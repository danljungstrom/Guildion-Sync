// Package window shows the app's page in a window of its own, so the app
// looks like an app and not like a browser tab.
//
// It uses the web view the system already has: WebKitGTK on Linux, loaded
// at run time with purego (no cgo, and a machine without it still runs the
// app, headless or with the page in the browser), and WebView2 on Windows
// (part of Windows 10 and 11). Where neither is there, Show answers
// ErrUnavailable and the caller opens the page in the browser instead.
//
// One window at a time: Show while it is open loads the new address into it
// and brings it to the front.
package window

import (
	"errors"
	"sync"
)

// ErrUnavailable means this system has no web view the package can use.
var ErrUnavailable = errors.New("no web view on this system")

// Options describe the window.
type Options struct {
	Title         string
	Width, Height int
	// AppID names the program to the desktop (Wayland app id, X11 WM_CLASS),
	// which is how the desktop finds its .desktop file and icon.
	AppID string
	// Icon is a PNG, used where the desktop takes the icon from the window
	// (X11, Windows).
	Icon []byte
	// Background is painted before the page has drawn, so opening the window
	// does not flash white. RGB.
	Background [3]uint8
	// DataDir is where the web view may keep its own files (WebView2 needs
	// one; WebKitGTK is told to keep nothing).
	DataDir string
}

// Window is the app's single window.
type Window struct {
	Options

	mu  sync.Mutex
	err error // set once the web view failed to load; Show answers it from then on
	imp impl  // per system
}

// New prepares a window; nothing is loaded or shown until Show.
func New(o Options) *Window {
	return &Window{Options: o}
}

// Show opens the window on url, or loads url into it and raises it when it
// is already open.
func (w *Window) Show(url string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if err := w.imp.show(&w.Options, url); err != nil {
		if errors.Is(err, ErrUnavailable) {
			w.err = err
		}
		return err
	}
	return nil
}
