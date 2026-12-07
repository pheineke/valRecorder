package main

import (
	"encoding/binary"
	"testing"
)

// iconImage returns the pixel accessor of the size×size image in an ICO.
func iconImage(t *testing.T, b []byte, size int) func(x, y int) []byte {
	t.Helper()
	if binary.LittleEndian.Uint16(b[2:]) != 1 {
		t.Fatal("not an ICO")
	}
	count := int(binary.LittleEndian.Uint16(b[4:]))
	for i := 0; i < count; i++ {
		e := b[6+16*i:]
		w := int(e[0])
		sz := binary.LittleEndian.Uint32(e[8:])
		off := binary.LittleEndian.Uint32(e[12:])
		if int(off+sz) > len(b) {
			t.Fatalf("entry %d out of bounds", i)
		}
		if w == size {
			return func(x, y int) []byte { j := int(off) + 40 + ((size-1-y)*size+x)*4; return b[j : j+4] }
		}
	}
	t.Fatalf("no %dx%d image", size, size)
	return nil
}

// The tray icon is a V like the game's logo (two slanted pieces with a gap
// between them), drawn in the status color.
func TestMakeICOIsVShapeInStatusColor(t *testing.T) {
	b := makeICO(0xf4, 0xc1, 0x52)
	for _, size := range []int{16, 32} {
		px := iconImage(t, b, size)
		at := func(lx, ly float64) []byte { // logo coordinates → pixel
			x, y := logoToIcon(lx, ly, float64(size))
			return px(int(x), int(y))
		}
		for name, p := range map[string][2]float64{"left stroke": {440, 800}, "right piece": {960, 560}} {
			if c := at(p[0], p[1]); c[0] != 0x52 || c[1] != 0xc1 || c[2] != 0xf4 || c[3] != 0xff {
				t.Errorf("%d px: %s %v, want opaque status color", size, name, c)
			}
		}
		if c := at(760, 400); c[3] != 0 { // gap between the pieces
			t.Errorf("%d px: gap alpha %d, want transparent", size, c[3])
		}
		if px(0, 0)[3] != 0 || px(size-1, size-1)[3] != 0 {
			t.Errorf("%d px: corners not transparent", size)
		}
	}
}
