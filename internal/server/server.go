// Package server is the replacement game server: the app API under /api/, the asset bundle CDN
// under /AssetBundles/DmmAndroid/, and a JSONL log of every request (like tools/logserver.py).
package server

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"barcarolle-rev/internal/master"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// Config holds the server's inputs.
type Config struct {
	LogDir       string
	ManifestPath string // generated DmmAndroid manifest bundle (barcarolle prepare)
	CacheDir     string // raw/UnityCache/Shared
	// CacheFallback is a second bundle cache, tried when CacheDir lacks a bundle (the server inside the APK:
	// bundles being moved from its import folder into the game's own Unity cache).
	CacheFallback string
	// BundleFetch, when set, is asked for a bundle found in neither cache, and returns the path of its __data
	// (the server inside the APK fetching it from the PC over Wi-Fi while the transfer runs).
	BundleFetch func(name, hash128 string) (string, error)
	// AdminKey, when set, must be given once as ?key= on any admin URL (it is then kept in a cookie). The server
	// inside the APK sets it: any other app on the phone can reach its loopback admin port.
	AdminKey string
	// AdminLinkHash, when set with AdminKey, also lets in requests with the code it was made from (AdminLinkHash).
	AdminLinkHash string
	Bundles       map[string]Bundle // CDN path -> cached bundle
	// UnknownErrorCode is the X-Error-Code for endpoints the server doesn't know (13000 DbConnectFailed).
	UnknownErrorCode int
	// Strict disables the generic (shape-only) replies for endpoints without a handler.
	Strict bool
	// CalendarPath keeps the event calendar chosen in the admin page (state/calendar.json).
	CalendarPath string
	// HelpDir holds help pages written to replace the official site's (see help.go); may be empty.
	HelpDir string
	// Translation, when set, can be switched on and off in the game's help screen (language.go).
	Translation *Translation
	// SkipTutorial creates new guests with the tutorial done (tutorialStep 10000), as before the
	// prologue was restored. By default a new guest starts at step 0 and plays the prologue
	// (adventures 91-94), which needs the patched client's tutorial-battle skip (tools/patch_client.py).
	SkipTutorial bool
	// Now is the clock (tests, replays).
	Now func() time.Time
	// Rand is the source of every random choice and token (default crypto/rand; replays fix a seed).
	Rand io.Reader
}

// Bundle is one cached asset bundle version.
type Bundle struct {
	Name    string `json:"name"`
	Hash128 string `json:"hash128"`
	// Dir is the folder holding <Name>/<Hash128>/__data; empty means Config.CacheDir. Rebuilt UI
	// bundles (barcarolle prepare) live in build/rebuilt.
	Dir string `json:"-"`
	// Kept: a copy the phone keeps because the game deletes it from its own cache (app.NestedBundles).
	Kept bool `json:"-"`
}

// Server implements http.Handler.
type Server struct {
	cfg       Config
	master    *master.Set
	store     *store.Store
	schemas   Schemas
	responses map[string]RespSpec
	endpoints map[string]Endpoint
	logMu     sync.Mutex
	gd        gameData                   // decoded master tables (game.go)
	lastUser  atomic.Pointer[store.User] // owner of the latest signed-in call (see unitOwner)
	lastByIP  sync.Map                   // the same per client address (string -> *store.User; see callerOf)
	randMu    sync.Mutex
	lang      language // language.go
}

// Endpoint says how the client sends an endpoint (internal/gamedata/endpoints.json).
type Endpoint struct {
	Auth    bool `json:"auth"`    // sealed with the owner's cipherToken
	Extract bool `json:"extract"` // the client reads the reply body
}

// Tables are the generated client tables (internal/gamedata).
type Tables struct {
	Schemas   Schemas
	Responses map[string]RespSpec
	Endpoints map[string]Endpoint
}

// LoadTables parses the embedded gamedata JSON.
func LoadTables(userdata, responses, endpoints []byte) (Tables, error) {
	var t Tables
	var err error
	if t.Schemas, err = LoadSchemas(userdata); err != nil {
		return t, fmt.Errorf("userdata.json: %w", err)
	}
	if t.Responses, err = LoadResponses(responses); err != nil {
		return t, fmt.Errorf("responses.json: %w", err)
	}
	if err = json.Unmarshal(endpoints, &t.Endpoints); err != nil {
		return t, fmt.Errorf("endpoints.json: %w", err)
	}
	return t, nil
}

// New builds a server.
func New(cfg Config, m *master.Set, st *store.Store, t Tables) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Reader
	}
	if cfg.UnknownErrorCode == 0 {
		cfg.UnknownErrorCode = ErrDbConnectFailed
	}
	s := &Server{cfg: cfg, master: m, store: st, schemas: t.Schemas, responses: t.Responses, endpoints: t.Endpoints}
	if tr := cfg.Translation; tr != nil {
		s.lang.on, s.lang.wanted = tr.On, tr.On
	}
	return s
}

// logRecord is one JSONL line (same layout as tools/logserver.py, plus "handler").
type logRecord struct {
	TS       string            `json:"ts"`
	Client   string            `json:"client"`
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Query    map[string]any    `json:"query,omitempty"`
	Headers  map[string]string `json:"headers"`
	BodyLen  int               `json:"body_len"`
	Body     string            `json:"body,omitempty"`
	Decoded  *decodedLog       `json:"decoded,omitempty"`
	Handler  string            `json:"handler,omitempty"`
	Response responseLog       `json:"response"`
	Note     string            `json:"note,omitempty"`
	MS       float64           `json:"ms"`
}

type decodedLog struct {
	Token string `json:"token"`
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

type responseLog struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Data    any               `json:"data,omitempty"`
	Size    int               `json:"size,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t0 := s.cfg.Now()
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	rec := &logRecord{
		TS:      t0.Format("2006-01-02T15:04:05.000"),
		Client:  clientIP(r),
		Method:  r.Method,
		Path:    r.URL.Path,
		Headers: map[string]string{},
		BodyLen: len(body),
	}
	if q := r.URL.Query(); len(q) > 0 {
		rec.Query = map[string]any{}
		for k, v := range q {
			if len(v) == 1 {
				rec.Query[k] = v[0]
			} else {
				rec.Query[k] = v
			}
		}
	}
	for k, v := range r.Header {
		rec.Headers[k] = strings.Join(v, ", ")
	}

	switch {
	case strings.HasPrefix(r.URL.Path, "/api/"):
		s.serveAPI(w, r, body, rec)
	case strings.HasPrefix(r.URL.Path, "/AssetBundles/"):
		s.serveAsset(w, r, rec)
	case s.cfg.Translation != nil && r.URL.Path == "/help/"+master.LanguageHelp:
		s.serveLanguage(w, r, body, rec)
	case strings.HasPrefix(r.URL.Path, "/help/"):
		s.serveHelp(w, r, rec)
	default:
		rec.Note = "no route"
		s.writePlain(w, rec, http.StatusNotFound, "not found\n")
	}
	rec.MS = float64(s.cfg.Now().Sub(t0).Microseconds()) / 1000
	s.writeLog(rec)
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func (s *Server) writePlain(w http.ResponseWriter, rec *logRecord, status int, text string) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	io.WriteString(w, text)
	rec.Response = responseLog{Status: status, Headers: map[string]string{"Content-Type": "text/plain"}}
}

// serveAsset serves the generated manifest and cached bundles by their hashed CDN path.
// ?param is hourly ticks for the manifest and the Hash128 for a bundle; it only chooses the language (language.go).
func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, rec *logRecord) {
	prefix := "/AssetBundles/DmmAndroid/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		rec.Note = "unknown platform"
		s.writePlain(w, rec, http.StatusNotFound, "not found\n")
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, prefix)
	param := r.URL.Query().Get("param")
	b, ok := s.bundle(rel, param)
	var file string
	if rel == "DmmAndroid" {
		file = s.manifestPath()
		rec.Note = "manifest"
	} else if ok {
		dir := s.cfg.CacheDir
		if b.Dir != "" {
			dir = b.Dir
		}
		file = filepath.Join(dir, filepath.FromSlash(b.Name), b.Hash128, "__data")
		if b.Dir == "" && s.cfg.CacheFallback != "" {
			if _, err := os.Stat(file); err != nil {
				file = filepath.Join(s.cfg.CacheFallback, filepath.FromSlash(b.Name), b.Hash128, "__data")
			}
		}
		rec.Note = b.Name + " " + b.Hash128
		if b.Kept {
			rec.Note += " (kept copy)"
		} else if b.Dir != "" {
			rec.Note += " (rebuilt)"
		}
		if param != "" && param != b.Hash128 {
			rec.Note += " (client param " + param + " differs)"
		}
	}
	f, err := os.Open(file)
	if file != "" && err != nil && s.cfg.BundleFetch != nil {
		if ok && b.Dir == "" {
			if p, ferr := s.cfg.BundleFetch(b.Name, b.Hash128); ferr == nil {
				if f, err = os.Open(p); err == nil {
					rec.Note += " (fetched from the PC)"
				}
			} else {
				err = ferr
			}
		}
	}
	if file == "" || err != nil {
		if rec.Note == "" {
			rec.Note = "bundle not cached"
		} else {
			rec.Note += ": " + fmt.Sprint(err)
		}
		s.writePlain(w, rec, http.StatusNotFound, "not found\n")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", st.ModTime(), f)
	rec.Response = responseLog{Status: http.StatusOK, Headers: map[string]string{"Content-Type": "application/octet-stream"},
		Size: int(st.Size())}
}

func (s *Server) writeLog(rec *logRecord) {
	line, err := json.Marshal(rec)
	if err != nil {
		line, _ = json.Marshal(map[string]any{"ts": rec.TS, "path": rec.Path, "log_error": err.Error()})
	}
	summary := fmt.Sprintf("%s %s %s %s -> %d", rec.TS[11:], rec.Client, rec.Method, rec.Path, rec.Response.Status)
	if ec, ok := rec.Response.Headers["X-Error-Code"]; ok {
		summary += " X-Error-Code=" + ec
	}
	if rec.Handler != "" {
		summary += " [" + rec.Handler + "]"
	}
	if rec.Note != "" {
		summary += " " + rec.Note
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if s.cfg.LogDir != "" {
		path := filepath.Join(s.cfg.LogDir, "server-"+rec.TS[:10]+".jsonl")
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			f.Write(append(line, '\n'))
			f.Close()
		} else {
			log.Printf("log: %v", err)
		}
	}
	log.Print(summary)
	if rec.Decoded != nil {
		var shown any = rec.Decoded.Error
		if rec.Decoded.OK {
			shown = rec.Decoded.Data
		}
		b, _ := json.Marshal(shown)
		log.Printf("    request (%s): %s", rec.Decoded.Token, truncate(string(b), 1500))
	} else if rec.Body != "" {
		log.Printf("    raw body: %s", truncate(rec.Body, 300))
	}
	if rec.Response.Data != nil {
		b, _ := json.Marshal(rec.Response.Data)
		log.Printf("    response: %s", truncate(string(b), 1500))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + fmt.Sprintf("…(+%d)", len(s)-n)
}

// formFields reads d/h from a POST body or, for GET MasterDataDownload, the query string.
func formFields(r *http.Request, body []byte) (d, h string, ok bool) {
	try := func(q url.Values) bool {
		if _, okd := q["d"]; !okd {
			return false
		}
		if _, okh := q["h"]; !okh {
			return false
		}
		d, h = q.Get("d"), q.Get("h")
		return true
	}
	if len(body) > 0 {
		if q, err := url.ParseQuery(string(body)); err == nil && try(q) {
			return d, h, true
		}
	}
	return d, h, try(r.URL.Query())
}

// jsonData converts a value for the log.
func jsonData(v any) any {
	if m, ok := v.(msgpack.Map); ok {
		return m
	}
	return msgpack.JSONable(v)
}
