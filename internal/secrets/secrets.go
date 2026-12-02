// Package secrets stores the per-guild upload tokens: in the OS keychain
// (Secret Service on Linux, Credential Manager on Windows), or in a 0600 file
// when no keychain answers (a headless server).
//
// Tokens travel as the Token type, which prints as "***" in every fmt verb,
// in JSON and in slog, so one cannot reach a log or an error by accident.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"

	"github.com/danljungstrom/Guildion-Sync/internal/atomicfile"
)

// Service is the keychain service name the tokens are filed under.
const Service = "guildion-sync"

// Masked is what a token looks like wherever it is printed.
const Masked = "***"

// ErrNotFound means no token is stored for that site.
var ErrNotFound = errors.New("no token stored for this guild site")

// Token is an upload secret. Only Reveal returns the real value.
type Token struct{ v string }

// NewToken wraps a secret.
func NewToken(v string) Token { return Token{v: v} }

// Reveal returns the secret itself, for the Authorization header and the
// keychain only.
func (t Token) Reveal() string { return t.v }

// Empty reports whether there is no secret.
func (t Token) Empty() bool { return t.v == "" }

// Format covers every fmt verb, including the ones (%d, %x) that would
// otherwise print the struct's field.
func (t Token) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, Masked) }
func (t Token) String() string               { return Masked }
func (t Token) GoString() string             { return Masked }
func (t Token) MarshalJSON() ([]byte, error) { return json.Marshal(Masked) }
func (t Token) MarshalText() ([]byte, error) { return []byte(Masked), nil }
func (t Token) LogValue() slog.Value         { return slog.StringValue(Masked) }

// Redact removes the secret from text that is about to be shown or logged
// (a server's error message could echo it).
func (t Token) Redact(s string) string {
	if t.v == "" {
		return s
	}
	return strings.ReplaceAll(s, t.v, Masked)
}

// Store keeps one token per guild site URL.
type Store interface {
	Get(site string) (Token, error)
	Set(site string, token Token) error
	Delete(site string) error
	// Where says where a token for site is (or would be) kept: "keychain" or "file".
	Where() string
}

// Open returns the token store for a config folder. mode "file" uses only
// the file; anything else tries the keychain first and falls back to the
// file when the keychain cannot be reached.
func Open(dir, mode string) Store {
	file := &fileStore{path: filepath.Join(dir, "tokens.json")}
	if mode == "file" {
		return file
	}
	return &autoStore{file: file}
}

// autoStore prefers the keychain. A token is written to the file only when
// the keychain refuses it, and read from the file only when the keychain has
// none.
type autoStore struct {
	file *fileStore
	mu   sync.Mutex
	down bool // the keychain failed; used for Where()
}

func (s *autoStore) Get(site string) (Token, error) {
	v, err := keyring.Get(Service, site)
	if err == nil && v != "" {
		return NewToken(v), nil
	}
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		s.setDown(true)
	}
	return s.file.Get(site)
}

func (s *autoStore) Set(site string, token Token) error {
	if err := keyring.Set(Service, site, token.Reveal()); err == nil {
		s.setDown(false)
		// Do not leave an older copy behind in the file.
		_ = s.file.Delete(site)
		return nil
	}
	s.setDown(true)
	return s.file.Set(site, token)
}

func (s *autoStore) Delete(site string) error {
	kerr := keyring.Delete(Service, site)
	ferr := s.file.Delete(site)
	if kerr != nil && !errors.Is(kerr, keyring.ErrNotFound) && ferr != nil {
		return ferr
	}
	return nil
}

func (s *autoStore) Where() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return "file"
	}
	return "keychain"
}

func (s *autoStore) setDown(v bool) {
	s.mu.Lock()
	s.down = v
	s.mu.Unlock()
}

// fileStore is tokens.json, mode 0600, in the config folder.
type fileStore struct {
	path string
	mu   sync.Mutex
}

func (s *fileStore) load() (map[string]string, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(raw, &m); err != nil {
		// Never quote the file's content in the error: it holds secrets.
		return nil, errors.New("tokens.json is not valid JSON")
	}
	return m, nil
}

func (s *fileStore) Get(site string) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return Token{}, err
	}
	v, ok := m[site]
	if !ok || v == "" {
		return Token{}, ErrNotFound
	}
	return NewToken(v), nil
}

func (s *fileStore) Set(site string, token Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return err
	}
	m[site] = token.Reveal()
	return s.save(m)
}

func (s *fileStore) Delete(site string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := m[site]; !ok {
		return nil
	}
	delete(m, site)
	if len(m) == 0 {
		err := os.Remove(s.path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return s.save(m)
}

func (s *fileStore) save(m map[string]string) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, append(raw, '\n'), 0o600)
}

func (s *fileStore) Where() string { return "file" }
