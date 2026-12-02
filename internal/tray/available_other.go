//go:build !linux

package tray

// Available reports whether there is a desktop session to put an icon in.
func Available() error { return nil }
