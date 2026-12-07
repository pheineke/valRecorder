package main

import (
	"bytes"
	"encoding/binary"
)

// The tray icon: a V of two slanted pieces in the style of the game's logo,
// filled with the status color. Outlines in "logo" units (bounding box
// x 125..1075, y 245..1025).
var iconShapes = [][][2]float64{
	{{125, 255}, {165, 250}, {745, 985}, {730, 1022}, {470, 1025}, {435, 1003}, {145, 625}, {125, 565}},
	{{1030, 255}, {1075, 265}, {1075, 585}, {990, 725}, {945, 750}, {700, 750}, {680, 712}},
}

const (
	logoMinX, logoMinY = 125.0, 245.0
	logoW, logoH       = 950.0, 780.0
)

func iconScale(size float64) (scale, ox, oy float64) {
	margin := size * 0.03
	scale = (size - 2*margin) / logoW
	return scale, margin, (size - logoH*scale) / 2
}

// logoToIcon maps logo coordinates to pixel coordinates in a size×size icon.
func logoToIcon(lx, ly, size float64) (float64, float64) {
	s, ox, oy := iconScale(size)
	return ox + (lx-logoMinX)*s, oy + (ly-logoMinY)*s
}

func inPolygon(x, y float64, poly [][2]float64) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		xi, yi, xj, yj := poly[i][0], poly[i][1], poly[j][0], poly[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

// renderIcon draws the V into straight-alpha BGRA rows (bottom-up), 4×4 supersampled.
func renderIcon(n int, r, g, b byte) []byte {
	const ss = 4
	s, ox, oy := iconScale(float64(n))
	pix := make([]byte, n*n*4)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					lx := (float64(x)+(float64(sx)+.5)/ss-ox)/s + logoMinX
					ly := (float64(y)+(float64(sy)+.5)/ss-oy)/s + logoMinY
					for _, p := range iconShapes {
						if inPolygon(lx, ly, p) {
							hits++
							break
						}
					}
				}
			}
			if hits > 0 {
				i := ((n-1-y)*n + x) * 4
				pix[i], pix[i+1], pix[i+2], pix[i+3] = b, g, r, byte(hits*255/(ss*ss))
			}
		}
	}
	return pix
}

// makeICO builds a .ico with 16 and 32 px images (crisp in the tray at any DPI).
func makeICO(r, g, b byte) []byte {
	sizes := []int{16, 32}
	var imgs [][]byte
	for _, n := range sizes {
		pix := renderIcon(n, r, g, b)
		mask := make([]byte, ((n+31)/32*4)*n) // AND mask rows padded to 32 bits; alpha is used
		var img bytes.Buffer
		hdr := []any{uint32(40), int32(n), int32(n * 2), uint16(1), uint16(32), uint32(0),
			uint32(len(pix) + len(mask)), int32(0), int32(0), uint32(0), uint32(0)}
		for _, v := range hdr {
			_ = binary.Write(&img, binary.LittleEndian, v)
		}
		img.Write(pix)
		img.Write(mask)
		imgs = append(imgs, img.Bytes())
	}
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))}) // ICONDIR
	off := 6 + 16*len(sizes)
	for i, n := range sizes { // ICONDIRENTRY
		for _, v := range []any{uint8(n), uint8(n), uint8(0), uint8(0), uint16(1), uint16(32), uint32(len(imgs[i])), uint32(off)} {
			_ = binary.Write(&out, binary.LittleEndian, v)
		}
		off += len(imgs[i])
	}
	for _, img := range imgs {
		out.Write(img)
	}
	return out.Bytes()
}
