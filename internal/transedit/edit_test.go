package transedit

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"barcarolle-rev/internal/prepare"
	"barcarolle-rev/internal/translation"
)

type fake struct{}

func (fake) Stories() []int { return []int{93, 201, 202, 1000101} }

func (fake) Story(id int) ([]prepare.StoryText, error) {
	return []prepare.StoryText{{Key: "synopsis", Text: "あらすじ"}, {Key: "10", Speaker: "天音", Text: "はい$nどうぞ", Size: 23},
		{Key: "20", Text: "語り", Size: 23}, {Key: "25"}, {Key: "30.1", Text: "いいえ"},
		{Key: "40", Speaker: "秘密", Text: "絵の後", Size: 23, Pictured: true}}, nil
}
func (fake) Screens() []string { return []string{"ui/a/b.assetbundle", "ui/none.assetbundle"} }
func (fake) UI(n string) ([]prepare.UIText, error) {
	if n != "ui/a/b.assetbundle" {
		return []prepare.UIText{{ID: 1, Object: "x", Text: "100"}}, nil
	}
	return []prepare.UIText{{ID: -7, Object: "Title", Text: "戻る"}}, nil
}
func (fake) Fit(b prepare.Box, s string, size int) (prepare.Fitted, error) {
	return prepare.Fitted{Lines: strings.Split(s, "\n"), Problems: []string{}}, nil
}
func (fake) StoryFont() ([]byte, error) { return []byte("font"), nil }

func rows(table string) ([]map[string]any, error) {
	return map[string][]map[string]any{
		"MainQuestEpisode": {{"openingAdventureId": 1000101, "mainQuestChapterId": 1, "name": "Story 1"}, {"openingAdventureId": 0}},
		"Unit":             {{"unitId": 2, "name": "周防 天音", "crownName": "水着", "words": "うん"}, {"unitId": 3, "name": "周防 天音", "crownName": "制服", "words": "ね"}},
		"Harem":            {{"unitId": 2, "adventureId": 201, "haremEpisodeId": 1}, {"unitId": 2, "adventureId": 202, "haremEpisodeId": 2}},
	}[table], nil
}

func start(t *testing.T) (http.Handler, *Editor, string) { return startWith(t, nil, nil) }

func startWith(t *testing.T, drafts *translation.Texts, build func(*translation.Texts) (string, error)) (http.Handler, *Editor, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "new")
	e, err := New(fake{}, rows, dir, drafts, build)
	if err != nil {
		t.Fatal(err)
	}
	e.ReadScreens()
	return e.Handler(), e, dir
}

func call(t *testing.T, h http.Handler, method, path, ctype string, body []byte, out any) int {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:8090"+path, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:50000"
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v: %s", path, err, w.Body)
		}
	}
	return w.Code
}

func save(t *testing.T, h http.Handler, id, key, original, text string) int {
	t.Helper()
	b, _ := json.Marshal(change{id, key, translation.Hash(original), text})
	return call(t, h, "POST", "/api/save", "application/json", b, nil)
}

type gotSection struct {
	Total, Done, Draft, Left int
	Texts                    []textInfo
}

func open(t *testing.T, h http.Handler, id string) (s gotSection) {
	t.Helper()
	if c := call(t, h, "GET", "/api/section?id="+id, "", nil, &s); c != 200 {
		t.Fatalf("section %s: %d", id, c)
	}
	return
}

func TestSections(t *testing.T) {
	h, _, _ := start(t)
	var l struct{ Sections []sectionInfo }
	call(t, h, "GET", "/api/sections", "", nil, &l)
	if s := open(t, h, "master/Unit"); s.Total != 5 {
		t.Errorf("Unit: %d texts, want 5 (the shared name once)", s.Total)
	}
}

func TestSave(t *testing.T) {
	h, _, dir := start(t)
	p := filepath.Join(dir, "story", "93.tsv")
	if c := save(t, h, "story/93", "20", "語り", " Line\tone \r\ntwo "); c != 200 {
		t.Fatal(c)
	}
	if c := save(t, h, "story/93", "synopsis", "あらすじ", "Synopsis"); c != 200 {
		t.Fatal(c)
	}
	want := "synopsis\t" + translation.Hash("あらすじ") + "\tSynopsis\n20\t" + translation.Hash("語り") + "\tLine one \\ntwo\n"
	if b, _ := os.ReadFile(p); string(b) != want {
		t.Errorf("got %q, want %q", b, want)
	}
	// What isn't the editor's stays: notes, lines of texts it leaves out. A line for another original goes once
	// there is a new one.
	own := "# a note\n10\t0000000000\told\n40\t" + translation.Hash("絵の後") + "\thidden\n"
	if err := os.WriteFile(p, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	save(t, h, "story/93", "10", "はい$nどうぞ", "Here")
	want = "# a note\n10\t" + translation.Hash("はい$nどうぞ") + "\tHere\n40\t" + translation.Hash("絵の後") + "\thidden\n"
	if b, _ := os.ReadFile(p); string(b) != want {
		t.Errorf("got %q, want %q", b, want)
	}
	save(t, h, "speakers", translation.Hash("天音"), "天音", "Amane")
	if s := open(t, h, "story/93"); s.Texts[1].WhoTr != "Amane" {
		t.Errorf("speaker %q", s.Texts[1].WhoTr)
	}
	save(t, h, "ui/ui/a/b", "-7", "戻る", "Back")
	save(t, h, "master/Unit", "words", "ね", "Right?")
	x, err := translation.Load(dir)
	if err != nil || x.Unhashed != 0 || x.UI["ui/a/b.assetbundle"][-7].Text != "Back" || x.Speakers[translation.Hash("天音")] != "Amane" ||
		x.Master["Unit"]["words"][translation.Hash("ね")] != "Right?" {
		t.Errorf("the build reads %+v, %v", x, err)
	}
	// Emptied, the file goes.
	save(t, h, "ui/ui/a/b", "-7", "戻る", "")
	if _, err := os.Stat(filepath.Join(dir, "ui", "ui+a+b.tsv")); !os.IsNotExist(err) {
		t.Errorf("the empty file is still there: %v", err)
	}
}

func TestShare(t *testing.T) {
	a, _, dirA := start(t)
	save(t, a, "story/93", "20", "語り", "Mine")
	save(t, a, "story/93", "synopsis", "あらすじ", "Same")
	save(t, a, "speakers", translation.Hash("天音"), "天音", "Amane")
	p := filepath.Join(dirA, "story", "93.tsv")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, append(b, []byte("40\t"+translation.Hash("絵の後"))...), 0o644)

	r := httptest.NewRequest("GET", "http://localhost:8090/export.zip", nil)
	r.RemoteAddr = "[::1]:5"
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	pack := w.Body.Bytes()
	z, err := zip.NewReader(bytes.NewReader(pack), int64(len(pack)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		rc, _ := f.Open()
		c, _ := io.ReadAll(rc)
		if japanese.Match(c) || bytes.Contains(c, []byte("hidden")) {
			t.Errorf("%s holds %q", f.Name, c)
		}
	}

	h, _, _ := start(t)
	save(t, h, "story/93", "20", "語り", "Other")
	save(t, h, "story/93", "synopsis", "あらすじ", "Same")
	var got struct {
		Added, Same, Unknown int
		Conflicts            []conflict
	}
	if c := call(t, h, "POST", "/api/import", "application/zip", pack, &got); c != 200 {
		t.Fatal(c)
	}
	if got.Added != 2 || got.Same != 1 || got.Unknown != 0 || len(got.Conflicts) != 1 || got.Conflicts[0].Theirs != "Mine" {
		t.Errorf("%+v", got)
	}
	if s := open(t, h, "story/93"); s.Texts[2].Tr != "Other" || s.Texts[1].WhoTr != "Amane" {
		t.Errorf("%+v", s.Texts)
	}
}

func TestImportStaysInside(t *testing.T) {
	h, _, dir := start(t)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, n := range []string{"../evil.tsv", "story/../../evil.tsv", "/evil.tsv", "story/999.tsv", "evil.exe"} {
		f, _ := z.Create(n)
		io.WriteString(f, "20\t"+translation.Hash("別")+"\tx\n40\t"+translation.Hash("絵の後")+"\tx\n")
	}
	z.Close()
	var got struct{ Added, Unknown int }
	if c := call(t, h, "POST", "/api/import", "application/zip", b.Bytes(), &got); c != 200 || got.Added != 0 || got.Unknown != 0 {
		t.Errorf("%d %+v", c, got)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "*")); len(m) != 0 {
		t.Errorf("written: %v", m)
	}
	if c := call(t, h, "POST", "/api/import", "application/zip", []byte("no zip"), nil); c != 400 {
		t.Errorf("not a zip: %d", c)
	}
}

func TestGuard(t *testing.T) {
	h, _, _ := start(t)
	for _, c := range []struct {
		remote, host, ctype string
		want                int
	}{{"127.0.0.1:1", "127.0.0.1:8090", "application/json", 400}, {"192.168.1.5:1", "127.0.0.1:8090", "application/json", 403},
		{"127.0.0.1:1", "evil.example:8090", "application/json", 403}, {"127.0.0.1:1", "127.0.0.1:8090", "text/plain", 415}} {
		r := httptest.NewRequest("POST", "http://"+c.host+"/api/save", strings.NewReader("{}"))
		r.RemoteAddr = c.remote
		r.Header.Set("Content-Type", c.ctype)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: %d", c, w.Code)
		}
	}
}

func TestDrafts(t *testing.T) {
	d, err := translation.LoadFS(fstest.MapFS{
		"speakers.tsv":     {Data: []byte(translation.Hash("天音") + "\tDraft Amane\n")},
		"story/93.tsv":     {Data: []byte("20\t" + translation.Hash("語り") + "\tDraft 20\n10\t0000000000\tfor another text\n30.1\t" + translation.Hash("いいえ") + "\tDraft no\n")},
		"master/Unit.tsv":  {Data: []byte("words\t" + translation.Hash("ね") + "\tDraft right\n")},
		"ui/ui+a+b.tsv":    {Data: []byte("-7\t" + translation.Hash("戻る") + "\tDraft back\n")},
		"notes/ignore.txt": {Data: []byte("x")},
	})
	if err != nil {
		t.Fatal(err)
	}
	var built *translation.Texts
	h, _, dir := startWith(t, d, func(x *translation.Texts) (string, error) { built = x; return "ok", nil })
	s := open(t, h, "story/93")
	if s.Done != 0 || s.Draft != 2 || s.Texts[2].Draft != "Draft 20" || s.Texts[2].Tr != "" || s.Texts[1].Draft != "" || s.Texts[1].WhoTr != "Draft Amane" || s.Texts[2].Fit == nil {
		t.Errorf("%+v", s)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("looking wrote something: %v", err)
	}
	save(t, h, "story/93", "20", "語り", "Mine")
	if s := open(t, h, "story/93"); s.Done != 1 || s.Draft != 1 {
		t.Errorf("done %d, drafts %d", s.Done, s.Draft)
	}
	if c := call(t, h, "POST", "/api/build", "application/json", []byte("{}"), nil); c != 200 {
		t.Fatal(c)
	}
	if built.Story[93]["20"].Text != "Mine" || built.Story[93]["30.1"].Text != "Draft no" || len(built.Story[93]) != 2 ||
		built.Speakers[translation.Hash("天音")] != "Draft Amane" || built.Master["Unit"]["words"][translation.Hash("ね")] != "Draft right" ||
		built.UI["ui/a/b.assetbundle"][-7].Text != "Draft back" {
		t.Errorf("built %+v", built)
	}
	r := httptest.NewRequest("GET", "http://127.0.0.1:8090/export.zip", nil)
	r.RemoteAddr = "127.0.0.1:5"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil || len(z.File) != 1 || z.File[0].Name != "story/93.tsv" {
		t.Errorf("the export holds more than what was written: %v %v", z, err)
	}
	save(t, h, "story/93", "20", "語り", "")
	if s := open(t, h, "story/93"); s.Done != 0 || s.Draft != 2 {
		t.Errorf("emptied: done %d, drafts %d", s.Done, s.Draft)
	}
}

// A small zip of millions of empty lines must be refused before it takes gigabytes of memory.
func TestImportTooManyLines(t *testing.T) {
	h, _, _ := start(t)
	pack := func(names ...string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, n := range names {
			f, _ := z.Create(n)
			f.Write(bytes.Repeat([]byte("\n"), maxLines*2/3))
		}
		z.Close()
		return b.Bytes()
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if c := call(t, h, "POST", "/api/import", "application/zip", pack("speakers.tsv", "story/93.tsv"), nil); c != 400 {
		t.Errorf("too many lines: %d", c)
	}
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 200 {
		t.Errorf("took %d MB", mb)
	}
	// The same name again is ignored, so it can't be used to get around anything either.
	if c := call(t, h, "POST", "/api/import", "application/zip", pack("speakers.tsv", "speakers.tsv", "speakers.tsv"), nil); c != 200 {
		t.Errorf("one file three times: %d", c)
	}
}
