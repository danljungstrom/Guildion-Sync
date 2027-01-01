// Package upload decides which outbox entries are new and sends them.
//
// The addon never learns whether an upload worked, so the decision is made
// here, from state.json:
//
//   - raid: an entry goes up when its (guild, realm, id, sha256(data)) has not
//     been accepted before. Changed data for the same id is an update and goes
//     up again. If one file's entry returns to a version accepted earlier
//     (A -> B -> A) it goes up once more, because the server now holds B.
//   - guild: only the newest roster entry of a guild counts (the outbox keeps
//     older ones). It goes up when its id differs from the last roster id the
//     site accepted for that guild + realm.
//   - professions: as guild, but per SavedVariables file: each WoW account's
//     file holds its own characters, so one account's export never hides
//     another's. The site applies it per character.
//   - talents: as professions.
//
// Entries are routed by in-game guild name + realm, case-insensitive, to the
// linked guild with that name and realm.
package upload

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/danljungstrom/Guildion-Sync/internal/api"
	"github.com/danljungstrom/Guildion-Sync/internal/config"
	"github.com/danljungstrom/Guildion-Sync/internal/outbox"
	"github.com/danljungstrom/Guildion-Sync/internal/secrets"
	"github.com/danljungstrom/Guildion-Sync/internal/store"
)

// Defaults for the retry timing.
const (
	DefaultBackoffBase  = 30 * time.Second
	DefaultBackoffMax   = time.Hour
	DefaultRefusedRetry = 24 * time.Hour
	maxRetryAfter       = 24 * time.Hour
	raidRecordAge       = 90 * 24 * time.Hour
	heldAge             = 30 * 24 * time.Hour
)

// Uploader is the part of the API client the engine needs.
type Uploader interface {
	Upload(ctx context.Context, site string, token secrets.Token, req api.UploadRequest) (string, error)
}

// Engine holds the state and performs passes over the outboxes. Its methods
// are safe to call from several goroutines; passes run one at a time.
type Engine struct {
	Client Uploader
	Tokens secrets.Store
	State  *store.State
	Log    *slog.Logger

	// Now, Jitter and the durations can be replaced in tests.
	Now          func() time.Time
	Jitter       func(time.Duration) time.Duration
	BackoffBase  time.Duration
	BackoffMax   time.Duration
	RefusedRetry time.Duration

	// OnAccepted is called (outside the pass) for every raid log the site
	// newly accepted; "duplicate" answers do not call it.
	OnAccepted func(g config.Guild, e outbox.Entry)

	mu sync.Mutex
}

// Input is one pass's view of the world.
type Input struct {
	Files  map[string][]outbox.Entry // parsed outbox per SavedVariables file
	Guilds []config.Guild            // linked guilds
	Paused bool                      // decide, but upload nothing
	DryRun bool                      // decide on a copy of the state; nothing is sent or saved
}

// GuildStatus is what the tray shows per linked guild.
type GuildStatus struct {
	Guild       config.Guild
	Waiting     int // new entries not uploaded yet (paused, backing off, link again)
	Refused     int // 403, retried once a day
	Rejected    int // 422 and the like, not retried until the data changes
	Uploaded    int // sent in this pass
	NeedsRelink bool
	RetryAt     time.Time // set while backing off
	LastError   string
	LastUpload  time.Time
	LastRaid    time.Time
}

// Skipped is an entry that was not uploaded, and why.
type Skipped struct {
	Kind, ID, Guild, Realm string
	Reason                 string // "not linked", "refused", "rejected"
	Message                string // the server's user-safe message, if any
}

// Report is the outcome of a pass.
type Report struct {
	At           time.Time
	Files        int
	Entries      int
	UnknownKinds int // entries of kinds this version does not upload
	Uploaded     int
	Paused       bool
	Guilds       []GuildStatus
	NotLinked    []Skipped
	Held         []Skipped
}

// Waiting sums the entries still to upload over all guilds.
func (r Report) Waiting() int {
	n := 0
	for _, g := range r.Guilds {
		n += g.Waiting
	}
	return n
}

type action struct {
	entry outbox.Entry
	sha   string
	gi    int      // index into Input.Guilds
	key   string   // raid: store key; guild: site guild key
	held  string   // key in State.Held
	files []string // raid: files holding this exact version
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) backoff(failures int) time.Duration {
	base, limit := e.BackoffBase, e.BackoffMax
	if base <= 0 {
		base = DefaultBackoffBase
	}
	if limit <= 0 {
		limit = DefaultBackoffMax
	}
	d := base
	for i := 1; i < failures && d < limit; i++ {
		d *= 2
	}
	if d > limit {
		d = limit
	}
	if e.Jitter != nil {
		return e.Jitter(d)
	}
	// +/- 20 %, so many installs do not come back in the same second.
	return d + time.Duration((rand.Float64()*0.4-0.2)*float64(d))
}

// Process runs one pass: decide, upload, record.
func (e *Engine) Process(ctx context.Context, in Input) Report {
	e.mu.Lock()
	var accepted []func()
	defer func() {
		e.mu.Unlock()
		for _, f := range accepted {
			f()
		}
	}()

	st := e.State
	if in.DryRun {
		st = st.Clone()
	}
	now := e.now()
	rep := Report{At: now, Files: len(in.Files), Paused: in.Paused}
	dirty := false

	for _, g := range in.Guilds {
		rep.Guilds = append(rep.Guilds, GuildStatus{Guild: g})
	}

	// A guild linked (again) since the last pass starts clean: no "link
	// again" mark, no backoff, and refusals get a new chance, since another
	// account may hold the permission.
	for _, g := range in.Guilds {
		site := st.Sites[g.SiteURL]
		if site == nil {
			if g.LinkedAt.IsZero() {
				continue
			}
			site = &store.Site{}
			st.Sites[g.SiteURL] = site
		}
		if g.LinkedAt.Equal(site.LinkSeen) {
			continue
		}
		*site = store.Site{LinkSeen: g.LinkedAt, LastUpload: site.LastUpload, LastRaid: site.LastRaid}
		for k, h := range st.Held {
			if h.Status == store.HeldRefused && heldFor(k, g) {
				delete(st.Held, k)
			}
		}
		dirty = true
	}

	paths := make([]string, 0, len(in.Files))
	for p := range in.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var actions []*action
	raidActs := map[string]*action{}
	newest := map[string]*action{}        // guild key -> newest roster entry
	newestProfs := map[string]*action{}   // guild key|file -> newest professions entry
	newestTalents := map[string]*action{} // the same for talents
	notLinked := map[string]bool{}

	for _, file := range paths {
		for _, en := range in.Files[file] {
			rep.Entries++
			if !en.Known() {
				rep.UnknownKinds++
				continue
			}
			gi, linked := route(in.Guilds, en.Guild, en.Realm)
			if !linked {
				if k := en.Kind + "|" + en.GuildKey() + "|" + en.ID; !notLinked[k] {
					notLinked[k] = true
					rep.NotLinked = append(rep.NotLinked, Skipped{Kind: en.Kind, ID: en.ID, Guild: en.Guild, Realm: en.Realm, Reason: "not linked"})
				}
				continue
			}
			gk := siteGuildKey(in.Guilds[gi], en)
			hk := heldKey(en.Kind, gk, en.RecordKey())
			switch en.Kind {
			case outbox.KindGuild:
				// The addon keeps the newest last, so a tie goes to the later entry.
				if cur := newest[gk]; cur == nil || en.At >= cur.entry.At {
					newest[gk] = &action{entry: en, gi: gi, key: gk, held: hk}
				}
			case outbox.KindProfessions, outbox.KindTalents:
				byFile := newestProfs
				if en.Kind == outbox.KindTalents {
					byFile = newestTalents
				}
				pk := gk + "|" + file
				if cur := byFile[pk]; cur == nil || en.At >= cur.entry.At {
					byFile[pk] = &action{entry: en, gi: gi, key: pk, held: hk, files: []string{file}}
				}
			case outbox.KindRaid:
				sha := en.SHA()
				key := gk + "|" + en.RecordKey()
				rec := st.Raids[key]
				need := rec == nil || !rec.Has(sha)
				if !need && sha != rec.Last {
					// Accepted once, but the server holds another version now.
					// Send it again only if this file itself changed back to it.
					prev := st.Seen[file][key]
					need = prev != "" && prev != sha
				}
				if rec != nil && now.Sub(rec.LastSeen) > time.Hour {
					rec.LastSeen = now
					dirty = true
				}
				if !need {
					if settle(st, file, key, sha) {
						dirty = true
					}
					if _, held := st.Held[hk]; held {
						delete(st.Held, hk)
						dirty = true
					}
					continue
				}
				if a := raidActs[key+"|"+sha]; a != nil {
					a.files = append(a.files, file)
					continue
				}
				a := &action{entry: en, sha: sha, gi: gi, key: key, held: hk, files: []string{file}}
				raidActs[key+"|"+sha] = a
				actions = append(actions, a)
			}
		}
	}

	// The newest roster (per guild) or professions or talents export (per
	// guild and file) goes up unless the site already took it or a later one.
	latest := func(records map[string]*store.RosterRecord, pending map[string]*action) {
		for key, a := range pending {
			rec := records[key]
			if rec != nil && (a.entry.ID == rec.ID || a.entry.At < rec.EntryAt) {
				if _, held := st.Held[a.held]; held && a.entry.ID == rec.ID {
					delete(st.Held, a.held)
					dirty = true
				}
				continue
			}
			a.sha = a.entry.SHA()
			actions = append(actions, a)
		}
	}
	latest(st.Rosters, newest)
	latest(st.Professions, newestProfs)
	latest(st.Talents, newestTalents)

	// Oldest first, so the site sees events in the order they happened.
	sort.SliceStable(actions, func(i, j int) bool {
		if actions[i].entry.At != actions[j].entry.At {
			return actions[i].entry.At < actions[j].entry.At
		}
		if actions[i].entry.Kind != actions[j].entry.Kind {
			return actions[i].entry.Kind < actions[j].entry.Kind
		}
		return actions[i].entry.ID < actions[j].entry.ID
	})

	// Entries the server already said no to.
	perGuild := make([][]*action, len(in.Guilds))
	for _, a := range actions {
		gs := &rep.Guilds[a.gi]
		hk := a.held
		if h := st.Held[hk]; h != nil {
			switch {
			case h.SHA != a.sha:
				delete(st.Held, hk) // the data changed: it gets a new chance
				dirty = true
			case h.Status == store.HeldRejected:
				gs.Rejected++
				rep.Held = append(rep.Held, skipped(a.entry, h))
				continue
			case now.Before(h.NextRetry):
				gs.Refused++
				rep.Held = append(rep.Held, skipped(a.entry, h))
				continue
			}
		}
		perGuild[a.gi] = append(perGuild[a.gi], a)
	}

	for gi, pending := range perGuild {
		g := in.Guilds[gi]
		gs := &rep.Guilds[gi]
		site := st.Sites[g.SiteURL]
		if site == nil {
			site = &store.Site{}
			if len(pending) > 0 {
				st.Sites[g.SiteURL] = site
			}
		}
		if len(pending) > 0 {
			var token secrets.Token
			blocked := in.Paused || in.DryRun || site.NeedsRelink || now.Before(site.RetryAt) || ctx.Err() != nil
			if !blocked {
				var err error
				token, err = e.Tokens.Get(g.SiteURL)
				switch {
				case errors.Is(err, secrets.ErrNotFound):
					site.NeedsRelink = true
					site.LastError = "no token stored for this guild; link it again"
					dirty, blocked = true, true
				case err != nil:
					e.logger().Warn("token store unavailable", "guild", g.Name, "error", err)
					site.LastError = "the token store could not be read"
					blocked = true
				}
			}
			if blocked {
				gs.Waiting += len(pending)
				pending = nil
			}
			for i, a := range pending {
				if ctx.Err() != nil {
					gs.Waiting += len(pending) - i
					break
				}
				stop := e.send(ctx, st, now, g, site, token, a, gs, &rep, &accepted)
				dirty = true
				if stop {
					gs.Waiting += len(pending) - i
					break
				}
				if !in.DryRun {
					e.save(st) // an accepted upload must survive a crash
				}
			}
		}
		gs.NeedsRelink = site.NeedsRelink
		gs.LastError = site.LastError
		gs.LastUpload = site.LastUpload
		gs.LastRaid = site.LastRaid
		if site.RetryAt.After(now) {
			gs.RetryAt = site.RetryAt
		}
	}

	if st.Prune(now, raidRecordAge, heldAge) {
		dirty = true
	}
	if dirty && !in.DryRun {
		e.save(st)
	}
	return rep
}

// send uploads one entry and records the outcome. It returns true when the
// rest of this guild's entries must wait (and this one with them).
func (e *Engine) send(ctx context.Context, st *store.State, now time.Time, g config.Guild, site *store.Site,
	token secrets.Token, a *action, gs *GuildStatus, rep *Report, accepted *[]func()) (stop bool) {
	en := a.entry
	log := e.logger().With("guild", g.Name, "kind", en.Kind, "id", en.ID)
	hk := a.held

	status, err := e.Client.Upload(ctx, g.SiteURL, token, api.UploadRequest{
		ID: en.ID, Kind: en.Kind, Guild: en.Guild, Realm: en.Realm, Data: en.Data, Via: en.Via,
	})
	if err == nil {
		switch en.Kind {
		case outbox.KindRaid:
			rec := st.Raids[a.key]
			if rec == nil {
				rec = &store.RaidRecord{}
				st.Raids[a.key] = rec
			}
			rec.Accept(a.sha, now)
			for _, f := range a.files {
				settle(st, f, a.key, a.sha)
			}
			if status == api.StatusAccepted {
				site.LastRaid = now
				if e.OnAccepted != nil {
					*accepted = append(*accepted, func() { e.OnAccepted(g, en) })
				}
			}
		case outbox.KindGuild:
			st.Rosters[a.key] = &store.RosterRecord{ID: en.ID, EntryAt: en.At, At: now}
		case outbox.KindProfessions:
			st.Professions[a.key] = &store.RosterRecord{ID: en.ID, EntryAt: en.At, At: now}
		case outbox.KindTalents:
			st.Talents[a.key] = &store.RosterRecord{ID: en.ID, EntryAt: en.At, At: now}
		}
		delete(st.Held, hk)
		site.Failures, site.RetryAt, site.LastError, site.LastUpload = 0, time.Time{}, "", now
		gs.Uploaded++
		rep.Uploaded++
		log.Info("uploaded", "status", status, "bytes", len(en.Data))
		return false
	}
	if ctx.Err() != nil {
		return true // shutting down: not the site's fault
	}

	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		apiErr = &api.Error{} // offline, DNS, TLS, timeout, unreadable answer
	}
	msg := token.Redact(err.Error())
	hold := func(status string, retry time.Time) {
		h := &store.Held{Status: status, SHA: a.sha, HTTP: apiErr.HTTPStatus, Code: apiErr.Code, Message: apiErr.Message, Since: now, NextRetry: retry}
		if old := st.Held[hk]; old != nil && old.SHA == a.sha && old.Status == status {
			h.Since = old.Since
		}
		st.Held[hk] = h
		rep.Held = append(rep.Held, skipped(en, h))
	}
	switch apiErr.HTTPStatus {
	case http.StatusUnauthorized:
		site.NeedsRelink = true
		site.LastError = "the guild site no longer accepts this app's token; link the guild again"
		log.Warn("token refused; uploads for this guild stop until it is linked again")
		return true
	case http.StatusForbidden:
		retry := e.RefusedRetry
		if retry <= 0 {
			retry = DefaultRefusedRetry
		}
		hold(store.HeldRefused, now.Add(retry))
		gs.Refused++
		log.Warn("refused: missing permission; trying again in a day", "error", msg)
		return false
	case http.StatusUnprocessableEntity, http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		hold(store.HeldRejected, time.Time{})
		gs.Rejected++
		log.Warn("rejected; not retried until its data changes", "error", msg)
		return false
	}
	// 429, 5xx, offline and anything unexpected: the whole site waits.
	site.Failures++
	delay := e.backoff(site.Failures)
	if apiErr.RetryAfter > delay {
		delay = min(apiErr.RetryAfter, maxRetryAfter)
	}
	site.RetryAt = now.Add(delay)
	site.LastError = msg
	log.Warn("upload failed; backing off", "error", msg, "retry_in", delay.Round(time.Second).String())
	return true
}

// Forget drops what is known about a site that was unlinked.
func (e *Engine) Forget(siteURL string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.State.Sites, siteURL)
	e.save(e.State)
}

func (e *Engine) save(st *store.State) {
	if err := st.Save(); err != nil {
		e.logger().Error("state.json could not be written", "error", err)
	}
}

func (e *Engine) logger() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

func heldKey(kind, guildKey, id string) string { return kind + "|" + guildKey + "|" + id }

// siteGuildKey is the in-game guild as one site knows it: "<site URL> <guild>@<realm>".
// What a site accepted or refused is that site's alone, so a guild linked to a
// test site first and the real one later sends the real one everything.
func siteGuildKey(g config.Guild, en outbox.Entry) string { return g.SiteURL + " " + en.GuildKey() }

// route picks the linked guild an entry recorded for guild + realm belongs to.
//
// The guild name must match (case and outer spaces aside, as the site
// compares it). The realm decides only when the link told us one: a guild
// linked with a realm takes that realm's entries, a guild linked without one
// (WoW: Forever sites store no realm) takes the name on any realm, provided
// no other linked guild claims it. Two realm-less guilds of one name cannot
// be told apart, so neither gets the entry.
func route(guilds []config.Guild, guild, realm string) (int, bool) {
	name := nameKey(guild)
	if name == "" {
		return 0, false
	}
	open, opens := 0, 0
	for i, g := range guilds {
		if nameKey(g.Name) != name {
			continue
		}
		if rk := realmKey(g.Realm); rk == "" {
			if opens == 0 {
				open = i
			}
			opens++
		} else if rk == realmKey(realm) {
			return i, true
		}
	}
	return open, opens == 1
}

func nameKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// realmKey compares realms the way the game's two spellings differ:
// "Pyrewood Village" (display) and "PyrewoodVillage" (normalised) are one.
func realmKey(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '\'', '\u2019':
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// heldFor reports whether a held entry's key belongs to linked guild g's site.
func heldFor(key string, g config.Guild) bool {
	parts := strings.SplitN(key, "|", 3)
	return len(parts) == 3 && strings.HasPrefix(parts[1], g.SiteURL+" ")
}

// settle notes that file holds sha for a raid and nothing is owed for it.
func settle(st *store.State, file, key, sha string) (changed bool) {
	m := st.Seen[file]
	if m == nil {
		m = map[string]string{}
		st.Seen[file] = m
	}
	if m[key] == sha {
		return false
	}
	m[key] = sha
	return true
}

func skipped(en outbox.Entry, h *store.Held) Skipped {
	return Skipped{Kind: en.Kind, ID: en.ID, Guild: en.Guild, Realm: en.Realm, Reason: h.Status, Message: h.Message}
}
