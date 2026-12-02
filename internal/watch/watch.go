// Package watch tells the app when a SavedVariables file has changed and
// come to rest.
//
// Two sources feed it: fsnotify on the SavedVariables folders (fast) and a
// poll (30 s by default) that catches whatever notifications miss: Wine may
// replace the file instead of writing it, network and FUSE mounts send
// nothing, and new accounts appear as new folders. Either way a change is
// only reported once size and modification time have stayed the same for the
// settle time, so a file is not read while the game is still writing it.
package watch

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Defaults.
const (
	DefaultPoll   = 30 * time.Second
	DefaultSettle = 2 * time.Second
)

// Options configure Run.
type Options struct {
	// Dirs returns the SavedVariables folders to watch. It is called on every
	// poll, so folders may come and go.
	Dirs func() []string
	// Names returns the file names of interest inside those folders
	// (Guildion.lua, optionally GuildionDev.lua).
	Names func() []string
	// OnChange is called, from Run's goroutine, when a file has changed and
	// settled (exists = true) or has gone (exists = false). Every existing
	// file is reported once at start.
	OnChange func(path string, exists bool)
	// Refresh, if set, makes Run list Dirs and Names again right away (a
	// setting changed).
	Refresh <-chan struct{}
	// OnPoll, if set, is called after every poll.
	OnPoll func()

	Poll   time.Duration
	Settle time.Duration
	Log    *slog.Logger
	// NoNotify turns fsnotify off (tests of the poll path).
	NoNotify bool
}

// sig is what "the file changed" is judged by.
type sig struct {
	exists bool
	size   int64
	mtime  int64
}

type fileState struct {
	reported  sig // what OnChange last told the app
	pending   sig // a different signature seen since
	since     time.Time
	isPending bool
}

func stat(path string) sig {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return sig{}
	}
	return sig{exists: true, size: info.Size(), mtime: info.ModTime().UnixNano()}
}

// Run watches until ctx ends.
func Run(ctx context.Context, o Options) {
	if o.Poll <= 0 {
		o.Poll = DefaultPoll
	}
	if o.Settle <= 0 {
		o.Settle = DefaultSettle
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	step := max(o.Settle/2, time.Millisecond)

	var notifier *fsnotify.Watcher
	var events chan fsnotify.Event
	var errs chan error
	if !o.NoNotify {
		w, err := fsnotify.NewWatcher()
		if err != nil {
			log.Warn("file notifications unavailable; polling only", "error", err)
		} else {
			notifier, events, errs = w, w.Events, w.Errors
			defer w.Close()
		}
	}

	watched := map[string]bool{}
	files := map[string]*fileState{}
	names := map[string]bool{}

	refresh := func() {
		names = map[string]bool{}
		for _, n := range o.Names() {
			names[n] = true
		}
		current := map[string]bool{}
		want := map[string]bool{}
		for _, dir := range o.Dirs() {
			current[dir] = true
			if notifier != nil && !watched[dir] {
				if err := notifier.Add(dir); err != nil {
					log.Warn("cannot watch folder; polling it instead", "dir", dir, "error", err)
				} else {
					watched[dir] = true
				}
			}
			for n := range names {
				path := filepath.Join(dir, n)
				want[path] = true
				if files[path] == nil {
					files[path] = &fileState{}
				}
			}
		}
		for dir := range watched {
			if !current[dir] {
				_ = notifier.Remove(dir)
				delete(watched, dir)
			}
		}
		for path, fs := range files {
			if !want[path] {
				if fs.reported.exists {
					o.OnChange(path, false)
				}
				delete(files, path)
			}
		}
	}

	// check compares every file with what was last reported and returns
	// whether any is still settling.
	check := func() (pending bool) {
		now := time.Now()
		for path, fs := range files {
			s := stat(path)
			switch {
			case s == fs.reported:
				fs.isPending = false
			case !fs.isPending || s != fs.pending:
				fs.pending, fs.since, fs.isPending = s, now, true
				pending = true
			case now.Sub(fs.since) >= o.Settle:
				fs.reported, fs.isPending = s, false
				o.OnChange(path, s.exists)
			default:
				pending = true
			}
		}
		return pending
	}

	settle := time.NewTimer(time.Hour)
	settle.Stop()
	arm := func() {
		settle.Reset(step)
	}
	poll := time.NewTicker(o.Poll)
	defer poll.Stop()
	defer settle.Stop()

	refresh()
	if check() {
		arm()
	}
	if o.OnPoll != nil {
		o.OnPoll()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if names[filepath.Base(ev.Name)] && check() {
				arm()
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			log.Warn("file notification error; the poll still runs", "error", err)
		case <-settle.C:
			if check() {
				arm()
			}
		case <-o.Refresh:
			refresh()
			if check() {
				arm()
			}
		case <-poll.C:
			refresh()
			if check() {
				arm()
			}
			if o.OnPoll != nil {
				o.OnPoll()
			}
		}
	}
}
