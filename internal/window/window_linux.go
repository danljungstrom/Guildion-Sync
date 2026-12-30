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
var libNames = struct{ gtk, webkit, jsc, gobject, glib, gdkpixbuf []string }{
	gtk:       []string{"libgtk-3.so.0"},
	webkit:    []string{"libwebkit2gtk-4.1.so.0", "libwebkit2gtk-4.0.so.37"},
	jsc:       []string{"libjavascriptcoregtk-4.1.so.0", "libjavascriptcoregtk-4.0.so.18"},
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

	// No system title bar: a client-side frame with an empty title bar
	// (shadow and resize edges only); the page draws its own controls and
	// asks for these through WebKit message handlers.
	gtkWindowSetTitlebar  func(w, bar uintptr)
	gtkBoxNew             func(orientation, spacing int32) uintptr
	gtkWindowMaximize     func(w uintptr)
	gtkWindowUnmaximize   func(w uintptr)
	gtkWindowIsMaximized  func(w uintptr) bool
	gtkWindowClose        func(w uintptr)
	gtkWindowBeginMove    func(w uintptr, button, x, y int32, time uint32)
	gtkCSSProviderNew     func() uintptr
	gtkCSSProviderLoad    func(p uintptr, data string, length int, err uintptr) bool
	gtkAddProviderScreen  func(screen, provider uintptr, priority uint32)
	gdkScreenDefault      func() uintptr
	gdkDisplayDefault     func() uintptr
	gdkDisplayDefaultSeat func(d uintptr) uintptr
	gdkSeatGetPointer     func(seat uintptr) uintptr
	gdkDeviceGetPosition  func(dev uintptr, screen uintptr, x, y *int32)
	webViewContentManager func(v uintptr) uintptr
	registerMessage       func(m uintptr, name string) bool
	jsResultValue         func(result uintptr) uintptr
	jscToInt32            func(value uintptr) int32
	webViewRunScript      func(v uintptr, script string, cancellable, done, data uintptr)
	gtkWidgetStyle        func(w uintptr) uintptr
	gtkStyleHasClass      func(ctx uintptr, class string) bool
	gdkWindowGetState     func(w uintptr) int32
	gtkWidgetHide         func(w uintptr)
	gtkWindowResize       func(w uintptr, width, height int32)
	gtkWindowGetSize      func(w uintptr, width, height *int32)
	gtkWidgetGetWindow    func(w uintptr) uintptr
	gdkMonitorAtWindow    func(d, w uintptr) uintptr
	gdkPrimaryMonitor     func(d uintptr) uintptr
	gdkMonitorWorkarea    func(m uintptr, r *gdkRect)
}

type gdkRect struct{ X, Y, W, H int32 }

// The page's window controls: window.webkit.messageHandlers.<name>.
// gsSize carries the height in CSS pixels that shows the page unscrolled;
// gsReady asks for the window's shape once the page has loaded.
var messages = []string{"gsDrag", "gsMin", "gsMax", "gsClose", "gsSize", "gsReady"}

// GdkWindowState bits of a window with an edge against the screen's:
// maximized, fullscreen, tiled, and tiled at the top, right, bottom or left.
const squareStates = 1<<2 | 1<<4 | 1<<8 | 1<<9 | 1<<11 | 1<<13 | 1<<15

// frameCSS: no theme border round the page, which draws its own 1 px gold
// edge; a shadow outside it, and the addon window's rounded corners. The
// radius is --windowRadius in localui's app.css. The web view is transparent
// and the window paints the background, so the corners are clear and nothing
// flashes before the page has loaded. Where nothing can be transparent GTK
// gives the window the class solid-csd instead of csd, and it stays square.
// The %s is the background. Themes give the empty title bar a height (Adwaita
// 46 px), a clear strip above the page: it is taken away.
const frameCSS = `
window > .titlebar { min-height: 0; padding: 0; margin: 0; border: none; background: none; box-shadow: none; }
window.csd { background: %s; }
window.csd, window.csd decoration { border-radius: 11.5px; }
window.csd decoration { border: none; box-shadow: 0 3px 12px 1px rgba(0, 0, 0, .6); margin: 8px; }
window.csd:backdrop decoration { box-shadow: 0 2px 8px 1px rgba(0, 0, 0, .45); }
window.maximized decoration, window.fullscreen decoration, window.tiled decoration { box-shadow: none; margin: 0; }
window.maximized, window.fullscreen, window.tiled, window.tiled-top, window.tiled-right, window.tiled-bottom, window.tiled-left,
window.maximized decoration, window.fullscreen decoration, window.tiled decoration, window.tiled-top decoration, window.tiled-right decoration, window.tiled-bottom decoration, window.tiled-left decoration { border-radius: 0; }
`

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

	idleCB, destroyCB, menuCB, msgCB, stateCB uintptr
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
		"gtk": libNames.gtk, "webkit": libNames.webkit, "jsc": libNames.jsc, "gobject": libNames.gobject,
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
	reg("gtk", &a.gtkWindowSetTitlebar, "gtk_window_set_titlebar")
	reg("gtk", &a.gtkBoxNew, "gtk_box_new")
	reg("gtk", &a.gtkWindowMaximize, "gtk_window_maximize")
	reg("gtk", &a.gtkWindowUnmaximize, "gtk_window_unmaximize")
	reg("gtk", &a.gtkWindowIsMaximized, "gtk_window_is_maximized")
	reg("gtk", &a.gtkWindowClose, "gtk_window_close")
	reg("gtk", &a.gtkWindowBeginMove, "gtk_window_begin_move_drag")
	reg("gtk", &a.gtkCSSProviderNew, "gtk_css_provider_new")
	reg("gtk", &a.gtkCSSProviderLoad, "gtk_css_provider_load_from_data")
	reg("gtk", &a.gtkAddProviderScreen, "gtk_style_context_add_provider_for_screen")
	reg("gtk", &a.gdkScreenDefault, "gdk_screen_get_default") // GDK comes in with GTK
	reg("gtk", &a.gdkDisplayDefault, "gdk_display_get_default")
	reg("gtk", &a.gdkDisplayDefaultSeat, "gdk_display_get_default_seat")
	reg("gtk", &a.gdkSeatGetPointer, "gdk_seat_get_pointer")
	reg("gtk", &a.gdkDeviceGetPosition, "gdk_device_get_position")
	reg("webkit", &a.webViewContentManager, "webkit_web_view_get_user_content_manager")
	reg("webkit", &a.registerMessage, "webkit_user_content_manager_register_script_message_handler")
	reg("webkit", &a.jsResultValue, "webkit_javascript_result_get_js_value")
	reg("jsc", &a.jscToInt32, "jsc_value_to_int32")
	reg("webkit", &a.webViewRunScript, "webkit_web_view_run_javascript")
	reg("gtk", &a.gtkWidgetStyle, "gtk_widget_get_style_context")
	reg("gtk", &a.gtkStyleHasClass, "gtk_style_context_has_class")
	reg("gtk", &a.gdkWindowGetState, "gdk_window_get_state")
	reg("gtk", &a.gtkWidgetHide, "gtk_widget_hide")
	reg("gtk", &a.gtkWindowResize, "gtk_window_resize")
	reg("gtk", &a.gtkWindowGetSize, "gtk_window_get_size")
	reg("gtk", &a.gtkWidgetGetWindow, "gtk_widget_get_window")
	reg("gtk", &a.gdkMonitorAtWindow, "gdk_display_get_monitor_at_window")
	reg("gtk", &a.gdkPrimaryMonitor, "gdk_display_get_primary_monitor")
	reg("gtk", &a.gdkMonitorWorkarea, "gdk_monitor_get_workarea")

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
	gui.msgCB = purego.NewCallback(func(_, result, which uintptr) uintptr { onMessage(which, result); return 0 })
	gui.stateCB = purego.NewCallback(func(_, _, _ uintptr) uintptr { shapePage(); return 0 })
	return nil
}

// onMessage runs on the GTK thread when the page presses a window control.
func onMessage(which, result uintptr) {
	a, w := &gui.api, gui.window
	if w == 0 || int(which) >= len(messages) {
		return
	}
	switch messages[which] {
	case "gsDrag":
		// Sent from the page's mousedown, so the button is still held:
		// Wayland takes the serial of that press, X11 the pointer position.
		var x, y int32
		if d := a.gdkDisplayDefault(); d != 0 {
			if seat := a.gdkDisplayDefaultSeat(d); seat != 0 {
				if p := a.gdkSeatGetPointer(seat); p != 0 {
					a.gdkDeviceGetPosition(p, 0, &x, &y)
				}
			}
		}
		a.gtkWindowBeginMove(w, 1, x, y, 0)
	case "gsMin":
		// To the tray: hidden, not iconified; the tray or a second start
		// brings it back.
		a.gtkWidgetHide(w)
	case "gsMax":
		if a.gtkWindowIsMaximized(w) {
			a.gtkWindowUnmaximize(w)
		} else {
			a.gtkWindowMaximize(w)
		}
	case "gsClose":
		a.gtkWindowClose(w) // like the system close: the app stays in the tray
	case "gsSize":
		if result == 0 || a.gtkWindowIsMaximized(w) {
			return
		}
		v := a.jsResultValue(result)
		if v == 0 {
			return
		}
		fitHeight(w, a.jscToInt32(v))
	case "gsReady":
		shapePage()
	}
}

// transparent reports whether GTK draws the window with see-through edges:
// not without a compositor, or under a window manager that cannot take them.
func transparent(w uintptr) bool {
	return gui.api.gtkStyleHasClass(gui.api.gtkWidgetStyle(w), "csd")
}

// shapePage tells the page whether its corners are round: not when the
// window is maximized or tiled, or cannot be transparent.
func shapePage() {
	a := &gui.api
	if gui.window == 0 || gui.view == 0 {
		return
	}
	round := transparent(gui.window)
	if gw := a.gtkWidgetGetWindow(gui.window); gw != 0 && a.gdkWindowGetState(gw)&squareStates != 0 {
		round = false
	}
	a.webViewRunScript(gui.view, fmt.Sprintf(`document.documentElement.classList.toggle("round", %t)`, round), 0, 0, 0)
}

// fitHeight makes the window as tall as the page asks, within the work
// area of its screen (less room for the frame's shadow), never below 420.
func fitHeight(w uintptr, want int32) {
	a := &gui.api
	if want <= 0 {
		return
	}
	var width, height int32
	a.gtkWindowGetSize(w, &width, &height)
	limit := int32(0)
	if d := a.gdkDisplayDefault(); d != 0 {
		var mon uintptr
		if gw := a.gtkWidgetGetWindow(w); gw != 0 {
			mon = a.gdkMonitorAtWindow(d, gw)
		}
		if mon == 0 {
			mon = a.gdkPrimaryMonitor(d)
		}
		if mon != 0 {
			var r gdkRect
			a.gdkMonitorWorkarea(mon, &r)
			limit = r.H - 24
		}
	}
	if limit > 0 && want > limit {
		want = limit
	}
	if want < 420 {
		want = 420
	}
	if want != height {
		a.gtkWindowResize(w, width, want)
	}
}

// loop is the GTK thread: it initialises GTK and runs its main loop for the
// rest of the process. Windows come and go on it.
func loop(appID string, background [3]uint8) {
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
	if screen := a.gdkScreenDefault(); screen != 0 {
		css := fmt.Sprintf(frameCSS, fmt.Sprintf("rgb(%d, %d, %d)", background[0], background[1], background[2]))
		if p := a.gtkCSSProviderNew(); p != 0 && a.gtkCSSProviderLoad(p, css, -1, 0) {
			a.gtkAddProviderScreen(screen, p, 600) // GTK_STYLE_PROVIDER_PRIORITY_APPLICATION
		}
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
		a.gtkWindowSetTitlebar(w, a.gtkBoxNew(0, 0)) // empty: no title bar, frame drawn by GTK
		if icon := iconFile(o.Icon); icon != "" {
			if pb := a.pixbufFromFile(icon, 0); pb != 0 {
				a.gtkWindowSetIcon(w, pb)
				a.gObjectUnref(pb)
			}
		}
		v := a.webViewNew()
		bg := gdkRGBA{float64(o.Background[0]) / 255, float64(o.Background[1]) / 255, float64(o.Background[2]) / 255, 1}
		if transparent(w) {
			bg.A = 0 // the window's own background shows through (frameCSS)
		}
		a.webViewSetBackground(v, &bg)
		if ctx := a.webViewGetContext(v); ctx != 0 {
			a.contextSetCacheModel(ctx, 0) // WEBKIT_CACHE_MODEL_DOCUMENT_VIEWER: no disk cache
		}
		a.gSignalConnect(v, "context-menu", gui.menuCB, 0, 0, 0)
		if m := a.webViewContentManager(v); m != 0 {
			for i, name := range messages {
				if a.registerMessage(m, name) {
					a.gSignalConnect(m, "script-message-received::"+name, gui.msgCB, uintptr(i), 0, 0)
				}
			}
		}
		a.gSignalConnect(w, "destroy", gui.destroyCB, 0, 0, 0)
		a.gSignalConnect(w, "window-state-event", gui.stateCB, 0, 0, 0)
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
		go loop(o.AppID, o.Background)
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
