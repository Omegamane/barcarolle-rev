package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWifiTransfer(t *testing.T) {
	pc := t.TempDir()
	cache := filepath.Join(pc, "cache")
	bundles := map[string]string{
		"global.assetbundle/aaaa":                "global data",
		"ui/quest/common.assetbundle/bbbb":       "quest data",
		"sound/voice/unit/0001.assetbundle/cccc": "voice data",
		"ui/title/transfer.assetbundle/dddd":     "title data",
	}
	sums := map[string]fileSum{}
	for k, body := range bundles {
		p := filepath.Join(cache, filepath.FromSlash(k), "__data")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
		h := sha256.Sum256([]byte(body))
		sums[k] = fileSum{int64(len(body)), hex.EncodeToString(h[:])}
	}
	cfg := &transferConfig{Token: newToken(), Bundles: sums}
	h := &transferHandler{cfg: cfg, cache: cache, done: make(chan struct{})}
	srv := httptest.NewServer(h)
	defer srv.Close()
	cfg.URLs = []string{"http://127.0.0.1:1", srv.URL} // the first address doesn't answer

	get := func(path string) int {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	for path, want := range map[string]int{
		"/" + cfg.Token + "/ping":                          200,
		"/wrongtoken/ping":                                 404,
		"/wrongtoken/b/global.assetbundle/aaaa":            404,
		"/" + cfg.Token + "/b/global.assetbundle/aaaa":     200,
		"/" + cfg.Token + "/b/../../etc/passwd":            404,
		"/" + cfg.Token + "/b/global.assetbundle/aaaa/../": 404,
	} {
		if got := get(path); got != want {
			t.Errorf("GET %s: %d, want %d", path, got, want)
		}
	}

	// The phone: the app's transfer.json, the game's Unity cache.
	phone := t.TempDir()
	unity := filepath.Join(phone, "UnityCache", "Shared")
	b, _ := json.Marshal(cfg)
	os.WriteFile(filepath.Join(phone, transferFile), b, 0o644)
	c := loadTransfer(phone, unity)
	if c == nil {
		t.Fatal("transfer.json not loaded")
	}
	// A bundle the game asks for first.
	p, err := c.fetchBundle("ui/quest/common.assetbundle", "bbbb")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "quest data" {
		t.Errorf("fetched: %q", b)
	}
	if info, _ := os.ReadFile(filepath.Join(filepath.Dir(p), "__info")); !strings.HasPrefix(string(info), "-1\n") || !strings.HasSuffix(string(info), "\n1\n__data\n") {
		t.Errorf("__info: %q", info)
	}
	if _, err := c.fetchBundle("not/listed.assetbundle", "eeee"); err == nil {
		t.Error("a bundle not in the transfer was fetched")
	}
	// A file changed on the PC after the app was made is refused.
	os.WriteFile(filepath.Join(cache, "sound/voice/unit/0001.assetbundle/cccc/__data"), []byte("voice DATA"), 0o644)
	c.run()
	if exists(filepath.Join(unity, "sound/voice/unit/0001.assetbundle/cccc/__data")) {
		t.Error("a changed file was accepted")
	}
	select {
	case <-h.done:
		t.Error("done sent while a bundle is missing")
	default:
	}
	// Put it back: the next start fetches the rest and tells the PC.
	os.WriteFile(filepath.Join(cache, "sound/voice/unit/0001.assetbundle/cccc/__data"), []byte("voice data"), 0o644)
	c = loadTransfer(phone, unity)
	c.run()
	for k, body := range bundles {
		if b, _ := os.ReadFile(filepath.Join(unity, filepath.FromSlash(k), "__data")); string(b) != body {
			t.Errorf("%s: %q", k, b)
		}
	}
	select {
	case <-h.done:
	default:
		t.Error("the PC wasn't told the phone has everything")
	}
	if exists(filepath.Join(phone, ".wifi")) {
		t.Error("temporary folder left behind")
	}
	// Nothing missing: no network at all.
	cfg2 := *cfg
	cfg2.URLs = []string{"http://127.0.0.1:1"}
	b, _ = json.Marshal(&cfg2)
	os.WriteFile(filepath.Join(phone, transferFile), b, 0o644)
	loadTransfer(phone, unity).run() // returns at once (the dead address would take 30 minutes)
}
