package prepare

import (
	"encoding/binary"
	"strings"
	"testing"
)

// plainFont has every letter from the space up, each half as wide as it is high.
func plainFont() *font {
	cmap := make([]byte, 28)
	for i, v := range []uint32{1, ' ', 0xffff, 1} { // one group: from, to, first glyph
		binary.BigEndian.PutUint32(cmap[12+4*i:], v)
	}
	return &font{cmap: cmap, hmtx: []byte{500 >> 8, 500 & 0xff, 0, 0}, metrics: 1, em: 1000}
}

func TestFitUI(t *testing.T) {
	f := plainFont()
	for _, c := range []struct {
		name           string
		box            UIBox
		original, text string
		size           int
		fits           bool
	}{
		{"fits as it is", UIBox{Width: 100, Height: 20, Size: 20}, "あいう", "ten letter", 20, true},
		{"smaller letters", UIBox{Width: 100, Height: 20, Size: 20}, "あいう", "twelve chars", 16, true},
		{"too long even so", UIBox{Width: 100, Height: 20, Size: 20}, "あいう", strings.Repeat("x", 20), 14, false},
		{"as wide as an original that leaves the box", UIBox{Width: 50, Height: 20, Size: 20}, strings.Repeat("あ", 10), "ten letter", 20, true},
		{"too many lines", UIBox{Width: 200, Height: 20, Size: 20}, "あ", "a\nb\nc", 14, false},
		{"the original's lines", UIBox{Width: 200, Height: 20, Size: 20}, "あ\nい", "a\nb", 20, true},
		{"broken between words", UIBox{Width: 100, Height: 60, Size: 20, Wrap: true}, "あ", "aaaaaa bbbbbb cccccc", 20, true},
		{"a layout grows a little", UIBox{Height: 20, Size: 20}, strings.Repeat("あ", 10), strings.Repeat("x", 11), 20, true},
		{"colors take no room", UIBox{Width: 100, Height: 20, Size: 20}, "あ", "<color=#FF8000>ten letter</color>", 20, true},
	} {
		size, problem := f.fitUI(c.box, c.original, c.text)
		if size != c.size || (problem == "") != c.fits {
			t.Errorf("%s: size %d, problem %q", c.name, size, problem)
		}
	}
}

// A character table of format 4 with two segments: A to C by a difference, X and Z by a list, Y missing.
func TestCmap12(t *testing.T) {
	var b []byte
	for _, v := range []int{4, 0, 0, 6, 0, 0, 0, 'C', 'Z', 0xffff, 0, 'A', 'X', 0xffff, 0x10000 - 'A' + 5, 0, 1, 0, 4, 0, 20, 0, 22} {
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	f := &font{cmap: cmap12(b)}
	for r, want := range map[rune]int{'A': 5, 'C': 7, 'X': 20, 'Y': 0, 'Z': 22, 'D': 0, ' ': 0, 0xffff: 0, 'あ': 0} {
		if g, ok := f.lookup(r); g != want || ok != (want != 0) {
			t.Errorf("%q: glyph %d, %v; want %d", r, g, ok, want)
		}
	}
}
