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
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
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
	if status != 200 || !strings.Contains(body, "Link a guild") || !strings.Contains(body, `name="color-scheme" content="dark"`) || !strings.Contains(body, `<dd class="sel">1.2.3</dd>`) {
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

func TestAssetsAndScriptPolicy(t *testing.T) {
	u, _ := newUI(t)
	base, _ := u.URL("")
	for path, want := range map[string]string{
		"assets/app.css":                         "text/css",
		"assets/app.js":                          "javascript",
		"assets/coin.png":                        "image/png",
		"assets/banner.jpg":                      "image/jpeg",
		"assets/fonts/GuildionText-Regular.ttf":  "font/ttf",
		"assets/fonts/CinzelDecorative-Bold.ttf": "font/ttf",
	} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), want) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	resp, err := http.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP = %q: only the page's own files may run", csp)
	}
	parsed, _ := url.Parse(base)
	if status, _ := get(t, "http://"+parsed.Host+"/assets/app.js", nil); status != 404 {
		t.Errorf("assets without the secret: %d", status)
	}
	if status, _ := post(t, base+"assets/app.js", nil, nil); status != 404 {
		t.Errorf("POST to an asset: %d", status)
	}
}

func TestSwitchesAndOpenSite(t *testing.T) {
	u, a := newUI(t)
	var opened []string
	u.OpenExternal = func(s string) error { opened = append(opened, s); return nil }
	base, _ := u.URL("")
	post(t, base+"pause", url.Values{"on": {"1"}}, nil)
	post(t, base+"notify", url.Values{"on": {"0"}}, nil)
	_, body := post(t, base+"updates", url.Values{"on": {"0"}}, nil)
	c := a.Config()
	if !c.Paused || !c.NoNotifications || !c.NoUpdateCheck {
		t.Fatalf("switches not saved: %+v", c)
	}
	// The state line puts "WoW not found" ahead of "Paused" (this test has no
	// install), so the pause shows in the button and the switch.
	pausedSwitch := regexp.MustCompile(`aria-checked="true"><span class="label">Pause uploads<`)
	if !strings.Contains(body, "Resume uploads") || !pausedSwitch.MatchString(body) {
		t.Error("the page should show it is paused")
	}
	post(t, base+"pause", url.Values{"on": {"0"}}, nil)
	if a.Config().Paused {
		t.Error("resume not saved")
	}
	_, body = post(t, base+"open", url.Values{"site": {"https://evil.example"}}, nil)
	if len(opened) != 0 || !strings.Contains(body, "not linked") {
		t.Errorf("an address that is no linked guild was opened: %v", opened)
	}
}

// Every switch shows the position the setting is in and sends the other one,
// also for the settings config.json stores as "no...".
func TestSwitchPositions(t *testing.T) {
	stored := config.Config{Paused: true, NoNotifications: true, NoUpdateCheck: true, IncludeDev: true}
	for _, c := range []struct {
		cfg                         config.Config
		pause, notify, updates, dev bool
	}{
		{config.Config{}, false, true, true, false},
		{stored, true, false, false, true},
	} {
		s := switches(c.cfg)
		if s.Pause.On != c.pause || s.Notify.On != c.notify || s.Updates.On != c.updates || s.Dev.On != c.dev {
			t.Errorf("switches(%+v) = %+v", c.cfg, s)
		}
	}
	u, _ := newUI(t)
	base, _ := u.URL("")
	_, body := get(t, base, nil)
	for action, on := range map[string]string{"pause": "1", "notify": "0", "updates": "0", "dev": "1"} {
		if !regexp.MustCompile(`action="` + action + `">\s*<input type="hidden" name="on" value="` + on + `">\s*<button class="switchrow"`).MatchString(body) {
			t.Errorf("%s: pressing the switch should send on=%s", action, on)
		}
	}
}

func TestInInstall(t *testing.T) {
	forever := filepath.Join("wow", "_forever_")
	in := filepath.Join(forever, "WTF", "Guildion.lua")
	if got, want := inInstall(in, []string{"other", forever}), filepath.Join("WTF", "Guildion.lua"); got != want {
		t.Errorf("inside: got %q, want %q", got, want)
	}
	if got := inInstall(in, []string{"other"}); got != in {
		t.Errorf("outside: got %q, want the whole path", got)
	}
}

func TestMark(t *testing.T) {
	snap := app.Snapshot{}
	if got := mark(snap); got != (markView{"No game", "bad"}) {
		t.Errorf("no install: %+v", got)
	}
	snap.Installs = []string{"/wow/_forever_"}
	if got := mark(snap); got != (markView{"No guild", "idle"}) {
		t.Errorf("no guild: %+v", got)
	}
	snap.Config.Guilds = []config.Guild{{Name: "Test Guild"}}
	if got := mark(snap); got != (markView{"Watching", ""}) {
		t.Errorf("all well: %+v", got)
	}
	snap.Config.Paused = true
	if got := mark(snap); got != (markView{"Paused", "warn"}) {
		t.Errorf("paused: %+v", got)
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

func TestJoinWords(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"a"}, "a"},
		{[]string{"a", "b"}, "a and b"},
		{[]string{"a", "b", "c"}, "a, b and c"},
	} {
		if got := joinWords(c.in); got != c.want {
			t.Errorf("joinWords(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWaitingAndHeldInWords(t *testing.T) {
	got := waiting([]upload.Skipped{
		{Kind: "guild", ID: "aaaaaaaa", Guild: "Mock Guild", Realm: "Testrealm"},
		{Kind: "guild", ID: "bbbbbbbb", Guild: "Mock Guild", Realm: "Testrealm"},
		{Kind: "raid", ID: "a1b2c3", Guild: "Mock Guild", Realm: "Testrealm"},
		{Kind: "raid", ID: "d4e5f6", Guild: "Other", Realm: "Testrealm"},
		{Kind: "professions", ID: "cccccccc", Guild: "Other", Realm: "Testrealm"},
		{Kind: "talents", ID: "dddddddd", Guild: "Other", Realm: "Testrealm"},
		{Kind: "raid", ID: "0a0b0c"},
	})
	want := []waitView{
		{Guild: "Mock Guild", Realm: "Testrealm", What: "The roster and 1 raid log"},
		{Guild: "Other", Realm: "Testrealm", What: "1 raid log, professions and talents"},
		{Guild: "Outside a guild", What: "1 raid log"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	h := held([]upload.Skipped{
		{Kind: "raid", ID: "a1b2c3", Guild: "Mock Guild", Reason: "refused"},
		{Kind: "guild", ID: "aaaaaaaa", Guild: "Mock Guild", Reason: "rejected", Message: "Roster too large"},
		{Kind: "professions", ID: "cccccccc", Guild: "Mock Guild", Reason: "refused", Message: "Your account is not in this guild."},
		{Kind: "talents", ID: "dddddddd", Guild: "Mock Guild", Reason: "rejected"},
	})
	if len(h) != 1 || len(h[0].Items) != 4 ||
		h[0].Items[2] != (heldItem{What: "Professions", Why: "Your account is not in this guild."}) || h[0].Items[0].What != "Raid log" || !strings.Contains(h[0].Items[0].Why, "lacks the right") ||
		h[0].Items[3].What != "Talents" || h[0].Items[1] != (heldItem{What: "Roster", Why: "Roster too large"}) {
		t.Errorf("held = %+v", h)
	}
}
