// Package tray is the notification-area icon and its menu. It uses
// fyne.io/systray, which speaks StatusNotifierItem over D-Bus on Linux (KDE,
// and GNOME with the AppIndicator extension) and the native tray on Windows,
// without cgo.
package tray

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"fyne.io/systray"

	"github.com/danljungstrom/Guildion-Sync/internal/app"
	"github.com/danljungstrom/Guildion-Sync/internal/localui"
	"github.com/danljungstrom/Guildion-Sync/internal/update"
)

// maxGuilds is how many linked guilds the menu shows (the rest are on the
// settings page).
const maxGuilds = 8

// Tray wires the menu to the app.
type Tray struct {
	App     *app.App
	UI      *localui.UI
	Updates *update.Checker // nil = never check
	Log     *slog.Logger
	// Open opens a URL in the browser.
	Open func(url string) error
	// Stop ends the app's loop; called on Quit.
	Stop context.CancelFunc
}

type guildSlot struct {
	item, open, relink *systray.MenuItem
	site               atomic.Value // string: the guild site this slot shows
}

// Run shows the icon and blocks until Quit (or ctx ends).
func (t *Tray) Run(ctx context.Context) {
	go func() {
		<-ctx.Done()
		systray.Quit()
	}()
	systray.Run(func() { t.ready(ctx) }, func() {})
}

func (t *Tray) ready(ctx context.Context) {
	systray.SetIcon(Icon(StateOK))
	systray.SetTitle("")
	systray.SetTooltip("Guildion Sync")

	status := systray.AddMenuItem("Guildion Sync", "")
	status.Disable()
	systray.AddSeparator()
	slots := make([]*guildSlot, maxGuilds)
	for i := range slots {
		item := systray.AddMenuItem("", "")
		s := &guildSlot{item: item}
		s.open = item.AddSubMenuItem("Open guild site", "")
		s.relink = item.AddSubMenuItem("Link again...", "")
		item.Hide()
		slots[i] = s
	}
	notLinked := systray.AddMenuItem("", "Raid logs or rosters of a guild that is not linked on this computer")
	notLinked.Hide()
	systray.AddSeparator()
	link := systray.AddMenuItem("Link a guild...", "")
	settings := systray.AddMenuItem("WoW folder and settings...", "")
	pause := systray.AddMenuItemCheckbox("Pause uploads", "", t.App.Config().Paused)
	updateItem := systray.AddMenuItem("", "")
	updateItem.Hide()
	systray.AddSeparator()
	quit := systray.AddMenuItem("Quit", "")

	openUI := func(section string) {
		url, err := t.UI.URL(section)
		if err == nil {
			err = t.Open(url)
		}
		if err != nil {
			t.Log.Error("the settings page could not be opened", "error", err)
		}
	}
	systray.SetOnTapped(func() { openUI("") })

	dirty := make(chan struct{}, 1)
	t.App.OnChange(func() {
		select {
		case dirty <- struct{}{}:
		default:
		}
	})

	refresh := func() {
		snap := t.App.Snapshot()
		now := time.Now()
		state := StateOK
		switch {
		case len(snap.Installs) == 0:
			status.SetTitle("WoW: Forever not found - choose the folder")
			state = StateAttention
		case len(snap.Config.Guilds) == 0:
			status.SetTitle("No guild linked yet")
		case snap.Config.Paused:
			status.SetTitle("Paused")
		default:
			status.SetTitle("Watching " + plural(len(snap.Files), "addon file", "addon files"))
		}
		for i, s := range slots {
			if i >= len(snap.Config.Guilds) {
				s.item.Hide()
				s.site.Store("")
				continue
			}
			g := snap.Config.Guilds[i]
			s.site.Store(g.SiteURL)
			line := "nothing uploaded yet"
			for _, gs := range snap.Report.Guilds {
				if gs.Guild.SiteURL != g.SiteURL {
					continue
				}
				line = localui.StatusLine(gs, snap.Config.Paused, now)
				if gs.NeedsRelink || gs.Refused > 0 || gs.Rejected > 0 {
					state = StateAttention
				}
			}
			s.item.SetTitle(g.Name + ": " + line)
			s.item.Show()
		}
		if n := len(snap.Report.NotLinked); n > 0 {
			notLinked.SetTitle(plural(n, "export", "exports") + " for a guild that is not linked")
			notLinked.Show()
		} else {
			notLinked.Hide()
		}
		if snap.Config.Paused {
			pause.Check()
			if state == StateOK {
				state = StatePaused
			}
		} else {
			pause.Uncheck()
		}
		systray.SetIcon(Icon(state))
	}
	refresh()

	for _, s := range slots {
		go func(s *guildSlot) {
			for {
				select {
				case <-ctx.Done():
					return
				case <-s.open.ClickedCh:
					if site, _ := s.site.Load().(string); site != "" {
						if err := t.Open(site); err != nil {
							t.Log.Error("the guild site could not be opened", "error", err)
						}
					}
				case <-s.relink.ClickedCh:
					openUI("link")
				}
			}
		}(s)
	}

	newer := make(chan string, 1)
	if t.Updates != nil {
		go func() {
			timer := time.NewTimer(30 * time.Second)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if !t.App.Config().NoUpdateCheck {
					v, err := t.Updates.Newer(ctx)
					if err != nil {
						t.Log.Debug("update check failed", "error", err)
					}
					select {
					case newer <- v:
					case <-ctx.Done():
						return
					}
				}
				timer.Reset(time.Hour) // the checker itself asks GitHub at most once a day
			}
		}()
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-dirty:
				refresh()
			case v := <-newer:
				if v == "" {
					updateItem.Hide()
				} else {
					updateItem.SetTitle("Update available: v" + v)
					updateItem.Show()
				}
			case <-link.ClickedCh:
				openUI("link")
			case <-settings.ClickedCh:
				openUI("folder")
			case <-notLinked.ClickedCh:
				openUI("link")
			case <-updateItem.ClickedCh:
				if err := t.Open(update.ReleasesURL); err != nil {
					t.Log.Error("the releases page could not be opened", "error", err)
				}
			case <-pause.ClickedCh:
				if err := t.App.SetPaused(!t.App.Config().Paused); err != nil {
					t.Log.Error("the pause setting could not be saved", "error", err)
				}
			case <-quit.ClickedCh:
				t.Stop()
				systray.Quit()
				return
			}
		}
	}()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
