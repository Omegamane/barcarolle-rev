package replay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"barcarolle-rev/internal/apicodec"
	"barcarolle-rev/internal/app"
	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/server"
)

const repo = "../.."

func TestFromJSON(t *testing.T) {
	v, err := fromJSON([]byte(`{"b":1,"a":[1.5,{"$bin":"00ff"},-3,true],"c":null,"d":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := msgpack.Map{
		{Key: "b", Value: int64(1)},
		{Key: "a", Value: []any{1.5, []byte{0, 0xff}, int64(-3), true}},
		{Key: "c", Value: nil},
		{Key: "d", Value: msgpack.Map{}},
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("got %#v", v)
	}
}

func TestSetClock(t *testing.T) {
	e := &Engine{}
	// Logged at local 09:00:00.250 in UTC+9, X-Server-Time 00:00:01 UTC (the reply came a little later).
	rec := &record{TS: "2026-12-08T09:00:00.250"}
	rec.Response.Headers = map[string]string{"X-Server-Time": "1796688001"}
	e.setClock(rec)
	if got := e.clock.UTC().Format("2006-01-02T15:04:05.000"); got != "2026-12-08T00:00:00.250" {
		t.Fatalf("clock %s, offset %d", got, e.off)
	}
	// A CDN record (no X-Server-Time) keeps the last offset.
	e.setClock(&record{TS: "2026-12-08T10:00:00.000"})
	if got := e.clock.UTC().Format("15:04"); got != "01:00" {
		t.Fatalf("clock %s", got)
	}
}

func testOptions(t *testing.T) app.Options {
	o := app.Defaults()
	if _, err := os.Stat(filepath.Join(repo, o.MasterDir)); err != nil {
		t.Skip("master data not present")
	}
	for _, p := range []*string{&o.MasterDir, &o.CacheDir, &o.BundleDeps, &o.RebuiltDir, &o.Manifest} {
		*p = filepath.Join(repo, *p)
	}
	o.HelpDir = ""
	return o
}

type caller struct {
	t         *testing.T
	h         http.Handler
	token     []byte
	sig, sess string
}

func (c *caller) call(ep string, req msgpack.Map) (msgpack.Map, string) {
	c.t.Helper()
	req = append(req, msgpack.KV{Key: "platformType", Value: 3}, msgpack.KV{Key: "ipAddress", Value: "127.0.0.1"})
	if c.sess != "" {
		req = append(req, msgpack.KV{Key: "loginSessionToken", Value: c.sess})
	}
	d, h, err := apicodec.SealValue(req, c.token)
	if err != nil {
		c.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/"+ep, strings.NewReader(apicodec.EncodeForm(d, h)))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.sig != "" {
		r.Header.Set("X-User-Signature-Id", c.sig)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	code := w.Header().Get("X-Error-Code")
	if code != "0" {
		return nil, code
	}
	q, _ := url.ParseQuery(w.Body.String())
	v, err := apicodec.OpenValue(q.Get("d"), q.Get("h"), c.token)
	if err != nil {
		c.t.Fatalf("%s: %v", ep, err)
	}
	m, _ := v.(msgpack.Map)
	return m, code
}

func get(m msgpack.Map, k string) any { v, _ := m.Get(k); return v }

func signIn(t *testing.T, h http.Handler, r msgpack.Map) *caller {
	t.Helper()
	d, _ := get(r, "data").(msgpack.Map)
	tok, err := hex.DecodeString(get(d, "cipherToken").(string))
	if err != nil {
		t.Fatal(err)
	}
	return &caller{t: t, h: h, token: tok, sig: get(d, "userSignatureId").(string), sess: get(d, "loginSessionToken").(string)}
}

// TestReplayRecordedSession records a session with a real server (crypto/rand, real clock): a new
// guest, an admin grant, a transfer code issued and used on a "new device", then replays the log
// twice. Every answer must have the recorded error code (same code, same empty start), and the two
// replays must agree byte for byte.
func TestReplayRecordedSession(t *testing.T) {
	o := testOptions(t)
	dir := t.TempDir()
	o.DB, o.LogDir, o.CalendarPath = filepath.Join(dir, "users.json"), filepath.Join(dir, "logs"), filepath.Join(dir, "calendar.json")
	defer log.SetOutput(log.Writer())
	log.SetOutput(io.Discard)
	srv, err := app.Build(o)
	if err != nil {
		t.Fatal(err)
	}
	playSession(t, srv)

	files, _ := filepath.Glob(filepath.Join(o.LogDir, "server-*.jsonl"))
	if len(files) == 0 {
		t.Fatal("nothing logged")
	}
	var runs [2][]Result
	for i := range runs {
		e, err := New(o, 7)
		if err != nil {
			t.Fatal(err)
		}
		if runs[i], err = e.Run(Options{Files: files}); err != nil {
			t.Fatal(err)
		}
	}
	admin := 0
	for _, r := range runs[0] {
		if r.Skip != "" {
			t.Errorf("%s %s skipped: %s", r.Src, r.EP, r.Skip)
		}
		if strings.HasPrefix(r.EP, "/admin/") {
			admin++
			if r.Status != http.StatusOK {
				t.Errorf("%s %s: status %d %s", r.Src, r.EP, r.Status, r.Data)
			}
		} else if r.Code != r.Recorded {
			t.Errorf("%s %s: code %d, recorded %d", r.Src, r.EP, r.Code, r.Recorded)
		}
	}
	if admin != 1 {
		t.Errorf("%d admin records replayed, want 1", admin)
	}
	if d := Compare(runs[0], runs[1]); len(d) > 0 {
		t.Errorf("two replays differ: %+v", d[0])
	}

	// Save and load keep the results.
	path := filepath.Join(dir, "golden.jsonl.gz")
	if err := Save(path, Header{Seed: 7}, runs[0]); err != nil {
		t.Fatal(err)
	}
	_, back, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := Compare(runs[0], back); len(d) > 0 {
		t.Errorf("golden file round trip: %+v", d[0])
	}
}

func playSession(t *testing.T, srv *server.Server) {
	anon := func() *caller { return &caller{t: t, h: srv, token: apicodec.DefaultToken} }
	must := func(c *caller, ep string, req msgpack.Map) msgpack.Map {
		t.Helper()
		r, code := c.call(ep, req)
		if code != "0" {
			t.Fatalf("%s: code %s", ep, code)
		}
		return r
	}
	must(anon(), "GameStartup", msgpack.Map{{Key: "token", Value: "abc"}})
	a := signIn(t, srv, must(anon(), "OwnerStartup", nil))
	info := must(a, "OwnerInfoFetch", nil)
	oid, _ := msgpack.Int(get(get(info, "data").(msgpack.Map), "ownerUniqueId"))

	body, _ := json.Marshal(map[string]any{"owner": oid, "kind": 11, "id": 1001, "amount": 5})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/grant", bytes.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.AdminHandler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("admin grant: %d %s", w.Code, w.Body)
	}
	must(a, "ExchangeItemListFetch", nil)

	must(a, "TransferCodeIssue", msgpack.Map{{Key: "password", Value: "pass1234"}})
	ti := must(a, "TransferInfoFetch", nil)
	code, _ := get(get(ti, "data").(msgpack.Map), "transferCode").(string)
	if code == "" {
		t.Fatalf("no transfer code in %v", ti)
	}
	creds := msgpack.Map{{Key: "transferCode", Value: code}, {Key: "password", Value: "pass1234"}}
	must(anon(), "TransferOwnerFetch", creds)
	b := signIn(t, srv, must(anon(), "TransferCodeVerify", append(creds, msgpack.KV{Key: "oldOwnerUniqueId", Value: nil})))
	b = signIn(t, srv, must(b, "OwnerStartup", nil))
	must(b, "OwnerInfoFetch", nil)
	must(b, "TransferCodeConsume", msgpack.Map{{Key: "transferCode", Value: code}})
	if _, code := a.call("OwnerInfoFetch", nil); code == "0" {
		t.Fatal("the old device is still signed in")
	}
}
