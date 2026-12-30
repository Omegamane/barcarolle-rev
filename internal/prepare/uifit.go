package prepare

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
)

// UIBox is the place a screen has for a text, in pixels of the 1136x640 screen.
type UIBox struct {
	Width, Height int
	Size          int  // font size
	Wrap          bool // the game breaks long lines; else they run over the edge
	Best          bool // the game makes the letters smaller by itself
}

const (
	canvasWidth, canvasHeight = 1136, 640
	screenFont                = "NudMotoyaCedarStd-W4" // nearly every text of the screens
	smallestUI                = 0.7                    // a translation's letters may shrink to this part of the original's size
)

var richTag = regexp.MustCompile(`</?(?:color|size|b|i)(?:=[^>]*)?>`)

func float(v any) float64 {
	switch x := v.(type) {
	case float32:
		return float64(x)
	case float64:
		return x
	}
	return float64(num(v))
}

const maxNesting = 1000 // boxes inside each other; the game's screens have a few dozen

// rectSize is a RectTransform's size: its part of its father's plus its own.
func (c *clone) rectSize(rt int64) (w, h float64) {
	var chain []int64 // from the box outwards
	for ; rt != 0; rt = target(c.t(rt)["m_Father"]) {
		if len(chain) == maxNesting {
			failf("%s: a box inside itself", c.src) // a damaged file: following it would never end
		}
		chain = append(chain, rt)
	}
	w, h = canvasWidth, canvasHeight
	for _, id := range slices.Backward(chain) {
		if c.kind(id) != "RectTransform" {
			continue
		}
		t := c.t(id)
		d, lo, hi := sub(t, "m_SizeDelta"), sub(t, "m_AnchorMin"), sub(t, "m_AnchorMax")
		w = w*(float(hi["x"])-float(lo["x"])) + float(d["x"])
		h = h*(float(hi["y"])-float(lo["y"])) + float(d["y"])
	}
	return w, h
}

// uiBox is the box of a UIText component.
func (c *clone) uiBox(text M) UIBox {
	w, h := c.rectSize(c.transform(target(text["m_GameObject"])))
	f := sub(text, "m_FontData")
	return UIBox{Width: int(math.Round(w)), Height: int(math.Round(h)), Size: int(num(f["m_FontSize"])),
		Wrap: num(f["m_HorizontalOverflow"]) == 0, Best: num(f["m_BestFit"]) != 0}
}

// uiFont is the font of a screen's text. The few that bring their own one are measured with the font of the others.
func (s *Source) uiFont(text M) *font {
	if f := s.uiFonts[target(sub(text, "m_FontData")["m_Font"])]; f != nil {
		return f
	}
	return s.uiFonts[0]
}

// loadUIFonts opens the fonts the screens share, once.
func (s *Source) loadUIFonts() error {
	s.uiFontOnce.Do(func() {
		s.uiFontErr = attempt(func() {
			s.uiFonts = map[int64]*font{}
			c := s.r.open("global.assetbundle")
			for _, o := range c.order {
				if classNames[o.Type.ClassID] != "Font" {
					continue
				}
				t := c.t(o.PathID)
				b, _ := t["m_FontData"].([]byte)
				if len(b) < 4 || string(b[:4]) != "OTTO" {
					continue
				}
				f := openFont(b)
				if s.uiFonts[o.PathID] = f; t["m_Name"] == screenFont {
					s.uiFonts[0] = f
				}
			}
			if s.uiFonts[0] == nil {
				failf("global has no font %s", screenFont)
			}
		})
	})
	return s.uiFontErr
}

// extent is the width and the number of lines of a text at a font size, in a box that is wrap wide (0: never wraps).
func (f *font) extent(text string, size int, wrap float64) (width float64, lines int) {
	text = richTag.ReplaceAllString(text, "")
	ls := strings.Split(text, "\n")
	if wrap > 0 {
		ls = f.wrap(text, size, wrap*widthMargin)
	}
	for _, l := range ls {
		width = max(width, f.width(l, size))
	}
	return width, len(ls)
}

// fitUI finds the font size a translation needs to take no more room than its box, or than the original where that
// runs over the edge. problem is "" when it fits at a size that can still be read.
func (f *font) fitUI(b UIBox, original, text string) (size int, problem string) {
	wrap := 0.0
	if b.Wrap && b.Width > 0 {
		wrap = float64(b.Width)
	}
	ow, ol := f.extent(original, b.Size, 0)
	width, height := max(float64(b.Width), ow), max(b.Height, ol*b.Size)
	if wrap > 0 {
		width = wrap
		_, ol = f.extent(original, b.Size, wrap)
		height = max(b.Height, ol*b.Size)
	}
	if b.Width <= 0 { // its size comes from a layout, which grows with the text
		width *= 1.1
	}
	least := int(math.Ceil(float64(b.Size) * smallestUI))
	for size = b.Size; size >= least; size-- {
		if w, l := f.extent(text, size, wrap); w <= width && l*size <= height {
			return size, ""
		}
	}
	w, l := f.extent(text, least, wrap)
	return least, fmt.Sprintf("needs %.0f pixels and %d lines at size %d, the box has %.0fx%d", w, l, least, width, height)
}
