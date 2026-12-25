package prepare

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// The unit core cards (ui/card/unit_core): a unit's portrait in a gem, in a basket whose colour shows the
// rarity. 27 of the 113 were never cached, all with the gold basket (five stars). For three of them the same
// picture was cached larger (ui/unit/core_full). The others are made like the originals from the unit's
// portrait (ui/card/user_icon): how basket, gem and portrait mix at each pixel is worked out from the gold
// cards the player has.

const cardSize = 200

// portraitAt is where a unit's portrait lies in its core card: scale and top left corner.
type portraitAt struct {
	unit        int
	scale, x, y float64
}

// coreSamples are the cached gold cards with a portrait, and where it lies in them (each was placed by hand;
// found by comparing the two pictures).
var coreSamples = []portraitAt{
	{2, 0.720, 28.0, 0.0}, {3, 0.738, 19.2, 5.2}, {5, 0.716, 29.4, 5.8}, {6, 0.774, 18.2, -2.4}, {8, 0.748, 19.2, 4.2}, {10, 0.790, 17.0, -3.4},
	{11, 0.796, 16.8, -3.2}, {12, 0.740, 28.4, -0.4}, {13, 0.784, 23.6, -5.4}, {14, 0.804, 16.2, -3.8}, {16, 0.756, 24.8, -0.2}, {17, 0.714, 28.6, 4.2},
	{18, 0.736, 20.4, 4.8}, {19, 0.710, 33.0, 5.0}, {20, 0.766, 28.0, 2.4}, {51, 0.770, 22.0, -2.6}, {55, 0.782, 21.4, -6.2}, {57, 0.750, 18.0, 5.0},
	{58, 0.794, 20.6, -3.4}, {59, 0.804, 19.2, -3.8}, {62, 0.800, 16.0, -1.0}, {63, 0.744, 23.2, -0.4}, {64, 0.786, 16.4, -3.2}, {65, 0.786, 16.8, -2.2},
	{66, 0.746, 24.4, 2.0}, {69, 0.764, 23.6, 6.0}, {70, 0.790, 17.0, -0.4}, {71, 0.750, 30.4, 0.0}, {73, 0.754, 24.0, 1.6}, {75, 0.776, 21.4, 0.4},
	{76, 0.742, 22.8, 6.8}, {79, 0.754, 22.6, 5.6}, {82, 0.760, 20.4, 0.0}, {83, 0.764, 25.0, 7.2}, {84, 0.750, 18.6, -1.0}, {85, 0.770, 18.0, -1.4},
	{86, 0.762, 26.4, 0.8}, {87, 0.760, 18.4, 4.0}, {88, 0.724, 29.6, 5.6}, {91, 0.726, 27.4, 2.8}, {93, 0.780, 18.0, -3.6}, {94, 0.778, 21.2, -2.8},
	{95, 0.756, 19.4, 1.8}, {96, 0.746, 21.4, 6.4}, {97, 0.770, 20.0, 4.0}, {100, 0.780, 19.0, 6.6}, {103, 0.784, 24.0, 4.6}, {104, 0.830, 20.6, -7.4},
	{105, 0.750, 33.4, 4.4}, {107, 0.784, 19.2, 2.0}, {108, 0.780, 19.4, 2.8}, {109, 0.766, 17.4, 0.4}, {113, 0.734, 18.2, 6.6},
}

// minCoreSamples is how few of coreSamples still give clean pictures.
const minCoreSamples = 25

const goldCard = 113 // the card the new ones are copied from

// missingCores are the cards to make. The portraits go to the middle of where they lie in the originals.
var missingCores = func() (l []newCore) {
	for _, u := range []int{1, 4, 7, 9, 15, 52, 53, 54, 56, 60, 61, 68, 72, 74, 77, 78, 81, 89, 92, 99, 101, 106, 111} {
		l = append(l, newCore{portraitAt{u, 0.764, 20.6, 0.8}, portraitName(u), false})
	}
	l = append(l, newCore{portraitAt{110, 0.95, 12, -14}, "ui/partyedit/party_chara/pty_unt_0110.assetbundle", false}) // no portrait cached
	for _, u := range []int{67, 90, 102} {
		l = append(l, newCore{portraitAt{u, 0.89, -25.5, -25.5}, fmt.Sprintf("ui/unit/core_full/cor_uni_ful_%04d.assetbundle", u), true})
	}
	return
}()

type newCore struct {
	portraitAt
	source string
	whole  bool // the source is the whole core, not a portrait
}

func coreName(unit int) string {
	return fmt.Sprintf("ui/card/unit_core/cor_uni_cad_%04d.assetbundle", unit)
}
func isCore(name string) bool { return strings.HasPrefix(name, "ui/card/unit_core/") }
func portraitName(unit int) string {
	return fmt.Sprintf("ui/card/user_icon/prf_unt_%04d.assetbundle", unit)
}

// samples are the coreSamples the player's files hold.
func (r *rebuilder) samples() (l []portraitAt) {
	for _, s := range coreSamples {
		if r.has(coreName(s.unit)) && r.has(portraitName(s.unit)) {
			l = append(l, s)
		}
	}
	return
}

func (r *rebuilder) has(name string) bool { _, ok := r.deps[name]; return ok }

// coreRecipes has the missing cards that can be made from the player's files. An original is never replaced.
func (r *rebuilder) coreRecipes() map[string]recipe {
	m := map[string]recipe{}
	if !r.has(coreName(goldCard)) || len(r.samples()) < minCoreSamples {
		return m
	}
	for _, n := range missingCores {
		if name := coreName(n.unit); !r.has(name) && r.has(n.source) {
			m[name] = recipe{coreName(goldCard), func(c *clone) Bundle { return coreCard(c, n) }}
		}
	}
	return m
}

func coreCard(c *clone, n newCore) Bundle {
	mix, art := c.r.cores(), c.r.readArt(n.source).placed(n.portraitAt)
	p := &picture{w: cardSize, h: cardSize, pix: make([]byte, cardSize*cardSize*4)}
	for i := range art {
		px := p.pix[i*4 : i*4+4]
		px[3] = 255
		for k := range 3 {
			var v float32
			if n.whole {
				v = mix.overlaid(i, k, art[i])
			} else {
				v = mix.mixed(i, k, art[i])
			}
			px[k] = clamp8(int(math.Round(float64(v) * 255)))
		}
	}
	tex, sprite := c.first("Texture2D"), c.first("Sprite")
	if t := c.t(tex); num(t["m_Width"]) != cardSize || num(t["m_Height"]) != cardSize {
		failf("%s isn't %dx%d", c.src, cardSize, cardSize)
	}
	name := fmt.Sprintf("cor_uni_cad_%04d", n.unit)
	for k, v := range inline(name, p.flipped()) {
		c.edit(tex)[k] = v
	}
	c.edit(sprite)["m_Name"] = name
	return c.save(coreName(n.unit), asset{"ui/card/unit_core/" + name + ".png", []int64{tex, sprite}})
}

// ---------------------------------------------------------------------------- pictures

// tone is a pixel with its colour multiplied by its alpha, all 0-1.
type tone [4]float32

type artwork struct {
	w, h int
	pix  []tone // rows from the top
}

// readArt reads the first picture of a bundle.
func (r *rebuilder) readArt(name string) *artwork {
	c := r.open(name)
	id := c.first("Texture2D")
	t, raw := c.t(id), c.pixels(id)
	a := &artwork{w: int(num(t["m_Width"])), h: int(num(t["m_Height"]))}
	size := 4
	switch f := num(t["m_TextureFormat"]); f {
	case formatRGB24:
		size = 3
	case formatRGBA32:
	case formatETC2RGBA8:
		raw = decodeETC2(raw, a.w, a.h)
	default:
		failf("%s: texture format %d", name, f)
	}
	if len(raw) < a.w*a.h*size {
		failf("%s: %d bytes aren't a %dx%d picture", name, len(raw), a.w, a.h)
	}
	a.pix = make([]tone, a.w*a.h)
	for i := range a.pix {
		src := raw[((a.h-1-i/a.w)*a.w+i%a.w)*size:]
		alpha := float32(1)
		if size == 4 {
			alpha = float32(src[3]) / 255
		}
		a.pix[i] = tone{float32(src[0]) / 255 * alpha, float32(src[1]) / 255 * alpha, float32(src[2]) / 255 * alpha, alpha}
	}
	return a
}

// placed is the card's area of the picture laid at p: four points per pixel, clear outside the picture.
func (a *artwork) placed(p portraitAt) []tone {
	out := make([]tone, cardSize*cardSize)
	for i := range out {
		for _, d := range [4]point{{0.25, 0.25}, {0.75, 0.25}, {0.25, 0.75}, {0.75, 0.75}} {
			x := (float64(i%cardSize)+d.x-p.x)/p.scale - 0.5
			y := (float64(i/cardSize)+d.y-p.y)/p.scale - 0.5
			x0, y0 := math.Floor(x), math.Floor(y)
			for _, q := range [4]point{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				px, py := int(x0+q.x), int(y0+q.y)
				if px < 0 || py < 0 || px >= a.w || py >= a.h {
					continue
				}
				w := float32((1 - math.Abs(x-x0-q.x)) * (1 - math.Abs(y-y0-q.y)) / 4)
				for k, v := range a.pix[py*a.w+px] {
					out[i][k] += w * v
				}
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------- how the cards are mixed

// coreMix says how a gold card is made: at each pixel and colour the card is empty + veil*alpha + share*colour
// of the portrait there. empty is the card without a portrait.
type coreMix [cardSize * cardSize][3]struct{ empty, veil, share float32 }

// learnCores fits the mix to the cached cards. Damaged ones are left out.
func (r *rebuilder) learnCores() *coreMix {
	var cards []*artwork
	var arts [][]tone
	for _, s := range r.samples() {
		err := attempt(func() {
			card, art := r.readArt(coreName(s.unit)), r.readArt(portraitName(s.unit)).placed(s)
			if card.w != cardSize || card.h != cardSize {
				failf("it isn't %dx%d", cardSize, cardSize)
			}
			cards, arts = append(cards, card), append(arts, art)
		})
		if err != nil {
			fmt.Fprintf(r.log, "core card of unit %d not used: %v\n", s.unit, err)
		}
	}
	if len(cards) < minCoreSamples {
		failf("only %d core cards to learn from", len(cards))
	}
	var colour, alpha [3]float64 // of the portraits, in the opening
	for i := range arts {
		for y := 50; y < 130; y++ {
			for x := 50; x < 150; x++ {
				for k := range 3 {
					colour[k] += float64(arts[i][y*cardSize+x][k])
					alpha[k] += float64(arts[i][y*cardSize+x][3])
				}
			}
		}
	}
	mix, weight := new(coreMix), make([]float64, len(cards))
	for i := range mix {
		for k := range 3 {
			for j := range weight {
				weight[j] = 1
			}
			var fit [3]float64
			for round := range 4 { // cards that don't fit count less each time
				a, b := [3][3]float64{{1e-6}, {0, 0.3}, {0, 0, 0.3}}, [3]float64{}
				for j := range cards {
					v, want := [3]float64{1, float64(arts[j][i][3]), float64(arts[j][i][k])}, float64(cards[j].pix[i][k])
					if round > 0 {
						weight[j] = 1 / max(1, math.Abs(fit[0]+fit[1]*v[1]+fit[2]*v[2]-want)/0.03)
					}
					for m := range 3 {
						for n := range 3 {
							a[m][n] += weight[j] * v[m] * v[n]
						}
						b[m] += weight[j] * v[m] * want
					}
				}
				fit = solve3(a, b)
			}
			// The portraits never lie exactly right, which makes them look fainter in the fit than they are.
			if share := fit[2]; share > 0.15 {
				fit[2] = min(1, share*1.2)
				fit[1] += (share - fit[2]) * colour[k] / alpha[k]
			}
			mix[i][k].empty, mix[i][k].veil, mix[i][k].share = float32(fit[0]), float32(fit[1]), float32(fit[2])
		}
	}
	return mix
}

// mixed is colour k of pixel i in a card with this portrait. The gem's facets stop at the face.
func (m *coreMix) mixed(i, k int, art tone) float32 {
	dx, dy := (float64(i%cardSize)-97)/46, (float64(i/cardSize)-78)/44
	face := float32(max(0, min(1, (1-math.Hypot(dx, dy))/0.3))) * art[3]
	p := m[i][k]
	return (p.empty+p.veil*art[3]+p.share*art[k])*(1-face) + art[k]*face
}

// overlaid is colour k of pixel i in a card with this whole core, which the card's border cuts off.
func (m *coreMix) overlaid(i, k int, core tone) float32 {
	const border = 10
	if x, y := i%cardSize, i/cardSize; min(x, y) < border || max(x, y) >= cardSize-border {
		return m[i][k].empty
	}
	return m[i][k].empty*(1-core[3]) + core[k]
}

// solve3 solves a*x = b.
func solve3(a [3][3]float64, b [3]float64) (x [3]float64) {
	for i := range 3 {
		best := i
		for r := i; r < 3; r++ {
			if math.Abs(a[r][i]) > math.Abs(a[best][i]) {
				best = r
			}
		}
		a[i], a[best], b[i], b[best] = a[best], a[i], b[best], b[i]
		for r := i + 1; r < 3; r++ {
			f := a[r][i] / a[i][i]
			for c := i; c < 3; c++ {
				a[r][c] -= f * a[i][c]
			}
			b[r] -= f * b[i]
		}
	}
	for i := range slices.Backward(x[:]) {
		v := b[i]
		for c := i + 1; c < 3; c++ {
			v -= a[i][c] * x[c]
		}
		x[i] = v / a[i][i]
	}
	return
}
