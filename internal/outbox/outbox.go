// Package outbox extracts GuildionDB.outbox, the addon's list of finished
// exports, from a SavedVariables file. Everything else in the file is ignored.
package outbox

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	"github.com/danljungstrom/Guildion-Sync/internal/savedvars"
)

// Kinds the app knows how to upload. Entries of any other kind are kept in
// the parsed list (so they can be counted) but never uploaded.
const (
	KindRaid        = "raid"
	KindGuild       = "guild"
	KindProfessions = "professions"
	KindTalents     = "talents"
)

// Global is the saved variable both the release and the test build write.
const Global = "GuildionDB"

// MaxFileSize is far above anything the addon writes (20 entries per kind,
// 256 KB each); a larger file is not ours to read.
const MaxFileSize = 64 << 20

// Entry is one finished export.
type Entry struct {
	ID    string // raid: 6 hex digits; guild, professions, talents: 8 hex fingerprint
	Kind  string
	Guild string // "" for a raid recorded outside a guild
	Realm string
	At    int64  // Unix seconds when the addon added the entry
	Data  string // the exact "GM1:..." string, uploaded as is
	// Raid only. Recorder is the character who recorded it (newer addons);
	// Via is the guildie whose addon handed it over, set only on a recording
	// received from another addon, never on the player's own.
	Recorder string
	Via      string
}

// Shared reports whether this is a recording another addon handed over.
func (e Entry) Shared() bool { return e.Via != "" }

// RecordKey tells apart raids that share an id. A raid id is only unique per
// recorder, so a shared recording is keyed by its recorder as well; the
// player's own keep the bare id, as before.
func (e Entry) RecordKey() string {
	if !e.Shared() {
		return e.ID
	}
	return e.ID + "|" + strings.ToLower(strings.TrimSpace(e.Recorder))
}

// Known reports whether the app uploads this kind.
func (e Entry) Known() bool {
	switch e.Kind {
	case KindRaid, KindGuild, KindProfessions, KindTalents:
		return true
	}
	return false
}

// SHA is the hex SHA-256 of Data.
func (e Entry) SHA() string {
	sum := sha256.Sum256([]byte(e.Data))
	return hex.EncodeToString(sum[:])
}

// GuildKey identifies the in-game guild an entry belongs to, case-insensitive.
func (e Entry) GuildKey() string { return GuildKey(e.Guild, e.Realm) }

// GuildKey builds the case-insensitive key for an in-game guild name + realm.
func GuildKey(guild, realm string) string {
	return strings.ToLower(strings.TrimSpace(guild)) + "@" + strings.ToLower(strings.TrimSpace(realm))
}

// Parse returns the outbox entries of a SavedVariables file in file order
// (the addon keeps the newest last). A file without GuildionDB or without an
// outbox (an older addon) yields no entries and no error. Malformed entries
// are dropped. The error is non-nil only when the file itself does not parse.
func Parse(src []byte) ([]Entry, error) {
	globals, err := savedvars.Parse(src)
	if err != nil {
		return nil, err
	}
	db, _ := globals[Global].(*savedvars.Table)
	var entries []Entry
	for _, item := range db.Table("outbox").Seq() {
		t, ok := item.(*savedvars.Table)
		if !ok {
			continue
		}
		e := Entry{}
		var okID, okKind, okData bool
		e.ID, okID = t.String("id")
		e.Kind, okKind = t.String("kind")
		e.Data, okData = t.String("data")
		if !okID || !okKind || !okData || e.ID == "" || e.Kind == "" || e.Data == "" {
			continue
		}
		e.Guild, _ = t.String("guild")
		e.Realm, _ = t.String("realm")
		e.Recorder, _ = t.String("recorder")
		e.Via, _ = t.String("via")
		if at, ok := t.Number("at"); ok && !math.IsNaN(at) && math.Abs(at) < 1<<53 {
			e.At = int64(at)
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// ReadFile parses the file at path.
func ReadFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(src) > MaxFileSize {
		return nil, fmt.Errorf("outbox: %s is larger than %d MB", path, MaxFileSize>>20)
	}
	return Parse(src)
}
