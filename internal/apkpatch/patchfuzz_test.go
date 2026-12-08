package apkpatch

import (
	"archive/zip"
	"io"
	"os"
	"strings"
	"testing"
)

// originalEntry reads one file of the original APK, if the repository has it (seeds for the fuzzers).
func originalEntry(f *testing.F, name string) []byte {
	zr, err := zip.OpenReader("../../raw/apk/new.apk")
	if err != nil {
		return nil
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if zf.Name == name {
			rc, _ := zf.Open()
			defer rc.Close()
			b, _ := io.ReadAll(rc)
			return b
		}
	}
	return nil
}

// The patchers read files out of the player's APK: a damaged or crafted one gives an error, never a panic.
func FuzzPatchManifest(f *testing.F) {
	if b := originalEntry(f, "AndroidManifest.xml"); b != nil {
		f.Add(b)
	}
	if b := originalEntry(f, NSCName); b != nil {
		f.Add(b)
	}
	f.Add([]byte{3, 0, 8, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		guarded(t, func() { patchNSC(b, "10.0.2.2") })
		guarded(t, func() { nscHosts(b) })
		guarded(t, func() { setApplicationClass(b, AppClass) })
	})
}

func FuzzPatchBootConfig(f *testing.F) {
	if b := originalEntry(f, BootName); b != nil {
		f.Add(b)
	}
	f.Add([]byte("buildDate=\n"))
	f.Add([]byte("buildDate=99999999999999999999\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		guarded(t, func() { patchBootConfig(b, "http://127.0.0.1:8080") })
	})
}

func FuzzPatchMetadata(f *testing.F) {
	if _, err := os.Stat("../../raw/apk/new.apk"); err == nil {
		f.Add([]byte("\xaf\x1b\xb1\xfa\x1d\x00\x00\x00"))
	}
	f.Add(make([]byte, 300))
	f.Fuzz(func(t *testing.T, b []byte) {
		guarded(t, func() { patchMetadata(b, []byte("http://127.0.0.1:8080")) })
	})
}

// guarded runs fn the way Build and Verify do: a panic must become damaged()'s error, not escape.
func guarded(t *testing.T, fn func()) {
	var err error
	func() {
		defer damaged(&err)
		fn()
	}()
	if err != nil && !strings.Contains(err.Error(), "damaged") {
		t.Fatal(err)
	}
}
