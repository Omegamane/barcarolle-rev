package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/apkpatch"
)

// TestDataApps builds a data app and has the phone side copy it into a Unity cache: one bundle asked for
// first (on demand), the rest by run, each with its __info.
func TestDataApps(t *testing.T) {
	dir := t.TempDir()
	key, _, err := apkpatch.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ui/a.assetbundle/0011": "aaaa", "sound/b.assetbundle/2233": "bb", "c/4455": strings.Repeat("c", 3<<20)}
	var files []apkpatch.DataFile
	for k, v := range want {
		p := filepath.Join(dir, strings.ReplaceAll(k, "/", "_"))
		os.WriteFile(p, []byte(v), 0o644)
		files = append(files, apkpatch.DataFile{Name: apkpatch.DataPrefix + k, Path: p, Size: int64(len(v))})
	}
	apk := filepath.Join(dir, "data1.apk")
	if err := apkpatch.BuildDataApp(apk, apkpatch.DataApp{Package: apkpatch.DataPackages[0], Label: "x", VersionCode: 1, Files: files}, key); err != nil {
		t.Fatal(err)
	}
	unity, srv := filepath.Join(dir, "UnityCache", "Shared"), filepath.Join(dir, "barcarolle")
	os.MkdirAll(unity, 0o755)
	if openDataApps([]string{"", ""}, srv, unity) != nil {
		t.Fatal("no data app installed, yet opened")
	}
	d := openDataApps([]string{apk, ""}, srv, unity)
	if d == nil {
		t.Fatal("data app not opened")
	}
	p, err := d.fetchBundle("ui/a.assetbundle", "0011")
	if b, _ := os.ReadFile(p); err != nil || string(b) != "aaaa" {
		t.Fatalf("on demand: %q %v", b, err)
	}
	if _, err := d.fetchBundle("ui/missing", "0000"); err == nil {
		t.Fatal("a bundle not in the data app was served")
	}
	d.run()
	for k, v := range want {
		b, err := os.ReadFile(filepath.Join(unity, filepath.FromSlash(k), "__data"))
		if err != nil || string(b) != v {
			t.Fatalf("%s: %v", k, err)
		}
		info, _ := os.ReadFile(filepath.Join(unity, filepath.FromSlash(k), "__info"))
		if !strings.HasPrefix(string(info), "-1\n") || !strings.HasSuffix(string(info), "\n1\n__data\n") {
			t.Fatalf("%s: __info %q", k, info)
		}
	}
	if exists(filepath.Join(srv, ".data")) {
		t.Fatal("temporary folder left behind")
	}
	if _, err := d.fetchBundle("c", "9999"); err == nil {
		t.Fatal("served after close")
	}
	for _, k := range []string{"../x/1", "a", `a\b/1`, "/abs/1"} {
		if validKey(k) {
			t.Fatalf("%q accepted", k)
		}
	}
}
