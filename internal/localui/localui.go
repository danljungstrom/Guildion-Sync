// Package localui is the app's only input window: a small page served on
// 127.0.0.1 and opened in the user's browser, for linking a guild (site
// address + one-time code) and for the settings a tray menu cannot hold
// (choosing the WoW folder).
//
// Why a local page and not zenity/kdialog or a GUI toolkit: it is the one
// option that behaves the same on KDE, GNOME and Windows, needs nothing
// installed, keeps the binary free of cgo, and can show two fields plus an
// error message in one form (kdialog cannot; zenity is not on Windows).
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
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/upload"
)

// IdleTimeout is how long the page stays up without a request.
const IdleTimeout = 10 * time.Minute

//go:embed page.html
var pageFS embed.FS

var page = template.Must(template.New("page.html").ParseFS(pageFS, "page.html"))

// Backend is the part of the app the page drives.
type Backend interface {
	Snapshot() app.Snapshot
	Link(ctx context.Context, site, code, label string) (config.Guild, error)
	Unlink(siteURL string) error
	AddWoWDir(path string) (string, error)
	SetIncludeDev(on bool) error
}

// UI serves the page on demand.
type UI struct {
	Backend Backend
	Version string
	Log     *slog.Logger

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
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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
		next(w, r, strings.TrimPrefix(r.URL.Path, prefix))
	}
}

type view struct {
	Version   string
	Snapshot  app.Snapshot
	Guilds    []guildView
	Label     string
	Site      string // what was typed, shown again after an error
	LinkError string
	LinkOK    string
	DirError  string
	DirOK     string
	Notice    string
}

type guildView struct {
	Name, Realm, SiteURL, Status string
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
				v.LinkOK = "Linked " + g.Name + " (" + g.Realm + "). Raid logs and rosters for this guild now upload by themselves."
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
		case "dev":
			if err := u.Backend.SetIncludeDev(r.PostFormValue("on") == "1"); err != nil {
				v.DirError = err.Error()
			}
		default:
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}
	v.Snapshot = u.Backend.Snapshot()
	for _, g := range v.Snapshot.Config.Guilds {
		gv := guildView{Name: g.Name, Realm: g.Realm, SiteURL: g.SiteURL}
		for _, s := range v.Snapshot.Report.Guilds {
			if s.Guild.SiteURL == g.SiteURL {
				gv.Status = StatusLine(s, v.Snapshot.Report.Paused, time.Now())
			}
		}
		v.Guilds = append(v.Guilds, gv)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, v); err != nil && u.Log != nil {
		u.Log.Warn("settings page could not be written", "error", err)
	}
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
