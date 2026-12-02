package tray

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestIconsRender(t *testing.T) {
	seen := map[string]bool{}
	for _, st := range []State{StateOK, StatePaused, StateAttention} {
		img := render(64, st)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		if _, err := png.Decode(bytes.NewReader(buf.Bytes())); err != nil {
			t.Fatal(err)
		}
		seen[buf.String()] = true
		if img.NRGBAAt(0, 0).A != 0 {
			t.Errorf("state %d: corner is not transparent", st)
		}
		if st != StateAttention && img.NRGBAAt(32, 50).A != 255 {
			t.Errorf("state %d: coin is not opaque", st)
		}
	}
	if len(seen) != 3 {
		t.Error("the three states must look different")
	}
}

func TestICOLayout(t *testing.T) {
	raw := ico(render(32, StateOK))
	if got := binary.LittleEndian.Uint16(raw[2:]); got != 1 {
		t.Errorf("type = %d, want 1 (icon)", got)
	}
	size := binary.LittleEndian.Uint32(raw[14:])
	offset := binary.LittleEndian.Uint32(raw[18:])
	if offset != 22 || int(offset+size) != len(raw) {
		t.Errorf("offset %d + size %d != file length %d", offset, size, len(raw))
	}
	if raw[6] != 32 || raw[7] != 32 || binary.LittleEndian.Uint32(raw[22:]) != 40 || binary.LittleEndian.Uint32(raw[30:]) != 64 {
		t.Errorf("bad header: % x", raw[:40])
	}
}
