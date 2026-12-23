package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestParseBundles(t *testing.T) {
	got, ok := parseBundles("12 ./ui/a.assetbundle/aa/__data\r\n5 ./b/bb/__data\nfind: something\nend\n")
	if want := map[string]int64{"ui/a.assetbundle/aa": 12, "b/bb": 5}; !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v", got, ok)
	}
	if _, ok := parseBundles("12 ./ui/a.assetbundle/aa/__data\n"); ok {
		t.Error("a list that was cut off passed as complete")
	}
}

func TestMissingBundles(t *testing.T) {
	local := []cachedBundle{{"a/1", 10}, {"b/2", 20}, {"c/3", 30}, {"d/4", 40}}
	// a is in the game's cache, b waits complete, c was cut off, d is new.
	missing, size := missingBundles(local, map[string]int64{"a/1": 10}, map[string]int64{"b/2": 20, "c/3": 7})
	if want := local[2:]; !reflect.DeepEqual(missing, want) || size != 70 {
		t.Errorf("got %v, %d", missing, size)
	}
}

func TestSplitParts(t *testing.T) {
	b := []cachedBundle{{"a", 4}, {"b", 6}, {"c", 1}, {"d", 50}, {"e", 2}}
	want := [][]cachedBundle{b[:2], b[2:3], b[3:4], b[4:]}
	if got := splitParts(b, 10); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if got := splitParts(nil, 10); len(got) != 0 {
		t.Errorf("no bundles: %v", got)
	}
}

// TestPushBundles sends a small cache with a stand-in for adb that keeps the "phone" in a folder, loses the
// connection on the first push, and has one bundle that an earlier push cut short.
func TestPushBundles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in adb is a shell script")
	}
	pushWait = 0
	pc, phone := t.TempDir(), t.TempDir()
	put := func(p, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	long := "adventure/" + strings.Repeat("long_name_", 12) + ".assetbundle/dd" // needs a long tar name
	cache, files := filepath.Join(pc, "cache"), filepath.Join(phone, phoneFiles)
	for rel, data := range map[string]string{"a.assetbundle/aa": "in the game", "ui/b.assetbundle/bb": "cut off before",
		"ui/c c.assetbundle/cc": "new", long: strings.Repeat("x", 5000)} {
		put(filepath.Join(cache, rel, "__data"), data)
		put(filepath.Join(cache, rel, "__info"), "info")
	}
	put(filepath.Join(files, "UnityCache/Shared/a.assetbundle/aa/__data"), "in the game")
	put(filepath.Join(files, "barcarolle/cache/ui/b.assetbundle/bb/__data"), "cut")
	put(filepath.Join(files, "barcarolle/admin-key"), strings.Repeat("ab", 16))
	put(filepath.Join(phone, partDir, "part.tar"), "leftover")
	put(filepath.Join(pc, "private"), "not the game's")
	if err := os.Symlink(filepath.Join(pc, "private"), filepath.Join(cache, "ui/b.assetbundle/bb/link")); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(pc, "adb")
	put(script, `#!/bin/sh
root="`+phone+`"
echo "$*" >> "$root/calls"
case "$1" in
push) if [ ! -e "$root/lost" ]; then touch "$root/lost"; echo "connection lost" >&2; exit 1; fi; 
  [ "$(stat -c %a "$root`+partDir+`")" = 700 ] || { echo "others can read the part" >&2; exit 1; }
  cp "$2" "$root$3" ;;
shell|exec-out) shift; [ "$1" = am ] && exit 0
  sh -c "$(printf %s "$*" | sed "s#/sdcard#$root/sdcard#g; s#/data/local/tmp#$root/data/local/tmp#g")" ;;
esac
`)
	os.Chmod(script, 0o755)

	adb := &adbTool{path: script}
	l := layout{dir: pc, cache: cache}
	if err := pushBundles(l, adb, false); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"ui/b.assetbundle/bb", "ui/c c.assetbundle/cc", long} {
		for _, f := range []string{"__data", "__info"} {
			want, _ := os.ReadFile(filepath.Join(cache, rel, f))
			got, err := os.ReadFile(filepath.Join(files, "barcarolle/cache", rel, f))
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s/%s: %q, %v", rel, f, got, err)
			}
		}
		if st, err := os.Stat(filepath.Join(files, "barcarolle/cache", rel)); err != nil || st.Mode().Perm() != 0o770 {
			t.Errorf("%s: the game's server can't move it (%v, %v)", rel, st, err)
		}
	}
	if _, err := os.Stat(filepath.Join(files, "barcarolle/cache/a.assetbundle")); err == nil {
		t.Error("sent a bundle the game has")
	}
	for _, p := range []string{filepath.Join(pc, ".push"), filepath.Join(phone, partDir), filepath.Join(files, "barcarolle/cache/ui/b.assetbundle/bb/link")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	os.Remove(filepath.Join(phone, "calls"))
	if err := pushBundles(l, adb, false); err != nil {
		t.Fatal(err)
	}
	if calls, _ := os.ReadFile(filepath.Join(phone, "calls")); strings.Contains("\n"+string(calls), "\npush ") {
		t.Errorf("sent something the second time:\n%s", calls)
	}

	// A failure on the phone isn't tried again.
	os.WriteFile(filepath.Join(cache, "ui/c c.assetbundle/cc/__data"), []byte("newer"), 0o644)
	os.Remove(filepath.Join(phone, "calls"))
	bad := filepath.Join(phone, "bad")
	put(bad, "a file where the folder should be")
	parts, _ := listBundles(cache)
	err := sendParts(adb, cache, filepath.Join(pc, ".push"), bad, parts, partSize)
	calls, _ := os.ReadFile(filepath.Join(phone, "calls"))
	if n := strings.Count("\n"+string(calls), "\npush "); err == nil || n != 1 {
		t.Errorf("error %v after %d tries", err, n)
	}
}

// TestSendPartsDevice sends real bundles to a real phone or emulator, into a folder of its own that it deletes:
//
//	DEVICE_ADB=/path/to/adb go test -run TestSendPartsDevice -v ./cmd/barcarolle
//
// DEVICE_CACHE is another folder of bundles to take them from.
func TestSendPartsDevice(t *testing.T) {
	adb := &adbTool{path: os.Getenv("DEVICE_ADB")}
	if adb.path == "" {
		t.Skip("DEVICE_ADB isn't set")
	}
	cache := os.Getenv("DEVICE_CACHE")
	if cache == "" {
		cache, _ = filepath.Abs("../../raw/UnityCache/Shared")
	}
	local, err := listBundles(cache)
	if err != nil || len(local) == 0 {
		t.Skip("the game's bundles aren't present")
	}
	var some []cachedBundle // about 350 MB from all over the list
	var size int64
	for i := 0; i < len(local) && size < 350<<20; i += len(local)/2500 + 1 {
		some, size = append(some, local[i]), size+local[i].size
	}
	dst := phoneTmp + "/barcarolle-test"
	defer adb.run("shell", "rm -rf "+dst)
	if err := sendParts(adb, cache, t.TempDir(), dst, some, 150<<20); err != nil {
		t.Fatal(err)
	}
	got, err := bundlesOn(adb, dst)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := missingBundles(some, nil, got); len(left) > 0 || len(got) != len(some) {
		t.Errorf("%d of %d arrived, %d missing", len(got), len(some), len(left))
	}
	fmt.Println(len(got), "bundles,", human(size))
}
