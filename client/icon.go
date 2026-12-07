package main

import (
	"bytes"
	"encoding/binary"
)

// makeICO renders a 32x32 tray icon: a filled circle in the given color.
func makeICO(r, g, b byte) []byte {
	const n = 32
	pix := make([]byte, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := float64(x)-15.5, float64(y)-15.5
			if dx*dx+dy*dy <= 12*12 {
				i := ((n-1-y)*n + x) * 4 // bottom-up rows, BGRA
				pix[i], pix[i+1], pix[i+2], pix[i+3] = b, g, r, 0xff
			}
		}
	}
	mask := make([]byte, n*n/8) // AND mask, all zero (alpha channel is used)
	var img bytes.Buffer
	hdr := []any{uint32(40), int32(n), int32(n * 2), uint16(1), uint16(32), uint32(0),
		uint32(len(pix) + len(mask)), int32(0), int32(0), uint32(0), uint32(0)}
	for _, v := range hdr {
		_ = binary.Write(&img, binary.LittleEndian, v)
	}
	img.Write(pix)
	img.Write(mask)

	var out bytes.Buffer
	for _, v := range []any{uint16(0), uint16(1), uint16(1), // ICONDIR
		uint8(n), uint8(n), uint8(0), uint8(0), uint16(1), uint16(32), uint32(img.Len()), uint32(22)} { // ICONDIRENTRY
		_ = binary.Write(&out, binary.LittleEndian, v)
	}
	out.Write(img.Bytes())
	return out.Bytes()
}
