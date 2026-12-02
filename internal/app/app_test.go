package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
)

const (
	testToken = "tok_APPSECRET_0123456789abcdef"
	fixture   = "../savedvars/testdata/Guildion.lua"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// site fakes a guild site: the link endpoint and the upload endpoint.
type site struct {
	*httptest.Server
	mu      sync.Mutex
	uploads []api.UploadRequest
	labels  []string
}

func newSite(t *testing.T) *site {
	s := &site{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case api.LinkPath:
			var req api.LinkRequest
			_ = json.Unmarshal(raw, &req)
			if req.Code != "CODE-1" {
				w.WriteHeader(400)
				io.WriteString(w, `{"success":false,"error":"That code is not valid or has expired.","code":"invalid_code"}`)
				return
			}
			s.mu.Lock()
			s.labels = append(s.labels, req.Label)
			s.mu.Unlock()
			io.WriteString(w, `{"success":true,"data":{"token":"`+testToken+`","guild":{"name":"Test Guild","realm":"Testrealm","slug":"test","siteUrl":"https://test.guildion.com"}}}`)
		case api.UploadPath:
			if r.Header.Get("Authorization") != "Bearer "+testToken {
				w.WriteHeader(401)
				io.WriteString(w, `{"success":false,"error":"Unknown token.","code":"unauthorized"}`)
				return
			}
			var req api.UploadRequest
			_ = json.Unmarshal(raw, &req)
			s.mu.Lock()
			s.uploads = append(s.uploads, req)
			s.mu.Unlock()
			io.WriteString(w, `{"success":true,"data":{"status":"accepted"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *site) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

type env struct {
	t       *testing.T
	app     *App
	dir     string // config folder
	sv      string // SavedVariables folder of the fake install
	forever string
	logs    *lockedBuffer
	notes   chan string
}

// newEnv builds a fake WoW install and an app pointed at it, with fast timings.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), logs: &lockedBuffer{}, notes: make(chan string, 16)}
	e.forever = filepath.Join(t.TempDir(), "World of Warcraft", "_forever_")
	e.sv = filepath.Join(e.forever, "WTF", "Account", "ACCOUNT", "SavedVariables")
	if err := os.MkdirAll(e.sv, 0o755); err != nil {
		t.Fatal(err)
	}
	// Tests must not touch the real keychain.
	if err := os.WriteFile(filepath.Join(e.dir, "config.json"), []byte(`{"tokenStore":"file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.app = e.open()
	return e
}

func (e *env) open() *App {
	e.t.Helper()
	a, err := New(e.dir, "test", slog.New(slog.NewTextHandler(e.logs, nil)))
	if err != nil {
		e.t.Fatal(err)
	}
	a.Find = func([]string) []string { return []string{e.forever} }
	a.Poll, a.Settle = 40*time.Millisecond, 30*time.Millisecond
	a.Notify = func(title, body string) { e.notes <- title + ": " + body }
	return a
}

func (e *env) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.app.Run(ctx); close(done) }()
	e.t.Cleanup(func() { cancel(); <-done })
}

func (e *env) put(name string, content []byte) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.sv, name), content, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func golden(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

// quiet lets several polls pass, so "nothing happened" means something.
func quiet() { time.Sleep(400 * time.Millisecond) }

func TestLinkWatchUploadNotify(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	g, err := e.app.Link(context.Background(), s.URL+"/settings/sync", "CODE-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "Test Guild" || g.SiteURL != s.URL || s.labels[0] == "" {
		t.Fatalf("linked %+v, label %q", g, s.labels)
	}
	e.run()
	quiet()
	if s.count() != 0 {
		t.Fatal("uploaded before the addon wrote anything")
	}

	e.put(FileRelease, golden(t))
	eventually(t, "both entries uploaded", func() bool { return s.count() == 2 })
	select {
	case note := <-e.notes:
		if note != "Raid log uploaded: Test Guild (Testrealm)" {
			t.Errorf("notification = %q", note)
		}
	case <-time.After(2 * time.Second):
		t.Error("no notification for the accepted raid log")
	}
	quiet()
	if s.count() != 2 || len(e.notes) != 0 {
		t.Fatalf("uploads repeated: %d requests, %d extra notifications", s.count(), len(e.notes))
	}
	snap := e.app.Snapshot()
	if len(snap.Files) != 1 || snap.Files[0].Entries != 2 || snap.Files[0].Err != "" || len(snap.Installs) != 1 {
		t.Errorf("snapshot = %+v", snap)
	}

	// Nothing secret or personal in the config, the state or the log.
	for _, name := range []string{"config.json", "state.json"} {
		raw, err := os.ReadFile(filepath.Join(e.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "APPSECRET") || strings.Contains(string(raw), "GM1:") {
			t.Errorf("%s holds a token or export data:\n%s", name, raw)
		}
	}
	if logs := e.logs.String(); strings.Contains(logs, "APPSECRET") || strings.Contains(logs, "GM1:") {
		t.Errorf("log holds a token or export data:\n%s", logs)
	}
	if raw, _ := os.ReadFile(filepath.Join(e.dir, "tokens.json")); !strings.Contains(string(raw), testToken) {
		t.Error("the token should be in tokens.json (file store was asked for)")
	}
}

func TestHalfWrittenFileIsIgnoredUntilItChanges(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	e.run()

	full := golden(t)
	e.put(FileRelease, full[:len(full)/2]) // the game is killed mid-write
	eventually(t, "the broken file is noticed", func() bool {
		snap := e.app.Snapshot()
		return len(snap.Files) == 1 && snap.Files[0].Err != ""
	})
	quiet()
	if s.count() != 0 {
		t.Fatalf("uploaded %d entries from half a file", s.count())
	}
	if n := strings.Count(e.logs.String(), "could not be read"); n != 1 {
		t.Fatalf("the broken file was read %d times; it must wait for its next change", n)
	}

	e.put(FileRelease, full) // the next /reload writes it whole
	eventually(t, "upload after the file is whole", func() bool { return s.count() == 2 })
	if snap := e.app.Snapshot(); snap.Files[0].Err != "" || snap.Files[0].Entries != 2 {
		t.Errorf("snapshot after repair = %+v", snap.Files)
	}

	// A good file that turns bad keeps its last good content: nothing is
	// re-uploaded, nothing is forgotten.
	e.put(FileRelease, full[:100])
	eventually(t, "second breakage noticed", func() bool { return e.app.Snapshot().Files[0].Err != "" })
	quiet()
	if snap := e.app.Snapshot(); s.count() != 2 || snap.Files[0].Entries != 2 {
		t.Errorf("after a later breakage: %d uploads, %+v", s.count(), snap.Files)
	}
}

func TestReplacedFileIsRead(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	e.put(FileRelease, []byte("GuildionDB = {\n\t[\"version\"] = 1,\n}\n")) // addon 0.7: no outbox yet
	e.run()
	eventually(t, "old file read", func() bool { return len(e.app.Snapshot().Files) == 1 })

	// WoW writes a new file and renames it over the old one.
	tmp := filepath.Join(e.sv, "Guildion.lua.tmp")
	if err := os.WriteFile(tmp, golden(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(e.sv, FileRelease)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "upload after replace", func() bool { return s.count() == 2 })
}

func TestDevFileOnlyWhenAskedFor(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	e.put(FileDev, golden(t))
	e.put("Guildion.sync-conflict-20261202-092655-ABCDEFG.lua", golden(t))
	e.run()
	quiet()
	if s.count() != 0 || len(e.app.Snapshot().Files) != 0 {
		t.Fatalf("read a file that is not Guildion.lua: %d uploads", s.count())
	}
	if err := e.app.SetIncludeDev(true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "dev file uploaded once enabled", func() bool { return s.count() == 2 })
	if files := e.app.Snapshot().Files; len(files) != 1 || filepath.Base(files[0].Path) != FileDev {
		t.Errorf("files = %+v", files)
	}
}

func TestLinkFromAnotherProcessIsPickedUp(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	e.put(FileRelease, golden(t))
	e.run()
	eventually(t, "entries listed as not linked", func() bool { return len(e.app.Snapshot().Report.NotLinked) == 2 })
	if s.count() != 0 {
		t.Fatal("uploaded without a link")
	}

	// `guildion-sync link` in a terminal while the tray is running.
	time.Sleep(20 * time.Millisecond) // a distinct config.json modification time
	cli := e.open()
	if _, err := cli.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "running app uploads after the link", func() bool { return s.count() == 2 })
}

func TestLinkErrors(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	for name, tc := range map[string]struct{ site, code, want string }{
		"bad code":   {s.URL, "WRONG", "not valid or has expired"},
		"no code":    {s.URL, "", "one-time code"},
		"plain http": {"http://myguild.guildion.com", "CODE-1", "https://"},
		"no site":    {"", "CODE-1", "guild site address"},
	} {
		_, err := e.app.Link(context.Background(), tc.site, tc.code, "pc")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.want)
		}
	}
	if len(e.app.Config().Guilds) != 0 {
		t.Error("a failed link left a guild behind")
	}
}

func TestUnlinkRemovesTheToken(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	if err := e.app.Unlink(s.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "tokens.json")); !os.IsNotExist(err) {
		t.Errorf("tokens.json still there: %v", err)
	}
	if len(e.app.Config().Guilds) != 0 {
		t.Error("guild still in config")
	}
	if err := e.app.Unlink(s.URL); err == nil {
		t.Error("unlinking twice should say so")
	}
}

func TestStatusDryRunSendsNothing(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	e.put(FileRelease, golden(t))
	e.app.ScanOnce()
	rep := e.app.Sync(context.Background(), true)
	if rep.Waiting() != 2 || rep.Entries != 2 || s.count() != 0 {
		t.Fatalf("dry run: %+v, %d uploads", rep, s.count())
	}
	if _, err := os.Stat(filepath.Join(e.dir, "state.json")); !os.IsNotExist(err) {
		t.Errorf("a dry run wrote state.json: %v", err)
	}
}

func TestAddWoWDir(t *testing.T) {
	e := newEnv(t)
	got, err := e.app.AddWoWDir(e.sv) // anything inside the install will do
	if err != nil || got != e.forever {
		t.Fatalf("got %q, %v", got, err)
	}
	if dirs := e.app.Config().WoWDirs; len(dirs) != 1 || dirs[0] != e.forever {
		t.Errorf("wowDirs = %v", dirs)
	}
	if _, err := e.app.AddWoWDir(t.TempDir()); err == nil {
		t.Error("a folder without _forever_ must be refused")
	}
}

func TestSlowSearchDoesNotBlockTheAppOrItsExit(t *testing.T) {
	s := newSite(t)
	e := newEnv(t)
	if _, err := e.app.Link(context.Background(), s.URL, "CODE-1", "pc"); err != nil {
		t.Fatal(err)
	}
	e.put(FileRelease, golden(t))
	release := make(chan struct{})
	calls := 0
	var mu sync.Mutex
	e.app.FindTimeout = 50 * time.Millisecond
	e.app.Find = func([]string) []string {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			return []string{e.forever}
		}
		<-release // a later search hangs on a slow disk
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.app.Run(ctx); close(done) }()
	eventually(t, "first uploads", func() bool { return s.count() == 2 })

	// A settings change forces a new search, which hangs.
	if err := e.app.SetIncludeDev(true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the slow search is reported", func() bool { return strings.Contains(e.logs.String(), "taking very long") })
	// The install found earlier is still watched meanwhile.
	e.put(FileDev, []byte(strings.Replace(string(golden(t)), "a1b2c3", "d4e5f6", 1)))
	eventually(t, "uploads continue during the slow search", func() bool { return s.count() == 3 })
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 2 {
		t.Errorf("%d searches started; a second one must not start while one hangs", n)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the app did not stop while a search was hanging")
	}
	close(release)
}
