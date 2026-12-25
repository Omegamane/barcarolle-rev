package prepare

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"barcarolle-rev/internal/translation"
)

// Translated bundles are the game's own with other texts, under their own names and new hashes: the server and the
// manifest prefer them, so without the translation's folder the game is as it was. They are made of the game's
// files: never publish them.

// The story's text boxes (adventure/common), in pixels and in the font they use. The message box and the synopsis
// don't wrap by themselves, so every line break is set here; the others cut off what doesn't fit.
const (
	storyFont = "FOT-UDKakugo_SmallPr6-DB"

	messageWidth, messageLines           = 694, 3 // the box has 730, but the log wraps at 664 with size 22, not 23
	synopsisWidth, synopsisLines         = 504, 5 // of 520, to stay inside the frame
	synopsisSize                         = 24
	speakerWidth, speakerSize            = 311, 22
	choiceWidth, choiceSize              = 562, 28
	widthMargin                  float64 = 0.98 // the game draws whole pixels per letter
)

// Source reads the texts of the game's bundles, the rebuilt ones included.
type Source struct{ r *rebuilder }

// OpenSource takes the bundle list, the rebuilt bundles' folder and the bundle cache.
func OpenSource(deps, rebuilt, cache string, log io.Writer) (*Source, error) {
	r := &rebuilder{cache: cache, log: &syncWriter{w: log}, dirs: map[string]string{}}
	if err := readJSON(deps, &r.deps); err != nil {
		return nil, err
	}
	extra := map[string]Bundle{}
	if err := readJSON(filepath.Join(rebuilt, "bundles.json"), &extra); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for n, b := range extra {
		r.deps[n], r.dirs[n] = b, rebuilt
	}
	return &Source{r}, nil
}

func scriptBundle(id int) string {
	return fmt.Sprintf("adventure/eventdata/eventdata%07d.evsc.assetbundle", id)
}

func synopsisBundle(id int) string {
	return fmt.Sprintf("adventure/adv_str_data/adv_str_%07d.strd.assetbundle", id)
}

func (c *clone) textAsset() []byte {
	switch x := c.t(c.first("TextAsset"))["m_Script"].(type) {
	case string:
		return []byte(x)
	case []byte:
		return x
	}
	failf("%s: a TextAsset without text", c.src)
	return nil
}

// StoryText is one text of an adventure: its synopsis, a message or an answer of a choice.
type StoryText struct {
	Key, Speaker, Text string
	Pictured           bool // after the script's first still or movie
}

// Story lists an adventure's texts.
func (s *Source) Story(id int) (out []StoryText, err error) {
	err = attempt(func() {
		syn, err := readStringTable(s.r.open(synopsisBundle(id)).textAsset())
		check(err)
		out = append(out, StoryText{Key: "synopsis", Text: syn})
		_, err = rewriteScript(s.r.open(scriptBundle(id)).textAsset(), func(t *scriptText) {
			if t.op == opBranchDisp {
				out = append(out, StoryText{fmt.Sprintf("%d.1", t.at), "", t.a, t.pictured},
					StoryText{fmt.Sprintf("%d.2", t.at), "", t.b, t.pictured})
				return
			}
			out = append(out, StoryText{strconv.Itoa(t.at), t.a, t.b, t.pictured})
		})
		check(err)
	})
	return
}

// UIText is a fixed text of a screen: a UIText component of GameObject Object.
type UIText struct {
	ID           int64
	Object, Text string
}

// UI lists a bundle's fixed texts.
func (s *Source) UI(bundle string) (out []UIText, err error) {
	err = attempt(func() {
		c := s.r.open(bundle)
		for _, o := range c.order {
			if classNames[o.Type.ClassID] != "MonoBehaviour" {
				continue
			}
			t := c.t(o.PathID)
			if text, ok := t["m_Text"].(string); ok && text != "" {
				name, _ := c.t(target(t["m_GameObject"]))["m_Name"].(string)
				out = append(out, UIText{o.PathID, name, text})
			}
		}
	})
	return
}

// width is a line's width in pixels at a font size.
func (f *font) width(s string, size int) float64 {
	w := 0.0
	for _, r := range s {
		w += f.advance(f.glyph(r))
	}
	return w * float64(size) / f.em
}

// wrap breaks a text between words so that no line is wider than width; its own line breaks stay.
func (f *font) wrap(text string, size int, width float64) []string {
	var out []string
	for _, par := range strings.Split(text, "\n") {
		line := ""
		for _, w := range words(par) {
			if line != "" && f.width(strings.TrimRight(line+w, " "), size) > width {
				out = append(out, strings.TrimRight(line, " "))
				line = ""
			}
			line += w
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	return out
}

// words cuts a text after each space and dash.
func words(s string) (out []string) {
	start := 0
	rs := []rune(s)
	for i, r := range rs {
		if i+1 == len(rs) || rs[i+1] == ' ' || rs[i+1] == '—' {
			continue
		}
		if r == ' ' || r == '—' && !closing(rs[i+1]) {
			out = append(out, string(rs[start:i+1]))
			start = i + 1
		}
	}
	return append(out, string(rs[start:]))
}

func closing(r rune) bool { return strings.ContainsRune(`"'”’.,!?…)`, r) }

// TranslateOptions says where Translate finds and puts things.
type TranslateOptions struct {
	Deps, Rebuilt, Cache string // the bundle list, the rebuilt bundles' folder, the bundle cache
	Out                  string // gets the bundles, bundles.json, master.json and the manifest DmmAndroid
	Texts                *translation.Texts
	Log                  io.Writer
}

// Translate makes everything the server needs to serve a translation, in one folder. It returns what is wrong with
// the texts: too long for their box, or written for another original (those stay as they were).
func Translate(o TranslateOptions) (problems []string, err error) {
	s, err := OpenSource(o.Deps, o.Rebuilt, o.Cache, o.Log)
	if err != nil {
		return nil, err
	}
	s.r.out = o.Out
	t := &translator{Source: s, texts: o.Texts}
	if err := attempt(func() { t.font = s.r.gameFont(storyFont) }); err != nil {
		return nil, err
	}
	var jobs []func() Bundle
	for _, id := range slices.Sorted(maps.Keys(o.Texts.Story)) {
		jobs = append(jobs, func() Bundle { return t.script(id) })
		if _, ok := o.Texts.Story[id]["synopsis"]; ok {
			jobs = append(jobs, func() Bundle { return t.synopsis(id) })
		}
	}
	for _, name := range slices.Sorted(maps.Keys(o.Texts.UI)) {
		jobs = append(jobs, func() Bundle { return t.screen(name) })
	}
	built, errs := make([]Bundle, len(jobs)), make([]error, len(jobs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			errs[i] = attempt(func() { built[i] = job() })
		}()
	}
	wg.Wait()
	index := map[string]Bundle{}
	for i, b := range built {
		if errs[i] != nil {
			return nil, errs[i]
		}
		index[*b.Name] = b
	}
	list := filepath.Join(o.Out, "bundles.json")
	old := map[string]Bundle{}
	if err := readJSON(list, &old); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("%s: %w", list, err)
	}
	if err := writeJSON(list, index); err != nil {
		return nil, err
	}
	for n, b := range old {
		if index[n].Hash != b.Hash {
			s.r.removeOld(n, b.Hash)
		}
	}
	m, err := json.Marshal(o.Texts.Master)
	if err != nil {
		return nil, err
	}
	if err := replaceFile(filepath.Join(o.Out, "master.json"), m); err != nil {
		return nil, err
	}
	slices.Sort(t.problems)
	return t.problems, manifestOf(o.Deps, []string{filepath.Join(o.Rebuilt, "bundles.json"), list}, o.Cache,
		filepath.Join(o.Out, "DmmAndroid"), o.Log)
}

type translator struct {
	*Source
	texts    *translation.Texts
	font     *font
	mu       sync.Mutex
	problems []string
}

func (t *translator) problem(format string, a ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.problems = append(t.problems, fmt.Sprintf(format, a...))
}

// line is the translation of a script's text, or "" when there is none for this original.
func (t *translator) line(id int, key, original string) string {
	l, ok := t.texts.Story[id][key]
	if !ok {
		return ""
	}
	if l.Hash != translation.Hash(original) {
		t.problem("story %d %s: written for another original, left out", id, key)
		return ""
	}
	return l.Text
}

// fit wraps a text for its box and reports one that doesn't fit.
func (t *translator) fit(what, text string, size, width, lines int) string {
	out := t.font.wrap(text, size, float64(width)*widthMargin)
	if len(out) > lines {
		t.problem("%s: %d lines, the box has %d: %q", what, len(out), lines, text)
	}
	for _, l := range out {
		if w := t.font.width(l, size); w > float64(width) {
			t.problem("%s: a line is %.0f pixels wide, the box has %d: %q", what, w, width, l)
		}
	}
	return strings.Join(out, "\n")
}

func (t *translator) script(id int) Bundle {
	c := t.r.open(scriptBundle(id))
	used := map[string]bool{"synopsis": true}
	b, err := rewriteScript(c.textAsset(), func(x *scriptText) {
		at := strconv.Itoa(x.at)
		if x.op == opBranchDisp {
			for i, p := range []*string{&x.a, &x.b} {
				key := fmt.Sprintf("%s.%d", at, i+1)
				used[key] = true
				if s := t.line(id, key, *p); s != "" {
					*p = t.fit(fmt.Sprintf("story %d %s", id, key), s, choiceSize, choiceWidth, 1)
				}
			}
			return
		}
		used[at] = true
		if x.a != "" {
			if s, ok := t.texts.Speakers[translation.Hash(x.a)]; ok {
				x.a = t.fit("speaker "+translation.Hash(x.a), s, speakerSize, speakerWidth, 1)
			}
		}
		if s := t.line(id, at, x.b); s != "" {
			if strings.Contains(s, "$") {
				t.problem("story %d %s: $ is a control character of the game", id, at)
			}
			x.b = strings.ReplaceAll(t.fit(fmt.Sprintf("story %d %s", id, at), s, x.size, messageWidth, messageLines), "\n", "$n")
		}
	})
	check(err)
	for key := range t.texts.Story[id] {
		if !used[key] {
			t.problem("story %d %s: no such text", id, key)
		}
	}
	c.edit(c.first("TextAsset"))["m_Script"] = string(b)
	return c.savePatched()
}

func (t *translator) synopsis(id int) Bundle {
	c := t.r.open(synopsisBundle(id))
	old, err := readStringTable(c.textAsset())
	check(err)
	if s := t.line(id, "synopsis", old); s != "" {
		s = t.fit(fmt.Sprintf("story %d synopsis", id), s, synopsisSize, synopsisWidth, synopsisLines)
		c.edit(c.first("TextAsset"))["m_Script"] = string(stringTable(s))
	}
	return c.savePatched()
}

func (t *translator) screen(name string) Bundle {
	c := t.r.open(name)
	for _, id := range slices.Sorted(maps.Keys(t.texts.UI[name])) {
		l := t.texts.UI[name][id]
		if c.obj[id] == nil {
			t.problem("%s %d: no such text", name, id)
			continue
		}
		if s, _ := c.t(id)["m_Text"].(string); translation.Hash(s) != l.Hash {
			t.problem("%s %d: written for another original, left out", name, id)
			continue
		}
		c.edit(id)["m_Text"] = l.Text
	}
	return c.savePatched()
}
