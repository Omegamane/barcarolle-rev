// Package replay plays recorded client traffic (logs/server-*.jsonl) back against the current server
// and records what it answers, so a code change can be checked against the answers before it.
//
// Every run starts from an empty player store, with the clock set to each recorded request's time and
// a fixed-seed random source, so the same logs and code give the same answers byte for byte. Requests
// are rebuilt from the decoded data in the log and sealed again; values the server made up when the
// log was recorded (owner ids, cipher/session/battle tokens, transfer codes) are mapped to the ones the
// replayed server made up, by walking each recorded reply beside the replayed one.
//
// What the logs don't hold can't be replayed: admin page actions, users.json edits and -dev-grant.
// Requests that relied on them get other answers than were recorded; that is expected. The point is
// the comparison between two replays (a saved "golden" run and the current code), not with the log.
//
// The logs, and so the golden file, hold login tokens and player data: keep them out of git (build/).
package replay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/app"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// Version is written in the golden file's header; bump it when Result changes meaning.
const Version = 1

// Result is the server's answer to one replayed request.
type Result struct {
	N      int             `json:"n"`              // position among the replayed records
	Src    string          `json:"src"`            // log file:line
	EP     string          `json:"ep"`             // API endpoint, or the CDN path
	Status int             `json:"status"`         // HTTP status
	Code   int             `json:"code"`           // X-Error-Code (-1: none)
	Data   json.RawMessage `json:"data,omitempty"` // decoded reply
	Hash   string          `json:"hash,omitempty"` // sha256 of the reply (master data and assets: too big to keep)
	Skip   string          `json:"skip,omitempty"` // why the record could not be replayed
	// Recorded is the X-Error-Code in the log (for the coverage summary; never compared).
	Recorded int `json:"recorded"`
}

// Header is the golden file's first line.
type Header struct {
	Version int      `json:"replay"`
	Seed    uint64   `json:"seed"`
	Assets  bool     `json:"assets"`
	Files   []string `json:"files"`
	Records int      `json:"records"`
}

// Options choose what is replayed.
type Options struct {
	Files  []string // logs, in order (server-<date>.jsonl sorts by date)
	Seed   uint64   // random source seed
	Assets bool     // also fetch CDN paths (bundles, manifest, help) and hash them
	// Progress, if set, is called every 500 records.
	Progress func(done int)
}

// Engine is one replay: a fresh server with a controlled clock and random source.
type Engine struct {
	srv   http.Handler
	admin http.Handler
	st    *store.Store
	clock time.Time
	off   int64 // last seen offset between the log's local timestamps and Unix time

	strs map[string]string // recorded token -> replayed token
	ints map[int64]int64   // recorded owner/display id -> replayed one
}

type lockedReader struct {
	mu sync.Mutex
	r  io.Reader
}

func (l *lockedReader) Read(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r.Read(p)
}

// New builds a server from o (its DB, LogDir, CalendarPath, Now and Rand are replaced: in memory,
// no files, the recorded clock, a ChaCha8 stream from seed).
func New(o app.Options, seed uint64) (*Engine, error) {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:], seed)
	e := &Engine{strs: map[string]string{}, ints: map[int64]int64{}}
	o.DB, o.LogDir, o.CalendarPath, o.DevGrant = "", "", "", 0
	o.Now = func() time.Time { return e.clock }
	o.Rand = &lockedReader{r: mrand.NewChaCha8(key)}
	e.clock = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	srv, err := app.Build(o)
	if err != nil {
		return nil, err
	}
	e.srv, e.admin, e.st = srv, srv.AdminHandler(), srv.Store()
	return e, nil
}

// record is the part of a log line the replay reads.
type record struct {
	TS      string            `json:"ts"`
	Client  string            `json:"client"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Body    string            `json:"body"`
	BodyLen int               `json:"body_len"`
	Query   map[string]any    `json:"query"`
	Headers map[string]string `json:"headers"`
	Decoded *struct {
		Token string          `json:"token"`
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
	} `json:"decoded"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Data    json.RawMessage   `json:"data"`
	} `json:"response"`
}

// Run replays every record of o.Files and returns the answers.
func (e *Engine) Run(o Options) ([]Result, error) {
	var out []Result
	for _, f := range o.Files {
		fh, err := os.Open(f)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 256<<20)
		line := 0
		for sc.Scan() {
			line++
			var rec record
			if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
				fh.Close()
				return nil, fmt.Errorf("%s:%d: %w", f, line, err)
			}
			api := strings.HasPrefix(rec.Path, "/api/")
			admin := strings.HasPrefix(rec.Path, "/admin/api/") && rec.Method == http.MethodPost
			if !api && !admin && !o.Assets {
				continue
			}
			r := Result{N: len(out), Src: fmt.Sprintf("%s:%d", filepath.Base(f), line), Code: -1, Recorded: -1}
			if c, err := strconv.Atoi(rec.Response.Headers["X-Error-Code"]); err == nil {
				r.Recorded = c
			}
			e.setClock(&rec)
			switch {
			case api:
				r.EP = strings.TrimPrefix(rec.Path, "/api/")
				e.replayAPI(&rec, &r)
			case admin:
				r.EP = rec.Path
				e.replayAdmin(&rec, &r)
			default:
				r.EP = rec.Path
				e.replayPlain(&rec, &r)
			}
			out = append(out, r)
			if o.Progress != nil && len(out)%500 == 0 {
				o.Progress(len(out))
			}
		}
		fh.Close()
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
	}
	return out, nil
}

// setClock sets the server clock to the record's time. ts is the recording machine's local time;
// X-Server-Time (Unix seconds, API replies only) gives the offset, rounded to 15 minutes.
func (e *Engine) setClock(rec *record) {
	t, err := time.ParseInLocation("2006-01-02T15:04:05.000", rec.TS, time.UTC)
	if err != nil {
		return
	}
	if st, err := strconv.ParseInt(rec.Response.Headers["X-Server-Time"], 10, 64); err == nil {
		e.off = int64(math.Round(float64(t.Unix()-st)/900)) * 900
	}
	e.clock = t.Add(-time.Duration(e.off) * time.Second)
}

func (e *Engine) replayAPI(rec *record, r *Result) {
	d := rec.Decoded
	token, sig := apicodec.DefaultToken, ""
	if s := rec.Headers["X-User-Signature-Id"]; s != "" {
		sig = e.strs[s] // unknown signature: dropped (the server then tries the built-in token)
	}
	if d == nil || !d.OK {
		// The server couldn't open it either (a stale device, an unknown token): send the same bytes.
		if rec.Body == "" || len(rec.Body) != rec.BodyLen {
			r.Skip = "not decoded in the log"
			return
		}
		e.send(rec, r, nil, sig, strings.NewReader(rec.Body), nil)
		return
	}
	req, err := fromJSON(d.Data)
	if err != nil {
		r.Skip = "request data: " + err.Error()
		return
	}
	req = e.subst("", req)

	if n, ok := strings.CutPrefix(d.Token, "owner:"); ok {
		id, _ := strconv.ParseInt(n, 10, 64)
		if m, ok := e.ints[id]; ok {
			id = m
		}
		u := e.st.ByOwner(int(id))
		if u == nil {
			r.Skip = fmt.Sprintf("owner %s not created in the replay", n)
			return
		}
		token, sig = u.Token(), u.UserSignatureID
	} else if d.Token != "default" {
		r.Skip = "token " + d.Token
		return
	}
	dd, hh, err := apicodec.SealValue(req, token)
	if err != nil {
		r.Skip = "seal: " + err.Error()
		return
	}

	q := url.Values{}
	for k, v := range rec.Query {
		if k == "d" || k == "h" {
			continue
		}
		q.Set(k, fmt.Sprint(v))
	}
	var body io.Reader
	if rec.Method == http.MethodGet {
		q.Set("d", dd)
		q.Set("h", hh)
	} else {
		body = strings.NewReader(apicodec.EncodeForm(dd, hh))
	}
	e.send(rec, r, q, sig, body, token)
}

// send makes the request and decodes the reply with token (nil: not expected to decode).
func (e *Engine) send(rec *record, r *Result, q url.Values, sig string, body io.Reader, token []byte) {
	target := rec.Path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	hr := httptest.NewRequest(rec.Method, target, body)
	for k, v := range rec.Headers {
		if k == "Content-Length" || k == "X-User-Signature-Id" {
			continue
		}
		hr.Header.Set(k, v)
	}
	if sig != "" {
		hr.Header.Set("X-User-Signature-Id", sig)
	}
	hr.RemoteAddr = rec.Client + ":40000"
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, hr)

	r.Status = w.Code
	if c, err := strconv.Atoi(w.Header().Get("X-Error-Code")); err == nil {
		r.Code = c
	}
	if w.Body.Len() == 0 {
		return
	}
	if token == nil {
		r.Hash = sum(w.Body.Bytes())
		return
	}
	rd, rh, err := apicodec.DecodeForm(w.Body.String())
	if err != nil {
		r.Skip = "reply form: " + err.Error()
		return
	}
	plain, err := apicodec.Open(rd, rh, token, true)
	if err != nil {
		r.Skip = "reply open: " + err.Error()
		return
	}
	if r.EP == "MasterDataDownload" || r.EP == "MasterDataVersionCheck" {
		r.Hash = sum(plain)
		return
	}
	v, err := msgpack.Unmarshal(plain)
	if err != nil {
		r.Skip = "reply decode: " + err.Error()
		return
	}
	b, err := json.Marshal(msgpack.JSONable(v))
	if err != nil {
		r.Skip = "reply json: " + err.Error()
		return
	}
	r.Data = b
	if len(rec.Response.Data) > 0 {
		var was, now any
		if json.Unmarshal(rec.Response.Data, &was) == nil && json.Unmarshal(b, &now) == nil {
			e.learn("", was, now)
		}
	}
}

// replayAdmin repeats an admin page action (logged since 2026-12-08; see server.LogAdmin).
func (e *Engine) replayAdmin(rec *record, r *Result) {
	body, err := fromJSON([]byte(rec.Body))
	if err != nil {
		r.Skip = "admin body: " + err.Error()
		return
	}
	body = e.subst("", body)
	b, err := json.Marshal(body)
	if err != nil {
		r.Skip = "admin body: " + err.Error()
		return
	}
	hr := httptest.NewRequest(http.MethodPost, rec.Path, bytes.NewReader(b))
	hr.Host = "127.0.0.1"
	hr.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.admin.ServeHTTP(w, hr)
	r.Status = w.Code
	r.Data = bytes.TrimSpace(w.Body.Bytes())
	var was, now any
	if json.Unmarshal(rec.Response.Data, &was) == nil && json.Unmarshal(r.Data, &now) == nil {
		e.learn("", was, now)
	}
}

func (e *Engine) replayPlain(rec *record, r *Result) {
	target := rec.Path
	if len(rec.Query) > 0 {
		q := url.Values{}
		for k, v := range rec.Query {
			q.Set(k, fmt.Sprint(v))
		}
		target += "?" + q.Encode()
	}
	hr := httptest.NewRequest(rec.Method, target, nil)
	hr.RemoteAddr = rec.Client + ":40000"
	w := &hashWriter{h: sha256.New(), hdr: http.Header{}, code: http.StatusOK}
	e.srv.ServeHTTP(w, hr)
	r.Status = w.code
	r.Hash = hex.EncodeToString(w.h.Sum(nil))
}

type hashWriter struct {
	h    hash.Hash
	hdr  http.Header
	code int
}

func (w *hashWriter) Header() http.Header         { return w.hdr }
func (w *hashWriter) WriteHeader(c int)           { w.code = c }
func (w *hashWriter) Write(b []byte) (int, error) { return w.h.Write(b) }

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// mappedKey says which integer keys hold owner ids (mapped from the sign-in replies, see learn).
func mappedKey(k string) bool {
	k = strings.ToLower(k)
	return strings.HasSuffix(k, "owneruniqueid") || k == "owner" // "owner": admin requests
}

// tokenLike says whether a string is one the server made up: hex tokens (sessions, cipher tokens,
// signatures, battle sessions) and transfer codes.
func tokenLike(s string) bool {
	if len(s) >= 16 {
		for _, c := range s {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
		return true
	}
	if len(s) == 12 {
		for _, c := range s {
			if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '9') {
				return false
			}
		}
		return true
	}
	return false
}

// learn walks a recorded reply beside the replayed one and maps what differs.
func (e *Engine) learn(key string, was, now any) {
	switch w := was.(type) {
	case map[string]any:
		if n, ok := now.(map[string]any); ok {
			// Owner ids: only from sign-in replies (OwnerStartup, transfers), which carry cipherToken.
			// Elsewhere a recorded owner id beside a replayed default (0) would map an owner away.
			_, auth1 := w["cipherToken"]
			_, auth2 := n["cipherToken"]
			if a, ok := w["ownerUniqueId"].(float64); ok && auth1 && auth2 {
				if b, ok := n["ownerUniqueId"].(float64); ok && a != b {
					e.ints[int64(a)] = int64(b)
				}
			}
			for k, v := range w {
				if nv, ok := n[k]; ok {
					e.learn(k, v, nv)
				}
			}
		}
	case []any:
		if n, ok := now.([]any); ok && len(n) == len(w) {
			for i := range w {
				e.learn(key, w[i], n[i])
			}
		}
	case string:
		if n, ok := now.(string); ok && n != w && tokenLike(w) && tokenLike(n) {
			e.strs[w] = n
		}
	}
}

// subst replaces recorded values in a request with the replayed server's.
func (e *Engine) subst(key string, v any) any {
	switch x := v.(type) {
	case msgpack.Map:
		for i := range x {
			k, _ := x[i].Key.(string)
			x[i].Value = e.subst(k, x[i].Value)
		}
	case []any:
		for i := range x {
			x[i] = e.subst(key, x[i])
		}
	case string:
		if m, ok := e.strs[x]; ok {
			return m
		}
	case int64:
		if mappedKey(key) {
			if m, ok := e.ints[x]; ok {
				return m
			}
		}
	}
	return v
}

// fromJSON turns a logged request back into msgpack values: objects keep their key order,
// {"$bin": hex} is a byte string, numbers without a fraction or exponent are integers.
func fromJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return jsonValue(dec)
}

func jsonValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			var m msgpack.Map
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := jsonValue(dec)
				if err != nil {
					return nil, err
				}
				m = append(m, msgpack.KV{Key: kt.(string), Value: v})
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if len(m) == 1 {
				if s, ok := m[0].Value.(string); ok {
					switch m[0].Key {
					case "$bin":
						return hex.DecodeString(s)
					case "$raw":
						b, err := hex.DecodeString(s)
						return msgpack.Raw(b), err
					}
				}
			}
			if m == nil {
				m = msgpack.Map{}
			}
			return m, nil
		case '[':
			a := []any{}
			for dec.More() {
				v, err := jsonValue(dec)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, fmt.Errorf("unexpected %v", x)
	case json.Number:
		s := x.String()
		if !strings.ContainsAny(s, ".eE") {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return n, nil
			}
			if n, err := strconv.ParseUint(s, 10, 64); err == nil {
				return n, nil
			}
		}
		return x.Float64()
	default:
		return x, nil // string, bool, nil
	}
}

// Save writes a golden file (gzip JSONL: the header, then one Result per line).
func Save(path string, h Header, rs []Result) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	enc := json.NewEncoder(zw)
	h.Version, h.Records = Version, len(rs)
	err = enc.Encode(h)
	for i := 0; err == nil && i < len(rs); i++ {
		err = enc.Encode(rs[i])
	}
	if err == nil {
		err = zw.Close()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads a golden file.
func Load(path string) (Header, []Result, error) {
	var h Header
	f, err := os.Open(path)
	if err != nil {
		return h, nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return h, nil, err
	}
	dec := json.NewDecoder(zr)
	if err := dec.Decode(&h); err != nil {
		return h, nil, err
	}
	if h.Version != Version {
		return h, nil, fmt.Errorf("%s: golden file version %d, this replay writes %d: rerun with -update", path, h.Version, Version)
	}
	var rs []Result
	for {
		var r Result
		if err := dec.Decode(&r); err == io.EOF {
			break
		} else if err != nil {
			return h, nil, err
		}
		rs = append(rs, r)
	}
	return h, rs, nil
}
