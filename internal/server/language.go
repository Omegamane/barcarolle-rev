package server

// The game's language, chosen in the game: with a translation (Config.Translation) the help screen has a topic whose
// page (/help/language.html) switches between the original and the translation. The choice is for the whole server: the
// client fetches the manifest before it signs in, so nothing says which player asks.
//
// Stories and screens are bundles, listed in the manifest, which the client fetches once, when the app starts; names and
// skills are master tables, which it checks all the time. A new choice therefore waits for the next manifest request, so
// that both change together. Bundles have the same path in both languages and are told apart by ?param (their Hash128):
// a device that is still running with the other manifest must get the file it asked for, or it would keep the wrong
// language in its cache under that hash.

import (
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"

	"barcarolle-rev/internal/store"
)

// Translation is a translation of the game that the player can switch on and off.
type Translation struct {
	ManifestPath string            // its manifest, in place of Config.ManifestPath
	Bundles      map[string]Bundle // CDN path -> translated bundle, in place of Config.Bundles
	// Master puts the translation's texts into the master tables, or takes them out, and returns the changed tables.
	Master func(on bool) ([]string, error)
	// PresentNames are the names from the tables that presents are described with, original -> translated.
	PresentNames map[string]string
	On           bool   // the language the master tables are in at start-up (LoadLanguage)
	ChoicePath   string // keeps the choice ("" = until the server stops)
}

type language struct {
	mu     sync.Mutex
	on     bool // the translation is being served
	wanted bool // the player's choice, served from the next start of the game
}

type languageChoice struct {
	Translated bool `json:"translated"`
}

// LoadLanguage reads the saved choice: true (the translation) without a file or with a damaged one.
func LoadLanguage(path string) bool {
	c := languageChoice{Translated: true}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("language: %v (starting with the translation)", err)
		return true
	}
	return c.Translated
}

// manifestPath returns the manifest for a game that is starting, after switching to the chosen language.
func (s *Server) manifestPath() string {
	tr := s.cfg.Translation
	if tr == nil {
		return s.cfg.ManifestPath
	}
	s.lang.mu.Lock()
	defer s.lang.mu.Unlock()
	if s.lang.wanted != s.lang.on {
		if names, err := tr.Master(s.lang.wanted); err != nil {
			log.Printf("language: not switched: %v", err) // tried again at the next start of the game
		} else {
			s.lang.on = s.lang.wanted
			s.dropRows(names...)
			s.rotateEvents(nil) // publishes the event tables among them
			log.Printf("language: translation %v, %d master tables changed", s.lang.on, len(names))
		}
	}
	if s.lang.on {
		return tr.ManifestPath
	}
	return s.cfg.ManifestPath
}

// bundle finds the bundle at a CDN path, in the language whose Hash128 the client asks for (any other hash: in the
// one being served).
func (s *Server) bundle(rel, hash string) (Bundle, bool) {
	orig, ok := s.cfg.Bundles[rel]
	tr := s.cfg.Translation
	if tr == nil {
		return orig, ok
	}
	b, translated := tr.Bundles[rel]
	if !translated || ok && hash == orig.Hash128 {
		return orig, ok
	}
	if !ok || hash == b.Hash128 {
		return b, true
	}
	s.lang.mu.Lock()
	defer s.lang.mu.Unlock()
	if s.lang.on {
		return b, true
	}
	return orig, true
}

func (s *Server) chooseLanguage(translated bool) error {
	s.lang.mu.Lock()
	defer s.lang.mu.Unlock()
	if p := s.cfg.Translation.ChoicePath; p != "" {
		b, err := json.Marshal(languageChoice{translated})
		if err != nil {
			return err
		}
		if err := store.WriteFile(p, b); err != nil {
			return err
		}
	}
	s.lang.wanted = translated
	return nil
}

// sameOrigin refuses a form sent by another website: any page open on this device could send one here.
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && u.Host == r.Host
}

// The help screen shows the topic's title above the page and has room for about 190 px of it: the two buttons and the
// notice must fit without scrolling.
var languagePage = template.Must(template.New("language").Parse(`<!DOCTYPE html>
<html lang="ja"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>言語 / Language</title>
<style>
body { margin: 0; padding: 14px 20px; font-family: sans-serif; background: #f4f8ff; color: #4c4c4c; line-height: 1.45; }
p { font-size: 14px; margin: 0 0 10px; }
button { display: block; width: 100%; max-width: 420px; margin: 0 0 10px; padding: 10px 14px; font-size: 17px; text-align: left;
  color: #3f5aa8; background: #fff; border: 2px solid #b8c8f0; border-radius: 8px; }
button.on { color: #fff; background: #3f5aa8; border-color: #3f5aa8; }
.wait { background: #fff4d6; border: 1px solid #e8cc80; border-radius: 8px; padding: 8px 12px; max-width: 420px; box-sizing: border-box; }
.note { font-size: 12px; color: #7a7a7a; }
</style></head><body>
<form method="post">
<button name="language" value="ja"{{if not .Wanted}} class="on"{{end}}>{{if not .Wanted}}✓ {{end}}日本語</button>
<button name="language" value="en"{{if .Wanted}} class="on"{{end}}>{{if .Wanted}}✓ {{end}}English</button>
</form>
{{if .Failed}}<p class="wait">保存できませんでした。もう一度お試しください。<br>The choice could not be saved. Please try again.</p>
{{else if ne .Wanted .On}}<p class="wait">ゲームを完全に終了して、もう一度起動すると切り替わります。<br>Close the game completely and start it again to switch.</p>{{end}}
<p class="note">翻訳は未完成です。未翻訳の部分は日本語で表示されます。<br>The translation is not finished: the rest stays in Japanese.</p>
<p class="note">この設定は、同じサーバーで遊ぶ全員に適用されます。<br>The choice applies to everyone who plays on this server.</p>
</body></html>
`))

// serveLanguage shows the page (GET) and takes the choice (POST language=ja|en).
func (s *Server) serveLanguage(w http.ResponseWriter, r *http.Request, body []byte, rec *logRecord) {
	rec.Note = "language page"
	failed := false
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		form, _ := url.ParseQuery(string(body))
		choice := form.Get("language")
		if !sameOrigin(r) || choice != "ja" && choice != "en" {
			rec.Note = "language: refused"
			s.writePlain(w, rec, http.StatusForbidden, "refused\n")
			return
		}
		rec.Note = "language chosen: " + choice
		if err := s.chooseLanguage(choice == "en"); err != nil {
			failed = true
			rec.Note += ": " + err.Error()
		}
	default:
		s.writePlain(w, rec, http.StatusMethodNotAllowed, "GET or POST\n")
		return
	}
	s.lang.mu.Lock()
	data := struct{ On, Wanted, Failed bool }{s.lang.on, s.lang.wanted, failed}
	s.lang.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	rec.Response = responseLog{Status: http.StatusOK, Headers: map[string]string{"Content-Type": "text/html"}}
	if err := languagePage.Execute(w, data); err != nil {
		rec.Note += ": " + err.Error()
	}
}
