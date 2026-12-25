package prepare

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"barcarolle-rev/internal/unity"
)

// TestPyRandom compares with values from Python: random.Random("ui/present.assetbundle").
func TestPyRandom(t *testing.T) {
	r, got := newPyRandom("ui/present.assetbundle"), []int64{}
	for range 4 {
		got = append(got, r.int64())
	}
	if want := []int64{4857925944566684177, 3239426143840252321, -4827247455867557117, 3831124980314017407}; !slices.Equal(got, want) {
		t.Errorf("got %d, want %d", got, want)
	}
}

// TestETC2 decodes 256 random blocks, which cover every block mode; the sum is of UnityPy's decoder's output.
func TestETC2(t *testing.T) {
	r, raw := newPyRandom("etc2"), []byte{}
	for range 2 * 64 * 64 / 16 {
		raw = binary.LittleEndian.AppendUint64(raw, uint64(r.int64()))
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(decodeETC2(raw, 64, 64))); got != "771666d6f8911a2824b23cdf95c20ba54adcc73bcb8677dd2566357a01e31705" {
		t.Errorf("decoded pixels differ: %s", got)
	}
}

// TestShapes checks the drawing's coverage, and that a mask's hole lets taps through (alpha 0) and nothing else.
func TestShapes(t *testing.T) {
	sum := func(s *shape) (n float64) {
		for _, c := range s.coverage() {
			n += c
		}
		return
	}
	for _, c := range []struct {
		what      string
		s         *shape
		area, tol float64
	}{
		{"rectangle", newShape(40, 40).roundedRect(5, 5, 25, 15, 0), 200, 0.01},
		{"circle", newShape(40, 40).circle(20, 20, 10), 314.16, 2},
		{"triangle", newShape(40, 40).polygon([]point{{5, 5}, {25, 5}, {5, 25}}), 200, 6},
		{"ring", newShape(40, 40).polygon([]point{{5, 5}, {25, 5}, {25, 25}, {5, 25}}, []point{{10, 10}, {10, 20}, {20, 20}, {20, 10}}), 300, 0.01},
		{"line", newShape(40, 40).line(point{5, 10}, point{25, 10}, 4), 80, 0.01},
		{"grown", newShape(40, 40).roundedRect(10, 10, 20, 20, 0).grown(2), 100 + 80 + 12.57, 3},
	} {
		if got := sum(c.s); got < c.area-c.tol || got > c.area+c.tol {
			t.Errorf("%s: area %.2f, want %.2f", c.what, got, c.area)
		}
	}
	p := &picture{w: 40, h: 40, pix: slices.Repeat([]byte{0, 0, 0, 150}, 1600)}
	p.cutHole(newShape(40, 40).circle(20, 20, 8), newShape(40, 40).circle(20, 20, 11))
	if p.pix[(20*40+20)*4+3] != 0 || p.pix[3] != 150 || p.pix[(20*40+30)*4+3] != 255 {
		t.Error("the hole, the ring or the dim part has the wrong alpha")
	}
}

// rebuiltSums has the start of the SHA-256 of each rebuilt bundle's serialized file. 26 of them were the same
// as those of the Python tool this replaced (2026-12-23); ui/common, 5001 and masks 1 and 2 differ from it only in how the edges of
// their drawings are smoothed.
var rebuiltSums = map[string]string{
	"adventure/adv_str_data/adv_str_0000001.strd.assetbundle": "255e6fe5e9c39e3d",
	"adventure/adv_str_data/adv_str_0000002.strd.assetbundle": "88363a4fc458825a",
	"adventure/adv_str_data/adv_str_0000003.strd.assetbundle": "f693dbcc0a8915da",
	"adventure/adv_str_data/adv_str_0000004.strd.assetbundle": "779e5d556dd2973c",
	"adventure/adv_str_data/adv_str_0000005.strd.assetbundle": "b1f59b11333982ee",
	"adventure/adv_str_data/adv_str_0000006.strd.assetbundle": "f5be16e700930fb6",
	"adventure/eventdata/eventdata0000001.evsc.assetbundle":   "c601bf9b505f8f9b",
	"adventure/eventdata/eventdata0000002.evsc.assetbundle":   "b9ddf6db0a44cdb2",
	"adventure/eventdata/eventdata0000003.evsc.assetbundle":   "f936b232a557741a",
	"adventure/eventdata/eventdata0000004.evsc.assetbundle":   "ae9127da02e235f8",
	"adventure/eventdata/eventdata0000005.evsc.assetbundle":   "565eda80520da780",
	"adventure/eventdata/eventdata0000006.evsc.assetbundle":   "7349088e87a27114",
	"battle/cutin/boss/5001.assetbundle":                      "84e40f9d4d9382d9",
	"ui/card/unit_core/cor_uni_cad_0001.assetbundle":          "b786b01d538851eb",
	"ui/card/unit_core/cor_uni_cad_0004.assetbundle":          "585757bd591dd09d",
	"ui/card/unit_core/cor_uni_cad_0007.assetbundle":          "774bdf24835b965e",
	"ui/card/unit_core/cor_uni_cad_0009.assetbundle":          "1e59817902dbb4bc",
	"ui/card/unit_core/cor_uni_cad_0015.assetbundle":          "ce0a42ba5bdd2c61",
	"ui/card/unit_core/cor_uni_cad_0052.assetbundle":          "5ed847cdd1d9de14",
	"ui/card/unit_core/cor_uni_cad_0053.assetbundle":          "4dd3438696642bcd",
	"ui/card/unit_core/cor_uni_cad_0054.assetbundle":          "8a5799f6e9477e9c",
	"ui/card/unit_core/cor_uni_cad_0056.assetbundle":          "3ecf5de9112c6dc5",
	"ui/card/unit_core/cor_uni_cad_0060.assetbundle":          "49278994cb96ec32",
	"ui/card/unit_core/cor_uni_cad_0061.assetbundle":          "f88562e86ad16fff",
	"ui/card/unit_core/cor_uni_cad_0067.assetbundle":          "9f95a20a378f15f1",
	"ui/card/unit_core/cor_uni_cad_0068.assetbundle":          "f0d0411c3dd32b77",
	"ui/card/unit_core/cor_uni_cad_0072.assetbundle":          "ddb1f21bff4ffe34",
	"ui/card/unit_core/cor_uni_cad_0074.assetbundle":          "e5c7e91274811613",
	"ui/card/unit_core/cor_uni_cad_0077.assetbundle":          "42745c2ad45d5c67",
	"ui/card/unit_core/cor_uni_cad_0078.assetbundle":          "fe508a304ab73f6c",
	"ui/card/unit_core/cor_uni_cad_0081.assetbundle":          "3d1fff2bf7a0a802",
	"ui/card/unit_core/cor_uni_cad_0089.assetbundle":          "46aa1d27a3316a58",
	"ui/card/unit_core/cor_uni_cad_0090.assetbundle":          "3b9bad80e8da6749",
	"ui/card/unit_core/cor_uni_cad_0092.assetbundle":          "f0f3a2888c82ca71",
	"ui/card/unit_core/cor_uni_cad_0099.assetbundle":          "f5e30839a59aeaf4",
	"ui/card/unit_core/cor_uni_cad_0101.assetbundle":          "343139b02878881b",
	"ui/card/unit_core/cor_uni_cad_0102.assetbundle":          "e6ca7cf33a931979",
	"ui/card/unit_core/cor_uni_cad_0106.assetbundle":          "e574f6123d0d201c",
	"ui/card/unit_core/cor_uni_cad_0110.assetbundle":          "b3c6be2183d06bad",
	"ui/card/unit_core/cor_uni_cad_0111.assetbundle":          "4cabc5e620e73331",
	"ui/common.assetbundle":                                   "f4df25762093ae2f",
	"ui/help.assetbundle":                                     "1cb92f9d80236c4f",
	"ui/item/top.assetbundle":                                 "7fbabdca5cbc6aa8",
	"ui/partyedit/auto_edit.assetbundle":                      "e3b433051b1ab8fd",
	"ui/partyedit/name_edit.assetbundle":                      "4743e343d1b65f61",
	"ui/passing_code.assetbundle":                             "7a2a45581eaad11a",
	"ui/profile/comment_edit.assetbundle":                     "afcc383a8a9e7664",
	"ui/profile/user_name_edit.assetbundle":                   "0382a612650db862",
	"ui/profile/usertitle_select.assetbundle":                 "5e92a40ba57599d3",
	"ui/quest/event/ranking/popup/reward_list.assetbundle":    "14708b29e94cc917",
	"ui/shop/ex_shop.assetbundle":                             "9f3a8e061ae1a421",
	"ui/tanzo/popup/recipe_sale_confirm_popup.assetbundle":    "7d9561f592b53e71",
	"ui/tanzo/recipe_sale.assetbundle":                        "0773ba0b5f030b6c",
	"ui/title/transfer.assetbundle":                           "9e32cc50e7f77f51",
	"ui/tutorial/tutorial_mask_00.assetbundle":                "101f0250aba66326",
	"ui/tutorial/tutorial_mask_01.assetbundle":                "a465bdcea1f78a99",
	"ui/tutorial/tutorial_mask_02.assetbundle":                "7db50ebbc5cd30a5",
}

// TestRebuild makes every bundle from the real game files.
func TestRebuild(t *testing.T) {
	const deps, cache = "../../notes/bundle_deps.json", "../../raw/UnityCache/Shared"
	if _, err := os.Stat(cache); err != nil {
		t.Skip("the game's bundles aren't present")
	}
	out := t.TempDir()
	for range 2 { // a second run must give the same bundles and keep them
		if err := Rebuild(deps, cache, out, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	var index map[string]Bundle
	if err := readJSON(out+"/bundles.json", &index); err != nil {
		t.Fatal(err)
	}
	if want := len(recipes) + len(missingCores); len(index) != want {
		t.Errorf("%d bundles, want %d", len(index), want)
	}
	for name, b := range index {
		u, err := unity.OpenFile(dataPath(out, name, b.Hash))
		if err != nil {
			t.Error(err)
			continue
		}
		raw, err := u.Read(u.Nodes[0])
		if err != nil {
			t.Error(err)
			continue
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(raw))[:16]; got != rebuiltSums[name] {
			t.Errorf("%q: %q, // changed", name, got)
		}
	}
}

func TestRemoveOldStaysInside(t *testing.T) {
	dir := t.TempDir()
	r := &rebuilder{out: filepath.Join(dir, "out")}
	inside, outside := dataPath(r.out, "ui/a", strings.Repeat("0a", 16)), filepath.Join(dir, "other", "__data")
	for _, p := range []string{inside, outside} {
		if err := replaceFile(p, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	r.removeOld("ui/a", "../../../other")
	if _, err := os.Stat(outside); err != nil {
		t.Error("a bad hash deleted a file outside the folder")
	}
	r.removeOld("ui/a", strings.Repeat("0a", 16))
	if _, err := os.Stat(inside); err == nil {
		t.Error("the old version is still there")
	}
}
