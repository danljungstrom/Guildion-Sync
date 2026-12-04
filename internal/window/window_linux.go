//go:build linux && (amd64 || arm64)

package window

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
)

// GTK 3 and WebKitGTK, opened with dlopen. WebKitGTK 4.1 is the GTK 3 build
// with libsoup 3 (Arch, Fedora, Debian 12+, Ubuntu 22.04+); 4.0 is the older
// libsoup 2 build of the same API.
var libNames = struct{ gtk, webkit, gobject, glib, gdkpixbuf []string }{
	gtk:       []string{"libgtk-3.so.0"},
	webkit:    []string{"libwebkit2gtk-4.1.so.0", "libwebkit2gtk-4.0.so.37"},
	gobject:   []string{"libgobject-2.0.so.0"},
	glib:      []string{"libglib-2.0.so.0"},
	gdkpixbuf: []string{"libgdk_pixbuf-2.0.so.0"},
}

type gdkRGBA struct{ R, G, B, A float64 }

type gtkAPI struct {
	gSetPrgname        func(name string)
	gtkInitCheck       func(argc, argv uintptr) bool
	gtkMain            func()
	gtkWindowNew       func(kind int32) uintptr
	gtkWindowSetTitle  func(w uintptr, title string)
	gtkWindowSetSize   func(w uintptr, width, height int32)
	gtkWindowSetIcon   func(w, pixbuf uintptr)
	gtkWindowPresent   func(w uintptr)
	gtkContainerAdd    func(c, child uintptr)
	gtkWidgetShowAll   func(w uintptr)
	gtkSettingsDefault func() uintptr
	gObjectSetBool     func(obj uintptr, name string, value bool, end uintptr)
	gSignalConnect     func(inst uintptr, signal string, cb, data, destroy uintptr, flags int32) uint64
	gIdleAdd           func(cb, data uintptr) uint32
	gObjectUnref       func(obj uintptr)
	pixbufFromFile     func(path string, err uintptr) uintptr

	webViewNew           func() uintptr
	webViewLoadURI       func(v uintptr, uri string)
	webViewSetBackground func(v uintptr, rgba *gdkRGBA)
	webViewGetContext    func(v uintptr) uintptr
	contextSetCacheModel func(ctx uintptr, model int32)
	hitTestIsEditable    func(hit uintptr) bool
}

type impl struct{}

var gui struct {
	once    sync.Once
	loadErr error
	api     gtkAPI
	started chan error

	// Touched only on the GTK thread.
	window, view uintptr

	mu      sync.Mutex
	pending string // the address the next idle call loads
	opts    *Options

	idleCB, destroyCB, menuCB uintptr
}

func open(names []string) (uintptr, error) {
	var last error
	for _, n := range names {
		h, err := purego.Dlopen(n, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return h, nil
		}
		last = err
	}
	return 0, last
}

func load() error {
	libs := map[string]uintptr{}
	for name, list := range map[string][]string{
		"gtk": libNames.gtk, "webkit": libNames.webkit, "gobject": libNames.gobject,
		"glib": libNames.glib, "gdkpixbuf": libNames.gdkpixbuf,
	} {
		h, err := open(list)
		if err != nil {
			return fmt.Errorf("%w: %s not found (%v)", ErrUnavailable, list[0], err)
		}
		libs[name] = h
	}
	a := &gui.api
	reg := func(lib string, fptr any, sym string) {
		purego.RegisterLibFunc(fptr, libs[lib], sym)
	}
	reg("glib", &a.gSetPrgname, "g_set_prgname")
	reg("glib", &a.gIdleAdd, "g_idle_add")
	reg("gtk", &a.gtkInitCheck, "gtk_init_check")
	reg("gtk", &a.gtkMain, "gtk_main")
	reg("gtk", &a.gtkWindowNew, "gtk_window_new")
	reg("gtk", &a.gtkWindowSetTitle, "gtk_window_set_title")
	reg("gtk", &a.gtkWindowSetSize, "gtk_window_set_default_size")
	reg("gtk", &a.gtkWindowSetIcon, "gtk_window_set_icon")
	reg("gtk", &a.gtkWindowPresent, "gtk_window_present")
	reg("gtk", &a.gtkContainerAdd, "gtk_container_add")
	reg("gtk", &a.gtkWidgetShowAll, "gtk_widget_show_all")
	reg("gtk", &a.gtkSettingsDefault, "gtk_settings_get_default")
	reg("gobject", &a.gObjectSetBool, "g_object_set")
	reg("gobject", &a.gSignalConnect, "g_signal_connect_data")
	reg("gobject", &a.gObjectUnref, "g_object_unref")
	reg("gdkpixbuf", &a.pixbufFromFile, "gdk_pixbuf_new_from_file")
	reg("webkit", &a.webViewNew, "webkit_web_view_new")
	reg("webkit", &a.webViewLoadURI, "webkit_web_view_load_uri")
	reg("webkit", &a.webViewSetBackground, "webkit_web_view_set_background_color")
	reg("webkit", &a.webViewGetContext, "webkit_web_view_get_context")
	reg("webkit", &a.contextSetCacheModel, "webkit_web_context_set_cache_model")
	reg("webkit", &a.hitTestIsEditable, "webkit_hit_test_result_context_is_editable")

	// Created once: purego callbacks are never freed.
	gui.idleCB = purego.NewCallback(func(uintptr) uintptr { onIdle(); return 0 })
	gui.destroyCB = purego.NewCallback(func(_, _ uintptr) uintptr { gui.window, gui.view = 0, 0; return 0 })
	// No Back/Reload menu on the page; the usual cut/copy/paste one in a
	// text field.
	gui.menuCB = purego.NewCallback(func(_, _, _, hit, _ uintptr) uintptr {
		if gui.api.hitTestIsEditable(hit) {
			return 0
		}
		return 1
	})
	return nil
}

// loop is the GTK thread: it initialises GTK and runs its main loop for the
// rest of the process. Windows come and go on it.
func loop(appID string) {
	runtime.LockOSThread()
	a := &gui.api
	if appID != "" {
		a.gSetPrgname(appID) // the Wayland app id, so the desktop finds our .desktop file and icon
	}
	if !a.gtkInitCheck(0, 0) {
		gui.started <- fmt.Errorf("%w: GTK could not open the display", ErrUnavailable)
		return
	}
	if s := a.gtkSettingsDefault(); s != 0 {
		a.gObjectSetBool(s, "gtk-application-prefer-dark-theme", true, 0)
	}
	gui.started <- nil
	a.gtkMain()
}

// onIdle runs on the GTK thread: open the window or reuse it.
func onIdle() {
	gui.mu.Lock()
	url, o := gui.pending, gui.opts
	gui.pending = ""
	gui.mu.Unlock()
	if url == "" {
		return
	}
	a := &gui.api
	if gui.window == 0 {
		w := a.gtkWindowNew(0)
		a.gtkWindowSetTitle(w, o.Title)
		a.gtkWindowSetSize(w, int32(o.Width), int32(o.Height))
		if icon := iconFile(o.Icon); icon != "" {
			if pb := a.pixbufFromFile(icon, 0); pb != 0 {
				a.gtkWindowSetIcon(w, pb)
				a.gObjectUnref(pb)
			}
		}
		v := a.webViewNew()
		bg := gdkRGBA{float64(o.Background[0]) / 255, float64(o.Background[1]) / 255, float64(o.Background[2]) / 255, 1}
		a.webViewSetBackground(v, &bg)
		if ctx := a.webViewGetContext(v); ctx != 0 {
			a.contextSetCacheModel(ctx, 0) // WEBKIT_CACHE_MODEL_DOCUMENT_VIEWER: no disk cache
		}
		a.gSignalConnect(v, "context-menu", gui.menuCB, 0, 0, 0)
		a.gSignalConnect(w, "destroy", gui.destroyCB, 0, 0, 0)
		a.gtkContainerAdd(w, v)
		gui.window, gui.view = w, v
		a.webViewLoadURI(v, url)
		a.gtkWidgetShowAll(w)
	} else {
		a.webViewLoadURI(gui.view, url)
	}
	a.gtkWindowPresent(gui.window)
}

// iconFile writes the PNG where GdkPixbuf can read it, once per run.
var iconFile = func() func([]byte) string {
	var once sync.Once
	var path string
	return func(png []byte) string {
		once.Do(func() {
			if len(png) == 0 {
				return
			}
			dir := os.Getenv("XDG_RUNTIME_DIR")
			if dir == "" {
				dir = os.TempDir()
			}
			p := filepath.Join(dir, fmt.Sprintf("guildion-sync-%d.png", os.Getpid()))
			if os.WriteFile(p, png, 0o600) == nil {
				path = p
			}
		})
		return path
	}
}()

func (impl) show(o *Options, url string) error {
	gui.once.Do(func() {
		if os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("DISPLAY") == "" {
			gui.loadErr = fmt.Errorf("%w: no display", ErrUnavailable)
			return
		}
		if gui.loadErr = load(); gui.loadErr != nil {
			return
		}
		gui.started = make(chan error, 1)
		go loop(o.AppID)
		gui.loadErr = <-gui.started
	})
	if gui.loadErr != nil {
		return gui.loadErr
	}
	gui.mu.Lock()
	gui.pending, gui.opts = url, o
	gui.mu.Unlock()
	gui.api.gIdleAdd(gui.idleCB, 0) // g_idle_add may be called from any thread
	return nil
}
