// Package config holds the settings file (config.json). It never holds
// tokens: those live in the OS keychain (see package secrets).
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/danljungstrom/Guildion-Sync/internal/atomicfile"
)

// AppName is the folder name under the user's config directory.
const AppName = "guildion-sync"

// EnvDir overrides the config folder (also settable with --config-dir).
const EnvDir = "GUILDION_SYNC_CONFIG_DIR"

// Guild is one linked guild site. The token for it is stored separately,
// keyed by SiteURL.
type Guild struct {
	SiteURL  string    `json:"siteUrl"` // e.g. https://myguild.guildion.com
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`  // in-game guild name, used for routing
	Realm    string    `json:"realm"` // in-game realm; empty = the site names none, route by name alone
	LinkedAt time.Time `json:"linkedAt"`
}

// Title is the guild as shown to the user: "Name (Realm)", or the name alone.
func (g Guild) Title() string {
	if g.Realm == "" {
		return g.Name
	}
	return g.Name + " (" + g.Realm + ")"
}

// Config is the content of config.json. The zero value is a usable default.
type Config struct {
	// WoWDirs are extra folders to look in besides the automatic search:
	// a WoW install folder, its _forever_ folder, or anything inside it.
	WoWDirs []string `json:"wowDirs"`
	// IncludeDev also reads GuildionDev.lua (the addon's test build).
	IncludeDev bool `json:"includeDev"`
	// Paused stops uploads; files are still watched.
	Paused bool `json:"paused"`
	// NoUpdateCheck turns off the daily look at the latest GitHub release.
	NoUpdateCheck bool `json:"noUpdateCheck"`
	// NoNotifications turns off the desktop notification per accepted raid.
	NoNotifications bool `json:"noNotifications"`
	// TokenStore is "" / "auto" (OS keychain, file as fallback) or "file".
	TokenStore string `json:"tokenStore,omitempty"`
	// Guilds are the linked guild sites.
	Guilds []Guild `json:"guilds"`
}

// Dir returns the app's config folder: override, else $GUILDION_SYNC_CONFIG_DIR,
// else os.UserConfigDir()/guildion-sync.
func Dir(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	if env := os.Getenv(EnvDir); env != "" {
		return filepath.Abs(env)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, AppName), nil
}

// Path is config.json inside dir.
func Path(dir string) string { return filepath.Join(dir, "config.json") }

// Load reads config.json. A missing file is an empty config, not an error.
func Load(dir string) (*Config, error) {
	c := &Config{}
	raw, err := os.ReadFile(Path(dir))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, errors.New("config.json is not valid JSON: " + err.Error())
	}
	return c, nil
}

// Save writes config.json atomically.
func (c *Config) Save(dir string) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(Path(dir), append(raw, '\n'), 0o600)
}

// Clone returns a deep copy.
func (c *Config) Clone() *Config {
	out := *c
	out.WoWDirs = append([]string(nil), c.WoWDirs...)
	out.Guilds = append([]Guild(nil), c.Guilds...)
	return &out
}

// UpsertGuild adds g or replaces the guild with the same site URL.
func (c *Config) UpsertGuild(g Guild) {
	for i := range c.Guilds {
		if strings.EqualFold(c.Guilds[i].SiteURL, g.SiteURL) {
			c.Guilds[i] = g
			return
		}
	}
	c.Guilds = append(c.Guilds, g)
}

// RemoveGuild drops the guild with that site URL and reports whether it was there.
func (c *Config) RemoveGuild(siteURL string) bool {
	for i := range c.Guilds {
		if strings.EqualFold(c.Guilds[i].SiteURL, siteURL) {
			c.Guilds = append(c.Guilds[:i], c.Guilds[i+1:]...)
			return true
		}
	}
	return false
}

// AddWoWDir remembers an extra folder once.
func (c *Config) AddWoWDir(dir string) {
	for _, d := range c.WoWDirs {
		if d == dir {
			return
		}
	}
	c.WoWDirs = append(c.WoWDirs, dir)
}
