package transedit

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"barcarolle-rev/internal/prepare"
	"barcarolle-rev/internal/translation"
)

//go:embed edit.html
var page []byte

const (
	maxRequest = 1 << 20  // a text
	maxImport  = 32 << 20 // a package, and also what it may unpack to
	maxLines   = 200_000  // in a package; the whole game has under 40,000 texts
	maxText    = 4000     // letters; the game's longest text has a few hundred
	maxFound   = 200
)

// Editor serves the page. Every change goes to the text files at once.
type Editor struct {
	src    Texts
	dir    string
	drafts *translation.Texts
	build  func(*translation.Texts) (string, error)

	mu       sync.Mutex // the text files, and what follows
	sections []*section
	byID     map[string]*section
	screens  string // "", "reading" or an error
	building bool
}

// New reads the stories and the master tables. The screens follow in the background, since they take seconds. dir
// is the translation's folder and may not exist yet. drafts are texts nobody has checked: the page offers them, they
// are built into the game where the folder has nothing, but they count as open and aren't exported. build makes the
// folder for the server and returns its report.
func New(src Texts, rows func(table string) ([]map[string]any, error), dir string, drafts *translation.Texts, build func(*translation.Texts) (string, error)) (*Editor, error) {
	if drafts == nil {
		drafts = translation.New()
	}
	e := &Editor{src: src, dir: dir, drafts: drafts, build: build, byID: map[string]*section{}, screens: "reading"}
	stories, err := readStories(src, rows)
	if err != nil {
		return nil, err
	}
	tables, err := readMaster(rows)
	if err != nil {
		return nil, err
	}
	e.add(append(stories, tables...))
	return e, nil
}

func (e *Editor) add(s []*section) {
	e.sections = append(e.sections, s...)
	for _, x := range s {
		e.byID[x.id] = x
		for i := range x.texts {
			x.texts[i].draft = draft(e.drafts, x, &x.texts[i])
		}
	}
}

// draft is the draft of a text, or "".
func draft(d *translation.Texts, s *section, x *entry) string {
	kind, name, _ := strings.Cut(s.id, "/")
	var l translation.Line
	switch kind {
	case "speakers":
		return d.Speakers[x.key]
	case "master":
		return d.Master[name][x.key][x.hash]
	case "story":
		l = d.Story[number(name)][x.key]
	case "ui":
		id, _ := strconv.ParseInt(x.key, 10, 64)
		l = d.UI[name+".assetbundle"][id]
	}
	if l.Hash != x.hash {
		return ""
	}
	return l.Text
}

// all is the whole translation for the game: the folder's, and the drafts where it has nothing.
func (e *Editor) all() (*translation.Texts, error) {
	t, err := translation.Load(e.dir)
	if os.IsNotExist(err) {
		t, err = translation.New(), nil
	}
	if err != nil {
		return nil, err
	}
	for _, s := range e.sections {
		l, err := e.lines(s)
		if err != nil {
			return nil, err
		}
		done, _ := s.written(l)
		var add []translation.Line
		for _, x := range s.texts {
			if x.draft != "" && done[[2]string{x.key, x.hash}] == "" {
				add = append(add, translation.Line{Key: x.key, Hash: x.hash, Text: x.draft})
			}
		}
		kind, name, _ := strings.Cut(s.id, "/")
		if kind == "ui" {
			name += ".assetbundle"
		}
		if err := t.Add(kind, name, s.id, add); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// ReadScreens reads the screens' texts.
func (e *Editor) ReadScreens() {
	s, err := readScreens(e.src)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.screens = ""; err != nil {
		e.screens = err.Error()
		return
	}
	e.add(s)
}

// Handler answers only this computer: the page shows the game's text.
func (e *Editor) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.Write(page)
	})
	m.HandleFunc("GET /font", func(w http.ResponseWriter, r *http.Request) {
		b, err := e.src.StoryFont()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "font/otf")
		w.Write(b)
	})
	m.HandleFunc("GET /api/sections", reply(e.list))
	m.HandleFunc("GET /api/section", reply(e.section))
	m.HandleFunc("GET /api/search", reply(e.search))
	m.HandleFunc("POST /api/save", reply(e.save))
	m.HandleFunc("POST /api/build", reply(e.make))
	m.HandleFunc("POST /api/import", reply(e.importZip))
	m.HandleFunc("GET /export.zip", e.export)
	return guard(m)
}

// guard refuses other computers, names that aren't this computer's (DNS rebinding), and changes sent by another
// website: those can't have this content type without asking first.
func guard(h http.Handler) http.Handler {
	loopback := func(hostport string) bool {
		host := hostport
		if x, _, err := net.SplitHostPort(hostport); err == nil {
			host = x
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		return host == "localhost" || ip != nil && ip.IsLoopback()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		if !loopback(r.RemoteAddr) || !loopback(r.Host) {
			http.Error(w, "only from this computer", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if t != "application/json" && t != "application/zip" {
				http.Error(w, "want JSON or a zip", http.StatusUnsupportedMediaType)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func reply(f func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := f(r)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			v = map[string]string{"error": err.Error()}
		}
		if err := json.NewEncoder(w).Encode(v); err != nil {
			log.Print(err)
		}
	}
}

func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxRequest+1))
	if err != nil {
		return err
	}
	if len(b) > maxRequest {
		return errors.New("too long")
	}
	return json.Unmarshal(b, v)
}

// lines are a section's lines in its text file.
func (e *Editor) lines(s *section) ([]translation.Line, error) {
	l, err := translation.Read(s.path(e.dir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	return l, err
}

// written gives the translations of a section's texts, by key and hash, and those written for another original.
func (s *section) written(lines []translation.Line) (done map[[2]string]string, stale map[string]string) {
	done, stale = map[[2]string]string{}, map[string]string{}
	for _, l := range lines {
		if l.Key == "" || l.Text == "" {
			continue
		}
		if x := s.find(l.Key, l.Hash); x != nil {
			done[[2]string{x.key, x.hash}] = l.Text
		} else if !strings.HasPrefix(s.id, "master/") {
			stale[l.Key] = l.Text
		}
	}
	return
}

type sectionInfo struct {
	ID    string `json:"id"`
	Group string `json:"group"`
	Name  string `json:"name"`
	Total int    `json:"total"`
	Done  int    `json:"done"`
	Draft int    `json:"draft"` // open texts that have a draft
}

func (s *section) info(done map[[2]string]string) sectionInfo {
	drafts := 0
	for _, x := range s.texts {
		if x.draft != "" && done[[2]string{x.key, x.hash}] == "" {
			drafts++
		}
	}
	return sectionInfo{s.id, s.group, s.name, len(s.texts), len(done), drafts}
}

func (e *Editor) list(*http.Request) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := struct {
		Folder   string        `json:"folder"`
		Screens  string        `json:"screens"`
		Sections []sectionInfo `json:"sections"`
	}{Folder: e.dir, Screens: e.screens}
	for _, s := range e.sections {
		l, err := e.lines(s)
		if err != nil {
			return nil, err
		}
		done, _ := s.written(l)
		out.Sections = append(out.Sections, s.info(done))
	}
	return out, nil
}

type textInfo struct {
	Key   string          `json:"key"`
	Hash  string          `json:"hash"`
	Who   string          `json:"who"`
	WhoTr string          `json:"whoTr"`
	Text  string          `json:"text"`
	Tr    string          `json:"tr"`
	Draft string          `json:"draft,omitempty"`
	Stale string          `json:"stale,omitempty"` // was written for another original
	Same  string          `json:"same,omitempty"`  // the translation of the same text elsewhere
	Fit   *prepare.Fitted `json:"fit"`
	Box   prepare.Box     `json:"box"`
}

func (e *Editor) get(id string) (*section, error) {
	if s := e.byID[id]; s != nil {
		return s, nil
	}
	return nil, fmt.Errorf("no section %q", id)
}

func (e *Editor) section(r *http.Request) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, err := e.get(r.URL.Query().Get("id"))
	if err != nil {
		return nil, err
	}
	l, err := e.lines(s)
	if err != nil {
		return nil, err
	}
	done, stale := s.written(l)
	names := maps.Clone(e.drafts.Speakers)
	if sp := e.byID["speakers"]; sp != nil {
		l, err := e.lines(sp)
		if err != nil {
			return nil, err
		}
		for _, x := range l {
			names[x.Key] = x.Text
		}
	}
	missing := map[string]string{}
	for _, x := range s.texts {
		if done[[2]string{x.key, x.hash}] == "" {
			missing[x.hash] = ""
		}
	}
	for _, o := range e.sections {
		if len(missing) == 0 {
			break
		}
		l, err := e.lines(o)
		if err != nil {
			return nil, err
		}
		for _, x := range l {
			if _, ok := missing[x.Hash]; ok && x.Hash != "" && x.Text != "" {
				missing[x.Hash] = x.Text
			}
		}
	}
	out := struct {
		sectionInfo
		Texts []textInfo `json:"texts"`
	}{sectionInfo: s.info(done)}
	for _, x := range s.texts {
		tr := done[[2]string{x.key, x.hash}]
		t := textInfo{Key: x.key, Hash: x.hash, Who: x.who, Text: x.text, Tr: tr, Draft: x.draft, Box: x.box}
		if x.box == prepare.BoxMessage && x.who != "" {
			t.WhoTr = names[translation.Hash(x.who)]
		}
		if tr == "" {
			t.Stale, t.Same = stale[x.key], missing[x.hash]
			tr = x.draft
		}
		if t.Fit, err = e.fitted(&x, tr); err != nil {
			return nil, err
		}
		out.Texts = append(out.Texts, t)
	}
	return out, nil
}

// fitted is nil for a text whose box isn't known, or without a translation.
func (e *Editor) fitted(x *entry, text string) (*prepare.Fitted, error) {
	if x.box == "" || text == "" {
		return nil, nil
	}
	f, err := e.src.Fit(x.box, text, x.size)
	return &f, err
}

type change struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Hash string `json:"hash"`
	Text string `json:"text"`
}

// clean makes a text one that fits a line of the text files.
func clean(s string) (string, error) {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", " ", "\u2028", "\n", "\u2029", "\n").Replace(s)
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", errors.New("not a text")
	}
	if utf8.RuneCountInString(s) > maxText {
		return "", errors.New("too long")
	}
	return s, nil
}

func (e *Editor) change(r *http.Request) (c change, s *section, x *entry, err error) {
	if err = decode(r, &c); err != nil {
		return
	}
	if c.Text, err = clean(c.Text); err != nil {
		return
	}
	if s, err = e.get(c.ID); err != nil {
		return
	}
	if x = s.find(c.Key, c.Hash); x == nil || c.Hash == "" {
		err = fmt.Errorf("%s has no text %s", c.ID, c.Key)
	}
	return
}

func (e *Editor) save(r *http.Request) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, s, x, err := e.change(r)
	if err != nil {
		return nil, err
	}
	info, err := e.put(s, map[*entry]string{x: c.Text})
	if err != nil {
		return nil, err
	}
	f, err := e.fitted(x, c.Text)
	return map[string]any{"done": info.Done, "draft": info.Draft, "fit": f}, err
}

// put writes translations into a section's text file; an empty one takes the line out. The file keeps the game's
// order, and at its end what isn't the editor's: notes, and lines of texts it doesn't show.
func (e *Editor) put(s *section, texts map[*entry]string) (info sectionInfo, err error) {
	old, err := e.lines(s)
	if err != nil {
		return info, err
	}
	have, _ := s.written(old)
	for x, t := range texts {
		if have[[2]string{x.key, x.hash}] = t; t == "" {
			delete(have, [2]string{x.key, x.hash})
		}
	}
	info = s.info(have)
	var out, rest []translation.Line
	top := true
	for _, l := range old {
		if l.Key == "" && top {
			out = append(out, l) // notes at the top stay there
			continue
		}
		top = false
		x := s.find(l.Key, l.Hash)
		if l.Key != "" && x != nil {
			continue
		}
		if l.Key != "" && s.find(l.Key, "") != nil && !strings.HasPrefix(s.id, "master/") && have[[2]string{l.Key, s.find(l.Key, "").hash}] != "" {
			continue // was for another original, and there is a new one now
		}
		rest = append(rest, l)
	}
	for _, x := range s.texts {
		if t := have[[2]string{x.key, x.hash}]; t != "" {
			l := translation.Line{Key: x.key, Hash: x.hash, Text: t}
			if s.id == "speakers" {
				l.Hash = ""
			}
			out = append(out, l)
		}
	}
	out = append(out, rest...)
	p := s.path(e.dir)
	if len(out) == 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return info, err
		}
		return info, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return info, err
	}
	return info, translation.Write(p, out)
}

func (e *Editor) search(r *http.Request) (any, error) {
	type found struct {
		ID    string `json:"id"`
		Group string `json:"group"`
		Name  string `json:"name"`
		Key   string `json:"key"`
		Hash  string `json:"hash"`
		Text  string `json:"text"`
		Tr    string `json:"tr"`
		Draft bool   `json:"draft"` // Tr is one
	}
	out := []found{}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" {
		return out, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.sections {
		l, err := e.lines(s)
		if err != nil {
			return nil, err
		}
		done, _ := s.written(l)
		for _, x := range s.texts {
			tr := done[[2]string{x.key, x.hash}]
			isDraft := tr == "" && x.draft != ""
			if isDraft {
				tr = x.draft
			}
			flat := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "\n", "")) }
			if strings.Contains(flat(x.text), q) || strings.Contains(strings.ToLower(strings.ReplaceAll(tr, "\n", " ")), q) {
				if out = append(out, found{s.id, s.group, s.name, x.key, x.hash, x.text, tr, isDraft}); len(out) == maxFound {
					return out, nil
				}
			}
		}
	}
	return out, nil
}

func (e *Editor) make(*http.Request) (any, error) {
	e.mu.Lock()
	if e.building {
		e.mu.Unlock()
		return nil, errors.New("still building")
	}
	texts, err := e.all()
	e.building = err == nil
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if texts.Unhashed > 0 {
		return nil, fmt.Errorf("%d lines in %s have no hash: run translate stamp first", texts.Unhashed, e.dir)
	}
	defer func() {
		e.mu.Lock()
		e.building = false
		e.mu.Unlock()
	}()
	out, err := e.build(texts)
	return map[string]string{"report": out}, err
}

// export is a package for other translators: only what people wrote or confirmed, not the drafts, and only for the
// texts the editor shows, in the format of the text files, so nothing of the game.
func (e *Editor) export(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	err := func() error {
		for _, s := range e.sections {
			old, err := e.lines(s)
			if err != nil {
				return err
			}
			done, _ := s.written(old)
			var l []translation.Line
			for _, x := range s.texts {
				if t := done[[2]string{x.key, x.hash}]; t != "" {
					l = append(l, translation.Line{Key: x.key, Hash: x.hash, Text: t})
				}
			}
			if len(l) == 0 {
				continue
			}
			if s.id == "speakers" {
				for i := range l {
					l[i].Hash = ""
				}
			}
			f, err := z.Create(filepath.ToSlash(s.path("")))
			if err != nil {
				return err
			}
			if _, err := f.Write(translation.Format(l)); err != nil {
				return err
			}
		}
		return z.Close()
	}()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="translation.zip"`)
	w.Write(b.Bytes())
}

type conflict struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Key    string `json:"key"`
	Hash   string `json:"hash"`
	Text   string `json:"text"`
	Mine   string `json:"mine"`
	Theirs string `json:"theirs"`
}

// importZip adds another translator's package. What both have and differ in stays as it is and is listed, for the
// page to ask about. Nothing in the package names a file to write: its names only find sections.
func (e *Editor) importZip(r *http.Request) (any, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxImport+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxImport {
		return nil, errors.New("the package is too large")
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, errors.New("not a zip file")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.screens == "reading" {
		return nil, errors.New("the screens are still being read; try again in a moment")
	}
	files := map[string]*section{}
	for _, s := range e.sections {
		files[filepath.ToSlash(s.path(""))] = s
	}
	out := struct {
		Added     int        `json:"added"`
		Same      int        `json:"same"`
		Unknown   int        `json:"unknown"` // for another version of a text, or for what the editor leaves out
		Conflicts []conflict `json:"conflicts"`
	}{Conflicts: []conflict{}}
	left, lines := int64(maxImport), 0
	add := map[*section]map[*entry]string{}
	for _, f := range z.File {
		s := files[f.Name]
		if s == nil {
			continue
		}
		delete(files, f.Name) // once
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		c, err := io.ReadAll(io.LimitReader(rc, left+1))
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		if left -= int64(len(c)); left < 0 {
			return nil, errors.New("the package is too large")
		}
		// Before they are parsed: a small zip can hold millions of empty lines, which take gigabytes.
		if lines += bytes.Count(c, []byte("\n")); lines > maxLines {
			return nil, errors.New("the package has too many lines")
		}
		theirs, err := translation.Parse(bytes.NewReader(c), f.Name)
		if err != nil {
			return nil, err
		}
		mine, err := e.lines(s)
		if err != nil {
			return nil, err
		}
		done, _ := s.written(mine)
		add[s] = map[*entry]string{}
		for _, l := range theirs {
			if l.Key == "" || l.Text == "" {
				continue
			}
			x := s.find(l.Key, l.Hash)
			if x == nil || l.Hash == "" && s.id != "speakers" {
				out.Unknown++
				continue
			}
			text, err := clean(l.Text)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", f.Name, l.Key, err)
			}
			switch have := done[[2]string{x.key, x.hash}]; have {
			case "":
				add[s][x] = text
				out.Added++
			case text:
				out.Same++
			default:
				out.Conflicts = append(out.Conflicts, conflict{s.id, s.group + ", " + s.name, x.key, x.hash, x.text, have, text})
			}
		}
	}
	for s, texts := range add {
		if len(texts) > 0 {
			if _, err := e.put(s, texts); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
