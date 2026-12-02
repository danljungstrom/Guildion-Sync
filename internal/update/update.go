// Package update looks, at most once a day, whether the repository has a
// newer release than the running version. It only ever tells; the app does
// not update itself.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/atomicfile"
)

// Repo is where releases are published.
const Repo = "danljungstrom/Guildion-Sync"

// Defaults.
const (
	LatestURL   = "https://api.github.com/repos/" + Repo + "/releases/latest"
	ReleasesURL = "https://github.com/" + Repo + "/releases/latest"
	Interval    = 24 * time.Hour
)

// Checker remembers the last look in a small file (update.json).
type Checker struct {
	Path    string // cache file
	URL     string // LatestURL unless a test says otherwise
	Current string // running version, e.g. "1.2.3" or "v1.2.3"; "dev" never checks
	HTTP    *http.Client
	Now     func() time.Time
}

type cache struct {
	CheckedAt time.Time `json:"checkedAt"`
	Latest    string    `json:"latest"`
}

// Newer returns the latest release's version when it is newer than the
// running one, else "". The network is used only when the last look is more
// than a day old; a failed look counts as a look.
func (c *Checker) Newer(ctx context.Context) (string, error) {
	if _, ok := parse(c.Current); !ok {
		return "", nil // a development build has no place in the release order
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	var saved cache
	if raw, err := os.ReadFile(c.Path); err == nil {
		_ = json.Unmarshal(raw, &saved)
	}
	var fetchErr error
	if saved.CheckedAt.IsZero() || now.Sub(saved.CheckedAt) >= Interval || now.Before(saved.CheckedAt) {
		latest, err := c.fetch(ctx)
		if err != nil {
			fetchErr = err
		} else {
			saved.Latest = latest
		}
		saved.CheckedAt = now
		if raw, err := json.Marshal(saved); err == nil {
			_ = atomicfile.Write(c.Path, append(raw, '\n'), 0o600)
		}
	}
	if IsNewer(saved.Latest, c.Current) {
		return strings.TrimPrefix(saved.Latest, "v"), fetchErr
	}
	return "", fetchErr
}

func (c *Checker) fetch(ctx context.Context) (string, error) {
	url := c.URL
	if url == "" {
		url = LatestURL
	}
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "guildion-sync")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil // no release yet
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("update check: HTTP %d", resp.StatusCode)
	}
	var rel struct {
		TagName string `json:"tag_name"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &rel); err != nil {
		return "", errors.New("update check: unreadable answer")
	}
	return rel.TagName, nil
}

// IsNewer reports whether version a is a later release than b. Versions are
// "v1.2.3" or "1.2.3"; a pre-release suffix (-rc1) makes a version older than
// the same numbers without one. Anything unparsable is never newer.
func IsNewer(a, b string) bool {
	va, ok1 := parse(a)
	vb, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if va.n[i] != vb.n[i] {
			return va.n[i] > vb.n[i]
		}
	}
	return !va.pre && vb.pre
}

type version struct {
	n   [3]int
	pre bool
}

func parse(s string) (version, bool) {
	var v version
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		v.pre = true
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v.n[i] = n
	}
	return v, true
}
