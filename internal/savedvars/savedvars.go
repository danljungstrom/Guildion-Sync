// Package savedvars reads the Lua subset the WoW client writes into
// SavedVariables files: `Name = value` statements whose values are strings,
// numbers, booleans, nil and nested tables.
//
// It is a data reader, not a Lua interpreter. Anything it does not understand
// as a value (a bare identifier, a number such as 1.#INF) becomes Unknown and
// is skipped by callers; only a structurally broken file (cut off, unbalanced)
// is an error.
package savedvars

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Unknown stands for a value the reader skipped: an identifier that is not
// true/false/nil, or a number it could not read.
type Unknown struct{ Text string }

// Table is a Lua table. Positional items are in Array in file order; keyed
// items are in Hash, keyed by string, int64, float64 or bool.
type Table struct {
	Array []any
	Hash  map[any]any
}

// Get returns the value stored under a string key.
func (t *Table) Get(key string) any {
	if t == nil {
		return nil
	}
	return t.Hash[key]
}

// String returns the string stored under key, or ok=false when the key is
// missing or holds another type.
func (t *Table) String(key string) (string, bool) {
	s, ok := t.Get(key).(string)
	return s, ok
}

// Number returns the number stored under key as a float64.
func (t *Table) Number(key string) (float64, bool) {
	switch n := t.Get(key).(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// Table returns the table stored under key, or nil.
func (t *Table) Table(key string) *Table {
	sub, _ := t.Get(key).(*Table)
	return sub
}

// Seq returns the table as a list: the positional items followed by the
// values of the integer keys that continue the sequence ([n+1], [n+2], ...),
// the way Lua's ipairs would walk it.
func (t *Table) Seq() []any {
	if t == nil {
		return nil
	}
	out := t.Array
	copied := false
	for i := int64(len(t.Array)) + 1; ; i++ {
		v, ok := t.Hash[i]
		if !ok || v == nil {
			break
		}
		if !copied {
			out = append([]any(nil), t.Array...)
			copied = true
		}
		out = append(out, v)
	}
	return out
}

// maxDepth bounds table nesting so a hostile file cannot exhaust the stack.
const maxDepth = 200

// ErrTooDeep is returned for tables nested deeper than the reader allows.
var ErrTooDeep = errors.New("savedvars: tables nested too deep")

// SyntaxError describes where a file stopped making sense.
type SyntaxError struct {
	Line int
	Msg  string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("savedvars: line %d: %s", e.Line, e.Msg)
}

// Parse reads every top-level `Name = value` statement and returns the
// globals by name. A later assignment to the same name wins.
func Parse(src []byte) (map[string]any, error) {
	p := &parser{src: src, line: 1}
	// A UTF-8 byte order mark is not Lua, but editors add one.
	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		p.pos = 3
	}
	globals := map[string]any{}
	for {
		p.skipSpace()
		if p.eof() {
			return globals, nil
		}
		if p.peek() == ';' {
			p.pos++
			continue
		}
		name := p.ident()
		if name == "" {
			return nil, p.errf("expected a variable name, found %q", p.peek())
		}
		if name == "local" { // `local x = ...` is not written by the client, but harmless
			p.skipSpace()
			if name = p.ident(); name == "" {
				return nil, p.errf("expected a name after local")
			}
		}
		p.skipSpace()
		if p.eof() || p.peek() != '=' {
			return nil, p.errf("expected '=' after %s", name)
		}
		p.pos++
		v, err := p.value(0)
		if err != nil {
			return nil, err
		}
		globals[name] = v
	}
}

type parser struct {
	src  []byte
	pos  int
	line int
}

func (p *parser) eof() bool  { return p.pos >= len(p.src) }
func (p *parser) peek() byte { return p.src[p.pos] }

func (p *parser) errf(format string, args ...any) error {
	return &SyntaxError{Line: p.line, Msg: fmt.Sprintf(format, args...)}
}

// skipSpace skips white space and comments (`-- ...` to end of line and
// `--[[ ... ]]` blocks).
func (p *parser) skipSpace() {
	for !p.eof() {
		switch c := p.peek(); {
		case c == '\n':
			p.line++
			p.pos++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			p.pos++
		case c == '-' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '-':
			p.pos += 2
			if level, ok := p.longOpen(); ok {
				// An unterminated block comment simply ends the file.
				_, _ = p.longBody(level)
				continue
			}
			for !p.eof() && p.peek() != '\n' {
				p.pos++
			}
		default:
			return
		}
	}
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *parser) ident() string {
	start := p.pos
	if p.eof() || !isIdentStart(p.peek()) {
		return ""
	}
	for !p.eof() && (isIdentStart(p.peek()) || isDigit(p.peek())) {
		p.pos++
	}
	return string(p.src[start:p.pos])
}

func (p *parser) value(depth int) (any, error) {
	p.skipSpace()
	if p.eof() {
		return nil, p.errf("file ends where a value should be")
	}
	switch c := p.peek(); {
	case c == '{':
		return p.table(depth)
	case c == '"' || c == '\'':
		return p.quoted()
	case c == '[':
		if level, ok := p.longOpen(); ok {
			return p.longBody(level)
		}
		return nil, p.errf("unexpected '['")
	case isDigit(c) || c == '-' || c == '+' || c == '.':
		return p.number(), nil
	case isIdentStart(c):
		switch word := p.ident(); word {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "nil":
			return nil, nil
		default:
			return Unknown{Text: word}, nil
		}
	default:
		return nil, p.errf("unexpected %q", c)
	}
}

// number reads a numeric token generously (so that oddities like 1.#INF or
// -nan(ind) are consumed whole) and returns int64, float64 or Unknown.
func (p *parser) number() any {
	start := p.pos
	if c := p.peek(); c == '-' || c == '+' {
		p.pos++
	}
	hex := p.pos+1 < len(p.src) && p.src[p.pos] == '0' && (p.src[p.pos+1] == 'x' || p.src[p.pos+1] == 'X')
	for !p.eof() {
		c := p.peek()
		if isDigit(c) || isIdentStart(c) || c == '.' || c == '#' {
			p.pos++
			continue
		}
		if (c == '+' || c == '-') && p.pos > start {
			prev := p.src[p.pos-1]
			if (!hex && (prev == 'e' || prev == 'E')) || (hex && (prev == 'p' || prev == 'P')) {
				p.pos++
				continue
			}
		}
		if c == '(' && p.pos > start && isIdentStart(p.src[p.pos-1]) { // -nan(ind)
			for !p.eof() && p.peek() != ')' && p.peek() != '\n' {
				p.pos++
			}
			if !p.eof() && p.peek() == ')' {
				p.pos++
			}
			continue
		}
		break
	}
	text := string(p.src[start:p.pos])
	if i, err := strconv.ParseInt(text, 0, 64); err == nil && !strings.ContainsAny(text, "_") {
		return i
	}
	if strings.ContainsAny(text, "_") {
		return Unknown{Text: text}
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
		// Go accepts "inf"/"nan" spellings; Lua does not write them as numbers.
		return f
	}
	return Unknown{Text: text}
}

func (p *parser) table(depth int) (*Table, error) {
	if depth >= maxDepth {
		return nil, ErrTooDeep
	}
	p.pos++ // {
	t := &Table{}
	set := func(k, v any) {
		if t.Hash == nil {
			t.Hash = map[any]any{}
		}
		t.Hash[k] = v
	}
	for {
		p.skipSpace()
		if p.eof() {
			return nil, p.errf("file ends inside a table")
		}
		c := p.peek()
		switch {
		case c == '}':
			p.pos++
			return t, nil
		case c == '[':
			if level, ok := p.longOpen(); ok { // a positional long string
				s, err := p.longBody(level)
				if err != nil {
					return nil, err
				}
				t.Array = append(t.Array, s)
				break
			}
			p.pos++
			k, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			p.skipSpace()
			if p.eof() || p.peek() != ']' {
				return nil, p.errf("expected ']' after a table key")
			}
			p.pos++
			p.skipSpace()
			if p.eof() || p.peek() != '=' {
				return nil, p.errf("expected '=' after a table key")
			}
			p.pos++
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			if key, ok := normalKey(k); ok {
				set(key, v)
			}
		case isIdentStart(c):
			// Either `name = value` or a positional true/false/nil/identifier.
			save, saveLine := p.pos, p.line
			name := p.ident()
			p.skipSpace()
			if !p.eof() && p.peek() == '=' && !(p.pos+1 < len(p.src) && p.src[p.pos+1] == '=') {
				p.pos++
				v, err := p.value(depth + 1)
				if err != nil {
					return nil, err
				}
				set(name, v)
				break
			}
			p.pos, p.line = save, saveLine
			fallthrough
		default:
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			t.Array = append(t.Array, v)
		}
		p.skipSpace()
		if p.eof() {
			return nil, p.errf("file ends inside a table")
		}
		switch p.peek() {
		case ',', ';':
			p.pos++
		case '}':
			// closed on the next turn
		default:
			return nil, p.errf("expected ',' or '}' in a table, found %q", p.peek())
		}
	}
}

// normalKey turns a parsed key into a map key. Whole floats become int64 so
// [1] and [1.0] are the same slot, as in Lua. Keys that cannot be keys (nil,
// tables, unknown values) are dropped together with their value.
func normalKey(k any) (any, bool) {
	switch v := k.(type) {
	case string, int64, bool:
		return v, true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return int64(v), true
		}
		return v, true
	}
	return nil, false
}

func (p *parser) quoted() (string, error) {
	quote := p.peek()
	p.pos++
	var b strings.Builder
	for {
		if p.eof() {
			return "", p.errf("file ends inside a string")
		}
		c := p.peek()
		switch {
		case c == quote:
			p.pos++
			return b.String(), nil
		case c == '\n':
			return "", p.errf("line ends inside a string")
		case c != '\\':
			// Copy the run up to the next quote, escape or newline in one go:
			// export strings are hundreds of kilobytes.
			start := p.pos
			for !p.eof() {
				c = p.peek()
				if c == quote || c == '\\' || c == '\n' {
					break
				}
				p.pos++
			}
			b.Write(p.src[start:p.pos])
		default:
			p.pos++
			if p.eof() {
				return "", p.errf("file ends inside a string")
			}
			if err := p.escape(&b); err != nil {
				return "", err
			}
		}
	}
}

func (p *parser) escape(b *strings.Builder) error {
	c := p.peek()
	p.pos++
	switch c {
	case 'n':
		b.WriteByte('\n')
	case 'r':
		b.WriteByte('\r')
	case 't':
		b.WriteByte('\t')
	case 'a':
		b.WriteByte('\a')
	case 'b':
		b.WriteByte('\b')
	case 'f':
		b.WriteByte('\f')
	case 'v':
		b.WriteByte('\v')
	case '\\', '"', '\'':
		b.WriteByte(c)
	case '\n':
		p.line++
		b.WriteByte('\n')
	case '\r': // \ + CRLF is one line break
		if !p.eof() && p.peek() == '\n' {
			p.pos++
		}
		p.line++
		b.WriteByte('\n')
	case 'x':
		if p.pos+2 > len(p.src) {
			return p.errf("file ends inside a string")
		}
		n, err := strconv.ParseUint(string(p.src[p.pos:p.pos+2]), 16, 8)
		if err != nil {
			return p.errf(`bad \x escape in a string`)
		}
		p.pos += 2
		b.WriteByte(byte(n))
	case 'z':
		for !p.eof() {
			switch p.peek() {
			case '\n':
				p.line++
				p.pos++
				continue
			case ' ', '\t', '\r', '\f', '\v':
				p.pos++
				continue
			}
			break
		}
	case 'u':
		end := p.pos
		for end < len(p.src) && p.src[end] != '}' && end-p.pos < 12 {
			end++
		}
		if p.eof() || p.peek() != '{' || end >= len(p.src) || p.src[end] != '}' {
			return p.errf(`bad \u escape in a string`)
		}
		n, err := strconv.ParseUint(string(p.src[p.pos+1:end]), 16, 32)
		if err != nil {
			return p.errf(`bad \u escape in a string`)
		}
		p.pos = end + 1
		b.WriteRune(rune(n))
	default:
		if !isDigit(c) {
			return p.errf(`unknown escape \%c in a string`, c)
		}
		n := int(c - '0')
		for i := 0; i < 2 && !p.eof() && isDigit(p.peek()); i++ {
			n = n*10 + int(p.peek()-'0')
			p.pos++
		}
		if n > 255 {
			return p.errf(`escape \%d is out of range in a string`, n)
		}
		b.WriteByte(byte(n))
	}
	return nil
}

// longOpen reports whether a long bracket (`[[`, `[=[`, ...) opens at the
// current position and, if so, moves past it.
func (p *parser) longOpen() (level int, ok bool) {
	i := p.pos
	if i >= len(p.src) || p.src[i] != '[' {
		return 0, false
	}
	i++
	for i < len(p.src) && p.src[i] == '=' {
		level++
		i++
	}
	if i >= len(p.src) || p.src[i] != '[' {
		return 0, false
	}
	p.pos = i + 1
	return level, true
}

func (p *parser) longBody(level int) (string, error) {
	// A line break right after the opening bracket is not part of the text.
	if !p.eof() && p.peek() == '\r' {
		p.pos++
	}
	if !p.eof() && p.peek() == '\n' {
		p.pos++
		p.line++
	}
	closer := "]" + strings.Repeat("=", level) + "]"
	end := strings.Index(string(p.src[p.pos:]), closer)
	if end < 0 {
		p.pos = len(p.src)
		return "", p.errf("file ends inside a long string")
	}
	body := string(p.src[p.pos : p.pos+end])
	p.line += strings.Count(body, "\n")
	p.pos += end + len(closer)
	return body, nil
}
