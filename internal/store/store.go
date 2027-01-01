// Package store is the app's memory between runs (state.json): what the
// server has accepted, which roster each guild last got, which entries were
// refused and when a guild site may be tried again. It never holds tokens.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/atomicfile"
)

// Version of the state.json layout.
const Version = 1

// Held statuses.
const (
	// HeldRefused: the server answered 403 (missing permission). Retried once a day.
	HeldRefused = "refused"
	// HeldRejected: the server answered 422/400/413 (wrong guild, undecodable
	// data). Not retried until the entry's data changes.
	HeldRejected = "rejected"
)

// MaxSHAs bounds how many accepted versions of one raid are remembered.
const MaxSHAs = 32

// RaidRecord remembers the versions of one raid log (site + guild + realm +
// id) that site has accepted.
type RaidRecord struct {
	SHAs     []string  `json:"shas"`     // SHA-256 of every accepted data, oldest first
	Last     string    `json:"last"`     // the version the server holds now
	At       time.Time `json:"at"`       // when Last was accepted
	LastSeen time.Time `json:"lastSeen"` // when the entry was last seen in an outbox
}

// Has reports whether sha was accepted before.
func (r *RaidRecord) Has(sha string) bool {
	for _, s := range r.SHAs {
		if s == sha {
			return true
		}
	}
	return false
}

// Accept records sha as the version the server now holds.
func (r *RaidRecord) Accept(sha string, now time.Time) {
	kept := r.SHAs[:0]
	for _, s := range r.SHAs {
		if s != sha {
			kept = append(kept, s)
		}
	}
	r.SHAs = append(kept, sha)
	if len(r.SHAs) > MaxSHAs {
		r.SHAs = r.SHAs[len(r.SHAs)-MaxSHAs:]
	}
	r.Last, r.At, r.LastSeen = sha, now, now
}

// RosterRecord is the last roster (or professions or talents export) a guild's site accepted.
type RosterRecord struct {
	ID      string    `json:"id"`      // the roster fingerprint
	EntryAt int64     `json:"entryAt"` // the outbox entry's own stamp
	At      time.Time `json:"at"`      // when it was accepted
}

// Held is an entry the server would not take.
type Held struct {
	Status    string    `json:"status"` // HeldRefused or HeldRejected
	SHA       string    `json:"sha"`    // the data it applies to
	HTTP      int       `json:"http"`
	Code      string    `json:"code,omitempty"`
	Message   string    `json:"message,omitempty"`
	Since     time.Time `json:"since"`
	NextRetry time.Time `json:"nextRetry,omitzero"` // HeldRefused only
}

// Site is what is known about one guild site's availability.
type Site struct {
	NeedsRelink bool      `json:"needsRelink,omitempty"` // 401: stop until linked again
	Failures    int       `json:"failures,omitempty"`    // consecutive 429/5xx/offline
	RetryAt     time.Time `json:"retryAt,omitzero"`      // do not try before
	LastError   string    `json:"lastError,omitempty"`
	LastUpload  time.Time `json:"lastUpload,omitzero"` // last accepted or duplicate
	LastRaid    time.Time `json:"lastRaid,omitzero"`   // last accepted raid log
	// LinkSeen is the guild's LinkedAt this record belongs to; a newer link
	// resets the record.
	LinkSeen time.Time `json:"linkSeen,omitzero"`
}

// State is the content of state.json.
type State struct {
	Version int `json:"version"`
	// Keys hold the site URL, as each site keeps its own uploads: a guild
	// linked to a test site and later to the real one sends the real one
	// everything. Keys written before that (without the site) match nothing
	// and age out through Prune; the site answers what they would have
	// skipped with "duplicate".
	//
	// Raids: "<site URL> <guild>@<realm>|<id>" (guild and realm lower case)
	// -> accepted versions.
	Raids map[string]*RaidRecord `json:"raids"`
	// Rosters: "<site URL> <guild>@<realm>" -> last accepted roster.
	Rosters map[string]*RosterRecord `json:"rosters"`
	// Professions: "<site URL> <guild>@<realm>|<file path>" -> last accepted
	// professions export. Per file, as each WoW account's SavedVariables
	// holds its own characters.
	Professions map[string]*RosterRecord `json:"professions,omitempty"`
	// Talents: as Professions, for the talents export.
	Talents map[string]*RosterRecord `json:"talents,omitempty"`
	// Seen: file path -> raid key -> SHA-256 of the data that file held when
	// the entry was last settled (accepted or known). It tells "this file
	// went back to an older version" from "another file holds an older one".
	Seen map[string]map[string]string `json:"seen"`
	// Held: "<kind>|<site URL> <guild>@<realm>|<id>" -> why that site would not take it.
	Held map[string]*Held `json:"held"`
	// Sites: site URL -> availability.
	Sites map[string]*Site `json:"sites"`

	path string
}

func (s *State) init() {
	s.Version = Version
	if s.Raids == nil {
		s.Raids = map[string]*RaidRecord{}
	}
	if s.Rosters == nil {
		s.Rosters = map[string]*RosterRecord{}
	}
	if s.Professions == nil {
		s.Professions = map[string]*RosterRecord{}
	}
	if s.Talents == nil {
		s.Talents = map[string]*RosterRecord{}
	}
	if s.Seen == nil {
		s.Seen = map[string]map[string]string{}
	}
	if s.Held == nil {
		s.Held = map[string]*Held{}
	}
	if s.Sites == nil {
		s.Sites = map[string]*Site{}
	}
}

// New returns an empty state that saves to path ("" = never saved).
func New(path string) *State {
	s := &State{path: path}
	s.init()
	return s
}

// Path is state.json inside the config folder.
func Path(dir string) string { return filepath.Join(dir, "state.json") }

// Load reads state.json. A missing file is an empty state. A file that does
// not parse is set aside as state.json.broken and the app starts empty: the
// worst that follows is uploads the server answers with "duplicate".
func Load(path string) (*State, error) {
	s := New(path)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		_ = os.Rename(path, path+".broken")
		fresh := New(path)
		return fresh, fmt.Errorf("state.json could not be read and was set aside as state.json.broken: %w", err)
	}
	if s.Version > Version {
		return nil, fmt.Errorf("state.json was written by a newer version of the app (layout %d)", s.Version)
	}
	s.init()
	return s, nil
}

// Save writes state.json atomically.
func (s *State) Save() error {
	if s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, append(raw, '\n'), 0o600)
}

// Clone returns a deep copy that is never saved (for dry runs).
func (s *State) Clone() *State {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err) // plain data: cannot fail
	}
	out := &State{}
	if err := json.Unmarshal(raw, out); err != nil {
		panic(err)
	}
	out.init()
	return out
}

// Site returns the record for a site URL, creating it.
func (s *State) Site(url string) *Site {
	site := s.Sites[url]
	if site == nil {
		site = &Site{}
		s.Sites[url] = site
	}
	return site
}

// Prune drops what can no longer matter: raid records whose entry has not
// been in any outbox for raidAge, and held entries older than heldAge.
// (The addon drops outbox entries after 14 days.)
func (s *State) Prune(now time.Time, raidAge, heldAge time.Duration) (changed bool) {
	for k, r := range s.Raids {
		if now.Sub(r.LastSeen) > raidAge && now.Sub(r.At) > raidAge {
			delete(s.Raids, k)
			changed = true
		}
	}
	for k, h := range s.Held {
		if now.Sub(h.Since) > heldAge {
			delete(s.Held, k)
			changed = true
		}
	}
	for file, m := range s.Seen {
		for k := range m {
			if _, ok := s.Raids[k]; !ok {
				delete(m, k)
				changed = true
			}
		}
		if len(m) == 0 {
			delete(s.Seen, file)
			changed = true
		}
	}
	return changed
}
