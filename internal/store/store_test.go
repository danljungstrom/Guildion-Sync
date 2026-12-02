package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestRoundTripAndAtomicSave(t *testing.T) {
	path := Path(t.TempDir())
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	rec := &RaidRecord{}
	rec.Accept("aaa", now)
	rec.Accept("bbb", now)
	rec.Accept("aaa", now)
	s.Raids["g@r|a1b2c3"] = rec
	s.Rosters["g@r"] = &RosterRecord{ID: "1fcb6c3b", EntryAt: 5, At: now}
	s.Held["raid|g@r|000001"] = &Held{Status: HeldRefused, SHA: "x", HTTP: 403, Since: now, NextRetry: now.Add(time.Hour)}
	s.Site("https://g.example").NeedsRelink = true
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	// Windows has no owner-only mode bits; the profile folder's ACL does that job there.
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("state.json mode: %v %v", info, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".state.json.tmp-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Raids["g@r|a1b2c3"]
	if r == nil || r.Last != "aaa" || len(r.SHAs) != 2 || !r.Has("bbb") || r.Has("ccc") {
		t.Errorf("raid record = %+v", r)
	}
	if got.Rosters["g@r"].ID != "1fcb6c3b" || !got.Sites["https://g.example"].NeedsRelink || !got.Held["raid|g@r|000001"].NextRetry.Equal(now.Add(time.Hour)) {
		t.Errorf("state = %+v", got)
	}
	// A clone is independent and never saved.
	c := got.Clone()
	c.Raids["g@r|a1b2c3"].Accept("zzz", now)
	delete(c.Rosters, "g@r")
	if got.Raids["g@r|a1b2c3"].Last != "aaa" || got.Rosters["g@r"] == nil {
		t.Error("Clone shares data with the original")
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if again, _ := Load(path); again.Raids["g@r|a1b2c3"].Last != "aaa" {
		t.Error("a clone wrote state.json")
	}
}

func TestBrokenStateIsSetAside(t *testing.T) {
	path := Path(t.TempDir())
	if err := os.WriteFile(path, []byte(`{"version":1,"raids":{`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err == nil || s == nil || len(s.Raids) != 0 {
		t.Fatalf("s=%v err=%v", s, err)
	}
	if _, err := os.Stat(path + ".broken"); err != nil {
		t.Errorf("broken file not kept: %v", err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Errorf("after starting over: %v", err)
	}
}

func TestNewerLayoutIsRefused(t *testing.T) {
	path := Path(t.TempDir())
	if err := os.WriteFile(path, []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Error("a newer layout must not be overwritten silently")
	}
}

func TestSHAHistoryIsBoundedAndPruned(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rec := &RaidRecord{}
	for i := 0; i < MaxSHAs+10; i++ {
		rec.Accept(string(rune('a'+i%26))+string(rune('a'+i/26)), now)
	}
	if len(rec.SHAs) != MaxSHAs {
		t.Errorf("history = %d", len(rec.SHAs))
	}
	s := New("")
	s.Raids["old"] = &RaidRecord{SHAs: []string{"x"}, Last: "x", At: now.Add(-100 * 24 * time.Hour), LastSeen: now.Add(-95 * 24 * time.Hour)}
	s.Raids["seen"] = &RaidRecord{SHAs: []string{"x"}, Last: "x", At: now.Add(-100 * 24 * time.Hour), LastSeen: now.Add(-time.Hour)}
	s.Seen["f.lua"] = map[string]string{"old": "x", "seen": "x"}
	s.Held["h"] = &Held{Since: now.Add(-40 * 24 * time.Hour)}
	if !s.Prune(now, 90*24*time.Hour, 30*24*time.Hour) {
		t.Fatal("nothing pruned")
	}
	if s.Raids["old"] != nil || s.Raids["seen"] == nil || len(s.Held) != 0 || len(s.Seen["f.lua"]) != 1 {
		t.Errorf("after prune: %+v", s)
	}
	if s.Prune(now, 90*24*time.Hour, 30*24*time.Hour) {
		t.Error("second prune reported a change")
	}
}
