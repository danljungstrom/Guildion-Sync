//go:build !linux && !windows

package notify

func send(string, string) error { return nil }
