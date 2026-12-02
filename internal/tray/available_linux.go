package tray

import (
	"errors"
	"os"
	"path/filepath"
)

// Available reports whether there is a desktop session to put an icon in.
func Available() error {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		return nil
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		if _, err := os.Stat(filepath.Join(dir, "bus")); err == nil {
			return nil
		}
	}
	return errors.New("no desktop session found (no D-Bus session bus); run with --headless on a server")
}
