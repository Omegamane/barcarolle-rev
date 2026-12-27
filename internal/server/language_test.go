package server

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/master"
)

func TestLanguagePage(t *testing.T) {
	var calls []bool
	var fail error
	dir := t.TempDir()
	orig, tr := filepath.Join(dir, "orig"), filepath.Join(dir, "tr")
	put := func(p, text string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(orig, "manifest"), "manifest ja")
	put(filepath.Join(tr, "manifest"), "manifest en")
	put(filepath.Join(orig, "a", "h-ja", "__data"), "bundle ja")
	put(filepath.Join(tr, "a", "h-en", "__data"), "bundle en")
	put(filepath.Join(orig, "b", "h-b", "__data"), "not translated")
	choice := filepath.Join(dir, "language.json")
	ts, _ := newTestServerWith(t, func(c *Config) {
		c.ManifestPath, c.CacheDir = filepath.Join(orig, "manifest"), orig
		c.Bundles = map[string]Bundle{"a.x": {Name: "a", Hash128: "h-ja"}, "b.x": {Name: "b", Hash128: "h-b"}}
		c.Translation = &Translation{
			ManifestPath: filepath.Join(tr, "manifest"),
			Bundles:      map[string]Bundle{"a.x": {Name: "a", Hash128: "h-en", Dir: tr}},
			Master:       func(on bool) ([]string, error) { calls = append(calls, on); return []string{"Unit"}, fail },
			On:           LoadLanguage(choice),
			ChoicePath:   choice,
		}
	})
	defer ts.Close()
	send := func(method, path, form string, h ...string) (int, string) {
		t.Helper()
		r, err := http.NewRequest(method, ts.URL+path, strings.NewReader(form))
		if err != nil {
			t.Fatal(err)
		}
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for i := 0; i < len(h); i += 2 {
			r.Header.Set(h[i], h[i+1])
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	const page, cdn, restart = "/help/" + master.LanguageHelp, "/AssetBundles/DmmAndroid/", "start it again to switch"
	want := func(path, text string) {
		t.Helper()
		if st, b := send("GET", path, ""); st != 200 || b != text {
			t.Errorf("%s: %d %q, want %q", path, st, b, text)
		}
	}

	if st, b := send("GET", page, ""); st != 200 || !strings.Contains(b, "✓ English") || strings.Contains(b, restart) {
		t.Fatalf("page: %d %s", st, b)
	}
	want(cdn+"DmmAndroid?param=1", "manifest en")

	// Refused: another website's form, and anything but the two languages.
	for _, h := range [][]string{{"Origin", "http://evil.example"}, {"Origin", "null"}, {"Sec-Fetch-Site", "cross-site"}} {
		if st, _ := send("POST", page, "language=ja", h...); st != 403 {
			t.Errorf("%v: %d", h, st)
		}
	}
	if st, _ := send("POST", page, "language=fr"); st != 403 {
		t.Errorf("fr: %d", st)
	}
	if !LoadLanguage(choice) || len(calls) != 0 {
		t.Fatal("a refused choice was kept")
	}

	// Chosen: nothing changes until the game starts again.
	u, _ := url.Parse(ts.URL)
	if st, b := send("POST", page, "language=ja", "Origin", "http://"+u.Host, "Sec-Fetch-Site", "same-origin"); st != 200 ||
		!strings.Contains(b, "✓ 日本語") || !strings.Contains(b, restart) {
		t.Fatalf("choose: %d %s", st, b)
	}
	if LoadLanguage(choice) || len(calls) != 0 {
		t.Fatalf("saved %v, switched %v", LoadLanguage(choice), calls)
	}
	want(cdn+"a.x", "bundle en")
	fail = errors.New("disk full")
	want(cdn+"DmmAndroid", "manifest en") // the tables didn't change, so nothing does
	fail = nil
	want(cdn+"DmmAndroid", "manifest ja")
	want(cdn+"DmmAndroid", "manifest ja")
	if len(calls) != 2 || calls[1] {
		t.Fatalf("switched %v", calls)
	}
	if _, b := send("GET", page, ""); strings.Contains(b, restart) {
		t.Error("the page still asks for a restart")
	}

	// Each device gets the file its own manifest names, whatever is being served.
	want(cdn+"a.x", "bundle ja")
	want(cdn+"a.x?param=h-ja", "bundle ja")
	want(cdn+"a.x?param=h-en", "bundle en")
	want(cdn+"b.x?param=h-b", "not translated")
}

func TestLoadLanguage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "language.json")
	for text, want := range map[string]bool{"": true, "{": true, "{}": true, `{"translated":false}`: false, `{"translated":true}`: true} {
		os.WriteFile(p, []byte(text), 0o644)
		if got := LoadLanguage(p); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

// Without a translation there is no such page.
func TestNoLanguagePage(t *testing.T) {
	ts, _ := newTestServer(t)
	defer ts.Close()
	resp, err := http.Post(ts.URL+"/help/"+master.LanguageHelp, "application/x-www-form-urlencoded", strings.NewReader("language=ja"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("%d", resp.StatusCode)
	}
}
