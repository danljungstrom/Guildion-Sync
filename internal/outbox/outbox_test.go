package outbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixture = "../savedvars/testdata/Guildion.lua"

func TestReadGoldenFixture(t *testing.T) {
	entries, err := ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries", len(entries))
	}
	raid, guild := entries[0], entries[1]
	if raid.ID != "a1b2c3" || raid.Kind != KindRaid || raid.Guild != "Test Guild" || raid.Realm != "Testrealm" || raid.At != 1789582411 {
		t.Errorf("raid = %+v", raid)
	}
	if guild.ID != "1fcb6c3b" || guild.Kind != KindGuild || guild.At != 1789582412 {
		t.Errorf("guild = %+v", guild)
	}
	if !strings.HasPrefix(raid.Data, "GM1:") || len(raid.Data) != 460 {
		t.Errorf("raid data: %d bytes", len(raid.Data))
	}
	if got := raid.SHA(); len(got) != 64 || got == guild.SHA() {
		t.Errorf("sha = %q", got)
	}
	if !raid.Known() || !guild.Known() {
		t.Error("raid and guild must be known kinds")
	}
	if !(Entry{Kind: KindProfessions}).Known() {
		t.Error("professions must be a known kind")
	}
	if !(Entry{Kind: KindTalents}).Known() {
		t.Error("talents must be a known kind")
	}
}

func TestParseEdgeCases(t *testing.T) {
	src := `GuildionDB = {
	["outbox"] = {
		{ ["id"] = "000001", ["kind"] = "raid", ["guild"] = "", ["realm"] = "R", ["at"] = 10, ["data"] = "GM1:a" }, -- [1]
		{ ["id"] = "p1", ["kind"] = "gear", ["guild"] = "G", ["realm"] = "R", ["at"] = 11.0, ["data"] = "GM1:b" }, -- [2]
		{ ["id"] = "000002", ["kind"] = "raid", ["at"] = 1.#INF, ["data"] = "GM1:c" }, -- [3] no guild, odd stamp
		{ ["id"] = 5, ["kind"] = "raid", ["data"] = "GM1:d" }, -- [4] id is not a string
		{ ["id"] = "000003", ["kind"] = "raid" }, -- [5] no data
		{ ["id"] = "000004", ["kind"] = "raid", ["data"] = "" }, -- [6] empty data
		"junk", -- [7]
		nil, -- [8]
		{ ["id"] = "000005", ["kind"] = "raid", ["guild"] = "Quote \"Guild\"", ["realm"] = "R", ["at"] = -3, ["data"] = "GM1:e\\f" }, -- [9]
	},
}
GuildionOther = { ["outbox"] = { { ["id"] = "x", ["kind"] = "raid", ["data"] = "no" } } }
`
	entries, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	// "nil" at [8] ends nothing: positional items are read in file order.
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	if got, want := strings.Join(ids, ","), "000001,p1,000002,000005"; got != want {
		t.Fatalf("ids = %s, want %s", got, want)
	}
	if entries[0].Guild != "" || entries[0].At != 10 {
		t.Errorf("guildless raid = %+v", entries[0])
	}
	if entries[1].Known() || entries[1].At != 11 {
		t.Errorf("unknown kind entry = %+v", entries[1])
	}
	if entries[2].At != 0 || entries[2].Guild != "" || entries[2].Realm != "" {
		t.Errorf("entry with odd stamp = %+v", entries[2])
	}
	if entries[3].Guild != `Quote "Guild"` || entries[3].Data != `GM1:e\f` || entries[3].At != -3 {
		t.Errorf("escaped entry = %+v", entries[3])
	}
}

func TestParseSharedRaid(t *testing.T) {
	src := `GuildionDB = {
	["outbox"] = {
		{ ["id"] = "a1b2c3", ["kind"] = "raid", ["guild"] = "G", ["realm"] = "R", ["at"] = 1, ["recorder"] = "Brisa", ["data"] = "GM1:a" },
		{ ["id"] = "a1b2c3", ["kind"] = "raid", ["guild"] = "G", ["realm"] = "R", ["at"] = 2, ["recorder"] = " Aldrin ", ["via"] = "Thandor", ["stop"] = 5, ["data"] = "GM1:b" },
	},
}
`
	entries, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	own, got := entries[0], entries[1]
	if own.Shared() || own.Recorder != "Brisa" || own.RecordKey() != "a1b2c3" {
		t.Errorf("own entry = %+v key %q", own, own.RecordKey())
	}
	if !got.Shared() || got.Via != "Thandor" || got.RecordKey() != "a1b2c3|aldrin" {
		t.Errorf("shared entry = %+v key %q", got, got.RecordKey())
	}
}

func TestNoOutbox(t *testing.T) {
	for name, src := range map[string]string{
		"old addon":      "GuildionDB = {\n\t[\"version\"] = 1,\n}\n",
		"no global":      "SomethingElse = 1\n",
		"empty":          "",
		"outbox not tbl": "GuildionDB = { [\"outbox\"] = 5 }",
		"db not table":   "GuildionDB = false",
		"empty outbox":   "GuildionDB = { [\"outbox\"] = {\n\t},\n}",
	} {
		entries, err := Parse([]byte(src))
		if err != nil || len(entries) != 0 {
			t.Errorf("%s: entries=%v err=%v", name, entries, err)
		}
	}
}

func TestTruncatedFileIsAnError(t *testing.T) {
	src, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(src[:len(src)/2]); err == nil {
		t.Error("half a file parsed without error")
	}
}

func TestReadFileErrors(t *testing.T) {
	if _, err := ReadFile(filepath.Join(t.TempDir(), "missing.lua")); !os.IsNotExist(err) {
		t.Errorf("err = %v", err)
	}
}

func TestGuildKeyIsCaseInsensitive(t *testing.T) {
	if GuildKey("Test Guild", "Testrealm") != GuildKey(" test GUILD ", "TESTREALM") {
		t.Error("keys differ by case/space")
	}
	if GuildKey("a", "b") == GuildKey("ab", "") {
		t.Error("guild and realm must not run together")
	}
}

func TestLargeEntry(t *testing.T) {
	data := "GM1:" + strings.Repeat("A", 256<<10)
	src := "GuildionDB = {\n\t[\"outbox\"] = {\n\t\t{\n\t\t\t[\"id\"] = \"abcdef\",\n\t\t\t[\"kind\"] = \"raid\",\n\t\t\t[\"data\"] = \"" + data + "\",\n\t\t}, -- [1]\n\t},\n}\n"
	entries, err := Parse([]byte(src))
	if err != nil || len(entries) != 1 || entries[0].Data != data {
		t.Fatalf("large entry: n=%d err=%v", len(entries), err)
	}
}
