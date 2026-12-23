package prepare

import "encoding/binary"

var etcTable = [8][2]int{{2, 8}, {5, 17}, {9, 29}, {13, 42}, {18, 60}, {24, 80}, {33, 106}, {47, 183}}
var etcDistance = [8]int{3, 6, 11, 16, 23, 32, 41, 64}
var eacTable = [16][8]int{
	{-3, -6, -9, -15, 2, 5, 8, 14}, {-3, -7, -10, -13, 2, 6, 9, 12}, {-2, -5, -8, -13, 1, 4, 7, 12}, {-2, -4, -6, -13, 1, 3, 5, 12},
	{-3, -6, -8, -12, 2, 5, 7, 11}, {-3, -7, -9, -11, 2, 6, 8, 10}, {-4, -7, -8, -11, 3, 6, 7, 10}, {-3, -5, -8, -11, 2, 4, 7, 10},
	{-2, -6, -8, -10, 1, 5, 7, 9}, {-2, -5, -8, -10, 1, 4, 7, 9}, {-2, -4, -8, -10, 1, 3, 7, 9}, {-2, -5, -7, -10, 1, 4, 6, 9},
	{-3, -4, -7, -10, 2, 3, 6, 9}, {-1, -2, -3, -10, 0, 1, 2, 9}, {-4, -6, -8, -9, 3, 5, 7, 8}, {-3, -5, -7, -9, 2, 4, 6, 8}}

func clamp8(v int) byte { return byte(max(0, min(255, v))) }

// decodeETC2 unpacks an ETC2 RGBA8 texture (width and height multiples of 4) to RGBA, rows in stored order.
func decodeETC2(src []byte, w, h int) []byte {
	if w%4 != 0 || h%4 != 0 || len(src) != w*h {
		failf("ETC2 texture of %d bytes isn't %dx%d", len(src), w, h)
	}
	out := make([]byte, w*h*4)
	for by := 0; by < h; by += 4 {
		for bx := 0; bx < w; bx += 4 {
			alpha, color := src[:8], [16][3]byte{}
			etc2Block(src[8:16], &color)
			idx := binary.BigEndian.Uint64(alpha) << 16
			for i := range 16 { // down the columns
				p := out[((by+i%4)*w+bx+i/4)*4:]
				copy(p, color[i][:])
				p[3] = clamp8(int(alpha[0]) + int(alpha[1]>>4)*eacTable[alpha[1]&15][idx>>61])
				idx <<= 3
			}
			src = src[16:]
		}
	}
	return out
}

func etc2Block(raw []byte, out *[16][3]byte) {
	var b [8]int
	for i := range b {
		b[i] = int(raw[i])
	}
	bits := binary.BigEndian.Uint32(raw[4:])
	index := func(i int) int { return int(bits>>(16+i)&1)<<1 | int(bits>>i&1) }
	var c1, c2 [3]int
	mode := ""
	if b[3]&2 == 0 {
		for k := range 3 {
			c1[k], c2[k] = b[k]>>4*17, b[k]&15*17
		}
	} else {
		for k := range 3 {
			v, d := b[k]>>3, b[k]&7
			if d > 3 {
				d -= 8
			}
			if (v+d < 0 || v+d > 31) && mode == "" {
				mode = "THP"[k : k+1]
			}
			c1[k], c2[k] = v<<3|v>>2, (v+d)<<3|(v+d)>>2
		}
	}
	paint := func(p [4][3]int) {
		for i := range 16 {
			for k, v := range p[index(i)] {
				out[i][k] = clamp8(v)
			}
		}
	}
	plus := func(c [3]int, d int) [3]int { return [3]int{c[0] + d, c[1] + d, c[2] + d} }
	switch mode {
	case "T":
		c1 = [3]int{(b[0]>>3&3<<2 | b[0]&3) * 17, b[1] >> 4 * 17, b[1] & 15 * 17}
		c2 = [3]int{b[2] >> 4 * 17, b[2] & 15 * 17, b[3] >> 4 * 17}
		d := etcDistance[b[3]>>2&3<<1|b[3]&1]
		paint([4][3]int{c1, plus(c2, d), c2, plus(c2, -d)})
	case "H":
		c1 = [3]int{b[0] >> 3 & 15 * 17, (b[0]&7<<1 | b[1]>>4&1) * 17, (b[1]&8 | b[1]&3<<1 | b[2]>>7) * 17}
		c2 = [3]int{b[2] >> 3 & 15 * 17, (b[2]&7<<1 | b[3]>>7) * 17, b[3] >> 3 & 15 * 17}
		i := b[3]&4 | b[3]&1<<1
		if c1[0]<<16|c1[1]<<8|c1[2] >= c2[0]<<16|c2[1]<<8|c2[2] {
			i |= 1
		}
		d := etcDistance[i]
		paint([4][3]int{plus(c1, d), plus(c1, -d), plus(c2, d), plus(c2, -d)})
	case "P":
		six := func(v int) int { return v<<2 | v>>4 }
		seven := func(v int) int { return v<<1 | v>>6 }
		o := [3]int{six(b[0] >> 1 & 63), seven(b[0]&1<<6 | b[1]>>1&63), six(b[1]&1<<5 | b[2]&0x18 | b[2]&3<<1 | b[3]>>7)}
		h := [3]int{six(b[3]>>1&0x3E | b[3]&1), seven(b[4] >> 1), six(b[4]&1<<5 | b[5]>>3)}
		v := [3]int{six(b[5]&7<<3 | b[6]>>5), seven(b[6]&31<<2 | b[7]>>6), six(b[7] & 63)}
		for i := range 16 {
			for k := range 3 {
				out[i][k] = clamp8((i/4*(h[k]-o[k]) + i%4*(v[k]-o[k]) + 4*o[k] + 2) >> 2)
			}
		}
	default:
		for i := range 16 {
			c, table, half := c1, b[3]>>5, i/4 // side by side
			if b[3]&1 != 0 {
				half = i % 4 // one above the other
			}
			if half >= 2 {
				c, table = c2, b[3]>>2&7
			}
			n := index(i)
			d := etcTable[table][n&1]
			if n&2 != 0 {
				d = -d
			}
			for k := range 3 {
				out[i][k] = clamp8(c[k] + d)
			}
		}
	}
}
