// Package app is the sync loop shared by the tray and the headless mode:
// find WoW, watch the SavedVariables files, parse them when they settle, and
// hand the outboxes to the upload engine.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/outbox"
	"github.com/danljungstrom/Guildion-Sync/internal/secrets"
	"github.com/danljungstrom/Guildion-Sync/internal/store"
	"github.com/danljungstrom/Guildion-Sync/internal/upload"
	"github.com/danljungstrom/Guildion-Sync/internal/watch"
	"github.com/danljungstrom/Guildion-Sync/internal/wowpath"
)

// File names the addon's two builds write.
const (
	FileRelease = "Guildion.lua"
	FileDev     = "GuildionDev.lua"
)

// rediscover is how often the (wider) search for WoW installs is repeated;
// the SavedVariables folders inside known installs are listed on every poll.
const rediscover = 10 * time.Minute

// FileInfo describes one watched SavedVariables file.
type FileInfo struct {
	Path    string
	Entries int    // outbox entries in the last good parse
	Err     string // set while the file does not parse (ignored until it changes)
}

// Snapshot is everything the tray and `status` show.
type Snapshot struct {
	Installs []string // _forever_ folders
	Files    []FileInfo
	Report   upload.Report
	Config   config.Config
	TokensIn string // "keychain" or "file"
}

// App is one running instance.
type App struct {
	Dir     string // config folder
	Version string
	Log     *slog.Logger
	Client  *api.Client
	Tokens  secrets.Store
	Engine  *upload.Engine

	// Notify shows a desktop notification; nil means none.
	Notify func(title, body string)
	// Find lists WoW installs; replaced in tests.
	Find func(extra []string) []string
	// Poll and Settle are passed to the watcher (zero = its defaults).
	Poll, Settle time.Duration
	// FindTimeout bounds one search for installs (zero = 20 s).
	FindTimeout time.Duration

	mu         sync.Mutex
	cfg        *config.Config
	cfgMod     time.Time
	files      map[string][]outbox.Entry
	broken     map[string]string
	installs   []string
	installsAt time.Time
	finding    bool
	report     upload.Report
	listeners  []func()

	kick    chan struct{}
	refresh chan struct{}
}

// New loads the config and state from dir.
func New(dir, version string, log *slog.Logger) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return nil, err
	}
	st, err := store.Load(store.Path(dir))
	if err != nil {
		if st == nil {
			return nil, err
		}
		log.Warn(err.Error())
	}
	a := &App{
		Dir:     dir,
		Version: version,
		Log:     log,
		Client:  api.New(version),
		Tokens:  secrets.Open(dir, cfg.TokenStore),
		Find:    wowpath.Find,
		cfg:     cfg,
		cfgMod:  modTime(config.Path(dir)),
		files:   map[string][]outbox.Entry{},
		broken:  map[string]string{},
		kick:    make(chan struct{}, 1),
		refresh: make(chan struct{}, 1),
	}
	a.Engine = &upload.Engine{Client: a.Client, Tokens: a.Tokens, State: st, Log: log}
	a.Engine.OnAccepted = func(g config.Guild, _ outbox.Entry) {
		a.mu.Lock()
		quiet := a.cfg.NoNotifications
		notify := a.Notify
		a.mu.Unlock()
		if notify != nil && !quiet {
			notify("Raid log uploaded", g.Title())
		}
	}
	return a, nil
}

func modTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// OnChange registers a function called after every pass and settings change.
func (a *App) OnChange(f func()) {
	a.mu.Lock()
	a.listeners = append(a.listeners, f)
	a.mu.Unlock()
}

func (a *App) changed() {
	a.mu.Lock()
	ls := append([]func(){}, a.listeners...)
	a.mu.Unlock()
	for _, f := range ls {
		f()
	}
}

// Kick asks the running loop for a pass soon.
func (a *App) Kick() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// Config returns a copy of the settings.
func (a *App) Config() config.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return *a.cfg.Clone()
}

// Snapshot returns the current picture.
func (a *App) Snapshot() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := Snapshot{
		Installs: append([]string(nil), a.installs...),
		Report:   a.report,
		Config:   *a.cfg.Clone(),
		TokensIn: a.Tokens.Where(),
	}
	seen := map[string]bool{}
	for path, entries := range a.files {
		s.Files = append(s.Files, FileInfo{Path: path, Entries: len(entries), Err: a.broken[path]})
		seen[path] = true
	}
	for path, msg := range a.broken {
		if !seen[path] {
			s.Files = append(s.Files, FileInfo{Path: path, Err: msg})
		}
	}
	sort.Slice(s.Files, func(i, j int) bool { return s.Files[i].Path < s.Files[j].Path })
	return s
}

// names lists the file names to read.
func (a *App) names() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.IncludeDev {
		return []string{FileRelease, FileDev}
	}
	return []string{FileRelease}
}

// dirs lists the SavedVariables folders of every known install, searching
// for installs again when the last search is old (or force is set).
func (a *App) dirs(force bool) []string {
	a.mu.Lock()
	stale := force || a.installsAt.IsZero() || time.Since(a.installsAt) > rediscover
	extra := append([]string(nil), a.cfg.WoWDirs...)
	installs := a.installs
	a.mu.Unlock()

	if stale {
		if found, ok := a.discover(extra); ok {
			a.mu.Lock()
			if fmt.Sprint(found) != fmt.Sprint(a.installs) || a.installsAt.IsZero() {
				if len(found) == 0 {
					a.Log.Warn("no WoW: Forever install found; choose the folder in the settings or add it to wowDirs in config.json")
				}
				for _, dir := range found {
					a.Log.Info("WoW: Forever found", "dir", dir)
				}
			}
			a.installs, a.installsAt = found, time.Now()
			a.mu.Unlock()
			installs = found
		}
	}
	var out []string
	for _, inst := range installs {
		out = append(out, wowpath.SavedVariablesDirs(inst)...)
	}
	return out
}

// discover runs the search for WoW installs with a time limit. A search that
// is stuck on a slow disk is left to finish in the background (its result is
// dropped) and no second one is started meanwhile; the app carries on with
// the installs it knows.
func (a *App) discover(extra []string) ([]string, bool) {
	a.mu.Lock()
	if a.finding {
		a.mu.Unlock()
		return nil, false
	}
	a.finding = true
	limit := a.FindTimeout
	a.mu.Unlock()
	if limit <= 0 {
		limit = 20 * time.Second
	}
	result := make(chan []string, 1)
	go func() {
		found := a.Find(extra)
		a.mu.Lock()
		a.finding = false
		a.mu.Unlock()
		result <- found
	}()
	select {
	case found := <-result:
		return found, true
	case <-time.After(limit):
		a.Log.Warn("the search for WoW installs is taking very long (a slow or network disk?); continuing with the folders known so far")
		a.mu.Lock()
		a.installsAt = time.Now() // try again at the next regular search
		a.mu.Unlock()
		return nil, false
	}
}

// fileChanged is the watcher's callback: read the file that settled.
func (a *App) fileChanged(path string, exists bool) {
	if !exists {
		a.mu.Lock()
		delete(a.files, path)
		delete(a.broken, path)
		a.mu.Unlock()
		a.Log.Info("saved variables file is gone", "file", path)
		a.Kick()
		return
	}
	entries, err := outbox.ReadFile(path)
	a.mu.Lock()
	if err != nil {
		// Half-written or not ours: keep what the last good read gave and
		// wait for the file's next change.
		a.broken[path] = err.Error()
	} else {
		delete(a.broken, path)
		a.files[path] = entries
	}
	a.mu.Unlock()
	if err != nil {
		a.Log.Warn("saved variables file could not be read; ignored until it changes", "file", path, "error", err)
		a.changed()
		return
	}
	a.Log.Info("saved variables file read", "file", path, "outbox_entries", len(entries))
	a.Kick()
}

// ScanOnce finds and reads every file right now, without the watcher (for
// `status` and tests).
func (a *App) ScanOnce() {
	for _, dir := range a.dirs(true) {
		for _, name := range a.names() {
			path := filepath.Join(dir, name)
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				a.fileChanged(path, true)
			}
		}
	}
	select { // ScanOnce callers run their own pass
	case <-a.kick:
	default:
	}
}

// Sync runs one upload pass over what has been read so far.
func (a *App) Sync(ctx context.Context, dryRun bool) upload.Report {
	a.reloadConfigIfChanged()
	a.mu.Lock()
	in := upload.Input{
		Files:  make(map[string][]outbox.Entry, len(a.files)),
		Guilds: append([]config.Guild(nil), a.cfg.Guilds...),
		Paused: a.cfg.Paused,
		DryRun: dryRun,
	}
	for p, e := range a.files {
		in.Files[p] = e
	}
	a.mu.Unlock()

	rep := a.Engine.Process(ctx, in)

	a.mu.Lock()
	a.report = rep
	a.mu.Unlock()
	a.changed()
	return rep
}

// reloadConfigIfChanged picks up a config.json written by another process
// (`guildion-sync link` while the tray or the service runs).
func (a *App) reloadConfigIfChanged() {
	mod := modTime(config.Path(a.Dir))
	a.mu.Lock()
	same := mod.Equal(a.cfgMod)
	a.mu.Unlock()
	if same {
		return
	}
	cfg, err := config.Load(a.Dir)
	if err != nil {
		a.Log.Warn("config.json changed but could not be read; keeping the old settings", "error", err)
		a.mu.Lock()
		a.cfgMod = mod
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	a.cfg, a.cfgMod = cfg, mod
	a.installsAt = time.Time{} // wowDirs may have changed
	a.mu.Unlock()
	select {
	case a.refresh <- struct{}{}:
	default:
	}
	a.Log.Info("config.json reloaded")
}

// Run watches and uploads until ctx ends.
func (a *App) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		watch.Run(ctx, watch.Options{
			Dirs:     func() []string { return a.dirs(false) },
			Names:    a.names,
			OnChange: a.fileChanged,
			Refresh:  a.refresh,
			OnPoll:   a.Kick, // retries and backoffs come due on the poll's beat
			Poll:     a.Poll,
			Settle:   a.Settle,
			Log:      a.Log,
		})
	}()
	for {
		select {
		case <-ctx.Done():
			// Do not let a watcher stuck on a dead disk hold up quitting.
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				a.Log.Warn("the file watcher did not stop in time; quitting anyway")
			}
			return
		case <-a.kick:
			a.Sync(ctx, false)
		}
	}
}

// update applies a settings change and saves config.json.
func (a *App) update(change func(c *config.Config) error) error {
	a.mu.Lock()
	next := a.cfg.Clone()
	if err := change(next); err != nil {
		a.mu.Unlock()
		return err
	}
	if err := next.Save(a.Dir); err != nil {
		a.mu.Unlock()
		return err
	}
	a.cfg, a.cfgMod = next, modTime(config.Path(a.Dir))
	a.installsAt = time.Time{} // folders or file names may have changed
	a.mu.Unlock()
	select {
	case a.refresh <- struct{}{}:
	default:
	}
	a.changed()
	a.Kick()
	return nil
}

// Link exchanges a one-time code for a token and remembers the guild.
func (a *App) Link(ctx context.Context, siteInput, code, label string) (config.Guild, error) {
	site, err := api.NormalizeSite(siteInput)
	if err != nil {
		return config.Guild{}, err
	}
	if code == "" {
		return config.Guild{}, errors.New("enter the one-time code from Settings -> Sync app on the guild site")
	}
	if label == "" {
		label = DefaultLabel()
	}
	res, err := a.Client.Link(ctx, site, code, label)
	if err != nil {
		return config.Guild{}, err
	}
	// The token is kept under the address it was issued by, whatever siteUrl
	// the answer names: it must never be sent to another host.
	g := config.Guild{SiteURL: site, Slug: res.Guild.Slug, Name: res.Guild.Name, Realm: res.Guild.Realm, LinkedAt: time.Now().UTC()}
	if err := a.Tokens.Set(site, res.Token); err != nil {
		return config.Guild{}, fmt.Errorf("the token could not be stored: %w", err)
	}
	if err := a.update(func(c *config.Config) error { c.UpsertGuild(g); return nil }); err != nil {
		return config.Guild{}, err
	}
	a.Log.Info("guild linked", "guild", g.Name, "realm", g.Realm, "site", g.SiteURL, "token_store", a.Tokens.Where())
	return g, nil
}

// Unlink forgets a guild and deletes its token from this machine. (The token
// stays valid on the site until it is revoked there.)
func (a *App) Unlink(siteURL string) error {
	found := false
	if err := a.update(func(c *config.Config) error { found = c.RemoveGuild(siteURL); return nil }); err != nil {
		return err
	}
	if !found {
		return errors.New("no linked guild with that site address")
	}
	a.Engine.Forget(siteURL)
	return a.Tokens.Delete(siteURL)
}

// SetPaused pauses or resumes uploads.
func (a *App) SetPaused(paused bool) error {
	return a.update(func(c *config.Config) error { c.Paused = paused; return nil })
}

// SetIncludeDev turns reading GuildionDev.lua on or off.
func (a *App) SetIncludeDev(on bool) error {
	return a.update(func(c *config.Config) error { c.IncludeDev = on; return nil })
}

// SetNotifications turns the desktop notification per accepted raid log on or off.
func (a *App) SetNotifications(on bool) error {
	return a.update(func(c *config.Config) error { c.NoNotifications = !on; return nil })
}

// SetUpdateCheck turns the daily look at the latest release on or off.
func (a *App) SetUpdateCheck(on bool) error {
	return a.update(func(c *config.Config) error { c.NoUpdateCheck = !on; return nil })
}

// AddWoWDir remembers a folder the user chose and returns the _forever_
// folder it resolved to.
func (a *App) AddWoWDir(path string) (string, error) {
	dir, ok := wowpath.Normalize(path)
	if !ok {
		return "", fmt.Errorf("no %s folder in or above %q; choose the World of Warcraft folder", wowpath.Flavor, path)
	}
	return dir, a.update(func(c *config.Config) error { c.AddWoWDir(dir); return nil })
}

// DefaultLabel is the device name offered when linking.
func DefaultLabel() string {
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	return "sync app"
}
