package prepare

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"barcarolle-rev/internal/translation"
)

func TestRewriteScript(t *testing.T) {
	s := &script{}
	s.op(opReadMessage, "一姫", "元の$n文", 23, 0, 7)
	s.op(opStillRegister, 1, 2)
	s.op(opReadMessage, "", "地の文", 23, 0, 0)
	s.op(opBranchDisp, "はい", "いいえ")
	s.op(opEnd)
	src := s.bytes()

	var got []scriptText
	same, err := rewriteScript(src, func(x *scriptText) { got = append(got, *x) })
	if err != nil || !bytes.Equal(same, src) {
		t.Fatalf("unedited, the script changed (%v)", err)
	}
	want := []scriptText{{0, opReadMessage, "一姫", "元の$n文", 23, false}, {9, opReadMessage, "", "地の文", 23, true},
		{15, opBranchDisp, "はい", "いいえ", 0, true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("texts %+v", got)
	}
	out, err := rewriteScript(src, func(x *scriptText) { x.a, x.b = strings.ToUpper("a"+x.a), "a much longer text than before" })
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	if _, err := rewriteScript(out, func(x *scriptText) {
		if !strings.HasPrefix(x.a, "A") || x.b != "a much longer text than before" {
			t.Errorf("read back %+v", x)
		}
		n++
	}); err != nil || n != 3 {
		t.Fatalf("read back %d texts, %v", n, err)
	}
	for _, b := range [][]byte{nil, src[:20], src[:len(src)-30], append([]byte("EVSC3.00"), src[8:]...)} {
		if _, err := rewriteScript(b, func(*scriptText) {}); err == nil {
			t.Errorf("%d damaged bytes were accepted", len(b))
		}
	}
	if s, err := readStringTable(stringTable("a\nb")); err != nil || s != "a\nb" {
		t.Fatalf("string table: %q, %v", s, err)
	}
}

func TestWords(t *testing.T) {
	got := words(`Wait—what? "No —" he said...`)
	if want := []string{"Wait—", "what? ", `"No —" `, "he ", "said..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("words = %q", got)
	}
}

// With the game's files: every script comes back unchanged, and a translation ends up in its bundle.
func TestTranslateGameFiles(t *testing.T) {
	repo := filepath.Join("..", "..")
	deps, rebuilt, cache := filepath.Join(repo, "notes", "bundle_deps.json"), filepath.Join(repo, "build", "rebuilt"), filepath.Join(repo, "raw", "UnityCache", "Shared")
	for _, p := range []string{deps, cache} {
		if _, err := os.Stat(p); err != nil {
			t.Skip("no game files")
		}
	}
	s, err := OpenSource(deps, rebuilt, cache, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for name := range maps.Clone(s.r.deps) {
		if !strings.HasPrefix(name, "adventure/eventdata/") {
			continue
		}
		src := s.r.open(name).textAsset()
		out, err := rewriteScript(src, func(*scriptText) {})
		if err != nil || !bytes.Equal(out, src) {
			t.Errorf("%s: changed (%v)", name, err)
		}
		n++
	}
	if n < 500 {
		t.Errorf("only %d scripts", n)
	}

	const id = 1000101
	texts, err := s.Story(id)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.TrimSpace(strings.Repeat("some words ", 12))
	tr := &translation.Texts{Speakers: map[string]string{translation.Hash(texts[1].Speaker): "Kazuki"},
		Story: map[int]map[string]translation.Line{id: {
			texts[1].Key: {Hash: translation.Hash(texts[1].Text), Text: long},
			texts[2].Key: {Hash: translation.Hash("another original"), Text: "wrong"},
			"99999":      {Hash: translation.Hash(""), Text: "nowhere"}}}}
	out := t.TempDir()
	problems, err := Translate(TranslateOptions{Deps: deps, Rebuilt: rebuilt, Cache: cache, Out: out, Texts: tr, Log: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 2 {
		t.Errorf("problems: %q", problems)
	}
	s, err = OpenSource(deps, out, cache, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Story(id)
	if err != nil {
		t.Fatal(err)
	}
	if got[1].Speaker != "Kazuki" || strings.ReplaceAll(got[1].Text, "$n", " ") != long || !strings.Contains(got[1].Text, "$n") {
		t.Errorf("message 1 is %+v", got[1])
	}
	if got[2].Text != texts[2].Text {
		t.Errorf("message 2 is %+v", got[2])
	}

	// With texts in the tables, the boxes that show them break their lines, also in screens without a translated text.
	tr = &translation.Texts{Master: translation.Master{"Item": {"name": {"x": "y"}}}}
	out = t.TempDir()
	if problems, err := Translate(TranslateOptions{Deps: deps, Rebuilt: rebuilt, Cache: cache, Out: out, Texts: tr, Log: io.Discard}); err != nil || len(problems) != 0 {
		t.Fatal(problems, err)
	}
	if s, err = OpenSource(deps, out, cache, io.Discard); err != nil {
		t.Fatal(err)
	}
	glows, c := 0, s.r.open(glowScreen)
	for _, o := range c.order {
		if classNames[o.Type.ClassID] != "MonoBehaviour" {
			continue
		}
		x := c.t(o.PathID)
		layers, ok := x["settingsTable"].([]any)
		if name, _ := c.t(target(x["m_GameObject"]))["m_Name"].(string); ok && strings.HasSuffix(name, "InfoText") {
			if glows++; len(layers) != 1 {
				t.Errorf("%s: a glow of %d layers", name, len(layers))
			}
		}
	}
	if glows != 6 { // two for each of three texts
		t.Errorf("%d glows", glows)
	}
	for name, boxes := range wrapBoxes {
		ui, err := s.UI(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, box := range boxes {
			n := 0
			for _, x := range ui {
				if x.Object == box {
					if n++; !x.Box.Wrap {
						t.Errorf("%s: %s doesn't break lines", name, box)
					}
				}
			}
			if n == 0 {
				t.Errorf("%s: no %s", name, box)
			}
		}
	}
}
