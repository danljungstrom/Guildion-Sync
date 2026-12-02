package watch

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const settle = 60 * time.Millisecond

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) onChange(path string, exists bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ev := filepath.Base(path)
	if !exists {
		ev += " gone"
	}
	r.events = append(r.events, ev)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func (r *recorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) == 0 {
		return ""
	}
	return r.events[len(r.events)-1]
}

// waitFor waits until the recorder holds n events and fails on more or fewer.
func (r *recorder) waitFor(t *testing.T, n int, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.count() < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(4 * settle) // anything extra would arrive by now
	if got := r.count(); got != n {
		r.mu.Lock()
		defer r.mu.Unlock()
		t.Fatalf("%s: %d events, want %d: %v", what, got, n, r.events)
	}
}

func start(t *testing.T, o Options) *recorder {
	t.Helper()
	r := &recorder{}
	o.OnChange = r.onChange
	if o.Names == nil {
		o.Names = func() []string { return []string{"Guildion.lua"} }
	}
	o.Settle = settle
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { Run(ctx, o); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Both ways a file can change, seen through notifications alone (the poll is
// set too slow to help) and through the poll alone.
func TestWrittenAndReplaced(t *testing.T) {
	for name, o := range map[string]Options{
		"notifications": {Poll: time.Hour},
		"poll only":     {Poll: 30 * time.Millisecond, NoNotify: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "Guildion.lua")
			write(t, path, "A = 1\n")
			write(t, filepath.Join(dir, "Other.lua"), "X = 1\n")
			o.Dirs = func() []string { return []string{dir} }
			r := start(t, o)
			r.waitFor(t, 1, "existing file at start")

			// Written in place (truncate + write, what a native client does).
			write(t, path, "A = 22\n")
			r.waitFor(t, 2, "written in place")

			// Replaced: a new file renamed over the old one (what WoW under Wine does).
			tmp := filepath.Join(dir, "Guildion.lua.tmp")
			write(t, tmp, "A = 333\n")
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
			r.waitFor(t, 3, "replaced by rename")

			// Replaced the other way: old one moved to .bak, new one created.
			if err := os.Rename(path, path+".bak"); err != nil {
				t.Fatal(err)
			}
			write(t, path, "A = 4444\n")
			r.waitFor(t, 4, "moved away and recreated")

			// Other files in the folder are nobody's business.
			write(t, filepath.Join(dir, "Other.lua"), "X = 2\n")
			write(t, filepath.Join(dir, "Guildion.sync-conflict-20261202-092655-ABCDEFG.lua"), "A = 5\n")
			r.waitFor(t, 4, "unrelated files")

			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			r.waitFor(t, 5, "removed")
			if r.last() != "Guildion.lua gone" {
				t.Fatalf("last event = %q", r.last())
			}
		})
	}
}

func TestNotReportedWhileStillBeingWritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Guildion.lua")
	r := start(t, Options{Dirs: func() []string { return []string{dir} }, Poll: time.Hour})

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the file growing in steps shorter than the settle time.
	for i := 0; i < 12; i++ {
		if _, err := f.WriteString("-- more\n"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(settle / 4)
		if n := r.count(); n != 0 {
			t.Fatalf("reported after %d writes while the file was still growing", i+1)
		}
	}
	f.Close()
	r.waitFor(t, 1, "after the writer stopped")
}

func TestFoldersAndNamesCanChange(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "ACC1")
	second := filepath.Join(root, "ACC2")
	for _, d := range []string{first, second} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(d, "Guildion.lua"), "A = 1\n")
		write(t, filepath.Join(d, "GuildionDev.lua"), "A = 1\n")
	}
	var mu sync.Mutex
	dirs := []string{first}
	names := []string{"Guildion.lua"}
	refresh := make(chan struct{}, 1)
	r := start(t, Options{
		Dirs:    func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), dirs...) },
		Names:   func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), names...) },
		Poll:    time.Hour,
		Refresh: refresh,
	})
	r.waitFor(t, 1, "first account")

	mu.Lock()
	dirs = []string{first, second} // a second account logged in
	mu.Unlock()
	refresh <- struct{}{}
	r.waitFor(t, 2, "second account appears")

	mu.Lock()
	names = []string{"Guildion.lua", "GuildionDev.lua"} // the dev setting was turned on
	mu.Unlock()
	refresh <- struct{}{}
	r.waitFor(t, 4, "dev files added")

	write(t, filepath.Join(second, "GuildionDev.lua"), "A = 22\n")
	r.waitFor(t, 5, "change in the newly watched folder")

	mu.Lock()
	dirs = []string{second} // the first install was removed from the settings
	mu.Unlock()
	refresh <- struct{}{}
	r.waitFor(t, 7, "first account dropped: its two files are reported gone")
}

func TestMissingFolderIsNotAnError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-there-yet")
	r := start(t, Options{Dirs: func() []string { return []string{dir} }, Poll: 30 * time.Millisecond})
	r.waitFor(t, 0, "missing folder")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "Guildion.lua"), "A = 1\n")
	r.waitFor(t, 1, "folder created later")
}
