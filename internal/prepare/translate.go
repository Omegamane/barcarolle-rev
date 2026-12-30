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
	titleWidth, titleSize                = 280, 23 // a chapter's name in the story list
	widthMargin                  float64 = 0.98    // the game draws whole pixels per letter
)

// Source reads the texts of the game's bundles, the rebuilt ones included.
type Source struct {
	r        *rebuilder
	fontOnce sync.Once
	font     *font
	fontData []byte
	fontErr  error

	uiFontOnce sync.Once
	uiFonts    map[int64]*font // the fonts of global.assetbundle, by object id
	uiFontErr  error
}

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
	return &Source{r: r}, nil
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
	Size               int  // a message's font size, else 0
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
				out = append(out, StoryText{fmt.Sprintf("%d.1", t.at), "", t.a, 0, t.pictured},
					StoryText{fmt.Sprintf("%d.2", t.at), "", t.b, 0, t.pictured})
				return
			}
			out = append(out, StoryText{strconv.Itoa(t.at), t.a, t.b, t.size, t.pictured})
		})
		check(err)
	})
	return
}

// UIText is a fixed text of a screen: a UIText component of GameObject Object.
type UIText struct {
	ID           int64
	Object, Text string
	Box          UIBox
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
				out = append(out, UIText{o.PathID, name, text, c.uiBox(t)})
			}
		}
	})
	return
}

// Stories lists the adventures there are scripts of.
func (s *Source) Stories() (ids []int) {
	for n := range s.r.deps {
		var id int
		if _, err := fmt.Sscanf(n, "adventure/eventdata/eventdata%d.evsc.assetbundle", &id); err == nil && n == scriptBundle(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// Screens lists the bundles that can hold a screen's fixed texts.
func (s *Source) Screens() (names []string) {
	for n := range s.r.deps {
		if strings.HasPrefix(n, "ui/") || strings.HasPrefix(n, "battle/") || n == "adventure/common.assetbundle" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

// Box is a text box of the story, whose size is known.
type Box string

const (
	BoxMessage  Box = "message"
	BoxSynopsis Box = "synopsis"
	BoxSpeaker  Box = "speaker"
	BoxChoice   Box = "choice"
	BoxTitle    Box = "title"
)

// limits are a box's font size, width and number of lines. A message brings its own size.
func (b Box) limits(messageSize int) (size, width, lines int) {
	switch b {
	case BoxMessage:
		return messageSize, messageWidth, messageLines
	case BoxSynopsis:
		return synopsisSize, synopsisWidth, synopsisLines
	case BoxSpeaker:
		return speakerSize, speakerWidth, 1
	case BoxChoice:
		return choiceSize, choiceWidth, 1
	case BoxTitle:
		return titleSize, titleWidth, 1
	}
	return 0, 0, 0
}

// loadFont opens the story's font, once.
func (s *Source) loadFont() error {
	s.fontOnce.Do(func() {
		s.fontErr = attempt(func() {
			s.fontData = s.r.gameFontData(storyFont)
			s.font = openFont(s.fontData)
		})
	})
	return s.fontErr
}

// StoryFont is the file of the font the story uses, from the player's own game files.
func (s *Source) StoryFont() ([]byte, error) {
	err := s.loadFont()
	return s.fontData, err
}

// Fitted is a text as its box shows it.
type Fitted struct {
	Lines    []string `json:"lines"`
	Size     int      `json:"size"`
	Width    int      `json:"width"`
	Max      int      `json:"max"` // lines the box has
	Problems []string `json:"problems"`
}

// Fit wraps a text for its box and says what is wrong with it. messageSize is a message's font size.
func (s *Source) Fit(box Box, text string, messageSize int) (Fitted, error) {
	if err := s.loadFont(); err != nil {
		return Fitted{}, err
	}
	size, width, lines := box.limits(messageSize)
	if width == 0 {
		return Fitted{}, fmt.Errorf("no box %q", box)
	}
	f := Fitted{Lines: s.font.wrap(text, size, float64(width)*widthMargin), Size: size, Width: width, Max: lines, Problems: []string{}}
	if len(f.Lines) > lines {
		f.Problems = append(f.Problems, fmt.Sprintf("%d lines, the box has %d", len(f.Lines), lines))
	}
	for _, l := range f.Lines {
		if w := s.font.width(l, size); w > float64(width) {
			f.Problems = append(f.Problems, fmt.Sprintf("a line is %.0f pixels wide, the box has %d", w, width))
		}
	}
	if box == BoxMessage && strings.Contains(text, "$") {
		f.Problems = append(f.Problems, "$ is a control character of the game")
	}
	if m := s.font.missing(text); m != "" {
		f.Problems = append(f.Problems, "the game's font has no "+m)
	}
	return f, nil
}

// missing are the letters of a text that the font lacks.
func (f *font) missing(text string) string {
	var out []string
	for _, r := range text {
		if _, ok := f.lookup(r); !ok && r != '\n' {
			if q := strconv.Quote(string(r)); !slices.Contains(out, q) {
				out = append(out, q)
			}
		}
	}
	return strings.Join(out, " ")
}

// width is a line's width in pixels at a font size. A letter the font lacks counts as a square one.
func (f *font) width(s string, size int) float64 {
	w := 0.0
	for _, r := range s {
		if g, ok := f.lookup(r); ok {
			w += f.advance(g)
		} else {
			w += f.em
		}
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
	if err := s.loadFont(); err != nil {
		return nil, err
	}
	var jobs []func() Bundle
	for _, id := range slices.Sorted(maps.Keys(o.Texts.Story)) {
		jobs = append(jobs, func() Bundle { return t.script(id) })
		if _, ok := o.Texts.Story[id]["synopsis"]; ok {
			jobs = append(jobs, func() Bundle { return t.synopsis(id) })
		}
	}
	screens := maps.Clone(o.Texts.UI)
	if len(o.Texts.Master) > 0 {
		for _, name := range append(slices.Collect(maps.Keys(wrapBoxes)), glowScreen) {
			if _, ok := screens[name]; !ok && s.r.has(name) {
				if screens == nil {
					screens = map[string]map[int64]translation.Line{}
				}
				screens[name] = nil
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(screens)) {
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

// fit wraps a text for its box and reports what is wrong with it.
func (t *translator) fit(what string, box Box, text string, messageSize int) string {
	f, err := t.Fit(box, text, messageSize)
	check(err)
	for _, p := range f.Problems {
		t.problem("%s: %s: %q", what, p, text)
	}
	return strings.Join(f.Lines, "\n")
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
					*p = t.fit(fmt.Sprintf("story %d %s", id, key), BoxChoice, s, 0)
				}
			}
			return
		}
		used[at] = true
		if x.a != "" {
			if s, ok := t.texts.Speakers[translation.Hash(x.a)]; ok {
				x.a = t.fit("speaker "+translation.Hash(x.a), BoxSpeaker, s, 0)
			}
		}
		if s := t.line(id, at, x.b); s != "" {
			x.b = strings.ReplaceAll(t.fit(fmt.Sprintf("story %d %s", id, at), BoxMessage, s, x.size), "\n", "$n")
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
		s = t.fit(fmt.Sprintf("story %d synopsis", id), BoxSynopsis, s, 0)
		c.edit(c.first("TextAsset"))["m_Script"] = string(stringTable(s))
	}
	return c.savePatched()
}

// wrapBoxes are the boxes, by screen, that show a text from a table without breaking its lines: the client breaks them
// itself, after so many characters. It leaves a text without Japanese letters alone (apkpatch, wordWrap), so a
// translation needs boxes that do it.
var wrapBoxes = map[string][]string{
	"ui/battle/common.assetbundle":           {"SkillInfoText"},
	"ui/common.assetbundle":                  {"SkillDescriptionText"},
	"ui/item/popup.assetbundle":              {"ItemGetHowToText"},
	"ui/mypage/top.assetbundle":              {"MissionNameText"},
	"ui/partyedit/party_change.assetbundle":  {"SkillDescriptionText"},
	"ui/quest/boss/challenge.assetbundle":    {"ChallengeInfoText"},
	"ui/unit/detail.assetbundle":             {"SkillInfoText"},
	"ui/unit/popup/skill_detail.assetbundle": {"SkillInfoText"},
}

// wrapLines switches line breaking on in a screen's wrapBoxes.
func (c *clone) wrapLines(names []string) {
	if len(names) == 0 {
		return
	}
	for _, o := range slices.Clone(c.order) {
		if classNames[o.Type.ClassID] != "MonoBehaviour" {
			continue
		}
		t := c.t(o.PathID)
		if _, ok := t["m_Text"].(string); !ok {
			continue
		}
		if name, _ := c.t(target(t["m_GameObject"]))["m_Name"].(string); slices.Contains(names, name) {
			sub(c.edit(o.PathID), "m_FontData")["m_HorizontalOverflow"] = 0
		}
	}
}

// glowScreen has three descriptions (Area1InfoText to Area3InfoText) with a glow that draws every letter 9 x 19 times.
// Unity draws nothing at all when a text needs more than 65,000 vertices, which here is one of over 63 letters: enough
// for Japanese (45), not for a translation. Without the second of the glow's two layers, both faint, it is 109.
const glowScreen = "ui/cooking/gathering_area_select.assetbundle"

func (c *clone) thinGlow() {
	for _, o := range slices.Clone(c.order) {
		if classNames[o.Type.ClassID] != "MonoBehaviour" {
			continue
		}
		t := c.t(o.PathID)
		layers, _ := t["settingsTable"].([]any)
		if len(layers) < 2 {
			continue
		}
		name, _ := c.t(target(t["m_GameObject"]))["m_Name"].(string)
		if strings.HasPrefix(name, "Area") && strings.HasSuffix(name, "InfoText") {
			c.edit(o.PathID)["settingsTable"] = layers[:1]
		}
	}
}

// screen puts the texts of a screen in. The game doesn't break or shrink most of them, so one that is too wide gets
// smaller letters.
func (t *translator) screen(name string) Bundle {
	check(t.loadUIFonts())
	c := t.r.open(name)
	c.wrapLines(wrapBoxes[name])
	if name == glowScreen {
		c.thinGlow()
	}
	for _, id := range slices.Sorted(maps.Keys(t.texts.UI[name])) {
		l := t.texts.UI[name][id]
		if c.obj[id] == nil {
			t.problem("%s %d: no such text", name, id)
			continue
		}
		s, _ := c.t(id)["m_Text"].(string)
		if translation.Hash(s) != l.Hash {
			t.problem("%s %d: written for another original, left out", name, id)
			continue
		}
		x := c.edit(id)
		box := c.uiBox(x)
		f := t.uiFont(x)
		size, problem := f.fitUI(box, s, l.Text)
		if problem != "" {
			t.problem("%s %d: %s: %q", name, id, problem, l.Text)
		}
		if m := f.missing(l.Text); m != "" {
			t.problem("%s %d: the game's font has no %s", name, id, m)
		}
		if x["m_Text"] = l.Text; size < box.Size && !box.Best {
			sub(x, "m_FontData")["m_FontSize"] = size
		}
	}
	return c.savePatched()
}
