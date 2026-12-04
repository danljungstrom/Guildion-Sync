package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"runtime"
	"sync"

	"github.com/danljungstrom/Guildion-Sync/internal/brand"
)

// State picks the icon's look.
type State int

const (
	StateOK        State = iota // the coin
	StatePaused                 // grey coin
	StateAttention              // the coin with a red dot: link again, refused, no WoW folder
)

// The icon is the Guildion addon's coin (internal/brand), 128 px, scaled down
// here; the state is drawn onto it.
var coinPNG = brand.CoinPNG

var coin = sync.OnceValue(func() *image.NRGBA {
	src, err := png.Decode(bytes.NewReader(coinPNG))
	if err != nil {
		panic("tray: embedded coin.png: " + err.Error())
	}
	img := image.NewNRGBA(src.Bounds())
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	return img
})

const coinSize = 128

// render scales the coin to size (a divisor of 128) and applies the state:
// grey when paused, a red dot in the corner when something needs the user.
func render(size int, st State) *image.NRGBA {
	src := coin()
	f := coinSize / size
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			// Box filter over f x f source pixels, weighted by alpha.
			var r, g, b, a float64
			for sy := 0; sy < f; sy++ {
				for sx := 0; sx < f; sx++ {
					c := src.NRGBAAt(px*f+sx, py*f+sy)
					w := float64(c.A)
					r, g, b, a = r+float64(c.R)*w, g+float64(c.G)*w, b+float64(c.B)*w, a+w
				}
			}
			if a > 0 {
				r, g, b = r/a, g/a, b/a
			}
			alpha := a / float64(f*f)
			if st == StatePaused {
				y := 0.299*r + 0.587*g + 0.114*b
				r, g, b = y, y, y
			}
			if st == StateAttention {
				// Red dot, bottom right, with a soft edge one pixel wide.
				x, yy := (float64(px)+0.5)/float64(size), (float64(py)+0.5)/float64(size)
				cover := (0.19 - math.Hypot(x-0.79, yy-0.79)) * float64(size)
				cover = math.Max(0, math.Min(1, cover+0.5))
				r, g, b = r+(0xef-r)*cover, g+(0x44-g)*cover, b+(0x44-b)*cover
				alpha += (255 - alpha) * cover
			}
			img.SetNRGBA(px, py, color.NRGBA{uint8(r + 0.5), uint8(g + 0.5), uint8(b + 0.5), uint8(alpha + 0.5)})
		}
	}
	return img
}

// Icon returns the tray icon in the format the platform's tray wants: ICO on
// Windows, PNG elsewhere.
func Icon(st State) []byte {
	if runtime.GOOS == "windows" {
		return ico(render(32, st))
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, render(64, st))
	return buf.Bytes()
}

// ico wraps one image as a 32-bit BMP-style .ico (readable by every Windows
// version, unlike PNG-compressed icons at small sizes).
func ico(img *image.NRGBA) []byte {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	maskRow := ((w + 31) / 32) * 4
	pixels := w * h * 4
	size := 40 + pixels + maskRow*h
	var buf bytes.Buffer
	le := binary.LittleEndian
	put := func(v any) { _ = binary.Write(&buf, le, v) }
	// ICONDIR + one ICONDIRENTRY
	put([]uint16{0, 1, 1})
	buf.Write([]byte{byte(w), byte(h), 0, 0})
	put([]uint16{1, 32})
	put([]uint32{uint32(size), 22})
	// BITMAPINFOHEADER (height counts the colour and the mask bitmap)
	put([]uint32{40, uint32(w), uint32(h * 2)})
	put([]uint16{1, 32})
	put([]uint32{0, uint32(pixels + maskRow*h), 0, 0, 0, 0})
	for y := h - 1; y >= 0; y-- { // bottom-up BGRA
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	buf.Write(make([]byte, maskRow*h)) // AND mask: all visible, alpha decides
	return buf.Bytes()
}
