// Command guildion-sync reads the Guildion addon's saved data and uploads
// finished raid logs, guild rosters, professions and talents to the guild's Guildion site.
//
//	guildion-sync                 tray icon (desktop); started again, it shows the window
//	guildion-sync --open          tray icon, and the window at once (the menu entry)
//	guildion-sync --headless      same loop without a tray, logs to stderr
//	guildion-sync link --site https://myguild.guildion.com --code ABCD-1234
//	guildion-sync unlink --site https://myguild.guildion.com
//	guildion-sync status          what it found and what it would upload
//	guildion-sync version
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/danljungstrom/Guildion-Sync/internal/activate"
	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/brand"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/localui"
	"github.com/danljungstrom/Guildion-Sync/internal/notify"
	"github.com/danljungstrom/Guildion-Sync/internal/tray"
	"github.com/danljungstrom/Guildion-Sync/internal/update"
	"github.com/danljungstrom/Guildion-Sync/internal/window"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

const usage = `Guildion Sync %s - uploads the Guildion addon's raid logs, rosters, professions and talents.

Usage:
  guildion-sync [flags]                 run with a tray icon (again: show its window)
  guildion-sync --headless [flags]      run without a tray (server, systemd)
  guildion-sync link --site URL --code CODE [--label NAME]
  guildion-sync unlink --site URL
  guildion-sync status                  show what was found and what would upload
  guildion-sync version

Flags:
  --headless           no tray; log to stderr
  --open               show the window at start (otherwise only the tray icon)
  --config-dir DIR     settings folder (default: %s)
  --log-level LEVEL    debug, info, warn or error (default info)

Settings are in config.json in the settings folder; see the README.
`

func main() {
	attachConsole()
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type options struct {
	headless  bool
	open      bool
	configDir string
	logLevel  string
}

// register adds the global flags. The current values are the defaults, so
// registering a second time (on a sub-command) keeps what was already parsed.
func (o *options) register(fs *flag.FlagSet) {
	fs.BoolVar(&o.headless, "headless", o.headless, "run without a tray")
	fs.BoolVar(&o.open, "open", o.open, "show the window at start")
	fs.StringVar(&o.configDir, "config-dir", o.configDir, "settings folder")
	fs.StringVar(&o.logLevel, "log-level", o.logLevel, "debug, info, warn or error")
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o := options{logLevel: "info"}
	fs := flag.NewFlagSet("guildion-sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o.register(fs)
	fs.Usage = func() {
		dir, _ := config.Dir("")
		fmt.Fprintf(stderr, usage, version, dir)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	rest := fs.Args()
	cmd := ""
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}
	if cmd == "version" {
		fmt.Fprintln(stdout, "guildion-sync", version)
		return 0
	}
	if cmd == "help" {
		fs.Usage()
		return 0
	}

	// Sub-commands take their own flags after the command word, and the
	// global ones there too (`status --config-dir X`).
	sub := flag.NewFlagSet("guildion-sync "+cmd, flag.ContinueOnError)
	sub.SetOutput(stderr)
	o.register(sub)
	site := sub.String("site", "", "guild site address, e.g. https://myguild.guildion.com")
	code := sub.String("code", "", "one-time code from Settings -> Sync app (\"-\" reads it from standard input)")
	label := sub.String("label", "", "name of this device on the guild site (default: host name)")
	if cmd != "" {
		if err := sub.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if sub.NArg() > 0 {
			fmt.Fprintf(stderr, "unexpected argument %q\n", sub.Arg(0))
			return 2
		}
	}

	// `status` is a report: keep the log lines out of it unless asked for.
	levelGiven := false
	for _, set := range []*flag.FlagSet{fs, sub} {
		set.Visit(func(f *flag.Flag) { levelGiven = levelGiven || f.Name == "log-level" })
	}
	if cmd == "status" && !levelGiven {
		o.logLevel = "warn"
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(o.logLevel)); err != nil {
		fmt.Fprintf(stderr, "unknown log level %q\n", o.logLevel)
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	dir, err := config.Dir(o.configDir)
	if err != nil {
		fmt.Fprintln(stderr, "cannot find the settings folder:", err)
		return 1
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(stderr, "cannot create the settings folder:", err)
		return 1
	}
	a, err := app.New(dir, version, log)
	if err != nil {
		fmt.Fprintln(stderr, "cannot start:", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "link":
		if *site == "" || *code == "" {
			fmt.Fprintln(stderr, "usage: guildion-sync link --site https://myguild.guildion.com --code CODE [--label NAME]")
			return 2
		}
		if *code == "-" {
			line, _ := bufio.NewReader(stdin).ReadString('\n')
			*code = strings.TrimSpace(line)
		}
		lctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		g, err := a.Link(lctx, *site, *code, *label)
		if err != nil {
			fmt.Fprintln(stderr, "link failed:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Linked %s at %s. The token is stored in the %s.\n", g.Title(), g.SiteURL, tokenPlace(a.Tokens.Where()))
		return 0
	case "unlink":
		if *site == "" {
			fmt.Fprintln(stderr, "usage: guildion-sync unlink --site https://myguild.guildion.com")
			return 2
		}
		target := *site
		for _, g := range a.Config().Guilds {
			if strings.EqualFold(g.SiteURL, strings.TrimRight(target, "/")) || strings.EqualFold(g.Slug, target) || strings.EqualFold(g.Name, target) {
				target = g.SiteURL
			}
		}
		if err := a.Unlink(target); err != nil {
			fmt.Fprintln(stderr, "unlink failed:", err)
			return 1
		}
		fmt.Fprintln(stdout, "Unlinked on this computer. To cancel the token too, remove the sync app under Settings -> Sync app on the guild site.")
		return 0
	case "status":
		printStatus(ctx, a, stdout)
		return 0
	case "":
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		fs.Usage()
		return 2
	}

	if !o.headless {
		if err := tray.Available(); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	// One running instance per settings folder: two would race on state.json.
	lock := flock.New(filepath.Join(dir, "lock"))
	if ok, err := lock.TryLock(); err != nil || !ok {
		// Started again from the menu: bring up the running one's window.
		if !o.headless && activate.Ask(dir, "") == nil {
			return 0
		}
		fmt.Fprintln(stderr, "guildion-sync is already running for this settings folder:", dir)
		return 1
	}
	defer lock.Unlock()

	updates := &update.Checker{Path: filepath.Join(dir, "update.json"), Current: version}
	log.Info("guildion-sync started", "version", version, "config_dir", dir, "headless", o.headless)

	if o.headless {
		go func() {
			for {
				if !a.Config().NoUpdateCheck {
					if v, _ := updates.Newer(ctx); v != "" {
						log.Info("a newer version is available", "version", v, "url", update.ReleasesURL)
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(6 * time.Hour):
				}
			}
		}()
		a.Run(ctx)
		log.Info("guildion-sync stopped")
		return 0
	}

	a.Notify = func(title, body string) {
		if err := notify.Send(title, body); err != nil {
			log.Debug("notification not shown", "error", err)
		}
	}
	ui := &localui.UI{Backend: a, Version: version, Log: log, OpenExternal: localui.OpenBrowser}
	defer ui.Close()
	win := window.New(window.Options{
		Title: "Guildion Sync", Width: 960, Height: 640, AppID: "guildion-sync",
		Icon: brand.CoinPNG, Background: [3]uint8{0x13, 0x12, 0x11}, // the addon's window body
		DataDir: filepath.Join(dir, "webview"),
	})
	show := func(section string) {
		url, err := ui.URL(section)
		if err == nil {
			if err = win.Show(url); errors.Is(err, window.ErrUnavailable) {
				log.Info("no web view for a window; the page opens in the browser", "reason", err)
				err = localui.OpenBrowser(url)
			}
		}
		if err != nil {
			log.Error("the window could not be opened", "error", err)
		}
	}
	if l, err := activate.Listen(dir, show); err != nil {
		log.Warn("a second start cannot reach this one", "error", err)
	} else {
		defer l.Close()
	}
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	if o.open {
		go show("")
	}
	t := &tray.Tray{App: a, Updates: updates, Log: log, Show: show, Open: localui.OpenBrowser, Stop: stop}
	t.Run(ctx)
	stop()
	<-done
	log.Info("guildion-sync stopped")
	return 0
}

func tokenPlace(where string) string {
	if where == "file" {
		return "tokens.json file in the settings folder"
	}
	return "system keychain"
}

// printStatus shows what a start would find and do, without sending anything.
func printStatus(ctx context.Context, a *app.App, w io.Writer) {
	a.ScanOnce()
	rep := a.Sync(ctx, true)
	snap := a.Snapshot()

	fmt.Fprintf(w, "guildion-sync %s\nSettings folder: %s\n\n", a.Version, a.Dir)
	fmt.Fprintf(w, "WoW: Forever installs: %d\n", len(snap.Installs))
	for _, dir := range snap.Installs {
		fmt.Fprintln(w, "  ", dir)
	}
	if len(snap.Installs) == 0 {
		fmt.Fprintln(w, "   none found; add the folder to \"wowDirs\" in config.json or choose it from the tray")
	}
	fmt.Fprintf(w, "\nAddon files: %d", len(snap.Files))
	if snap.Config.IncludeDev {
		fmt.Fprint(w, " (including GuildionDev.lua)")
	}
	fmt.Fprintln(w)
	for _, f := range snap.Files {
		if f.Err != "" {
			fmt.Fprintf(w, "   %s\n      could not be read: %s\n", f.Path, f.Err)
			continue
		}
		fmt.Fprintf(w, "   %s\n      %d outbox entries\n", f.Path, f.Entries)
	}
	fmt.Fprintf(w, "\nLinked guilds: %d\n", len(rep.Guilds))
	now := time.Now()
	for _, g := range rep.Guilds {
		fmt.Fprintf(w, "   %s at %s\n      %s\n", g.Guild.Title(), g.Guild.SiteURL, localui.StatusLine(g, rep.Paused, now))
	}
	fmt.Fprintf(w, "\nOutbox entries read: %d\n", rep.Entries)
	fmt.Fprintf(w, "   would upload now:   %d\n", rep.Waiting())
	fmt.Fprintf(w, "   not linked:         %d\n", len(rep.NotLinked))
	for _, s := range rep.NotLinked {
		where := "recorded outside a guild"
		if s.Guild != "" {
			where = s.Guild + " (" + s.Realm + ")"
		}
		fmt.Fprintf(w, "      %s %s: %s\n", s.Kind, s.ID, where)
	}
	fmt.Fprintf(w, "   held back:          %d\n", len(rep.Held))
	for _, s := range rep.Held {
		fmt.Fprintf(w, "      %s %s: %s %s\n", s.Kind, s.ID, s.Reason, s.Message)
	}
	if rep.UnknownKinds > 0 {
		fmt.Fprintf(w, "   of a kind this version does not upload: %d\n", rep.UnknownKinds)
	}
	if rep.Paused {
		fmt.Fprintln(w, "\nUploads are paused.")
	}
}
