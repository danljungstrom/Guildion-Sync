package localui

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/upload"
)

const testToken = "tok_UISECRET_0123456789abcdef"

func fakeSite(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.LinkRequest
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		if r.URL.Path != api.LinkPath || req.Code != "CODE-1" {
			w.WriteHeader(400)
			io.WriteString(w, `{"success":false,"error":"Bad code <script>alert(1)</script>","code":"invalid_code"}`)
			return
		}
		io.WriteString(w, `{"success":true,"data":{"token":"`+testToken+`","guild":{"name":"Test <Guild>","realm":"Testrealm","slug":"test","siteUrl":"x"}}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newUI(t *testing.T) (*UI, *app.App) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"tokenStore":"file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(dir, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	a.Find = func([]string) []string { return nil }
	u := &UI{Backend: a, Version: "1.2.3"}
	t.Cleanup(u.Close)
	return u, a
}

func get(t *testing.T, target string, edit func(*http.Request)) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	if edit != nil {
		edit(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func post(t *testing.T, target string, form url.Values, edit func(*http.Request)) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if edit != nil {
		edit(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestPageIsLocalSecretAndDark(t *testing.T) {
	u, _ := newUI(t)
	base, err := u.URL("")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(base)
	if parsed.Hostname() != "127.0.0.1" || len(strings.Trim(parsed.Path, "/")) != 32 {
		t.Fatalf("address = %s (want 127.0.0.1 and a 128-bit path)", base)
	}
	if again, _ := u.URL("link"); again != base+"#link" {
		t.Errorf("a second open should reuse the page: %s", again)
	}
	status, body := get(t, base, nil)
	if status != 200 || !strings.Contains(body, "Link a guild") || !strings.Contains(body, `name="color-scheme" content="dark"`) || !strings.Contains(body, "Version 1.2.3") {
		t.Fatalf("status %d\n%s", status, body)
	}
	root := "http://" + parsed.Host
	for name, tc := range map[string]struct {
		target string
		edit   func(*http.Request)
		want   int
	}{
		"no secret":       {root + "/", nil, 404},
		"wrong secret":    {root + "/00000000000000000000000000000000/", nil, 404},
		"dns rebinding":   {base, func(r *http.Request) { r.Host = "evil.example:" + parsed.Port() }, 404},
		"cross-site":      {base, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		"foreign origin":  {base, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		"unknown subpath": {base + "nope", nil, 404},
	} {
		if status, _ := get(t, tc.target, tc.edit); status != tc.want {
			t.Errorf("%s: status %d, want %d", name, status, tc.want)
		}
	}
	if status, _ := post(t, base+"link", url.Values{"site": {"x"}, "code": {"y"}}, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }); status != 403 {
		t.Errorf("cross-origin POST: status %d", status)
	}
}

func TestLinkThroughThePage(t *testing.T) {
	site := fakeSite(t)
	u, a := newUI(t)
	base, _ := u.URL("")

	status, body := post(t, base+"link", url.Values{"site": {site.URL}, "code": {"WRONG"}, "label": {"my pc"}}, nil)
	if status != 200 || !strings.Contains(body, "Bad code &lt;script&gt;") || strings.Contains(body, "<script>") {
		t.Fatalf("error not shown or not escaped: %d\n%s", status, body)
	}
	if !strings.Contains(body, `value="`+site.URL+`"`) {
		t.Error("the address typed should still be in the form after an error")
	}

	status, body = post(t, base+"link", url.Values{"site": {site.URL}, "code": {"CODE-1"}, "label": {"my pc"}}, nil)
	if status != 200 || !strings.Contains(body, "Linked Test &lt;Guild&gt; (Testrealm)") {
		t.Fatalf("link: %d\n%s", status, body)
	}
	if strings.Contains(body, "UISECRET") {
		t.Fatal("the page shows the token")
	}
	if g := a.Config().Guilds; len(g) != 1 || g[0].SiteURL != site.URL {
		t.Fatalf("guilds = %+v", g)
	}

	status, body = post(t, base+"unlink", url.Values{"site": {site.URL}}, nil)
	if status != 200 || !strings.Contains(body, "Guild unlinked") || len(a.Config().Guilds) != 0 {
		t.Fatalf("unlink: %d", status)
	}
}

func TestFolderAndDevSetting(t *testing.T) {
	u, a := newUI(t)
	base, _ := u.URL("")
	_, body := get(t, base, nil)
	if !strings.Contains(body, "No WoW: Forever install was found") {
		t.Error("the page should say when WoW was not found")
	}
	_, body = post(t, base+"folder", url.Values{"path": {t.TempDir()}}, nil)
	if !strings.Contains(body, "no _forever_ folder") {
		t.Errorf("bad folder not explained:\n%s", body)
	}
	forever := filepath.Join(t.TempDir(), "World of Warcraft", "_forever_")
	if err := os.MkdirAll(forever, 0o755); err != nil {
		t.Fatal(err)
	}
	_, body = post(t, base+"folder", url.Values{"path": {filepath.Dir(forever)}}, nil)
	if !strings.Contains(body, "Added "+forever) || len(a.Config().WoWDirs) != 1 {
		t.Errorf("folder not added:\n%s", body)
	}
	post(t, base+"dev", url.Values{"on": {"1"}}, nil)
	if !a.Config().IncludeDev {
		t.Error("dev setting not saved")
	}
}

func TestCloseStopsServing(t *testing.T) {
	u, _ := newUI(t)
	base, _ := u.URL("")
	u.Close()
	client := &http.Client{Timeout: 2 * time.Second}
	if resp, err := client.Get(base); err == nil {
		resp.Body.Close()
		t.Error("the page still answers after Close")
	}
	if again, err := u.URL(""); err != nil || again == base {
		t.Errorf("reopening should give a new address: %s, %v", again, err)
	}
}

func TestStatusLine(t *testing.T) {
	now := time.Date(2026, 12, 2, 21, 30, 0, 0, time.Local)
	for want, s := range map[string]upload.GuildStatus{
		"Link again":                         {NeedsRelink: true, Waiting: 3},
		"nothing uploaded yet":               {},
		"last upload today 21:04":            {LastUpload: time.Date(2026, 12, 2, 21, 4, 0, 0, time.Local)},
		"last upload 30 Nov 08:15":           {LastUpload: time.Date(2026, 11, 30, 8, 15, 0, 0, time.Local)},
		"2 waiting (next try today 21:40)":   {Waiting: 2, RetryAt: now.Add(10 * time.Minute)},
		"1 waiting, 1 refused, 2 rejected":   {Waiting: 1, Refused: 1, Rejected: 2},
		"1 refused, last upload today 21:04": {Refused: 1, LastUpload: time.Date(2026, 12, 2, 21, 4, 0, 0, time.Local)},
	} {
		if got := StatusLine(s, false, now); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := StatusLine(upload.GuildStatus{Waiting: 4}, true, now); got != "4 waiting (paused)" {
		t.Errorf("paused: %q", got)
	}
	_ = context.Background
}
