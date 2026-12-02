//go:build !windows

package wowpath

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var libraryPath = regexp.MustCompile(`"path"\s+"([^"]+)"`)

// candidates lists folders that may be a WoW install (the folder that holds
// _forever_) on Linux: Steam Proton prefixes, Lutris / Heroic / Bottles /
// plain Wine prefixes, and a few places people copy the game to.
func candidates(home string) []string {
	return candidatesGuarded(home, guard{slow: slowMounts()})
}

func candidatesGuarded(home string, g guard) []string {
	if home == "" {
		return nil
	}
	var prefixes []string

	// Steam (native, Flatpak, Snap) and its extra library folders.
	steamRoots := []string{
		filepath.Join(home, ".local", "share", "Steam"),
		filepath.Join(home, ".steam", "steam"),
		filepath.Join(home, ".steam", "root"),
		filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".local", "share", "Steam"),
		filepath.Join(home, "snap", "steam", "common", ".local", "share", "Steam"),
	}
	libraries := append([]string(nil), steamRoots...)
	for _, root := range steamRoots {
		raw, err := os.ReadFile(filepath.Join(root, "steamapps", "libraryfolders.vdf"))
		if err != nil {
			continue
		}
		for _, m := range libraryPath.FindAllSubmatch(raw, -1) {
			libraries = append(libraries, string(m[1]))
		}
	}
	for _, lib := range libraries {
		prefixes = append(prefixes, g.children(filepath.Join(lib, "steamapps", "compatdata"))...)
	}

	// Plain Wine, Lutris (~/Games/<name>), Heroic (~/Games/Heroic/Prefixes/...),
	// umu, Bottles, PlayOnLinux.
	prefixes = append(prefixes, filepath.Join(home, ".wine"))
	games := filepath.Join(home, "Games")
	// Heroic nests four deep (Heroic/Prefixes/default/<game>). Below the
	// first level only real folders are entered, never symlinks, and never a
	// prefix's own insides: Wine's dosdevices links (z: -> /, and whatever
	// drives the launcher mapped) lead to the whole machine.
	level := g.children(games)
	for depth := 0; depth < 4 && len(level) > 0; depth++ {
		prefixes = append(prefixes, level...)
		if depth == 3 {
			break
		}
		var next []string
		for _, dir := range level {
			if isDir(filepath.Join(dir, "drive_c")) || isDir(filepath.Join(dir, "pfx")) {
				continue // a prefix: prefixInstalls looks inside it
			}
			next = append(next, g.realChildren(dir)...)
		}
		level = next
	}
	for _, dir := range []string{
		filepath.Join(home, ".local", "share", "wineprefixes"),
		filepath.Join(home, ".local", "share", "bottles", "bottles"),
		filepath.Join(home, ".var", "app", "com.usebottles.bottles", "data", "bottles", "bottles"),
		filepath.Join(home, ".var", "app", "net.lutris.Lutris", "Games"),
		filepath.Join(home, ".PlayOnLinux", "wineprefix"),
	} {
		prefixes = append(prefixes, g.children(dir)...)
	}

	out := prefixInstalls(prefixes)
	// macOS, and a game folder copied straight into the home folder.
	out = append(out, "/Applications/World of Warcraft", filepath.Join(home, "World of Warcraft"), filepath.Join(games, "World of Warcraft"))
	return out
}

// guard keeps the automatic search off slow file systems. Listing a cloud
// drive (rclone, sshfs, NFS ...) can take minutes or hang, and a thread stuck
// in such a call cannot even be killed, so those mounts are recognised by
// their path before anything on them is touched.
type guard struct {
	slow []string // mount points of network and FUSE file systems
}

// blocked reports whether path is on (or is) a slow mount.
func (g guard) blocked(path string) bool {
	for _, m := range g.slow {
		if path == m || strings.HasPrefix(path, m+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// usable reports whether path is a folder the search may enter. Symlinks are
// followed by hand, one hop at a time, so the target is checked against the
// slow mounts before it is opened.
func (g guard) usable(path string) bool {
	for hop := 0; hop < 8; hop++ {
		if g.blocked(path) {
			return false
		}
		info, err := os.Lstat(path)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return info.IsDir()
		}
		target, err := os.Readlink(path)
		if err != nil {
			return false
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = filepath.Clean(target)
	}
	return false
}

// children lists the sub-folders of dir, following symlinks to folders that
// are not on a slow mount.
func (g guard) children(dir string) []string {
	if !g.usable(dir) {
		return nil
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		if p := filepath.Join(dir, it.Name()); g.usable(p) {
			out = append(out, p)
		}
	}
	return out
}

// realChildren lists only true sub-folders of dir: no symlinks.
func (g guard) realChildren(dir string) []string {
	if g.blocked(dir) {
		return nil
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		if p := filepath.Join(dir, it.Name()); it.IsDir() && !g.blocked(p) {
			out = append(out, p)
		}
	}
	return out
}

// slowMounts reads the mount table (Linux) and returns the mount points of
// network and FUSE file systems. fuseblk (NTFS, exFAT on a local disk) is not
// one of them.
func slowMounts() []string {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	return parseSlowMounts(string(raw))
}

func parseSlowMounts(mountinfo string) []string {
	var out []string
	for _, line := range strings.Split(mountinfo, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields := strings.Fields(left)
		kind := strings.Fields(right)
		if !ok || len(fields) < 5 || len(kind) < 1 {
			continue
		}
		t := kind[0]
		slow := t == "fuse" || strings.HasPrefix(t, "fuse.") || strings.HasPrefix(t, "nfs") ||
			t == "cifs" || t == "smb3" || t == "smbfs" || t == "9p" || t == "davfs" || t == "afs" || t == "ceph" || t == "glusterfs" || t == "ncpfs"
		if !slow {
			continue
		}
		// Spaces and the like are written as octal escapes (\040).
		point := fields[4]
		for _, esc := range [][2]string{{`\040`, " "}, {`\011`, "\t"}, {`\012`, "\n"}, {`\134`, `\`}} {
			point = strings.ReplaceAll(point, esc[0], esc[1])
		}
		out = append(out, point)
	}
	return out
}

// prefixInstalls expands Wine prefixes into the WoW folders they may hold.
// A prefix is either the folder with drive_c in it or (Steam, umu) its pfx
// child; a plain copy of the game without a prefix is covered too.
func prefixInstalls(prefixes []string) []string {
	var out []string
	for _, p := range prefixes {
		out = append(out, p, filepath.Join(p, "World of Warcraft"))
		for _, drive := range []string{filepath.Join(p, "drive_c"), filepath.Join(p, "pfx", "drive_c")} {
			for _, d := range installDirs {
				out = append(out, filepath.Join(drive, d))
			}
		}
	}
	return out
}
