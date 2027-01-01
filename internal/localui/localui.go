// Package localui is the app's window: a small page served on 127.0.0.1
// and shown in a window of the app's own (package window: the system's web
// view), or in the browser where there is none. It links a guild (site
// address + one-time code), shows what the app sees and holds the settings.
// It wears the Guildion addon's look (palette, fonts, coin), so the two read
// as one suite.
//
// Why a page and not a GUI toolkit: the system web view is already on every
// desktop it targets, the binary stays free of cgo, the same page works in a
// browser as a fallback, and it can use the addon's own fonts and colours.
//
// The page is reachable only from this machine and only with the link the
// app opened: the listener is bound to 127.0.0.1 on a random port, every URL
// starts with a random 128-bit path, the Host header must match (which stops
// DNS rebinding), cross-site requests are refused, and the server stops by
// itself after ten minutes without use.
package localui

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/brand"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/outbox"
	"github.com/danljungstrom/Guildion-Sync/internal/upload"
)

// IdleTimeout is how long the page stays up without a request.
const IdleTimeout = 10 * time.Minute

//go:embed page.html assets
var pageFS embed.FS

var page = template.Must(template.New("page.html").ParseFS(pageFS, "page.html"))

// assets are the page's stylesheet, script and fonts, plus the coin.
var assets = func() http.Handler {
	sub, err := fs.Sub(pageFS, "assets")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "coin.png" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(brand.CoinPNG)
			return
		}
		files.ServeHTTP(w, r)
	})
}()

// Backend is the part of the app the page drives.
type Backend interface {
	Snapshot() app.Snapshot
	Link(ctx context.Context, site, code, label string) (config.Guild, error)
	Unlink(siteURL string) error
	AddWoWDir(path string) (string, error)
	SetIncludeDev(on bool) error
	SetPaused(paused bool) error
	SetNotifications(on bool) error
	SetUpdateCheck(on bool) error
}

// UI serves the page on demand.
type UI struct {
	Backend Backend
	Version string
	Log     *slog.Logger
	// OpenExternal opens a linked guild's site in the browser ("Open site").
	OpenExternal func(url string) error

	mu     sync.Mutex
	server *http.Server
	base   string // http://127.0.0.1:port/<secret>/
	timer  *time.Timer
}

// URL starts the server if it is not running and returns the page's address,
// optionally with a section anchor ("link" or "folder").
func (u *UI) URL(section string) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil {
		if err := u.start(); err != nil {
			return "", err
		}
	}
	u.touch()
	if section != "" {
		return u.base + "#" + section, nil
	}
	return u.base, nil
}

// Close stops the server.
func (u *UI) Close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stop()
}

func (u *UI) start() error {
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	host := ln.Addr().String()
	prefix := "/" + hex.EncodeToString(secret) + "/"
	mux := http.NewServeMux()
	mux.HandleFunc(prefix, u.guard(host, prefix, u.handle))
	u.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	u.base = "http://" + host + prefix
	srv := u.server
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && u.Log != nil {
			u.Log.Warn("settings page stopped", "error", err)
		}
	}()
	return nil
}

func (u *UI) stop() {
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
	if u.server != nil {
		_ = u.server.Close()
		u.server, u.base = nil, ""
	}
}

// touch restarts the idle countdown. The caller holds u.mu.
func (u *UI) touch() {
	if u.timer != nil {
		u.timer.Stop()
	}
	srv := u.server
	u.timer = time.AfterFunc(IdleTimeout, func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.server == srv {
			u.stop()
		}
	})
}

// guard refuses everything that is not this machine's browser on this page.
func (u *UI) guard(host, prefix string, next func(w http.ResponseWriter, r *http.Request, action string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.Host != host {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		u.mu.Lock()
		if u.server != nil {
			u.touch()
		}
		u.mu.Unlock()
		action := strings.TrimPrefix(r.URL.Path, prefix)
		if rest, ok := strings.CutPrefix(action, "assets/"); ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			r2 := r.Clone(r.Context())
			r2.URL.Path = rest
			assets.ServeHTTP(w, r2)
			return
		}
		next(w, r, action)
	}
}

type view struct {
	Version   string
	Snapshot  app.Snapshot
	Guilds    []guildView
	Files     []fileView
	State     string // the Guilds page's facts line, as the tray's first item
	Mark      markView
	Switches  switchesView
	TokensIn  string
	PathHint  string
	Label     string
	Site      string // what was typed, shown again after an error
	LinkError string
	LinkOK    string
	DirError  string
	DirOK     string
	SetError  string
	Notice    string
	Waiting   []waitView // what the addon holds for guilds not linked here, per guild
	Held      []heldView // what a guild site did not accept, per guild
}

type fileView struct {
	app.FileInfo
	Short string // Path from the install on, which the page lists above the files
}

// markView is the rail's short state beside the version.
type markView struct {
	Text string
	Dot  string // as guildView.Dot
}

// switchView is one row on the Settings page. Pressing it sends the
// other position.
type switchView struct {
	Action, Label, Desc string
	On                  bool
}

type switchesView struct{ Pause, Notify, Updates, Dev switchView }

type waitView struct {
	Guild, Realm string
	What         string // "The roster and 2 raid logs"
}

type heldView struct {
	Guild string
	Items []heldItem
}

type heldItem struct{ What, Why string }

type guildView struct {
	Name, Realm, SiteURL, Status string
	Host                         string // SiteURL without "https://"; any other scheme stays visible
	Dot                          string // "" all well, "warn" waiting, "bad" needs the user, "idle" nothing yet
}

func (u *UI) handle(w http.ResponseWriter, r *http.Request, action string) {
	v := view{Version: u.Version, Label: app.DefaultLabel()}
	switch {
	case action == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
	case r.Method != http.MethodPost:
		http.Error(w, "not found", http.StatusNotFound)
		return
	default:
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch action {
		case "link":
			v.Site = strings.TrimSpace(r.PostFormValue("site"))
			if label := strings.TrimSpace(r.PostFormValue("label")); label != "" {
				v.Label = label
			}
			ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			g, err := u.Backend.Link(ctx, v.Site, strings.TrimSpace(r.PostFormValue("code")), v.Label)
			cancel()
			if err != nil {
				v.LinkError = err.Error()
			} else {
				v.LinkOK = "Linked " + g.Title() + ". Raid logs, rosters and professions for this guild now upload by themselves."
				v.Site = ""
			}
		case "unlink":
			if err := u.Backend.Unlink(r.PostFormValue("site")); err != nil {
				v.Notice = err.Error()
			} else {
				v.Notice = "Guild unlinked on this computer. To also cancel its token, remove the sync app under Settings -> Sync app on the guild site."
			}
		case "folder":
			dir, err := u.Backend.AddWoWDir(strings.TrimSpace(r.PostFormValue("path")))
			if err != nil {
				v.DirError = err.Error()
			} else {
				v.DirOK = "Added " + dir
			}
		case "dev", "pause", "notify", "updates":
			on := r.PostFormValue("on") == "1"
			set := map[string]func(bool) error{
				"dev": u.Backend.SetIncludeDev, "pause": u.Backend.SetPaused,
				"notify": u.Backend.SetNotifications, "updates": u.Backend.SetUpdateCheck,
			}[action]
			if err := set(on); err != nil {
				v.SetError = err.Error()
			}
		case "open":
			// Only a linked guild's own address: the page cannot be made to
			// open anything else.
			site := r.PostFormValue("site")
			known := false
			for _, g := range u.Backend.Snapshot().Config.Guilds {
				known = known || g.SiteURL == site
			}
			switch {
			case !known:
				v.Notice = "That guild is not linked on this computer."
			case u.OpenExternal == nil:
			default:
				if err := u.OpenExternal(site); err != nil {
					v.Notice = "The browser could not be opened: " + err.Error()
				}
			}
		default:
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}
	v.Snapshot = u.Backend.Snapshot()
	v.State = State(v.Snapshot)
	v.Mark = mark(v.Snapshot)
	v.Switches = switches(v.Snapshot.Config)
	v.TokensIn = "system keychain"
	if v.Snapshot.TokensIn == "file" {
		v.TokensIn = "tokens.json file in the settings folder, readable only by you"
	}
	v.PathHint = "/home/you/Games/battlenet/drive_c/Program Files (x86)/World of Warcraft"
	if runtime.GOOS == "windows" {
		v.PathHint = `C:\Program Files (x86)\World of Warcraft`
	}
	for _, g := range v.Snapshot.Config.Guilds {
		gv := guildView{Name: g.Name, Realm: g.Realm, SiteURL: g.SiteURL, Host: strings.TrimPrefix(g.SiteURL, "https://"), Status: "nothing uploaded yet", Dot: "idle"}
		for _, s := range v.Snapshot.Report.Guilds {
			if s.Guild.SiteURL == g.SiteURL {
				gv.Status = StatusLine(s, v.Snapshot.Report.Paused, time.Now())
				gv.Dot = dot(s)
			}
		}
		v.Guilds = append(v.Guilds, gv)
	}
	for _, f := range v.Snapshot.Files {
		v.Files = append(v.Files, fileView{FileInfo: f, Short: inInstall(f.Path, v.Snapshot.Installs)})
	}
	v.Waiting = waiting(v.Snapshot.Report.NotLinked)
	v.Held = held(v.Snapshot.Report.Held)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, v); err != nil && u.Log != nil {
		u.Log.Warn("settings page could not be written", "error", err)
	}
}

// waiting groups the entries for unlinked guilds by guild, in words: the
// addon keeps several roster versions, but only the newest is ever sent.
func waiting(list []upload.Skipped) []waitView {
	type count struct {
		w                             waitView
		raids, roster, profs, talents int
	}
	var order []string
	by := map[string]*count{}
	for _, s := range list {
		key := s.Guild + "\x00" + s.Realm
		c := by[key]
		if c == nil {
			c = &count{w: waitView{Guild: s.Guild, Realm: s.Realm}}
			if s.Guild == "" {
				c.w.Guild = "Outside a guild"
			}
			by[key] = c
			order = append(order, key)
		}
		switch s.Kind {
		case outbox.KindRaid:
			c.raids++
		case outbox.KindGuild:
			c.roster++
		case outbox.KindProfessions:
			c.profs++
		case outbox.KindTalents:
			c.talents++
		}
	}
	out := make([]waitView, 0, len(order))
	for _, k := range order {
		c := by[k]
		var parts []string
		if c.roster > 0 {
			parts = append(parts, "the roster")
		}
		if c.raids > 0 {
			parts = append(parts, plural(c.raids, "raid log", "raid logs"))
		}
		if c.profs > 0 {
			parts = append(parts, "professions")
		}
		if c.talents > 0 {
			parts = append(parts, "talents")
		}
		if len(parts) == 0 {
			parts = append(parts, "exports")
		}
		what := joinWords(parts)
		c.w.What = strings.ToUpper(what[:1]) + what[1:]
		out = append(out, c.w)
	}
	return out
}

// joinWords lists words as "a", "a and b" or "a, b and c".
func joinWords(parts []string) string {
	if len(parts) < 3 {
		return strings.Join(parts, " and ")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// held groups what the sites did not take by guild, with the site's reason.
func held(list []upload.Skipped) []heldView {
	var out []heldView
	idx := map[string]int{}
	for _, s := range list {
		i, ok := idx[s.Guild]
		if !ok {
			i = len(out)
			idx[s.Guild] = i
			out = append(out, heldView{Guild: s.Guild})
		}
		it := heldItem{What: "Raid log", Why: s.Message}
		switch s.Kind {
		case outbox.KindGuild:
			it.What = "Roster"
		case outbox.KindProfessions:
			it.What = "Professions"
		case outbox.KindTalents:
			it.What = "Talents"
		}
		if it.Why == "" {
			switch s.Reason {
			case "refused":
				it.Why = "Your account on the guild site lacks the right for this. Tried again once a day."
			default:
				it.Why = "The guild site could not use it."
			}
		}
		out[i].Items = append(out[i].Items, it)
	}
	return out
}

// State is the app's one-line state, shared with the tray's first item.
func State(snap app.Snapshot) string {
	switch {
	case len(snap.Installs) == 0:
		return "WoW: Forever not found - choose the folder"
	case len(snap.Config.Guilds) == 0:
		return "No guild linked yet"
	case snap.Config.Paused:
		return "Paused"
	default:
		return "Watching " + plural(len(snap.Files), "addon file", "addon files")
	}
}

// inInstall cuts the install's folder off a path inside it.
func inInstall(path string, installs []string) string {
	for _, dir := range installs {
		if rel, err := filepath.Rel(dir, path); err == nil && filepath.IsLocal(rel) {
			return rel
		}
	}
	return path
}

// mark is State in a word or two, for the rail.
func mark(snap app.Snapshot) markView {
	switch {
	case len(snap.Installs) == 0:
		return markView{"No game", "bad"}
	case len(snap.Config.Guilds) == 0:
		return markView{"No guild", "idle"}
	case snap.Config.Paused:
		return markView{"Paused", "warn"}
	}
	return markView{"Watching", ""}
}

func switches(c config.Config) switchesView {
	row := func(action, label, desc string, on bool) switchView {
		return switchView{Action: action, Label: label, Desc: desc, On: on}
	}
	return switchesView{
		Pause:   row("pause", "Pause uploads", "Keeps watching the addon, sends nothing until resumed.", c.Paused),
		Notify:  row("notify", "Notify per raid log", "A desktop notification when the site has taken a raid log.", !c.NoNotifications),
		Updates: row("updates", "Look for new versions", "Once a day, on GitHub. The app never updates itself.", !c.NoUpdateCheck),
		Dev:     row("dev", "Read the addon's dev build", "Also reads GuildionDev.lua, for testing the addon.", c.IncludeDev),
	}
}

func dot(s upload.GuildStatus) string {
	switch {
	case s.NeedsRelink || s.Refused > 0 || s.Rejected > 0:
		return "bad"
	case s.Waiting > 0:
		return "warn"
	case s.LastUpload.IsZero():
		return "idle"
	}
	return ""
}

// StatusLine is the one-line state of a guild, shared with the tray:
// "Link again", "2 waiting", "1 refused", "last upload today 21:04".
func StatusLine(s upload.GuildStatus, paused bool, now time.Time) string {
	if s.NeedsRelink {
		return "Link again"
	}
	var parts []string
	if s.Waiting > 0 {
		wait := plural(s.Waiting, "waiting", "waiting")
		switch {
		case paused:
			wait += " (paused)"
		case !s.RetryAt.IsZero():
			wait += " (next try " + clock(s.RetryAt, now) + ")"
		}
		parts = append(parts, wait)
	}
	if s.Refused > 0 {
		parts = append(parts, plural(s.Refused, "refused", "refused"))
	}
	if s.Rejected > 0 {
		parts = append(parts, plural(s.Rejected, "rejected", "rejected"))
	}
	switch {
	case !s.LastUpload.IsZero():
		parts = append(parts, "last upload "+clock(s.LastUpload, now))
	case len(parts) == 0:
		parts = append(parts, "nothing uploaded yet")
	}
	return strings.Join(parts, ", ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// clock formats a moment for a status line: the time for today, else the date too.
func clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "today " + t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}
