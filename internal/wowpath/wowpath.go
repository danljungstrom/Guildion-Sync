// Package wowpath finds World of Warcraft: Forever installs and the
// SavedVariables folders inside them. It only ever reads.
package wowpath

import (
	"os"
	"path/filepath"
	"sort"
)

// Flavor is the folder Battle.net keeps WoW: Forever in, inside the WoW
// install folder (next to _retail_, _classic_ and the shared Data folder).
const Flavor = "_forever_"

// installDirs are where a WoW install usually sits on a Windows drive (or a
// Wine prefix's drive_c).
var installDirs = []string{
	filepath.Join("Program Files (x86)", "World of Warcraft"),
	filepath.Join("Program Files", "World of Warcraft"),
	"World of Warcraft",
	filepath.Join("Games", "World of Warcraft"),
	filepath.Join("Blizzard", "World of Warcraft"),
}

// Find returns every _forever_ folder found by the automatic search plus the
// user's extra folders, each once (symlinks resolved), sorted.
func Find(extra []string) []string {
	home, _ := os.UserHomeDir()
	return find(candidates(home), extra)
}

func find(candidates, extra []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return
		}
		if !seen[real] {
			seen[real] = true
			out = append(out, real)
		}
	}
	for _, c := range candidates {
		if isDir(filepath.Join(c, Flavor)) {
			add(filepath.Join(c, Flavor))
		}
	}
	for _, e := range extra {
		if dir, ok := Normalize(e); ok {
			add(dir)
		}
	}
	sort.Strings(out)
	return out
}

// Normalize turns a folder the user picked into the _forever_ folder it
// belongs to: the folder itself, its child, or the nearest one above it (so
// the WoW folder, _forever_, anything inside it such as WTF, or a sibling
// like _retail_ all work).
func Normalize(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	for i := 0; i < 8; i++ {
		if filepath.Base(p) == Flavor && isDir(p) {
			return p, true
		}
		if child := filepath.Join(p, Flavor); isDir(child) {
			return child, true
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return "", false
}

// SavedVariablesDirs lists <forever>/WTF/Account/<ACCOUNT>/SavedVariables for
// every account that has one.
func SavedVariablesDirs(forever string) []string {
	accounts := filepath.Join(forever, "WTF", "Account")
	items, err := os.ReadDir(accounts)
	if err != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		dir := filepath.Join(accounts, it.Name(), "SavedVariables")
		if isDir(dir) {
			out = append(out, dir)
		}
	}
	return out
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
