package main

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/apkpatch"
	"barcarolle-rev/internal/drafts"
)

func TestTranslationNeedsPreparedFiles(t *testing.T) {
	l := packageLayout(t.TempDir())
	if err := runEditor(context.Background(), l, editorAddr, nil); err == nil || !strings.Contains(err.Error(), "prepare the game files first") {
		t.Errorf("editor without game files: %v", err)
	}
	if l.hasTranslation() {
		t.Error("a translation without files")
	}
	if err := os.MkdirAll(l.translated, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.translated, "bundles.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !l.hasTranslation() {
		t.Error("the built translation isn't found")
	}
}

// The drafts go out with the program: they must hold no original text, no unstamped line.
func TestDrafts(t *testing.T) {
	d, err := drafts.English()
	if err != nil {
		t.Fatal(err)
	}
	if d.Unhashed > 0 || len(d.Story) == 0 || len(d.Speakers) == 0 {
		t.Errorf("%d lines without a hash, %d stories, %d names", d.Unhashed, len(d.Story), len(d.Speakers))
	}
	filepath.WalkDir("../../internal/drafts/en", func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, r := range string(b) {
			if r >= 0x3040 && r <= 0x30ff || r >= 0x4e00 && r <= 0x9fff {
				t.Errorf("%s holds Japanese text", p)
				break
			}
		}
		return err
	})
}

// A translation goes into the phone app with the originals of its bundles, comes out where the server looks for it,
// and is gone again after an update to an app without one.
func TestTranslationInApp(t *testing.T) {
	l := packageLayout(t.TempDir())
	put := func(p, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(l.dir, "android", "barcarolle-linux-arm64"), "server")
	put(filepath.Join(l.master, "m!1"), "table")
	put(l.manifest, "manifest")
	put(l.deps, `{"story":{"hash128":"ja"},"screen":{"hash128":"old"},"other":{"hash128":"o"}}`)
	put(filepath.Join(l.rebuilt, "bundles.json"), `{"screen":{"hash128":"rebuilt"}}`)
	put(filepath.Join(l.rebuilt, "screen", "rebuilt", "__data"), "rebuilt screen")
	for _, f := range []string{"story/ja", "screen/old", "other/o"} {
		put(filepath.Join(l.cache, filepath.FromSlash(f), "__data"), f)
	}
	if _, err := embedFiles(l, false, l.translated); err == nil {
		t.Error("a translation that isn't built was accepted")
	}
	put(filepath.Join(l.translated, "bundles.json"), `{"story":{"hash128":"en"},"screen":{"hash128":"en2"}}`)
	put(filepath.Join(l.translated, "master.json"), "{}")
	put(filepath.Join(l.translated, "DmmAndroid"), "english manifest")
	put(filepath.Join(l.translated, "story", "en", "__data"), "english story")
	put(filepath.Join(l.translated, "story", "older", "__data"), "an older build")
	if _, err := embedFiles(l, false, l.translated); err == nil {
		t.Error("a translation with a missing bundle was accepted")
	}
	put(filepath.Join(l.translated, "screen", "en2", "__data"), "english screen")

	phone := packageLayout(t.TempDir())
	install := func(translation string) map[string][]byte {
		t.Helper()
		e, err := embedFiles(l, false, translation)
		if err != nil {
			t.Fatal(err)
		}
		apk := filepath.Join(t.TempDir(), "app.apk")
		f, err := os.Create(apk)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for n, b := range e.Assets {
			w, err := zw.Create(apkpatch.AssetsDir + n)
			if err != nil {
				t.Fatal(err)
			}
			w.Write(b)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if err := unpackAssets(apk, phone.dir); err != nil {
			t.Fatal(err)
		}
		return e.Assets
	}
	files := install(l.translated)
	for p, want := range map[string]string{"translated/en/story/en/__data": "english story", "translated/en/screen/en2/__data": "english screen",
		"translated/en/DmmAndroid": "english manifest", "keep/story/ja/__data": "story/ja"} {
		if got, err := os.ReadFile(filepath.Join(phone.dir, filepath.FromSlash(p))); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", p, got, err)
		}
	}
	for _, p := range []string{"translated/en/story/older/__data", "keep/screen/old/__data", "keep/other/o/__data"} {
		if _, ok := files[p]; ok {
			t.Errorf("%s is in the app", p)
		}
	}
	if !phone.hasTranslation() {
		t.Error("the phone's server doesn't find the translation")
	}
	install("")
	if phone.hasTranslation() || exists(filepath.Join(phone.dir, "keep", "story")) {
		t.Error("the translation stayed after an update without one")
	}
}
