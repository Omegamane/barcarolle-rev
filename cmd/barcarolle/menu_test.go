package main

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	w.Close()
	return b.Bytes()
}

func TestDownloadPlatformTools(t *testing.T) {
	good := zipOf(t, map[string]string{"platform-tools/adb": "adb", "platform-tools/lib/x": "x"})
	evil := zipOf(t, map[string]string{"platform-tools/adb": "adb", "platform-tools/../../evil": "x"})
	other := zipOf(t, map[string]string{"elsewhere/adb": "adb"})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.zip":
			w.Write(good)
		case "/evil.zip":
			w.Write(evil)
		case "/other.zip":
			w.Write(other)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := t.TempDir()
	if err := downloadPlatformTools(srv.Client(), srv.URL+"/good.zip", dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "platform-tools", "adb")); err != nil || string(b) != "adb" {
		t.Fatalf("adb: %q %v", b, err)
	}
	// Again over an existing folder: replaced, no leftovers.
	if err := downloadPlatformTools(srv.Client(), srv.URL+"/good.zip", dest); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dest); len(ents) != 1 {
		t.Errorf("leftovers in %s: %v", dest, ents)
	}
	for _, bad := range []string{"/evil.zip", "/other.zip", "/missing.zip"} {
		d := t.TempDir()
		if err := downloadPlatformTools(srv.Client(), srv.URL+bad, d); err == nil {
			t.Errorf("%s accepted", bad)
		}
		if ents, _ := os.ReadDir(d); len(ents) != 0 {
			t.Errorf("%s left files: %v", bad, ents)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(d), "evil")); err == nil {
			t.Errorf("%s wrote outside the folder", bad)
		}
	}
	// Plain HTTP is refused.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(good) }))
	defer plain.Close()
	if err := downloadPlatformTools(plain.Client(), plain.URL+"/good.zip", t.TempDir()); err == nil {
		t.Error("plain HTTP accepted")
	}
}

func TestGatherGameFiles(t *testing.T) {
	root := t.TempDir()
	put := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	put("game-files/grisaia.apk", "apk")
	put("game-files/files/w.dgs.rel.mas/m!1", "m")
	put("game-files/files/UnityCache/Shared/global.assetbundle/aa/__data", "d")
	m := &menu{root: root, l: repoLayout(root)}
	if err := m.gatherGameFiles(); err != nil {
		t.Fatal(err)
	}
	if !m.haveGameFiles() {
		t.Fatal("game files not in raw/")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "raw", "apk", "new.apk")); string(b) != "apk" {
		t.Errorf("apk: %q", b)
	}

	two := t.TempDir()
	m = &menu{root: two, l: repoLayout(two)}
	for _, n := range []string{"a.apk", "b.apk"} {
		os.MkdirAll(filepath.Join(two, "game-files"), 0o755)
		os.WriteFile(filepath.Join(two, "game-files", n), nil, 0o644)
	}
	if err := m.gatherGameFiles(); err == nil {
		t.Error("two APKs accepted")
	}
}

func TestPythonCheck(t *testing.T) {
	py, err := findPython()
	if err != nil {
		t.Skip(err)
	}
	deps, _ := filepath.Abs(filepath.Join("..", "..", ".pydeps"))
	if _, err := os.Stat(deps); err != nil {
		t.Skip("no .pydeps in this checkout")
	}
	run := func(path string) error {
		c := exec.Command(py[0], append(py[1:], "-c", pythonCheck())...)
		c.Env = append(os.Environ(), "PYTHONPATH="+path, "PYTHONNOUSERSITE=1")
		return c.Run()
	}
	if err := run(deps); err != nil {
		t.Errorf("the checkout's .pydeps (the tested versions) failed the check: %v", err)
	}
	if err := run(t.TempDir()); err == nil {
		t.Error("an empty folder passed the check")
	}
}
