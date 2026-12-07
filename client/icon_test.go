package main

import (
	"encoding/binary"
	"testing"
)

func TestMakeICOHeader(t *testing.T) {
	b := makeICO(0xf4, 0xc1, 0x52)
	if binary.LittleEndian.Uint16(b[2:]) != 1 || binary.LittleEndian.Uint16(b[4:]) != 1 {
		t.Fatal("not an ICO with one image")
	}
	size := binary.LittleEndian.Uint32(b[14:])
	off := binary.LittleEndian.Uint32(b[18:])
	if int(off+size) != len(b) || b[6] != 32 {
		t.Fatalf("bad directory: off=%d size=%d len=%d w=%d", off, size, len(b), b[6])
	}
	// Center pixel (BGRA, bottom-up) is the requested color, corner is transparent.
	px := func(x, y int) []byte { i := int(off) + 40 + ((31-y)*32+x)*4; return b[i : i+4] }
	if c := px(16, 16); c[0] != 0x52 || c[1] != 0xc1 || c[2] != 0xf4 || c[3] != 0xff {
		t.Fatalf("center %v", c)
	}
	if px(0, 0)[3] != 0 {
		t.Fatal("corner not transparent")
	}
}
