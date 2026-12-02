package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestIsNewer(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"v1.2.4", "1.2.3", true}, {"1.3.0", "v1.2.9", true}, {"2.0.0", "1.99.99", true}, {"1.10.0", "1.9.0", true},
		{"1.2.3", "1.2.3", false}, {"1.2.2", "1.2.3", false}, {"v1.2.3", "1.2.3-rc1", true}, {"1.2.3-rc1", "1.2.3", false},
		{"1.2.4-rc1", "1.2.3", true}, {"", "1.0.0", false}, {"1.0.0", "dev", false}, {"nightly", "1.0.0", false}, {"1.2", "1.0.0", false},
		{"1.2.3+build5", "1.2.3", false},
	} {
		if got := IsNewer(tc.a, tc.b); got != tc.want {
			t.Errorf("IsNewer(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestCheckerLooksAtMostOnceADay(t *testing.T) {
	hits := 0
	tag := "v1.1.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if tag == "" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"tag_name":"` + tag + `","name":"x"}`))
	}))
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	c := &Checker{Path: filepath.Join(t.TempDir(), "update.json"), URL: srv.URL, Current: "1.0.0", Now: func() time.Time { return now }}

	for i := 0; i < 3; i++ {
		got, err := c.Newer(context.Background())
		if err != nil || got != "1.1.0" {
			t.Fatalf("got %q, %v", got, err)
		}
		now = now.Add(7 * time.Hour)
	}
	if hits != 1 {
		t.Fatalf("%d requests within a day", hits)
	}
	now = now.Add(4 * time.Hour) // 25 h after the first look
	tag = "v1.2.0"
	if got, _ := c.Newer(context.Background()); got != "1.2.0" || hits != 2 {
		t.Fatalf("after a day: %q, %d requests", got, hits)
	}
	// Up to date, development builds, no release yet, server trouble.
	c.Current = "1.2.0"
	if got, _ := c.Newer(context.Background()); got != "" {
		t.Errorf("same version reported as newer: %q", got)
	}
	dev := &Checker{Path: filepath.Join(t.TempDir(), "u.json"), URL: srv.URL, Current: "dev"}
	if got, _ := dev.Newer(context.Background()); got != "" || hits != 2 {
		t.Errorf("a dev build checked: %q, %d requests", got, hits)
	}
	tag = ""
	none := &Checker{Path: filepath.Join(t.TempDir(), "u.json"), URL: srv.URL, Current: "1.0.0"}
	if got, err := none.Newer(context.Background()); got != "" || err != nil {
		t.Errorf("no release yet: %q, %v", got, err)
	}
	srv.Close()
	down := &Checker{Path: filepath.Join(t.TempDir(), "u.json"), URL: srv.URL, Current: "1.0.0"}
	if got, err := down.Newer(context.Background()); got != "" || err == nil {
		t.Errorf("offline: %q, %v", got, err)
	}
	if _, err := down.Newer(context.Background()); err != nil {
		t.Errorf("a failed look must count as a look (no retry storm): %v", err)
	}
}
