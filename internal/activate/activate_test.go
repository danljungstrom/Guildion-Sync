package activate

import (
	"testing"
	"time"
)

func TestAskShowsTheRunningWindow(t *testing.T) {
	dir := t.TempDir()
	got := make(chan string, 4)
	c, err := Listen(dir, func(s string) { got <- s })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, s := range []string{"", "link"} {
		if err := Ask(dir, s); err != nil {
			t.Fatalf("ask %q: %v", s, err)
		}
		select {
		case v := <-got:
			if v != s {
				t.Fatalf("shown %q, want %q", v, s)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("not shown")
		}
	}
	if err := Ask(dir, "../etc"); err == nil {
		t.Error("an unknown section was sent")
	}
}

func TestAskWithoutARunningApp(t *testing.T) {
	if err := Ask(t.TempDir(), ""); err == nil {
		t.Fatal("no app runs, but Ask succeeded")
	}
}
