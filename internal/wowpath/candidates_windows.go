package wowpath

import (
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// candidates lists folders that may be a WoW install on Windows: what
// Battle.net wrote to the registry, then the usual folders on every drive.
func candidates(string) []string {
	var out []string
	for _, key := range []string{
		`SOFTWARE\WOW6432Node\Blizzard Entertainment\World of Warcraft`,
		`SOFTWARE\Blizzard Entertainment\World of Warcraft`,
	} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		// InstallPath points at one flavor's folder (e.g. ...\_retail_\).
		if path, _, err := k.GetStringValue("InstallPath"); err == nil && path != "" {
			clean := filepath.Clean(path)
			out = append(out, clean, filepath.Dir(clean))
		}
		k.Close()
	}
	for drive := 'C'; drive <= 'Z'; drive++ {
		root := string(drive) + `:\`
		if !isDir(root) {
			continue
		}
		for _, d := range installDirs {
			out = append(out, filepath.Join(root, d))
		}
	}
	return out
}
