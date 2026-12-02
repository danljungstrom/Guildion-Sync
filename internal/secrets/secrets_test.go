package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

const secret = "tok_SUPERSECRET_1234567890"

func TestTokenNeverPrints(t *testing.T) {
	tok := NewToken(secret)
	type holder struct {
		T Token
		P *Token
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("x", "token", tok, "holder", holder{tok, &tok})
	jsonLog := slog.New(slog.NewJSONHandler(&buf, nil))
	jsonLog.Info("x", "token", tok, "holder", holder{tok, &tok})
	raw, _ := json.Marshal(holder{tok, &tok})
	buf.Write(raw)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		fmt.Fprintf(&buf, verb+" "+verb+" "+verb+"\n", tok, &tok, holder{tok, &tok})
	}
	fmt.Fprintln(&buf, tok, &tok, fmt.Errorf("failed with %v: %w", tok, errors.New("x")))
	if strings.Contains(buf.String(), secret) || strings.Contains(buf.String(), "SUPERSECRET") {
		t.Fatalf("token leaked:\n%s", buf.String())
	}
	if tok.Reveal() != secret {
		t.Error("Reveal lost the value")
	}
	if got := tok.Redact("server said: bad token " + secret + "!"); strings.Contains(got, secret) || !strings.Contains(got, Masked) {
		t.Errorf("Redact = %q", got)
	}
}

func TestFileStore(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, "file")
	if _, err := s.Get("https://a.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if err := s.Set("https://a.example", NewToken(secret)); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("https://b.example", NewToken("other")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("https://a.example")
	if err != nil || got.Reveal() != secret {
		t.Fatalf("got %v, %v", got, err)
	}
	path := filepath.Join(dir, "tokens.json")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("tokens.json mode = %v, %v", info.Mode(), err)
		}
	}
	if err := s.Delete("https://a.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("https://a.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.Delete("https://b.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("empty tokens.json should be removed: %v", err)
	}
	if err := s.Delete("https://never.example"); err != nil {
		t.Errorf("deleting a missing token: %v", err)
	}
}

func TestBrokenFileDoesNotLeak(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte(`{"x": "`+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(dir, "file").Get("x")
	if err == nil || strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("err = %v", err)
	}
}

func TestAutoStoreUsesKeychain(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	s := Open(dir, "")
	if err := s.Set("https://a.example", NewToken(secret)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tokens.json")); !os.IsNotExist(err) {
		t.Fatal("token went to the file although the keychain works")
	}
	got, err := s.Get("https://a.example")
	if err != nil || got.Reveal() != secret || s.Where() != "keychain" {
		t.Fatalf("got %v, %v, where=%s", got, err, s.Where())
	}
	if err := s.Delete("https://a.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("https://a.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestAutoStoreFallsBackToFile(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	t.Cleanup(keyring.MockInit)
	dir := t.TempDir()
	s := Open(dir, "auto")
	if err := s.Set("https://a.example", NewToken(secret)); err != nil {
		t.Fatal(err)
	}
	if s.Where() != "file" {
		t.Errorf("where = %s", s.Where())
	}
	got, err := s.Get("https://a.example")
	if err != nil || got.Reveal() != secret {
		t.Fatalf("got %v, %v", got, err)
	}
	if err := s.Delete("https://a.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("https://a.example"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}
