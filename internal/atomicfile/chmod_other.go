//go:build !windows

package atomicfile

func isWindowsChmod(error) bool { return false }
