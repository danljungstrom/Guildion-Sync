//go:build !windows && !(linux && (amd64 || arm64))

package window

type impl struct{}

func (impl) show(*Options, string) error { return ErrUnavailable }
