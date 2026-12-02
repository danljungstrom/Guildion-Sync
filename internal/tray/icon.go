package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
)

// State picks the icon's look.
type State int

const (
	StateOK        State = iota // gold coin
	StatePaused                 // grey coin
	StateAttention              // gold coin with a red dot: link again, refused, no WoW folder
)

// The icon is drawn in code (a coin with an upload arrow) so the repository
// carries no binary art; a designed logo can replace render() later.
type rgb struct{ r, g, b float64 }

var (
	gold    = rgb{0xe3, 0xaa, 0x2c}
	rim     = rgb{0xa8, 0x77, 0x12}
	grey    = rgb{0x9a, 0xa1, 0xad}
	greyRim = rgb{0x6b, 0x72, 0x7d}
	ink     = rgb{0x24, 0x19, 0x04}
	red     = rgb{0xef, 0x44, 0x44}
)

// shape returns the colour and coverage of the point (x, y) in the unit square.
func shape(x, y float64, st State) (rgb, bool) {
	if st == StateAttention && math.Hypot(x-0.77, y-0.77) <= 0.21 {
		return red, true
	}
	face, edge := gold, rim
	if st == StatePaused {
		face, edge = grey, greyRim
	}
	d := math.Hypot(x-0.5, y-0.5)
	switch {
	case d > 0.48:
		return rgb{}, false
	case d > 0.41:
		return edge, true
	}
	// Upload arrow: a triangle head on a shaft.
	if y >= 0.22 && y <= 0.47 && math.Abs(x-0.5) <= (y-0.22)/0.25*0.21 {
		return ink, true
	}
	if y > 0.47 && y <= 0.74 && math.Abs(x-0.5) <= 0.065 {
		return ink, true
	}
	return face, true
}

func render(size int, st State) *image.NRGBA {
	const ss = 4 // supersampling per axis
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					if c, ok := shape(x, y, st); ok {
						r, g, b, a = r+c.r, g+c.g, b+c.b, a+1
					}
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a / (ss * ss) * 255)})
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
