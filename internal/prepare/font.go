package prepare

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// font reads glyph outlines from an OpenType font with CFF outlines, as the game's are: just enough to write a
// few words into the tutorial masks. A damaged font makes it panic (index out of range), which Rebuild turns
// into an error.
type font struct {
	cmap, hmtx      []byte
	metrics         int // glyphs with a width of their own
	em              float64
	ascent, descent float64
	glyphs          [][]byte
	global          [][]byte
	local           [][][]byte // per font dictionary
	dictOf          func(glyph int) int
}

type point struct{ x, y float64 }

func be16(b []byte, p int) int { return int(binary.BigEndian.Uint16(b[p:])) }
func be32(b []byte, p int) int { return int(binary.BigEndian.Uint32(b[p:])) }

func openFont(b []byte) *font {
	if string(b[:4]) != "OTTO" {
		failf("the game's font isn't an OpenType CFF font")
	}
	t := map[string][]byte{}
	for i := range be16(b, 4) {
		e := b[12+16*i:]
		t[string(e[:4])] = b[be32(e, 8):][:be32(e, 12)]
	}
	f := &font{hmtx: t["hmtx"], metrics: be16(t["hhea"], 34), em: float64(be16(t["head"], 18)),
		ascent: float64(int16(be16(t["hhea"], 4))), descent: float64(int16(be16(t["hhea"], 6)))}
	for i := range be16(t["cmap"], 2) { // the table with 32-bit characters
		switch s := t["cmap"][be32(t["cmap"], 8+8*i):]; be16(s, 0) {
		case 12:
			f.cmap = s
		case 4:
			if f.cmap == nil {
				f.cmap = cmap12(s)
			}
		}
	}
	if f.cmap == nil {
		failf("the game's font has no character table of format 4 or 12")
	}

	cff := t["CFF "]
	_, p := cffIndex(cff, int(cff[2])) // names
	tops, p := cffIndex(cff, p)
	_, p = cffIndex(cff, p) // strings
	f.global, _ = cffIndex(cff, p)
	top := cffDict(tops[0])
	f.glyphs, _ = cffIndex(cff, int(top[17][0]))
	locals := func(d map[int][]float64) [][]byte {
		if len(d[18]) < 2 {
			return nil
		}
		size, off := int(d[18][0]), int(d[18][1])
		if s := cffDict(cff[off : off+size])[19]; len(s) > 0 {
			l, _ := cffIndex(cff, off+int(s[0]))
			return l
		}
		return nil
	}
	if fd := top[1236]; len(fd) > 0 { // several font dictionaries
		dicts, _ := cffIndex(cff, int(fd[0]))
		for _, d := range dicts {
			f.local = append(f.local, locals(cffDict(d)))
		}
		sel := cff[int(top[1237][0]):]
		f.dictOf = func(g int) int {
			if sel[0] == 0 {
				return int(sel[1+g])
			}
			d := 0 // format 3: ranges
			for i := range be16(sel, 1) {
				if be16(sel, 3+3*i) <= g {
					d = int(sel[5+3*i])
				}
			}
			return d
		}
	} else {
		f.local, f.dictOf = [][][]byte{locals(top)}, func(int) int { return 0 }
	}
	return f
}

// cffIndex reads a list of byte strings at p, and where it ends.
func cffIndex(b []byte, p int) (out [][]byte, end int) {
	n := be16(b, p)
	if n == 0 {
		return nil, p + 2
	}
	size := int(b[p+2])
	offset := func(i int) (v int) {
		for _, x := range b[p+3+i*size:][:size] {
			v = v<<8 | int(x)
		}
		return
	}
	data := p + 2 + (n+1)*size
	for i := range n {
		out = append(out, b[data+offset(i):data+offset(i+1)])
	}
	return out, data + offset(n)
}

// cffDict reads a dictionary: operands by operator (1200 + the second byte for two-byte ones).
func cffDict(b []byte) map[int][]float64 {
	d := map[int][]float64{}
	var args []float64
	for p := 0; p < len(b); {
		v := int(b[p])
		p++
		switch {
		case v == 12:
			d[1200+int(b[p])], args = args, nil
			p++
		case v <= 21:
			d[v], args = args, nil
		case v == 28:
			args = append(args, float64(int16(be16(b, p))))
			p += 2
		case v == 29:
			args = append(args, float64(int32(be32(b, p))))
			p += 4
		case v == 30: // a decimal number: none of those is needed
			for b[p]&15 != 15 && b[p]>>4 != 15 {
				p++
			}
			p++
			args = append(args, 0)
		case v <= 246:
			args = append(args, float64(v-139))
		default:
			args = append(args, cffSmall(v, int(b[p])))
			p++
		}
	}
	return d
}

func cffSmall(v, w int) float64 {
	if v <= 250 {
		return float64((v-247)*256 + w + 108)
	}
	return float64(-(v-251)*256 - w - 108)
}

func (f *font) glyph(r rune) int {
	g, ok := f.lookup(r)
	if !ok {
		failf("the game's font has no %q", r)
	}
	return g
}

// cmap12 rewrites a character table of format 4 (16-bit characters) as one of format 12, a group per character. The
// segments are in order and don't overlap; in a damaged font each character still counts once, or a few KB could ask
// for gigabytes.
func cmap12(s []byte) []byte {
	n := be16(s, 6) // segments, twice: the size of each of the four lists
	var groups []byte
	next := 0 // the first character no segment had yet
	for i := 0; i < n; i += 2 {
		end, start, delta := be16(s, 14+i), be16(s, 16+n+i), be16(s, 16+2*n+i)
		at := 16 + 3*n + i
		for r := max(start, next); r <= end && r < 0xffff; r++ {
			g := r
			if off := be16(s, at); off != 0 {
				if g = be16(s, at+off+2*(r-start)); g == 0 {
					continue
				}
			}
			if g = (g + delta) & 0xffff; g != 0 {
				for _, v := range []int{r, r, g} {
					groups = binary.BigEndian.AppendUint32(groups, uint32(v))
				}
			}
		}
		next = max(next, end+1)
	}
	return append(binary.BigEndian.AppendUint32(make([]byte, 12), uint32(len(groups)/12)), groups...)
}

// lookup is a letter's glyph, if the font knows the letter.
func (f *font) lookup(r rune) (glyph int, ok bool) {
	i := sort.Search(be32(f.cmap, 12), func(i int) bool { return be32(f.cmap, 20+12*i) >= int(r) })
	if i == be32(f.cmap, 12) {
		return 0, false
	}
	if from := be32(f.cmap, 16+12*i); int(r) >= from {
		glyph = be32(f.cmap, 24+12*i) + int(r) - from
	}
	return glyph, glyph != 0
}

func (f *font) advance(glyph int) float64 { return float64(be16(f.hmtx, 4*min(glyph, f.metrics-1))) }

// outline is a glyph's contours in font units (y up), curves cut into lines.
func (f *font) outline(glyph int) (contours [][]point) {
	var (
		stack []float64
		hints int
		at    point
		first = true // the first operator may have the width before its arguments
	)
	local := f.local[f.dictOf(glyph)]
	move := func(dx, dy float64) {
		at = point{at.x + dx, at.y + dy}
		contours = append(contours, []point{at})
	}
	line := func(dx, dy float64) {
		at = point{at.x + dx, at.y + dy}
		contours[len(contours)-1] = append(contours[len(contours)-1], at)
	}
	curve := func(a, b, c, d, e, g float64) {
		p0 := at
		p1 := point{p0.x + a, p0.y + b}
		p2 := point{p1.x + c, p1.y + d}
		p3 := point{p2.x + e, p2.y + g}
		const n = 12
		for i := 1; i <= n; i++ {
			t := float64(i) / n
			u := 1 - t
			k0, k1, k2, k3 := u*u*u, 3*u*u*t, 3*u*t*t, t*t*t
			at = point{k0*p0.x + k1*p1.x + k2*p2.x + k3*p3.x, k0*p0.y + k1*p1.y + k2*p2.y + k3*p3.y}
			contours[len(contours)-1] = append(contours[len(contours)-1], at)
		}
		at = p3
	}
	// skipWidth drops the width in front of an operator's n arguments (even: any even number).
	skipWidth := func(n int, even bool) {
		if first && (even && len(stack)%2 == 1 || !even && len(stack) > n) {
			stack = stack[1:]
		}
		first = false
	}
	var run func(code []byte, depth int) bool // false when the glyph ends
	run = func(code []byte, depth int) bool {
		if depth > 10 {
			panic(fmt.Errorf("the font's subroutines are nested too deep"))
		}
		for p := 0; p < len(code); {
			v := int(code[p])
			p++
			switch {
			case v == 28:
				stack = append(stack, float64(int16(be16(code, p))))
				p += 2
				continue
			case v == 255:
				stack = append(stack, float64(int32(be32(code, p)))/65536)
				p += 4
				continue
			case v >= 247:
				stack = append(stack, cffSmall(v, int(code[p])))
				p++
				continue
			case v >= 32:
				stack = append(stack, float64(v-139))
				continue
			}
			switch v {
			case 10, 29: // callsubr, callgsubr
				subs := local
				if v == 29 {
					subs = f.global
				}
				bias := 107
				if len(subs) >= 33900 {
					bias = 32768
				} else if len(subs) >= 1240 {
					bias = 1131
				}
				n := int(stack[len(stack)-1]) + bias
				stack = stack[:len(stack)-1]
				if !run(subs[n], depth+1) {
					return false
				}
				continue
			case 11: // return
				return true
			case 14: // endchar
				return false
			case 1, 3, 18, 23: // stems
				skipWidth(0, true)
				hints += len(stack) / 2
			case 19, 20: // hintmask, cntrmask, after an implied vstem
				skipWidth(0, true)
				hints += len(stack) / 2
				p += (hints + 7) / 8
			case 21: // rmoveto
				skipWidth(2, false)
				move(stack[0], stack[1])
			case 22: // hmoveto
				skipWidth(1, false)
				move(stack[0], 0)
			case 4: // vmoveto
				skipWidth(1, false)
				move(0, stack[0])
			case 5: // rlineto
				for s := stack; len(s) >= 2; s = s[2:] {
					line(s[0], s[1])
				}
			case 6, 7: // hlineto, vlineto
				for i, d := range stack {
					if (v == 6) == (i%2 == 0) {
						line(d, 0)
					} else {
						line(0, d)
					}
				}
			case 8, 24: // rrcurveto, rcurveline
				s := stack
				for ; len(s) >= 6; s = s[6:] {
					curve(s[0], s[1], s[2], s[3], s[4], s[5])
				}
				if v == 24 {
					line(s[0], s[1])
				}
			case 25: // rlinecurve
				s := stack
				for ; len(s) > 6; s = s[2:] {
					line(s[0], s[1])
				}
				curve(s[0], s[1], s[2], s[3], s[4], s[5])
			case 26, 27: // vvcurveto, hhcurveto
				s, side := stack, 0.0
				if len(s)%4 == 1 {
					side, s = s[0], s[1:]
				}
				for ; len(s) >= 4; s = s[4:] {
					if v == 26 {
						curve(side, s[0], s[1], s[2], 0, s[3])
					} else {
						curve(s[0], side, s[1], s[2], s[3], 0)
					}
					side = 0
				}
			case 30, 31: // vhcurveto, hvcurveto
				horizontal := v == 31
				for s := stack; len(s) >= 4; s = s[4:] {
					last := 0.0
					if len(s) == 5 {
						last = s[4]
					}
					if horizontal {
						curve(s[0], 0, s[1], s[2], last, s[3])
					} else {
						curve(0, s[0], s[1], s[2], s[3], last)
					}
					horizontal = !horizontal
				}
			case 12:
				s := stack
				switch code[p] {
				case 34: // hflex
					curve(s[0], 0, s[1], s[2], s[3], 0)
					curve(s[4], 0, s[5], -s[2], s[6], 0)
				case 35: // flex
					curve(s[0], s[1], s[2], s[3], s[4], s[5])
					curve(s[6], s[7], s[8], s[9], s[10], s[11])
				case 36: // hflex1
					curve(s[0], s[1], s[2], s[3], s[4], 0)
					curve(s[5], 0, s[6], s[7], s[8], -(s[1] + s[3] + s[7]))
				case 37: // flex1
					dx, dy := s[0]+s[2]+s[4]+s[6]+s[8], s[1]+s[3]+s[5]+s[7]+s[9]
					curve(s[0], s[1], s[2], s[3], s[4], s[5])
					if math.Abs(dx) > math.Abs(dy) {
						curve(s[6], s[7], s[8], s[9], s[10], -dy)
					} else {
						curve(s[6], s[7], s[8], s[9], -dx, s[10])
					}
				default:
					panic(fmt.Errorf("font operator 12 %d isn't supported", code[p]))
				}
				p++
			default:
				panic(fmt.Errorf("font operator %d isn't supported", v))
			}
			stack = stack[:0]
		}
		return true
	}
	run(f.glyphs[glyph], 0)
	return contours
}
