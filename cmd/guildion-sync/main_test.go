package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
)

const testToken = "tok_CLISECRET_0123456789abcdef"

func setup(t *testing.T) (dir, sv string, site *httptest.Server) {
	t.Helper()
	// Keep the search for WoW away from the real home folder.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir = t.TempDir()
	forever := filepath.Join(t.TempDir(), "World of Warcraft", "_forever_")
	sv = filepath.Join(forever, "WTF", "Account", "ACCOUNT", "SavedVariables")
	if err := os.MkdirAll(sv, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"tokenStore": "file", "wowDirs": []string{forever}})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.LinkRequest
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		if r.URL.Path == api.LinkPath && req.Code == "CODE-1" {
			io.WriteString(w, `{"success":true,"data":{"token":"`+testToken+`","guild":{"name":"Test Guild","realm":"Testrealm","slug":"test","siteUrl":"x"}}}`)
			return
		}
		if r.URL.Path == api.UploadPath {
			t.Error("a status or link command uploaded something")
		}
		w.WriteHeader(400)
		io.WriteString(w, `{"success":false,"error":"That code is not valid or has expired.","code":"invalid_code"}`)
	}))
	t.Cleanup(site.Close)
	return dir, sv, site
}

func cli(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(args, strings.NewReader(stdin), &out, &errb)
	if strings.Contains(out.String()+errb.String(), "CLISECRET") {
		t.Fatalf("the token was printed:\n%s\n%s", out.String(), errb.String())
	}
	return code, out.String(), errb.String()
}

func TestVersionHelpAndBadInput(t *testing.T) {
	if code, out, _ := cli(t, "", "version"); code != 0 || !strings.HasPrefix(out, "guildion-sync ") {
		t.Errorf("version: %d %q", code, out)
	}
	if code, _, errOut := cli(t, "", "--help"); code != 0 || !strings.Contains(errOut, "--headless") {
		t.Errorf("help: %d %q", code, errOut)
	}
	dir, _, _ := setup(t)
	for _, args := range [][]string{{"--nope"}, {"--config-dir", dir, "frobnicate"}, {"--config-dir", dir, "link"}, {"--config-dir", dir, "unlink"}, {"--config-dir", dir, "--log-level", "loud", "status"}, {"--config-dir", dir, "status", "extra"}} {
		if code, _, _ := cli(t, "", args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestLinkStatusUnlink(t *testing.T) {
	dir, sv, site := setup(t)
	golden, err := os.ReadFile("../../internal/savedvars/testdata/Guildion.lua")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sv, "Guildion.lua"), golden, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, _ := cli(t, "", "--config-dir", dir, "status")
	if code != 0 || !strings.Contains(out, "WoW: Forever installs: 1") || !strings.Contains(out, "2 outbox entries") ||
		!strings.Contains(out, "not linked:         2") || !strings.Contains(out, "would upload now:   0") {
		t.Fatalf("status before link: %d\n%s", code, out)
	}

	if code, _, errOut := cli(t, "", "link", "--config-dir", dir, "--site", site.URL, "--code", "WRONG"); code != 1 || !strings.Contains(errOut, "not valid or has expired") {
		t.Fatalf("bad code: %d %q", code, errOut)
	}
	// The code can come from standard input, so it stays out of the shell history.
	code, out, errOut := cli(t, "CODE-1\n", "link", "--config-dir", dir, "--site", site.URL, "--code", "-", "--label", "server")
	if code != 0 || !strings.Contains(out, "Linked Test Guild (Testrealm)") || !strings.Contains(out, "tokens.json") {
		t.Fatalf("link: %d %q %q", code, out, errOut)
	}

	code, out, _ = cli(t, "", "status", "--config-dir", dir)
	if code != 0 || !strings.Contains(out, "Linked guilds: 1") || !strings.Contains(out, "would upload now:   2") || !strings.Contains(out, "not linked:         0") {
		t.Fatalf("status after link: %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); !os.IsNotExist(err) {
		t.Error("status wrote state.json")
	}

	if code, out, _ := cli(t, "", "unlink", "--config-dir", dir, "--site", "test"); code != 0 || !strings.Contains(out, "Unlinked") {
		t.Fatalf("unlink by slug: %d %q", code, out)
	}
	if code, _, _ := cli(t, "", "unlink", "--config-dir", dir, "--site", site.URL); code != 1 {
		t.Errorf("second unlink: exit %d, want 1", code)
	}
}
