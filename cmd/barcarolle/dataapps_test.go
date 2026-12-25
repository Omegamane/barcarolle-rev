package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	if openDataApps([]string{"", ""}, unity) != nil {
		t.Fatal("no data app installed, yet opened")
	}
	d := openDataApps([]string{apk, ""}, unity)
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
	// Too little space for everything: nothing is copied but what the game asks for, and the spare stays free.
	real := d.free
	d.free = func() int64 { return spareBytes + 1<<20 }
	if left := d.run(); left != 2 || d.closed {
		t.Fatalf("little space: %d left, closed %v; want 2, open", left, d.closed)
	}
	if _, err := d.fetchBundle("sound/b.assetbundle", "2233"); err != nil {
		t.Fatalf("on demand with little space: %v", err)
	}
	if _, err := d.fetchBundle("c", "4455"); err == nil || exists(filepath.Join(unity, "c")) {
		t.Fatalf("a bundle was copied into the spare space (%v)", err)
	}
	d.free = func() int64 { return 1 << 40 }
	if !d.fits(1<<30) || d.fits(-1) || d.fits(1<<63-1) {
		t.Fatal("impossible sizes must not fit")
	}
	// Many requests at once: only maxCopies look at the space and write at the same time.
	var running, most atomic.Int32
	d.free = func() int64 {
		n := running.Add(1)
		defer running.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		return 0
	}
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.fetchBundle("c", "4455"); !errors.Is(err, errNoSpace) {
				t.Errorf("no space: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := most.Load(); n < 2 || n > maxCopies {
		t.Fatalf("%d copies at once; want at most %d", n, maxCopies)
	}
	// The space runs out while everything is being copied: the rest isn't tried, and the apps stay open.
	calls := 0
	d.free = func() int64 {
		if calls++; calls == 1 {
			return -1
		}
		return spareBytes
	}
	if left := d.run(); left != 1 || d.closed || exists(filepath.Join(unity, "c")) {
		t.Fatalf("space ran out: %d left, closed %v; want 1, open", left, d.closed)
	}
	d.free = real
	if a, b := freeSpace(filepath.Join(dir, "not", "there")), freeBytes(dir); a <= 0 || b <= 0 {
		t.Fatalf("free space of a folder not made yet: %d (its parent: %d)", a, b)
	}
	// What a failed copy of v0.1.0-rc.11 left: an __info without its __data.
	os.MkdirAll(filepath.Join(unity, "c", "4455"), 0o755)
	os.WriteFile(filepath.Join(unity, "c", "4455", "__info"), []byte("-1\n1\n1\n__data\n"), 0o644)
	if left := d.run(); left != 0 || !d.closed {
		t.Fatalf("%d left, closed %v; want 0, closed", left, d.closed)
	}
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
