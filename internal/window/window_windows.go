//go:build windows

package window

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	dwmapi                  = windows.NewLazySystemDLL("dwmapi.dll")
	procCreateIconFromRes   = user32.NewProc("CreateIconFromResourceEx")
	procSendMessage         = user32.NewProc("SendMessageW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procIsIconic            = user32.NewProc("IsIconic")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procDwmSetAttribute     = dwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	wmSetIcon                   = 0x0080
	swRestore                   = 9
	dwmwaUseImmersiveDarkMode   = 20
	lrDefaultColor              = 0
	iconVersion                 = 0x00030000
	iconBig, iconSmall          = 1, 0
	webView2BackgroundEnvPrefix = "WEBVIEW2_DEFAULT_BACKGROUND_COLOR"
)

type impl struct {
	mu sync.Mutex
	wv webview2.WebView // nil while no window is open
}

func (m *impl) show(o *Options, url string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.wv != nil {
		wv := m.wv
		wv.Dispatch(func() {
			wv.Navigate(url)
			raise(uintptr(wv.Window()))
		})
		return nil
	}
	// The loader's own errors end the process (log.Fatal), so make sure
	// the runtime is there before handing it anything.
	if v, err := webviewloader.GetInstalledVersion(); err != nil || v == "" {
		return fmt.Errorf("%w: the WebView2 runtime is not installed", ErrUnavailable)
	}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // the window and its message loop live on this thread
		defer runtime.UnlockOSThread()
		// Painted until the page draws: AARRGGBB.
		bg := o.Background
		_ = os.Setenv(webView2BackgroundEnvPrefix, fmt.Sprintf("FF%02X%02X%02X", bg[0], bg[1], bg[2]))
		wv := webview2.NewWithOptions(webview2.WebViewOptions{
			AutoFocus: true,
			DataPath:  o.DataDir,
			WindowOptions: webview2.WindowOptions{
				Title: o.Title, Width: uint(o.Width), Height: uint(o.Height), Center: true,
			},
		})
		if wv == nil {
			ready <- fmt.Errorf("%w: WebView2 could not start", ErrUnavailable)
			return
		}
		hwnd := uintptr(wv.Window())
		darkTitleBar(hwnd)
		setIcon(hwnd, o.Icon)
		wv.Navigate(url)
		m.mu.Lock()
		m.wv = wv
		m.mu.Unlock()
		ready <- nil
		wv.Run() // until the window is closed
		m.mu.Lock()
		m.wv = nil
		m.mu.Unlock()
	}()
	m.mu.Unlock()
	err := <-ready
	m.mu.Lock()
	return err
}

func raise(hwnd uintptr) {
	if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	}
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

func darkTitleBar(hwnd uintptr) {
	if procDwmSetAttribute.Find() != nil {
		return
	}
	on := int32(1)
	_, _, _ = procDwmSetAttribute.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&on)), unsafe.Sizeof(on))
}

// setIcon gives the window the coin: Windows reads PNG icon data since Vista.
func setIcon(hwnd uintptr, png []byte) {
	if len(png) == 0 {
		return
	}
	for _, kind := range []uintptr{iconBig, iconSmall} {
		size := uintptr(0) // the image's own size for the big icon
		if kind == iconSmall {
			size = 32
		}
		h, _, _ := procCreateIconFromRes.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, iconVersion, size, size, lrDefaultColor)
		if h != 0 {
			_, _, _ = procSendMessage.Call(hwnd, wmSetIcon, kind, h)
		}
	}
}
