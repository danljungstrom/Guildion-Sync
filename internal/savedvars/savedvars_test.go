package savedvars

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func mustParse(t *testing.T, src string) map[string]any {
	t.Helper()
	g, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, src)
	}
	return g
}

func TestGoldenFixture(t *testing.T) {
	src, err := os.ReadFile("testdata/Guildion.lua")
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	db, ok := g["GuildionDB"].(*Table)
	if !ok {
		t.Fatalf("GuildionDB is %T", g["GuildionDB"])
	}
	if v, _ := db.Number("version"); v != 1 {
		t.Errorf("version = %v", v)
	}
	out := db.Table("outbox").Seq()
	if len(out) != 2 {
		t.Fatalf("outbox has %d entries", len(out))
	}
	raid := out[0].(*Table)
	if id, _ := raid.String("id"); id != "a1b2c3" {
		t.Errorf("raid id = %q", id)
	}
	if at := raid.Get("at"); at != int64(1789582411) {
		t.Errorf("raid at = %#v", at)
	}
	data, _ := raid.String("data")
	if !strings.HasPrefix(data, "GM1:eJyNUtFq") || !strings.HasSuffix(data, "N9/D2A==") {
		t.Errorf("raid data = %.20q...", data)
	}
	guild := out[1].(*Table)
	if kind, _ := guild.String("kind"); kind != "guild" {
		t.Errorf("second kind = %q", kind)
	}
	// Nested: sessions[1].encounters[1].roster == {1, 2}
	enc := db.Table("sessions").Seq()[0].(*Table).Table("encounters").Seq()[0].(*Table)
	if got := enc.Table("roster").Seq(); !reflect.DeepEqual(got, []any{int64(1), int64(2)}) {
		t.Errorf("roster = %#v", got)
	}
	if enc.Get("kill") != true {
		t.Errorf("kill = %#v", enc.Get("kill"))
	}
	if db.Table("settings").Get("offerSync") != false {
		t.Errorf("offerSync = %#v", db.Table("settings").Get("offerSync"))
	}
}

func TestScalars(t *testing.T) {
	g := mustParse(t, `
A = 42
B = -7
C = 3.5
D = -0.25
E = 1e3
F = 2.5E-2
G = -1.5e+10
H = 0x1F
I = true
J = false
K = nil
L = .5
`)
	want := map[string]any{
		"A": int64(42), "B": int64(-7), "C": 3.5, "D": -0.25, "E": 1000.0, "F": 0.025,
		"G": -1.5e10, "H": int64(31), "I": true, "J": false, "K": nil, "L": 0.5,
	}
	if !reflect.DeepEqual(g, want) {
		t.Errorf("got  %#v\nwant %#v", g, want)
	}
}

func TestStringEscapes(t *testing.T) {
	g := mustParse(t, `S = "a\\b\"c\nd\re\tf\065\0669\255|" T = 'it\'s "q"' U = "\x41\u{E5}\z
	   x" V = [[long
"raw" \n]] W = [==[a]]b]==] X = "tab	inside"`)
	if got, want := g["S"], "a\\b\"c\nd\re\tfAB9\xff|"; got != want {
		t.Errorf("S = %q, want %q", got, want)
	}
	if g["T"] != `it's "q"` {
		t.Errorf("T = %q", g["T"])
	}
	if g["U"] != "Aåx" {
		t.Errorf("U = %q", g["U"])
	}
	if g["V"] != "long\n\"raw\" \\n" {
		t.Errorf("V = %q", g["V"])
	}
	if g["W"] != "a]]b" {
		t.Errorf("W = %q", g["W"])
	}
	if g["X"] != "tab\tinside" {
		t.Errorf("X = %q", g["X"])
	}
}

func TestTables(t *testing.T) {
	g := mustParse(t, "T = {\n\t[\"empty\"] = {},\n\t[\"nested\"] = {\n\t\t{\n\t\t}, -- [1]\n\t\t{ { }, }, -- [2]\n\t},\n"+
		"\t[3] = \"three\",\n\t[-1] = \"minus\",\n\t[1.5] = \"float key\",\n\t[true] = 1,\n\tbare = 2;\n\t\"pos1\", -- [1]\n\tnil, -- [2]\n\tfalse,\n}\n")
	tb := g["T"].(*Table)
	if e := tb.Table("empty"); e == nil || len(e.Array) != 0 || len(e.Hash) != 0 {
		t.Errorf("empty = %#v", e)
	}
	nested := tb.Table("nested").Seq()
	if len(nested) != 2 || len(nested[1].(*Table).Array) != 1 {
		t.Errorf("nested = %#v", nested)
	}
	if tb.Hash[int64(3)] != "three" || tb.Hash[int64(-1)] != "minus" || tb.Hash[1.5] != "float key" || tb.Hash[true] != int64(1) {
		t.Errorf("hash = %#v", tb.Hash)
	}
	if tb.Get("bare") != int64(2) {
		t.Errorf("bare = %#v", tb.Get("bare"))
	}
	if !reflect.DeepEqual(tb.Array, []any{"pos1", nil, false}) {
		t.Errorf("array = %#v", tb.Array)
	}
}

func TestSeqContinuesWithIntegerKeys(t *testing.T) {
	g := mustParse(t, `T = { "a", "b", [3] = "c", [4.0] = "d", [6] = "skipped" }
U = { [1] = "x", [2] = "y" }`)
	if got := g["T"].(*Table).Seq(); !reflect.DeepEqual(got, []any{"a", "b", "c", "d"}) {
		t.Errorf("T = %#v", got)
	}
	if got := g["U"].(*Table).Seq(); !reflect.DeepEqual(got, []any{"x", "y"}) {
		t.Errorf("U = %#v", got)
	}
}

func TestComments(t *testing.T) {
	g := mustParse(t, "-- header\nA = 1 -- trailing\n--[[ block\nB = 2\n]]\nC = { 1, -- [1]\n--[==[ x ]==] 2 }\n-- last line without newline")
	if _, has := g["B"]; has || g["A"] != int64(1) {
		t.Errorf("globals = %#v", g)
	}
	if got := g["C"].(*Table).Array; !reflect.DeepEqual(got, []any{int64(1), int64(2)}) {
		t.Errorf("C = %#v", got)
	}
}

func TestUnknownValuesAreSkippedNotErrors(t *testing.T) {
	g := mustParse(t, `T = {
	["inf"] = 1.#INF,
	["ninf"] = -1.#INF,
	["nan"] = -nan(ind),
	["nan2"] = nan,
	["word"] = somefunc,
	["huge"] = 1e999,
	["ok"] = "still here",
	[nil] = "dropped",
	[{}] = "dropped",
	inf, -- positional unknown
}
After = 5`)
	tb := g["T"].(*Table)
	for _, k := range []string{"inf", "ninf", "nan", "nan2", "word", "huge"} {
		if _, ok := tb.Get(k).(Unknown); !ok {
			t.Errorf("%s = %#v, want Unknown", k, tb.Get(k))
		}
	}
	if tb.Get("ok") != "still here" || g["After"] != int64(5) {
		t.Errorf("values after unknown ones were lost: %#v", g)
	}
	if len(tb.Hash) != 7 {
		t.Errorf("hash has %d keys, want 7", len(tb.Hash))
	}
}

func TestSecondGlobalAndBOM(t *testing.T) {
	g := mustParse(t, "\xEF\xBB\xBF\r\nGuildionDB = {\r\n\t[\"version\"] = 1,\r\n}\r\nGuildionCharDB = {\r\n\t[\"x\"] = \"y\",\r\n}\r\nOther = nil\r\n")
	if len(g) != 3 {
		t.Fatalf("globals = %#v", g)
	}
	if s, _ := g["GuildionCharDB"].(*Table).String("x"); s != "y" {
		t.Errorf("second global = %#v", g["GuildionCharDB"])
	}
}

func TestBrokenFilesAreErrors(t *testing.T) {
	golden, err := os.ReadFile("testdata/Guildion.lua")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"cut in table":      "GuildionDB = {\n\t[\"outbox\"] = {\n\t\t{\n\t\t\t[\"at\"] = 17",
		"cut in string":     "GuildionDB = {\n\t[\"data\"] = \"GM1:eJyNUt",
		"cut after key":     "GuildionDB = {\n\t[\"data\"",
		"cut after equals":  "GuildionDB = ",
		"cut before equals": "GuildionDB",
		"missing comma":     "T = { 1 2 }",
		"stray close":       "T = { } }",
		"bad escape":        `S = "\q"`,
		"escape range":      `S = "\999"`,
		"newline in string": "S = \"a\nb\"",
		"not lua":           "<html>",
		"open long string":  "S = [[abc",
		"garbage value":     "S = @",
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: no error", name)
		} else {
			var se *SyntaxError
			if !errors.As(err, &se) || se.Line < 1 {
				t.Errorf("%s: error %v is not a SyntaxError with a line", name, err)
			}
		}
	}
	// Every strict prefix of the golden file that stops before its last
	// closing brace is a half-written file and must fail.
	end := strings.LastIndex(string(golden), "}")
	for _, cut := range []int{1, 10, 14, 15, 40, 200, 900, end / 2, end - 1, end} {
		if _, err := Parse(golden[:cut]); err == nil {
			t.Errorf("golden cut at %d bytes parsed without error", cut)
		}
	}
}

func TestDepthLimit(t *testing.T) {
	deep := "T = " + strings.Repeat("{", maxDepth+5) + strings.Repeat("}", maxDepth+5)
	if _, err := Parse([]byte(deep)); !errors.Is(err, ErrTooDeep) {
		t.Errorf("err = %v, want ErrTooDeep", err)
	}
	ok := "T = " + strings.Repeat("{", maxDepth) + strings.Repeat("}", maxDepth)
	if _, err := Parse([]byte(ok)); err != nil {
		t.Errorf("depth %d: %v", maxDepth, err)
	}
}

func TestEmptyFile(t *testing.T) {
	for _, src := range []string{"", "\n\n", "-- nothing\n"} {
		if g := mustParse(t, src); len(g) != 0 {
			t.Errorf("%q: %#v", src, g)
		}
	}
}

func FuzzParse(f *testing.F) {
	golden, _ := os.ReadFile("testdata/Guildion.lua")
	f.Add(golden)
	f.Add([]byte(`T = { [1.#INF] = -nan(ind), "\065", [[x]], a = {}, }`))
	f.Fuzz(func(t *testing.T, src []byte) {
		_, _ = Parse(src) // must not panic or hang
	})
}
