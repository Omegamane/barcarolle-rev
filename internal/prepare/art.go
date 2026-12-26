package prepare

import (
	"math"
	"slices"
	"strings"

	"barcarolle-rev/internal/unity"
)

// The rebuilt bundles with art of their own: the menu's "back to title" icon, the tutorial battles' masks and
// a boss's cut-in. Everything is drawn from the player's own files; nothing of the game is in this program.

const over = 4 // shapes are drawn at 4x and averaged down

// shape is a drawing area at 4x.
type shape struct {
	w, h int // in pixels of the picture
	on   []bool
}

func newShape(w, h int) *shape { return &shape{w, h, make([]bool, w*h*over*over)} }

// add marks the points of the box x0,y0-x1,y1 for which in is true.
func (s *shape) add(x0, y0, x1, y1 float64, in func(x, y float64) bool) *shape {
	w := s.w * over
	for y := max(0, int(y0*over)); y < min(s.h*over, int(y1*over)+1); y++ {
		for x := max(0, int(x0*over)); x < min(w, int(x1*over)+1); x++ {
			if in((float64(x)+0.5)/over, (float64(y)+0.5)/over) {
				s.on[y*w+x] = true
			}
		}
	}
	return s
}

func (s *shape) roundedRect(x0, y0, x1, y1, r float64) *shape {
	return s.add(x0, y0, x1, y1, func(x, y float64) bool {
		dx, dy := max(x0+r-x, x-(x1-r), 0), max(y0+r-y, y-(y1-r), 0)
		return x >= x0 && x <= x1 && y >= y0 && y <= y1 && dx*dx+dy*dy <= r*r || r == 0 && dx+dy == 0
	})
}

func (s *shape) circle(cx, cy, r float64) *shape {
	return s.add(cx-r, cy-r, cx+r, cy+r, func(x, y float64) bool { return math.Hypot(x-cx, y-cy) <= r })
}

// polygon fills contours by the nonzero rule.
func (s *shape) polygon(contours ...[]point) *shape {
	type crossing struct {
		x   float64
		dir int
	}
	w := s.w * over
	rows := make(map[int][]crossing)
	for _, c := range contours {
		for i, a := range c {
			b := c[(i+1)%len(c)]
			dir := 1
			if a.y > b.y {
				a, b, dir = b, a, -1
			}
			for y := max(0, int(math.Ceil(a.y*over-0.5))); y < s.h*over && (float64(y)+0.5)/over < b.y; y++ {
				t := ((float64(y)+0.5)/over - a.y) / (b.y - a.y)
				rows[y] = append(rows[y], crossing{(a.x + t*(b.x-a.x)) * over, dir})
			}
		}
	}
	for y, xs := range rows {
		slices.SortFunc(xs, func(a, b crossing) int {
			if a.x < b.x {
				return -1
			}
			return 1
		})
		n := 0
		for i := 0; i+1 < len(xs); i++ {
			if n += xs[i].dir; n == 0 {
				continue
			}
			for x := max(0, int(math.Ceil(xs[i].x-0.5))); x < w && float64(x)+0.5 < xs[i+1].x; x++ {
				s.on[y*w+x] = true
			}
		}
	}
	return s
}

// line is a thick line with square ends.
func (s *shape) line(a, b point, width float64) *shape {
	d := math.Hypot(b.x-a.x, b.y-a.y)
	nx, ny := -(b.y-a.y)/d*width/2, (b.x-a.x)/d*width/2
	return s.polygon([]point{{a.x + nx, a.y + ny}, {b.x + nx, b.y + ny}, {b.x - nx, b.y - ny}, {a.x - nx, a.y - ny}})
}

// grown is the shape made fatter by r on every side.
func (s *shape) grown(r float64) *shape {
	out, w, h, n := newShape(s.w, s.h), s.w*over, s.h*over, int(r*over)
	for y := range h {
		for x := range w {
			i := y*w + x
			if !s.on[i] {
				continue
			}
			if x > 0 && x < w-1 && y > 0 && y < h-1 && s.on[i-1] && s.on[i+1] && s.on[i-w] && s.on[i+w] {
				out.on[i] = true // inside: its edge covers the rest
				continue
			}
			for dy := -n; dy <= n; dy++ {
				for dx := -n; dx <= n; dx++ {
					if dx*dx+dy*dy <= n*n && x+dx >= 0 && x+dx < w && y+dy >= 0 && y+dy < h {
						out.on[(y+dy)*w+x+dx] = true
					}
				}
			}
		}
	}
	return out
}

// coverage is how much of each pixel the shape covers, 0-1.
func (s *shape) coverage() []float64 {
	out := make([]float64, s.w*s.h)
	for i, on := range s.on {
		if on {
			out[i/(s.w*over)/over*s.w+i%(s.w*over)/over] += 1.0 / (over * over)
		}
	}
	return out
}

// picture is RGBA, 0-255, rows from the top.
type picture struct {
	w, h int
	pix  []byte
}

type rgba8 [4]float64

// draw puts a colour over the picture where cover is 1, and mixes it in where it is between 0 and 1. Colour
// and alpha replace the picture's; they don't add to them.
func (p *picture) draw(cover []float64, c rgba8) {
	for i, k := range cover {
		if k == 0 {
			continue
		}
		px := p.pix[i*4 : i*4+4]
		old := float64(px[3])
		a := old*(1-k) + c[3]*k
		for j := range 3 {
			if a > 0 {
				px[j] = clamp8(int(math.Round((float64(px[j])*old*(1-k) + c[j]*c[3]*k) / a)))
			}
		}
		px[3] = clamp8(int(math.Round(a)))
	}
}

// flipped is the pixels as Unity stores them: rows from the bottom.
func (p *picture) flipped() []byte {
	out := make([]byte, 0, len(p.pix))
	for y := p.h - 1; y >= 0; y-- {
		out = append(out, p.pix[y*p.w*4:(y+1)*p.w*4]...)
	}
	return out
}

// pixels reads a texture's data, from the texture itself or the bundle's .resS file.
func (c *clone) pixels(tex int64) []byte {
	t := c.t(tex)
	if b := t["image data"].([]byte); len(b) > 0 {
		return b
	}
	s := sub(t, "m_StreamData")
	for _, n := range c.bundle.Nodes {
		if n != c.node {
			b, err := c.bundle.Read(n)
			check(err)
			off, size := num(s["offset"]), num(s["size"])
			return b[off : off+size : off+size]
		}
	}
	failf("%s: texture %d has no pixels", c.src, tex)
	return nil
}

// inline is the fields of a texture that holds its own RGBA pixels.
func inline(name string, pix []byte) M {
	return M{"m_Name": name, "m_TextureFormat": formatRGBA32, "m_MipCount": 1, "m_CompleteImageSize": len(pix), "image data": pix,
		"m_StreamData": M{"offset": 0, "size": 0, "path": ""}}
}

const formatRGB24, formatRGBA32, formatETC2RGBA8 = 3, 4, 47

// ---------------------------------------------------------------------------- menu icon

// titleIcon is the header menu's "back to title" icon: the help button (its blue icon band on the left) with
// the "?" painted out, and a door with an arrow leaving it in the game's style (white, dark blue outline).
func titleIcon(p *picture) {
	at := func(x, y int) []byte { return p.pix[(y*p.w+x)*4:][:4] }
	blue := func(c []byte) bool { return c[2] > 180 && c[0] < 120 && c[1] < 200 }
	const x0, y0, x1, y1 = 16, 9, 47, 47
	for y := y0; y < y1; y++ {
		var band []int
		for x := x0 - 6; x < x1+6; x++ {
			if blue(at(x, y)) {
				band = append(band, x)
			}
		}
		for x := x0; x < x1; x++ {
			if blue(at(x, y)) {
				continue
			}
			left, right := -1, -1
			for _, b := range band {
				if b < x {
					left = b
				} else if b > x && right < 0 {
					right = b
				}
			}
			switch {
			case left < 0 && right < 0:
				failf("the help icon isn't as expected")
			case right < 0:
				copy(at(x, y), at(left, y))
			case left < 0:
				copy(at(x, y), at(right, y))
			default:
				for k := range 4 {
					at(x, y)[k] = byte((int(at(left, y)[k]) + int(at(right, y)[k])) / 2)
				}
			}
		}
	}
	glyph := newShape(p.w, p.h).
		add(25, 13, 41.25, 43.25, func(x, y float64) bool { // door frame
			in := func(d float64) bool { return x >= 25+d && x <= 41.25-d && y >= 13+d && y <= 43.25-d }
			return in(0) && !in(3)
		}).
		polygon([]point{{36, 15}, {36, 41}, {30, 44}, {30, 18}}). // open leaf
		line(point{14, 28}, point{27, 28}, 4).                    // arrow
		polygon([]point{{10, 28}, {18, 21}, {18, 35}}).coverage()
	outline := make([]float64, len(glyph)) // one pixel around it
	for y := range p.h {
		for x := range p.w {
			for dy := max(0, y-1); dy <= min(p.h-1, y+1); dy++ {
				for dx := max(0, x-1); dx <= min(p.w-1, x+1); dx++ {
					outline[y*p.w+x] = max(outline[y*p.w+x], glyph[dy*p.w+dx])
				}
			}
		}
	}
	p.draw(outline, rgba8{37, 97, 174, 255})
	p.draw(glyph, rgba8{255, 255, 255, 255})
}

// menuIcons adds two header menu icons to ui/common, for the entries the patched client adds
// (internal/apkpatch). The client has no text for new icon names, so the patch builds their paths from names
// the menu already loads, on the other base path (ui/common/header instead of ui/common/header/menu):
// menu_m_help is the cached menu_m_code (transfer code, never used in v1.23.0), menu_m_profile the new icon.
func menuIcons(c *clone) Bundle {
	entry := func(name string) (tex, sprite int64) {
		for _, e := range list(c.t(c.first("AssetBundle")), "m_Container") {
			if p := e.(unity.Pair); p.First == prefabRoot+"ui/common/header/menu/"+name {
				switch id := target(p.Second.(M)["asset"]); c.kind(id) {
				case "Texture2D":
					tex = id
				case "Sprite":
					sprite = id
				}
			}
		}
		if tex == 0 || sprite == 0 {
			failf("ui/common has no %s", name)
		}
		return
	}
	codeTex, codeSprite := entry("menu_m_code.png")
	helpTex, helpSprite := entry("menu_m_help.png")
	t := c.t(helpTex)
	p := &picture{w: int(num(t["m_Width"])), h: int(num(t["m_Height"])), pix: c.pixels(helpTex)}
	if num(t["m_TextureFormat"]) != formatRGBA32 || p.w != 234 || p.h != 56 || len(p.pix) != 234*56*4 {
		failf("menu_m_help isn't a 234x56 RGBA picture")
	}
	p.pix = p.flipped()
	titleIcon(p)
	const name = "menu_m_title"
	tex := c.copyOf(helpTex, inline(name, p.flipped()))
	sprite := c.copyOf(helpSprite, M{"m_Name": name})
	sub(c.t(sprite), "m_RD")["texture"] = pp(tex)
	return c.savePatched(asset{"ui/common/header/menu_m_help.png", []int64{codeTex, codeSprite}},
		asset{"ui/common/header/menu_m_profile.png", []int64{tex, sprite}})
}

// ---------------------------------------------------------------------------- tutorial masks

// A mask is one 1136x640 sprite over the whole screen. Taps pass only where its alpha is 0 (the client reads
// the pixels, so the texture must be readable). Mask 0 blocks every tap and shows nothing (alpha 1); masks 1
// and 2 dim the screen and leave a hole over the button the battle waits for. Positions are BattleUIMainView's
// (ui/battle/common), from the top left: unit cards from (86,444), 138x174; burst buttons at (1013,341),
// (954,430) and (1015,515), 140x140. A missing mask is asked for again forever, so all three must exist.
const maskW, maskH = 1136, 640

var gold = rgba8{255, 204, 107, 255}

func tutorialMask(n int) func(*clone) Bundle {
	return func(c *clone) Bundle {
		p := &picture{w: maskW, h: maskH, pix: make([]byte, maskW*maskH*4)}
		dim := byte(1)
		if n > 0 {
			dim = 150
		}
		for i := 3; i < len(p.pix); i += 4 {
			p.pix[i] = dim
		}
		hole, ring := newShape(maskW, maskH), newShape(maskW, maskH)
		switch n {
		case 1:
			hole.roundedRect(80, 438, 230, 624, 12)
			ring.roundedRect(75, 433, 235, 629, 16)
			p.cutHole(hole, ring)
			c.r.caption(p, []string{"天音のカードをタップして", "スキルを発動しよう！"}, 60, 250, 470, 360)
			p.arrow(point{160, 362}, point{160, 430})
		case 2:
			for _, b := range []point{{1083, 411}, {1024, 500}, {1085, 585}} {
				hole.circle(b.x, b.y, 62)
				ring.circle(b.x, b.y, 67)
			}
			p.cutHole(hole, ring)
			c.r.caption(p, []string{"右下のボタンをタップして", "バーストを発動しよう！"}, 500, 360, 900, 470)
			p.arrow(point{902, 440}, point{950, 470})
		}
		tex, sprite := c.first("Texture2D"), c.first("Sprite")
		t := c.edit(tex)
		if num(t["m_Width"]) != maskW || num(t["m_Height"]) != maskH {
			failf("%s isn't %dx%d", c.src, maskW, maskH)
		}
		name := "tutorial_mask_0" + string(rune('0'+n))
		for k, v := range with(inline(name, p.flipped()), "m_IsReadable", 1) {
			t[k] = v
		}
		c.edit(sprite)["m_Name"] = name
		return c.save("ui/tutorial/"+name+".assetbundle", asset{"ui/tutorial/" + name + ".png", []int64{tex, sprite}})
	}
}

func (p *picture) cutHole(hole, ring *shape) {
	p.draw(ring.coverage(), gold)
	p.draw(hole.coverage(), rgba8{})
}

// caption is a dark blue panel with a gold edge and lines of white text in the game's own font.
func (r *rebuilder) caption(p *picture, lines []string, x0, y0, x1, y1 float64) {
	p.draw(newShape(p.w, p.h).roundedRect(x0, y0, x1, y1, 14).coverage(), gold)
	p.draw(newShape(p.w, p.h).roundedRect(x0+3, y0+3, x1-3, y1-3, 11).coverage(), rgba8{18, 34, 70, 235})
	f := r.gameFont("FOT-UDKakugo_SmallPr6-B")
	const px, lineH = 26.0, 36.0
	k := px / f.em
	text := newShape(p.w, p.h)
	for i, l := range lines {
		width := 0.0
		for _, ch := range l {
			width += f.advance(f.glyph(ch)) * k
		}
		x := (x0+x1)/2 - width/2
		base := (y0+y1)/2 + (float64(i)-float64(len(lines)-1)/2)*lineH + (f.ascent+f.descent)/2*k
		for _, ch := range l {
			g := f.glyph(ch)
			outline := f.outline(g)
			for _, c := range outline {
				for j := range c {
					c[j] = point{x + c[j].x*k, base - c[j].y*k}
				}
			}
			text.polygon(outline...)
			x += f.advance(g) * k
		}
	}
	p.draw(text.grown(2).coverage(), rgba8{10, 20, 45, 255})
	p.draw(text.coverage(), rgba8{255, 255, 255, 255})
}

func (p *picture) arrow(tail, tip point) {
	d := math.Hypot(tip.x-tail.x, tip.y-tail.y)
	dx, dy := (tip.x-tail.x)/d, (tip.y-tail.y)/d
	const head, side = 26, 18
	neck := point{tip.x - head*dx, tip.y - head*dy}
	p.draw(newShape(p.w, p.h).line(tail, neck, 10).polygon([]point{tip, {neck.x + side*dy, neck.y - side*dx},
		{neck.x - side*dy, neck.y + side*dx}}).coverage(), gold)
}

// gameFont is a font from the player's own global.assetbundle.
func (r *rebuilder) gameFont(name string) *font { return openFont(r.gameFontData(name)) }

func (r *rebuilder) gameFontData(name string) []byte {
	c := r.open("global.assetbundle")
	for _, o := range c.order {
		if classNames[o.Type.ClassID] == "Font" {
			if t := c.t(o.PathID); t["m_Name"] == name {
				return t["m_FontData"].([]byte)
			}
		}
	}
	failf("global has no font %s", name)
	return nil
}

// ---------------------------------------------------------------------------- boss cut-in

// bossCutin is battle/cutin/boss/5001, Ar-Dra T's cut-in at the start of the second training battle:
// Ar-Dra XF's (5002, the same model) with its magenta and red parts turned to Ar-Dra T's green (hue 108 of 255
// in its battle sprite). The outline around it stays as it is.
func bossCutin(c *clone) Bundle {
	type picks struct{ tex, sprite int64 }
	entries := map[string]*picks{}
	var paths []string
	for _, e := range list(c.t(c.first("AssetBundle")), "m_Container") {
		p := e.(unity.Pair)
		path := p.First.(string)[len(prefabRoot):]
		if entries[path] == nil {
			entries[path] = &picks{}
			paths = append(paths, path)
		}
		switch id := target(p.Second.(M)["asset"]); c.kind(id) {
		case "Texture2D":
			entries[path].tex = id
		case "Sprite":
			entries[path].sprite = id
		}
	}
	var out []asset
	for _, path := range paths {
		e := entries[path]
		t := c.t(e.tex)
		pix := slices.Clone(c.pixels(e.tex))
		switch f := num(t["m_TextureFormat"]); f {
		case formatRGBA32:
		case formatETC2RGBA8:
			pix = decodeETC2(pix, int(num(t["m_Width"])), int(num(t["m_Height"])))
		default:
			failf("%s: texture format %d", path, f)
		}
		name := renamed(t["m_Name"].(string))
		if name == "ful_bos_5001" {
			for i := 0; i < len(pix); i += 4 {
				turnGreen(pix[i : i+3])
			}
		}
		for k, v := range inline(name, pix) {
			c.edit(e.tex)[k] = v
		}
		c.edit(e.sprite)["m_Name"] = name
		out = append(out, asset{renamed(path), []int64{e.tex, e.sprite}})
	}
	return c.save("battle/cutin/boss/5001.assetbundle", out...)
}

func renamed(s string) string { return strings.ReplaceAll(s, "5002", "5001") }

// turnGreen gives strongly red and magenta colours a green hue and a little less saturation. Integers 0-255
// all the way, rounded like the Python tool's image library.
func turnGreen(c []byte) {
	r, g, b := float32(c[0]), float32(c[1]), float32(c[2])
	hi, lo := max(r, g, b), min(r, g, b)
	if hi == lo {
		return // grey
	}
	var h float32
	switch d := hi - lo; hi {
	case r:
		h = (hi-b)/d - (hi-g)/d
	case g:
		h = 2 + (hi-r)/d - (hi-b)/d
	default:
		h = 4 + (hi-g)/d - (hi-r)/d
	}
	hue := int(math.Mod(float64(h)/6+1, 1) * 255)
	sat := int((hi - lo) / hi * 255)
	mix := 0 // how much to change
	if hue >= 190 || hue <= 12 {
		mix = max(0, min(255, (sat-40)*255/60))
	}
	blend := func(a, b int) int { // a, or b where mix is 255
		v := a*(255-mix) + b*mix + 128
		return (v>>8 + v) >> 8
	}
	hue, sat = blend(hue, 108), blend(sat, sat*4/5)

	fs, fh := float32(sat)/255, float32(hue)*6/255
	f := fh - float32(math.Floor(float64(fh)))
	round := func(v float32) byte { return clamp8(int(math.Round(float64(v)))) }
	v, p, q, t := byte(hi), round(hi*(1-fs)), round(hi*(1-fs*f)), round(hi*(1-fs*(1-f)))
	copy(c, [][]byte{{v, t, p}, {q, v, p}, {p, v, t}, {p, q, v}, {t, p, v}, {v, p, q}}[int(fh)%6])
}
