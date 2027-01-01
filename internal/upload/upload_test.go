package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/outbox"
	"github.com/danljungstrom/Guildion-Sync/internal/secrets"
	"github.com/danljungstrom/Guildion-Sync/internal/store"
)

const testToken = "tok_TESTSECRET_abcdef0123456789"

// fakeSite is a stand-in for a guild site's upload API.
type fakeSite struct {
	*httptest.Server
	mu       sync.Mutex
	requests []api.UploadRequest
	auth     []string
	// respond decides the answer; nil means 200 accepted.
	respond func(n int, req api.UploadRequest) (status int, body string, header http.Header)
}

func ok(status string) (int, string, http.Header) {
	return 200, `{"success":true,"data":{"status":"` + status + `"}}`, nil
}

func fail(status int, code, msg string) (int, string, http.Header) {
	return status, fmt.Sprintf(`{"success":false,"error":%q,"code":%q}`, msg, code), nil
}

func newFakeSite(t *testing.T) *fakeSite {
	t.Helper()
	f := &fakeSite{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != api.UploadPath {
			http.NotFound(w, r)
			return
		}
		var req api.UploadRequest
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("fake site: bad body: %v", err)
		}
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		n := len(f.requests)
		respond := f.respond
		f.mu.Unlock()
		status, body, header := ok("accepted")
		if respond != nil {
			status, body, header = respond(n, req)
		}
		for k, v := range header {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSite) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeSite) ids() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for _, r := range f.requests {
		ids = append(ids, r.Kind+":"+r.ID+":"+r.Data)
	}
	return strings.Join(ids, " ")
}

func (f *fakeSite) set(respond func(n int, req api.UploadRequest) (int, string, http.Header)) {
	f.mu.Lock()
	f.respond = respond
	f.mu.Unlock()
}

// rig is an engine wired to fake sites with a clock the test moves.
type rig struct {
	t        *testing.T
	eng      *Engine
	clock    time.Time
	guilds   []config.Guild
	files    map[string][]outbox.Entry
	logs     *bytes.Buffer
	accepted []string
	dir      string
}

func newRig(t *testing.T, sites ...*fakeSite) *rig {
	t.Helper()
	r := &rig{t: t, clock: time.Unix(1_800_000_000, 0), files: map[string][]outbox.Entry{}, logs: &bytes.Buffer{}, dir: t.TempDir()}
	tokens := secrets.Open(r.dir, "file")
	names := []string{"Test Guild", "Other Guild", "Third"}
	for i, s := range sites {
		g := config.Guild{SiteURL: s.URL, Slug: fmt.Sprintf("g%d", i), Name: names[i], Realm: "Testrealm"}
		r.guilds = append(r.guilds, g)
		if err := tokens.Set(s.URL, secrets.NewToken(testToken)); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Load(store.Path(r.dir))
	if err != nil {
		t.Fatal(err)
	}
	r.eng = &Engine{
		Client:     api.New("test"),
		Tokens:     tokens,
		State:      st,
		Log:        slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:        func() time.Time { return r.clock },
		Jitter:     func(d time.Duration) time.Duration { return d },
		OnAccepted: func(g config.Guild, e outbox.Entry) { r.accepted = append(r.accepted, g.Name+":"+e.ID) },
	}
	return r
}

func (r *rig) pass() Report {
	r.t.Helper()
	return r.eng.Process(context.Background(), Input{Files: r.files, Guilds: r.guilds})
}

func (r *rig) advance(d time.Duration) { r.clock = r.clock.Add(d) }

func raid(id, data string, at int64) outbox.Entry {
	return outbox.Entry{ID: id, Kind: outbox.KindRaid, Guild: "Test Guild", Realm: "Testrealm", At: at, Data: data}
}

func roster(id, data string, at int64) outbox.Entry {
	return outbox.Entry{ID: id, Kind: outbox.KindGuild, Guild: "Test Guild", Realm: "Testrealm", At: at, Data: data}
}

func TestGoldenFixtureUploadsBothEntries(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	entries, err := outbox.ReadFile("../savedvars/testdata/Guildion.lua")
	if err != nil {
		t.Fatal(err)
	}
	r.files["Guildion.lua"] = entries
	rep := r.pass()
	if rep.Uploaded != 2 || site.count() != 2 || rep.Entries != 2 {
		t.Fatalf("report = %+v, requests = %d", rep, site.count())
	}
	// Body is the entry as is; the token is in the header only.
	if site.requests[0].Data != entries[0].Data || site.requests[0].ID != "a1b2c3" || site.requests[0].Guild != "Test Guild" || site.requests[0].Realm != "Testrealm" {
		t.Errorf("request = %+v", site.requests[0])
	}
	if site.auth[0] != "Bearer "+testToken {
		t.Errorf("Authorization = %q", site.auth[0])
	}
	if len(r.accepted) != 1 || r.accepted[0] != "Test Guild:a1b2c3" {
		t.Errorf("notifications = %v (want the raid only)", r.accepted)
	}
	if rep2 := r.pass(); rep2.Uploaded != 0 || site.count() != 2 {
		t.Errorf("second pass uploaded again: %+v", rep2)
	}
}

func TestRouting(t *testing.T) {
	a, b := newFakeSite(t), newFakeSite(t)
	r := newRig(t, a, b) // a = "Test Guild", b = "Other Guild", both on Testrealm
	r.files["f.lua"] = []outbox.Entry{
		{ID: "000001", Kind: "raid", Guild: "TEST guild", Realm: "testREALM", At: 1, Data: "GM1:one"},
		{ID: "000002", Kind: "raid", Guild: "Other Guild", Realm: "Testrealm", At: 2, Data: "GM1:two"},
		{ID: "000003", Kind: "raid", Guild: "", Realm: "Testrealm", At: 3, Data: "GM1:pug"},
		{ID: "000004", Kind: "raid", Guild: "Test Guild", Realm: "Elsewhere", At: 4, Data: "GM1:other realm"},
		{ID: "000005", Kind: "raid", Guild: "Strangers", Realm: "Testrealm", At: 5, Data: "GM1:strangers"},
		{ID: "g3ar", Kind: "gear", Guild: "Test Guild", Realm: "Testrealm", At: 6, Data: "GM1:later kind"},
		{ID: "aaaaaaaa", Kind: "guild", Guild: "other guild", Realm: "Testrealm", At: 7, Data: "GM1:roster"},
		{ID: "bbbbbbbb", Kind: "guild", Guild: "Strangers", Realm: "Testrealm", At: 8, Data: "GM1:strangers roster"},
	}
	rep := r.pass()
	if got := a.ids(); got != "raid:000001:GM1:one" {
		t.Errorf("site a got %q", got)
	}
	if got := b.ids(); got != "raid:000002:GM1:two guild:aaaaaaaa:GM1:roster" {
		t.Errorf("site b got %q", got)
	}
	if rep.UnknownKinds != 1 {
		t.Errorf("unknown kinds = %d", rep.UnknownKinds)
	}
	var skipped []string
	for _, s := range rep.NotLinked {
		skipped = append(skipped, s.ID+"="+s.Reason)
	}
	if got, want := strings.Join(skipped, ","), "000003=not linked,000004=not linked,000005=not linked,bbbbbbbb=not linked"; got != want {
		t.Errorf("not linked = %s\nwant        %s", got, want)
	}
	// The request keeps the guild and realm exactly as the addon wrote them.
	if a.requests[0].Guild != "TEST guild" || a.requests[0].Realm != "testREALM" {
		t.Errorf("request rewrote guild/realm: %+v", a.requests[0])
	}
}

func TestRoute(t *testing.T) {
	g := func(name, realm string) config.Guild { return config.Guild{Name: name, Realm: realm} }
	cases := []struct {
		name         string
		guilds       []config.Guild
		guild, realm string
		want         int // -1 = not linked
	}{
		{"realm given and equal", []config.Guild{g("Test Guild", "Testrealm")}, " test GUILD ", "TESTREALM", 0},
		{"realm given and different", []config.Guild{g("Test Guild", "Testrealm")}, "Test Guild", "Elsewhere", -1},
		{"realm spelled the other way", []config.Guild{g("Test Guild", "PyrewoodVillage")}, "Test Guild", "Pyrewood Village", 0},
		{"apostrophe and hyphen", []config.Guild{g("Test Guild", "Azjol-Nerub"), g("Test Guild", "Kel'Thuzad")}, "Test Guild", "kelthuzad", 1},
		{"site names no realm", []config.Guild{g("Test Guild", "")}, "Test Guild", "Whatever", 0},
		{"site names no realm, entry has none", []config.Guild{g("Test Guild", "")}, "Test Guild", "", 0},
		{"a guild with the realm wins over one without", []config.Guild{g("Test Guild", ""), g("Test Guild", "Testrealm")}, "Test Guild", "Testrealm", 1},
		{"the one without takes the other realms", []config.Guild{g("Test Guild", ""), g("Test Guild", "Testrealm")}, "Test Guild", "Elsewhere", 0},
		{"two without a realm cannot be told apart", []config.Guild{g("Test Guild", ""), g("Test Guild", "")}, "Test Guild", "Testrealm", -1},
		{"another name", []config.Guild{g("Test Guild", "")}, "Test Guilds", "Testrealm", -1},
		{"no guild", []config.Guild{g("", ""), g("Test Guild", "")}, "", "Testrealm", -1},
		{"spaces inside a name count", []config.Guild{g("TestGuild", "")}, "Test Guild", "Testrealm", -1},
	}
	for _, c := range cases {
		i, ok := route(c.guilds, c.guild, c.realm)
		if got := map[bool]int{true: i, false: -1}[ok]; got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// A WoW: Forever site stores no realm, so its link answer has none: the guild
// then takes its name's entries whatever realm the addon wrote, and a 403 held
// under that realm is still found when the guild is linked again.
func TestGuildLinkedWithoutARealm(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	r.guilds[0].Realm = ""
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:one", 1)}
	site.set(func(int, api.UploadRequest) (int, string, http.Header) { return fail(403, "forbidden", "no") })
	if rep := r.pass(); len(rep.NotLinked) != 0 || len(rep.Held) != 1 {
		t.Fatalf("first pass: %+v", rep)
	}
	if site.requests[0].Realm != "Testrealm" {
		t.Errorf("request realm = %q, want the addon's", site.requests[0].Realm)
	}
	site.set(func(int, api.UploadRequest) (int, string, http.Header) { return ok("accepted") })
	if r.pass(); site.count() != 1 {
		t.Fatalf("a refused entry was retried at once: %d requests", site.count())
	}
	r.guilds[0].LinkedAt = r.guilds[0].LinkedAt.Add(time.Minute) // linked again
	if rep := r.pass(); site.count() != 2 || len(rep.Held) != 0 {
		t.Errorf("after linking again: %d requests, held %+v", site.count(), rep.Held)
	}
}

func TestRaidDedupe(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:A", 10)}
	r.pass()
	r.pass()
	if site.count() != 1 {
		t.Fatalf("unchanged raid went up %d times", site.count())
	}
	// A loot award undone after the raid: same id, new data.
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:B", 11)}
	r.pass()
	r.pass()
	if got := site.ids(); got != "raid:a1b2c3:GM1:A raid:a1b2c3:GM1:B" {
		t.Fatalf("after change: %s", got)
	}
	// ... and redone: back to the first version. The server holds B, so A goes up again.
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:A", 12)}
	r.pass()
	r.pass()
	if got := site.ids(); got != "raid:a1b2c3:GM1:A raid:a1b2c3:GM1:B raid:a1b2c3:GM1:A" {
		t.Fatalf("after change back: %s", got)
	}
	// A new stamp with the same data (the addon re-adds at load) is not news.
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:A", 99)}
	if r.pass(); site.count() != 3 {
		t.Fatalf("same data, new stamp went up: %s", site.ids())
	}
	// A reused id (old session pruned) with other data is a new raid.
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:another night", 500)}
	if r.pass(); site.count() != 4 {
		t.Fatalf("reused id did not go up: %s", site.ids())
	}
}

func shared(id, data, recorder, via string, at int64) outbox.Entry {
	e := raid(id, data, at)
	e.Recorder, e.Via = recorder, via
	return e
}

func (f *fakeSite) vias() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, r.ID+"="+r.Via)
	}
	return strings.Join(out, " ")
}

func TestSharedRaidSendsVia(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	own := raid("a1b2c3", "GM1:mine", 10)
	own.Recorder = "Brisa"
	r.files["f.lua"] = []outbox.Entry{own, shared("d4e5f6", "GM1:theirs", "Aldrin", "Thandor", 11)}
	r.pass()
	if got := site.vias(); got != "a1b2c3= d4e5f6=Thandor" {
		t.Fatalf("vias = %s", got)
	}
}

func TestSharedRaidIsKeyedByRecorder(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// Raid ids are unique per recorder only: the player's own raid and two
	// guildies' raids may all carry the same id.
	r.files["f.lua"] = []outbox.Entry{
		raid("a1b2c3", "GM1:mine", 10),
		shared("a1b2c3", "GM1:aldrin", "Aldrin", "Thandor", 11),
		shared("a1b2c3", "GM1:pip", "Pip", "Pip", 12),
	}
	r.pass()
	r.pass()
	if site.count() != 3 {
		t.Fatalf("raids sharing an id: %s", site.ids())
	}
	// The same recording handed over by another guildie is not news.
	r.files["f.lua"] = append(r.files["f.lua"], shared("a1b2c3", "GM1:aldrin", "aldrin", "Pip", 13))
	if r.pass(); site.count() != 3 {
		t.Fatalf("same recording via another guildie went up again: %s", site.ids())
	}
	// Each keeps its own versions: Aldrin's edit goes up, nobody else's does.
	r.files["f.lua"] = []outbox.Entry{
		raid("a1b2c3", "GM1:mine", 10),
		shared("a1b2c3", "GM1:aldrin v2", "Aldrin", "Thandor", 20),
		shared("a1b2c3", "GM1:pip", "Pip", "Pip", 12),
	}
	if r.pass(); site.count() != 4 {
		t.Fatalf("after Aldrin's edit: %s", site.ids())
	}
}

func TestSharedRaidRefusedIsHeldApart(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// A member without raids.manage: the site refuses every raid log.
	site.set(func(n int, req api.UploadRequest) (int, string, http.Header) {
		if req.Via != "" {
			return fail(403, "forbidden", "no")
		}
		return ok("accepted")
	})
	r.files["f.lua"] = []outbox.Entry{
		raid("a1b2c3", "GM1:mine", 10),
		shared("a1b2c3", "GM1:aldrin", "Aldrin", "Thandor", 11),
	}
	r.pass()
	if got := site.vias(); got != "a1b2c3= a1b2c3=Thandor" {
		t.Fatalf("first pass: %s", got)
	}
	// The refusal holds the shared one only; the own raid stays done.
	r.pass()
	if site.count() != 2 {
		t.Fatalf("held shared raid retried at once: %s", site.vias())
	}
	r.clock = r.clock.Add(25 * time.Hour)
	r.pass()
	if got := site.vias(); got != "a1b2c3= a1b2c3=Thandor a1b2c3=Thandor" {
		t.Fatalf("after a day: %s", got)
	}
}

func TestTwoFilesWithDifferentVersionsDoNotPingPong(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// Two accounts' files (or a Syncthing copy) hold different versions of one raid.
	r.files["a/Guildion.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:A", 10)}
	r.files["b/Guildion.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:B", 11)}
	for i := 0; i < 5; i++ {
		r.pass()
	}
	if got := site.ids(); got != "raid:a1b2c3:GM1:A raid:a1b2c3:GM1:B" {
		t.Fatalf("got %s", got)
	}
	// The same version in both files goes up once.
	r.files["a/Guildion.lua"] = []outbox.Entry{raid("d4e5f6", "GM1:same", 20)}
	r.files["b/Guildion.lua"] = []outbox.Entry{raid("d4e5f6", "GM1:same", 20)}
	r.pass()
	r.pass()
	if site.count() != 3 {
		t.Fatalf("same entry in two files: %s", site.ids())
	}
}

func TestRosterDedupe(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	step := func(e ...outbox.Entry) {
		r.files["f.lua"] = e
		r.pass()
		r.pass()
	}
	step(roster("aaaaaaaa", "GM1:rosterA t1", 100))
	// The quiet 6-hourly read: same roster, new stamp and data -> not news.
	step(roster("aaaaaaaa", "GM1:rosterA t2", 200))
	if got := site.ids(); got != "guild:aaaaaaaa:GM1:rosterA t1" {
		t.Fatalf("unchanged roster: %s", got)
	}
	// A -> B -> A: all three go up (the id is compared with the LAST accepted one).
	step(roster("aaaaaaaa", "GM1:rosterA t2", 200), roster("bbbbbbbb", "GM1:rosterB", 300))
	step(roster("bbbbbbbb", "GM1:rosterB", 300), roster("aaaaaaaa", "GM1:rosterA t3", 400))
	want := "guild:aaaaaaaa:GM1:rosterA t1 guild:bbbbbbbb:GM1:rosterB guild:aaaaaaaa:GM1:rosterA t3"
	if got := site.ids(); got != want {
		t.Fatalf("A -> B -> A:\ngot  %s\nwant %s", got, want)
	}
}

func TestOnlyTheNewestRosterGoesUp(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// The outbox keeps up to 20 older rosters; a second account's file has its own.
	r.files["a.lua"] = []outbox.Entry{roster("11111111", "GM1:old", 100), roster("22222222", "GM1:mid", 200), roster("33333333", "GM1:new", 300)}
	r.files["b.lua"] = []outbox.Entry{roster("44444444", "GM1:other account, older", 250)}
	r.pass()
	r.pass()
	if got := site.ids(); got != "guild:33333333:GM1:new" {
		t.Fatalf("got %s", got)
	}
	// The newest one ages out of the outbox: an older roster must not replace it.
	r.files["a.lua"] = nil
	r.pass()
	if site.count() != 1 {
		t.Fatalf("an older roster went up after the newest left the outbox: %s", site.ids())
	}
}

func profs(id, data string, at int64) outbox.Entry {
	return outbox.Entry{ID: id, Kind: outbox.KindProfessions, Guild: "Test Guild", Realm: "Testrealm", At: at, Data: data}
}

func TestProfessionsGoUpNewestPerFile(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// Two WoW accounts: each file holds its own characters' export.
	r.files["a.lua"] = []outbox.Entry{profs("11111111", "GM1:a old", 100), profs("22222222", "GM1:a new", 200)}
	r.files["b.lua"] = []outbox.Entry{profs("33333333", "GM1:b", 150)}
	r.pass()
	r.pass()
	want := "professions:33333333:GM1:b professions:22222222:GM1:a new"
	if got := site.ids(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// An unchanged export (same id, new stamp and data) is not news.
	r.files["a.lua"] = []outbox.Entry{profs("22222222", "GM1:a new t2", 300)}
	r.pass()
	if site.count() != 2 {
		t.Fatalf("an unchanged export went up again: %s", site.ids())
	}
	// A changed one is.
	r.files["a.lua"] = []outbox.Entry{profs("44444444", "GM1:a changed", 400)}
	r.pass()
	if !strings.HasSuffix(site.ids(), "professions:44444444:GM1:a changed") || site.count() != 3 {
		t.Fatalf("a changed export did not go up once: %s", site.ids())
	}
	// The newest leaves the outbox: an older one must not replace it.
	r.files["a.lua"] = []outbox.Entry{profs("22222222", "GM1:a new", 200)}
	r.pass()
	if site.count() != 3 {
		t.Fatalf("an older export went up: %s", site.ids())
	}
}

func TestProfessionsAndRosterKeepTheirOwnRecords(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// Same fingerprint by chance: neither kind may stand in for the other.
	r.files["a.lua"] = []outbox.Entry{roster("abcdef01", "GM1:roster", 100), profs("abcdef01", "GM1:profs", 200)}
	r.pass()
	if got := site.ids(); got != "guild:abcdef01:GM1:roster professions:abcdef01:GM1:profs" {
		t.Fatalf("got %s", got)
	}
}

func talents(id, data string, at int64) outbox.Entry {
	return outbox.Entry{ID: id, Kind: outbox.KindTalents, Guild: "Test Guild", Realm: "Testrealm", At: at, Data: data}
}

func TestTalentsGoUpNewestPerFile(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	// The same fingerprint as a professions export by chance: each kind keeps its own record.
	r.files["a.lua"] = []outbox.Entry{talents("11111111", "GM1:a old", 100), profs("22222222", "GM1:p", 190), talents("22222222", "GM1:a new", 200)}
	r.files["b.lua"] = []outbox.Entry{talents("33333333", "GM1:b", 150)}
	r.pass()
	r.pass()
	want := "talents:33333333:GM1:b professions:22222222:GM1:p talents:22222222:GM1:a new"
	if got := site.ids(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// The newest leaves the outbox: an older one must not replace it.
	r.files["a.lua"] = []outbox.Entry{talents("11111111", "GM1:a old", 100)}
	r.pass()
	if site.count() != 3 {
		t.Fatalf("an older export went up: %s", site.ids())
	}
}

func TestProfessionsRefusedAreRetriedOnceADay(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(int, api.UploadRequest) (int, string, http.Header) {
		return fail(403, "AUTHORIZATION_ERROR", "Your account is not in this guild.")
	})
	r := newRig(t, site)
	r.files["a.lua"] = []outbox.Entry{profs("11111111", "GM1:p", 100)}
	rep := r.pass()
	if len(rep.Held) != 1 || rep.Held[0].Kind != outbox.KindProfessions {
		t.Fatalf("not held: %+v", rep.Held)
	}
	r.pass()
	if site.count() != 1 {
		t.Fatalf("retried before a day: %d", site.count())
	}
	site.set(nil)
	r.advance(25 * time.Hour)
	r.pass()
	if site.count() != 2 {
		t.Fatalf("not retried after a day: %d", site.count())
	}
}

func TestDuplicateCountsAsDone(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(int, api.UploadRequest) (int, string, http.Header) { return ok("duplicate") })
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("a1b2c3", "GM1:A", 10), roster("aaaaaaaa", "GM1:R", 11)}
	rep := r.pass()
	r.pass()
	if rep.Uploaded != 2 || site.count() != 2 {
		t.Fatalf("report %+v, requests %d", rep, site.count())
	}
	if len(r.accepted) != 0 {
		t.Errorf("a duplicate must not notify: %v", r.accepted)
	}
}

func TestUnauthorizedMeansLinkAgain(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(int, api.UploadRequest) (int, string, http.Header) {
		return fail(401, "unauthorized", "This sync app was unlinked.")
	})
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), raid("000002", "GM1:2", 2), roster("aaaaaaaa", "GM1:R", 3)}
	rep := r.pass()
	if site.count() != 1 {
		t.Fatalf("uploads continued after 401: %d requests", site.count())
	}
	if g := rep.Guilds[0]; !g.NeedsRelink || g.Waiting != 3 {
		t.Fatalf("status = %+v", g)
	}
	r.advance(48 * time.Hour)
	if rep = r.pass(); site.count() != 1 || !rep.Guilds[0].NeedsRelink {
		t.Fatalf("retried without a new link: %d requests", site.count())
	}
	// Linking again resumes.
	site.set(nil)
	r.guilds[0].LinkedAt = r.clock // what linking again does
	rep = r.pass()
	if rep.Uploaded != 3 || rep.Guilds[0].NeedsRelink || rep.Guilds[0].Waiting != 0 {
		t.Fatalf("after relink: %+v", rep.Guilds[0])
	}
}

func TestMissingTokenMeansLinkAgain(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	if err := r.eng.Tokens.Delete(site.URL); err != nil {
		t.Fatal(err)
	}
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1)}
	rep := r.pass()
	if site.count() != 0 || !rep.Guilds[0].NeedsRelink || rep.Guilds[0].Waiting != 1 {
		t.Fatalf("status = %+v, requests = %d", rep.Guilds[0], site.count())
	}
}

func TestForbiddenIsRetriedOnceADay(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(_ int, req api.UploadRequest) (int, string, http.Header) {
		if req.Kind == "raid" {
			return fail(403, "forbidden", "You need the raids.manage permission.")
		}
		return ok("accepted")
	})
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), roster("aaaaaaaa", "GM1:R", 2)}
	rep := r.pass()
	// The refusal is per entry: the roster after it still goes up.
	if site.count() != 2 || rep.Guilds[0].Refused != 1 || rep.Uploaded != 1 {
		t.Fatalf("first pass: %+v, requests %d", rep.Guilds[0], site.count())
	}
	if len(rep.Held) != 1 || rep.Held[0].Reason != "refused" || !strings.Contains(rep.Held[0].Message, "raids.manage") {
		t.Fatalf("held = %+v", rep.Held)
	}
	r.advance(23 * time.Hour)
	if rep = r.pass(); site.count() != 2 || rep.Guilds[0].Refused != 1 {
		t.Fatalf("retried before a day passed: %d requests", site.count())
	}
	r.advance(2 * time.Hour)
	if rep = r.pass(); site.count() != 3 || rep.Guilds[0].Refused != 1 {
		t.Fatalf("not retried after a day: %d requests, %+v", site.count(), rep.Guilds[0])
	}
	// The role is granted: the next daily try succeeds and the entry is no longer listed.
	site.set(nil)
	r.advance(25 * time.Hour)
	rep = r.pass()
	if rep.Uploaded != 1 || rep.Guilds[0].Refused != 0 || len(rep.Held) != 0 {
		t.Fatalf("after grant: %+v", rep)
	}
}

func TestRejectedWaitsForNewData(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{422, "guild_mismatch"}, {422, "invalid_data"}, {400, "bad_request"}, {413, "too_large"}} {
		t.Run(fmt.Sprintf("%d_%s", tc.status, tc.code), func(t *testing.T) {
			site := newFakeSite(t)
			site.set(func(_ int, req api.UploadRequest) (int, string, http.Header) {
				if req.Data == "GM1:bad" {
					return fail(tc.status, tc.code, "This log belongs to another guild.")
				}
				return ok("accepted")
			})
			r := newRig(t, site)
			r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:bad", 1), raid("000002", "GM1:fine", 2)}
			rep := r.pass()
			if site.count() != 2 || rep.Guilds[0].Rejected != 1 || rep.Uploaded != 1 {
				t.Fatalf("first pass: %+v, requests %d", rep.Guilds[0], site.count())
			}
			if len(rep.Held) != 1 || rep.Held[0].Reason != "rejected" || rep.Held[0].ID != "000001" {
				t.Fatalf("held = %+v", rep.Held)
			}
			r.advance(72 * time.Hour)
			if rep = r.pass(); site.count() != 2 || rep.Guilds[0].Rejected != 1 || len(rep.Held) != 1 {
				t.Fatalf("a rejected entry was retried: %d requests, %+v", site.count(), rep)
			}
			r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:fixed", 3), raid("000002", "GM1:fine", 2)}
			if rep = r.pass(); site.count() != 3 || rep.Uploaded != 1 || rep.Guilds[0].Rejected != 0 {
				t.Fatalf("changed data did not go up: %d requests, %+v", site.count(), rep.Guilds[0])
			}
		})
	}
}

func TestRateLimitHonoursRetryAfter(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(n int, _ api.UploadRequest) (int, string, http.Header) {
		if n == 1 {
			s, b, _ := fail(429, "rate_limited", "Too many uploads.")
			return s, b, http.Header{"Retry-After": {"600"}}
		}
		return ok("accepted")
	})
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), raid("000002", "GM1:2", 2)}
	rep := r.pass()
	if site.count() != 1 || rep.Guilds[0].Waiting != 2 || !rep.Guilds[0].RetryAt.Equal(r.clock.Add(10*time.Minute)) {
		t.Fatalf("after 429: requests %d, %+v", site.count(), rep.Guilds[0])
	}
	r.advance(9 * time.Minute)
	if r.pass(); site.count() != 1 {
		t.Fatal("retried before Retry-After passed")
	}
	r.advance(2 * time.Minute)
	if rep = r.pass(); rep.Uploaded != 2 || rep.Guilds[0].Waiting != 0 || !rep.Guilds[0].RetryAt.IsZero() {
		t.Fatalf("after waiting: %+v", rep.Guilds[0])
	}
}

func TestServerErrorsBackOffExponentially(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(int, api.UploadRequest) (int, string, http.Header) { return 503, "<html>bad gateway</html>", nil })
	r := newRig(t, site)
	r.eng.BackoffBase, r.eng.BackoffMax = 30*time.Second, 4*time.Minute
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), raid("000002", "GM1:2", 2)}

	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 4 * time.Minute}
	for i, delay := range want {
		rep := r.pass()
		if site.count() != i+1 {
			t.Fatalf("attempt %d: %d requests (one failing request per attempt expected)", i+1, site.count())
		}
		if got := rep.Guilds[0].RetryAt.Sub(r.clock); got != delay {
			t.Fatalf("attempt %d: backoff %v, want %v", i+1, got, delay)
		}
		r.advance(delay - time.Second)
		if r.pass(); site.count() != i+1 {
			t.Fatalf("attempt %d: retried a second early", i+1)
		}
		r.advance(time.Second)
	}
	site.set(nil)
	rep := r.pass()
	if rep.Uploaded != 2 || rep.Guilds[0].LastError != "" || !rep.Guilds[0].RetryAt.IsZero() {
		t.Fatalf("after recovery: %+v", rep.Guilds[0])
	}
	// The failure count starts over after a success.
	site.set(func(int, api.UploadRequest) (int, string, http.Header) { return 500, "", nil })
	r.files["f.lua"] = append(r.files["f.lua"], raid("000003", "GM1:3", 3))
	if rep = r.pass(); rep.Guilds[0].RetryAt.Sub(r.clock) != 30*time.Second {
		t.Fatalf("backoff did not reset: %v", rep.Guilds[0].RetryAt.Sub(r.clock))
	}
}

func TestOfflineBacksOffAndOtherGuildsContinue(t *testing.T) {
	down, up := newFakeSite(t), newFakeSite(t)
	r := newRig(t, down, up)
	down.Close() // connection refused
	r.files["f.lua"] = []outbox.Entry{
		raid("000001", "GM1:1", 1),
		{ID: "000002", Kind: "raid", Guild: "Other Guild", Realm: "Testrealm", At: 2, Data: "GM1:2"},
	}
	rep := r.pass()
	if rep.Guilds[0].Waiting != 1 || rep.Guilds[0].RetryAt.Sub(r.clock) != DefaultBackoffBase || rep.Guilds[0].LastError == "" {
		t.Fatalf("offline guild: %+v", rep.Guilds[0])
	}
	if rep.Guilds[1].Uploaded != 1 || up.count() != 1 {
		t.Fatalf("the other guild should not wait: %+v", rep.Guilds[1])
	}
}

func TestUnexpectedAnswersAreFailuresNotSuccess(t *testing.T) {
	for name, respond := range map[string]func(int, api.UploadRequest) (int, string, http.Header){
		"html 200":       func(int, api.UploadRequest) (int, string, http.Header) { return 200, "<html>login</html>", nil },
		"unknown status": func(int, api.UploadRequest) (int, string, http.Header) { return ok("queued") },
		"success false":  func(int, api.UploadRequest) (int, string, http.Header) { return fail(200, "weird", "nope") },
		"not found":      func(int, api.UploadRequest) (int, string, http.Header) { return 404, "not found", nil },
		"redirect": func(int, api.UploadRequest) (int, string, http.Header) {
			return 302, "", http.Header{"Location": {"https://example.invalid/"}}
		},
		"missing success": func(int, api.UploadRequest) (int, string, http.Header) {
			return 200, `{"data":{"status":"accepted"}}`, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			site := newFakeSite(t)
			site.set(respond)
			r := newRig(t, site)
			r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1)}
			rep := r.pass()
			if rep.Uploaded != 0 || rep.Guilds[0].Waiting != 1 || rep.Guilds[0].RetryAt.IsZero() || site.count() != 1 {
				t.Fatalf("report = %+v", rep.Guilds[0])
			}
		})
	}
}

func TestPausedAndDryRunSendNothing(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), roster("aaaaaaaa", "GM1:R", 2)}
	rep := r.eng.Process(context.Background(), Input{Files: r.files, Guilds: r.guilds, Paused: true})
	if site.count() != 0 || rep.Waiting() != 2 || !rep.Paused {
		t.Fatalf("paused: %+v", rep)
	}
	rep = r.eng.Process(context.Background(), Input{Files: r.files, Guilds: r.guilds, DryRun: true})
	if site.count() != 0 || rep.Waiting() != 2 {
		t.Fatalf("dry run: %+v", rep)
	}
	if _, err := os.Stat(store.Path(r.dir)); !os.IsNotExist(err) {
		t.Errorf("a pass that sent nothing wrote state.json: %v", err)
	}
	if rep = r.pass(); rep.Uploaded != 2 {
		t.Fatalf("resume: %+v", rep)
	}
}

func TestCancelledContextIsNotAFailure(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep := r.eng.Process(ctx, Input{Files: r.files, Guilds: r.guilds})
	if rep.Guilds[0].Waiting != 1 || !rep.Guilds[0].RetryAt.IsZero() || rep.Guilds[0].LastError != "" {
		t.Fatalf("report = %+v", rep.Guilds[0])
	}
}

func TestStateSurvivesRestartAndHoldsNoSecrets(t *testing.T) {
	site := newFakeSite(t)
	site.set(func(_ int, req api.UploadRequest) (int, string, http.Header) {
		if req.ID == "000002" {
			// A badly behaved server echoing the token must not get it into our files or logs.
			return fail(403, "forbidden", "token "+testToken+" lacks raids.manage")
		}
		return ok("accepted")
	})
	r := newRig(t, site)
	r.files["f.lua"] = []outbox.Entry{raid("000001", "GM1:1", 1), raid("000002", "GM1:2", 2), roster("aaaaaaaa", "GM1:R", 3)}
	r.pass()
	if site.count() != 3 {
		t.Fatalf("requests = %d", site.count())
	}

	raw, err := os.ReadFile(store.Path(r.dir))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"state.json": string(raw), "log": r.logs.String()} {
		if strings.Contains(text, testToken) || strings.Contains(text, "TESTSECRET") {
			t.Errorf("%s contains the token:\n%s", name, text)
		}
		if strings.Contains(text, "GM1:") {
			t.Errorf("%s contains export data", name)
		}
	}
	if !strings.Contains(string(raw), secrets.Masked+" lacks raids.manage") {
		t.Errorf("the server message should be kept, masked:\n%s", raw)
	}
	leftovers, _ := filepath.Glob(filepath.Join(r.dir, ".state.json.tmp-*"))
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}

	// A new process: same folder, fresh engine.
	st, err := store.Load(store.Path(r.dir))
	if err != nil {
		t.Fatal(err)
	}
	r.eng.State = st
	rep := r.pass()
	if site.count() != 3 || rep.Uploaded != 0 || rep.Guilds[0].Refused != 1 {
		t.Fatalf("after restart: requests %d, %+v", site.count(), rep.Guilds[0])
	}
	if rep.Guilds[0].LastUpload.IsZero() || rep.Guilds[0].LastRaid.IsZero() {
		t.Errorf("last upload times were not kept: %+v", rep.Guilds[0])
	}
}

func TestUploadsGoOldestFirst(t *testing.T) {
	site := newFakeSite(t)
	r := newRig(t, site)
	r.files["b.lua"] = []outbox.Entry{raid("000003", "GM1:3", 30), raid("000001", "GM1:1", 10)}
	r.files["a.lua"] = []outbox.Entry{roster("aaaaaaaa", "GM1:R", 20)}
	r.pass()
	if got := site.ids(); got != "raid:000001:GM1:1 guild:aaaaaaaa:GM1:R raid:000003:GM1:3" {
		t.Fatalf("order: %s", got)
	}
}

// A guild moved to another site (a test site first, then the real one) is a
// new audience: what the first site accepted, or would not take, says nothing
// about the second, and going back to the first sends nothing again.
func TestEachSiteKeepsItsOwnRecord(t *testing.T) {
	test, prod := newFakeSite(t), newFakeSite(t)
	r := newRig(t, test)
	r.files["f.lua"] = []outbox.Entry{
		raid("000001", "GM1:one", 1),
		raid("000002", "GM1:two", 2),
		roster("aaaaaaaa", "GM1:roster", 3),
	}
	test.set(func(n int, req api.UploadRequest) (int, string, http.Header) {
		if req.ID == "000002" {
			return fail(422, "guild_mismatch", "This log is for another guild.")
		}
		return ok("accepted")
	})
	if rep := r.pass(); rep.Uploaded != 2 || test.count() != 3 {
		t.Fatalf("test site: report = %+v, requests = %d", rep, test.count())
	}

	// Linked to the real site instead, same in-game guild.
	if err := r.eng.Tokens.Set(prod.URL, secrets.NewToken(testToken)); err != nil {
		t.Fatal(err)
	}
	moved := r.guilds[0]
	moved.SiteURL, moved.LinkedAt = prod.URL, r.clock
	r.guilds = []config.Guild{moved}
	r.advance(time.Minute)
	if rep := r.pass(); rep.Uploaded != 3 {
		t.Fatalf("real site: report = %+v", rep)
	}
	if got, want := prod.ids(), "raid:000001:GM1:one raid:000002:GM1:two guild:aaaaaaaa:GM1:roster"; got != want {
		t.Errorf("real site got %q\nwant          %q", got, want)
	}

	// Back on the test site: it still holds what it took, and still says no to the other.
	back := r.guilds[0]
	back.SiteURL, back.LinkedAt = test.URL, time.Time{}
	r.guilds = []config.Guild{back}
	r.advance(time.Minute)
	if rep := r.pass(); rep.Uploaded != 0 || test.count() != 3 {
		t.Errorf("test site again: report = %+v, requests = %d", rep, test.count())
	}
}
