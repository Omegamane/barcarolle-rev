package prepare

import (
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestSolve3(t *testing.T) {
	got := solve3([3][3]float64{{0, 2, 1}, {1, 1, 1}, {4, 0, -1}}, [3]float64{7, 6, 1}) // needs its rows swapped
	for i, want := range [3]float64{1, 2, 3} {
		if math.Abs(got[i]-want) > 1e-9 {
			t.Errorf("x%d = %v, want %v", i, got[i], want)
		}
	}
}

// A picture laid on the card keeps its colours, and nothing shows outside it.
func TestPlaced(t *testing.T) {
	a := &artwork{w: 20, h: 10, pix: make([]tone, 200)}
	for i := range a.pix {
		a.pix[i] = tone{0.5, 0.25, 0, 1}
	}
	p := a.placed(portraitAt{0, 2, 30, 60}) // covers 30-70, 60-80
	if got := p[70*cardSize+50]; got != a.pix[0] {
		t.Errorf("inside: %v", got)
	}
	for _, xy := range [][2]int{{28, 70}, {72, 70}, {50, 58}, {50, 82}} {
		if got := p[xy[1]*cardSize+xy[0]]; got != (tone{}) {
			t.Errorf("outside at %v: %v", xy, got)
		}
	}
}

func coreRebuilder(t *testing.T) *rebuilder {
	const deps, cache = "../../notes/bundle_deps.json", "../../raw/UnityCache/Shared"
	if _, err := os.Stat(cache); err != nil {
		t.Skip("the game's bundles aren't present")
	}
	r := &rebuilder{cache: cache, log: io.Discard}
	if err := readJSON(deps, &r.deps); err != nil {
		t.Fatal(err)
	}
	r.cores = sync.OnceValue(r.learnCores)
	return r
}

// Cards the player has, made again without learning from them, come close to the originals.
func TestCoreCardsLikeOriginals(t *testing.T) {
	all := coreRebuilder(t)
	units := []int{2, 14, 62, 76, 93, 104}
	without := *all
	without.deps = maps.Clone(all.deps)
	for _, u := range units {
		delete(without.deps, coreName(u))
	}
	mix := without.learnCores()
	for _, s := range coreSamples {
		if !slices.Contains(units, s.unit) {
			continue
		}
		art, want := all.readArt(portraitName(s.unit)).placed(s), all.readArt(coreName(s.unit))
		sum := 0.0
		for i := range art {
			for k := range 3 {
				sum += math.Abs(float64(min(1, max(0, mix.mixed(i, k, art[i])))-want.pix[i][k])) * 255
			}
		}
		if d := sum / float64(3*len(art)); d > 7.5 {
			t.Errorf("unit %d: %.1f of 255 away from the original on average", s.unit, d)
		}
	}
}

// Only missing cards are made, and too few originals to learn from make none.
func TestCoreRecipes(t *testing.T) {
	r := coreRebuilder(t)
	if n := len(r.coreRecipes()); n != len(missingCores) || n != 27 {
		t.Errorf("%d cards, want 27", n)
	}
	r.deps[coreName(67)] = r.deps[coreName(goldCard)]
	delete(r.deps, portraitName(1))
	m := r.coreRecipes()
	if _, ok := m[coreName(67)]; ok {
		t.Error("a card the player has is made again")
	}
	if _, ok := m[coreName(1)]; ok || len(m) != 25 {
		t.Errorf("%d cards without the portrait of unit 1", len(m))
	}
	for _, s := range coreSamples[minCoreSamples-1:] {
		delete(r.deps, portraitName(s.unit))
	}
	if n := len(r.coreRecipes()); n != 0 {
		t.Errorf("%d cards from too few originals", n)
	}
}

// Core cards that can't be read cost only themselves: the screens are still rebuilt.
func TestCoreCardsUnreadable(t *testing.T) {
	r, dir := coreRebuilder(t), t.TempDir()
	unreadable := func(names ...string) {
		for _, n := range names {
			b := r.deps[n]
			b.Hash = strings.Repeat("0", 32) // no such file
			r.deps[n] = b
		}
	}
	rebuild := func(want int, wantLog string) {
		t.Helper()
		deps, out, log := filepath.Join(dir, "deps.json"), filepath.Join(dir, "out"), &strings.Builder{}
		if err := writeJSON(deps, r.deps); err != nil {
			t.Fatal(err)
		}
		if err := Rebuild(deps, r.cache, out, log); err != nil {
			t.Fatal(err)
		}
		index := map[string]Bundle{}
		if err := readJSON(filepath.Join(out, "bundles.json"), &index); err != nil {
			t.Fatal(err)
		}
		if got := len(index) - len(recipes); got != want || !strings.Contains(log.String(), wantLog) {
			t.Errorf("%d core cards, want %d and %q in the log:\n%s", got, want, wantLog, log)
		}
	}
	unreadable(portraitName(1), coreName(2)) // one to make, one to learn from
	rebuild(26, "core card of unit 2 not used")
	unreadable(coreName(goldCard)) // the template
	rebuild(0, "left out "+coreName(4))
}
