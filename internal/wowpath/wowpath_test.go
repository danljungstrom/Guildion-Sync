//go:build !windows

package wowpath

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFindOnLinuxLayouts(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	wow := filepath.Join("drive_c", "Program Files (x86)", "World of Warcraft")

	// Steam Proton prefix.
	steam := mkdir(t, home, ".local", "share", "Steam", "steamapps", "compatdata", "123456", "pfx", wow, Flavor)
	// A second Steam library named in libraryfolders.vdf.
	lib := filepath.Join(home, "ssd", "SteamLibrary")
	steam2 := mkdir(t, lib, "steamapps", "compatdata", "42", "pfx", "drive_c", "Program Files", "World of Warcraft", Flavor)
	vdf := "\"libraryfolders\"\n{\n\t\"1\"\n\t{\n\t\t\"path\"\t\t\"" + lib + "\"\n\t}\n}\n"
	if err := os.WriteFile(filepath.Join(home, ".local", "share", "Steam", "steamapps", "libraryfolders.vdf"), []byte(vdf), 0o644); err != nil {
		t.Fatal(err)
	}
	// Lutris/umu prefix whose pfx is a symlink to itself (found twice, listed once).
	lutris := mkdir(t, home, "Games", "battlenet", wow, Flavor)
	if err := os.Symlink(".", filepath.Join(home, "Games", "battlenet", "pfx")); err != nil {
		t.Fatal(err)
	}
	// Plain Wine prefix with the game at C:\World of Warcraft.
	wine := mkdir(t, home, ".wine", "drive_c", "World of Warcraft", Flavor)
	// Heroic-style nested prefix.
	heroic := mkdir(t, home, "Games", "Heroic", "Prefixes", "default", "Battle.net", wow, Flavor)
	// Installs of other flavors only are not ours.
	mkdir(t, home, "Games", "retail-only", wow, "_retail_")
	// A folder the user chose by hand, given as something deep inside it.
	manual := mkdir(t, home, "elsewhere", "WoW", Flavor)
	deep := mkdir(t, manual, "WTF", "Account", "ACC", "SavedVariables")

	got := find(candidates(home), []string{deep, filepath.Join(home, "does-not-exist"), lutris})
	want := []string{steam, steam2, lutris, wine, heroic, manual}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// The search must stay inside prefixes and off cloud drives: Wine's
// dosdevices links point at the home folder and at /, and listing a slow
// network mount can hang the whole app.
func TestSearchDoesNotWander(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	wow := filepath.Join("drive_c", "Program Files (x86)", "World of Warcraft")
	outside := t.TempDir()
	if real, err := filepath.EvalSymlinks(outside); err == nil {
		outside = real
	}

	// A prefix with drive links, as umu/Proton make them.
	prefix := mkdir(t, home, "Games", "battlenet")
	found := mkdir(t, prefix, wow, Flavor)
	mkdir(t, prefix, "dosdevices")
	for name, target := range map[string]string{"c:": "../drive_c", "x:": home, "z:": "/"} {
		if err := os.Symlink(target, filepath.Join(prefix, "dosdevices", name)); err != nil {
			t.Fatal(err)
		}
	}
	// Only reachable through x: -> home; must not be found.
	mkdir(t, home, "elsewhere", "old-prefix", wow, Flavor)

	// A prefix symlinked into ~/Games from another disk is followed ...
	linked := mkdir(t, outside, "big-disk", "prefix", wow, Flavor)
	if err := os.Symlink(filepath.Join(outside, "big-disk", "prefix"), filepath.Join(home, "Games", "on-big-disk")); err != nil {
		t.Fatal(err)
	}
	// ... a symlink deeper down is not ...
	mkdir(t, home, "Games", "emulators", "roms")
	mkdir(t, outside, "deep", wow, Flavor)
	if err := os.Symlink(filepath.Join(outside, "deep"), filepath.Join(home, "Games", "emulators", "roms", "link")); err != nil {
		t.Fatal(err)
	}
	// ... and nothing on a network or FUSE mount is touched, linked or not.
	cloud := mkdir(t, outside, "OneDrive")
	mkdir(t, cloud, "prefix", wow, Flavor)
	if err := os.Symlink(filepath.Join(cloud, "prefix"), filepath.Join(home, "Games", "in-the-cloud")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cloud, filepath.Join(home, ".wine")); err != nil {
		t.Fatal(err)
	}

	g := guard{slow: []string{cloud}}
	got := find(candidatesGuarded(home, g), nil)
	want := []string{found, linked}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	for _, c := range candidatesGuarded(home, g) {
		if g.blocked(c) {
			t.Errorf("candidate on a slow mount: %s", c)
		}
	}
}

func TestParseSlowMounts(t *testing.T) {
	mountinfo := `29 1 0:27 / / rw,noatime shared:1 - btrfs /dev/nvme0n1p6 rw,ssd
108 29 0:108 / /home/u/GoogleDrive rw,nosuid,nodev shared:900 - fuse.rclone gdrive: rw,user_id=1000
109 29 0:109 / /home/u/One\040Drive rw,nosuid,nodev shared:901 - fuse.rclone onedrive: rw,user_id=1000
93 60 0:93 / /run/user/1000/doc rw,nosuid,nodev - fuse.portal portal rw
70 29 8:1 / /mnt/data ro,relatime - fuseblk /dev/sda1 ro,user_id=0
71 29 0:50 / /mnt/nas rw,relatime - nfs4 nas:/export rw,vers=4.2
72 29 0:51 / /mnt/share rw,relatime - cifs //pc/share rw
73 29 0:52 / /mnt/phone rw,relatime - fuse.sshfs phone:/ rw
broken line
`
	got := parseSlowMounts(mountinfo)
	want := []string{"/home/u/GoogleDrive", "/home/u/One Drive", "/run/user/1000/doc", "/mnt/nas", "/mnt/share", "/mnt/phone"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	g := guard{slow: got}
	for path, blocked := range map[string]bool{
		"/home/u/GoogleDrive": true, "/home/u/GoogleDrive/a/b": true, "/home/u/GoogleDriveBackup": false,
		"/home/u": false, "/mnt/data/x": false, "/mnt/nas/wow": true,
	} {
		if g.blocked(path) != blocked {
			t.Errorf("blocked(%s) = %v", path, !blocked)
		}
	}
}

func TestNormalize(t *testing.T) {
	root := t.TempDir()
	forever := mkdir(t, root, "World of Warcraft", Flavor)
	retail := mkdir(t, root, "World of Warcraft", "_retail_")
	sv := mkdir(t, forever, "WTF", "Account", "ACC", "SavedVariables")
	for _, in := range []string{forever, filepath.Dir(forever), retail, sv, filepath.Join(forever, "WTF")} {
		if got, ok := Normalize(in); !ok || got != forever {
			t.Errorf("Normalize(%s) = %s, %v", in, got, ok)
		}
	}
	other := mkdir(t, t.TempDir(), "a", "b")
	if got, ok := Normalize(other); ok {
		t.Errorf("Normalize(%s) = %s, want not found", other, got)
	}
	if _, ok := Normalize(""); ok {
		t.Error("empty path must not normalize")
	}
}

func TestSavedVariablesDirs(t *testing.T) {
	forever := mkdir(t, t.TempDir(), Flavor)
	a := mkdir(t, forever, "WTF", "Account", "ACCOUNT [1]", "SavedVariables")
	b := mkdir(t, forever, "WTF", "Account", "SECOND", "SavedVariables")
	mkdir(t, forever, "WTF", "Account", "NO_SV_YET")
	if err := os.WriteFile(filepath.Join(forever, "WTF", "Account", "file.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := SavedVariablesDirs(forever); !reflect.DeepEqual(got, []string{a, b}) {
		t.Errorf("got %v", got)
	}
	if got := SavedVariablesDirs(filepath.Join(forever, "missing")); got != nil {
		t.Errorf("missing folder: %v", got)
	}
}
