package apkpatch

import (
	"archive/zip"
	"bytes"
	"testing"
)

// FuzzReadZip: a damaged or crafted APK gives an error, never a panic or an unbounded allocation.
func FuzzReadZip(f *testing.F) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("AndroidManifest.xml")
	w.Write(bytes.Repeat([]byte("abc"), 100))
	w, _ = zw.CreateHeader(&zip.FileHeader{Name: "resources.arsc", Method: zip.Store})
	w.Write([]byte("stored"))
	zw.Close()
	f.Add(buf.Bytes())
	f.Add([]byte("PK\x05\x06"))
	f.Fuzz(func(t *testing.T, b []byte) {
		readZip(b)
	})
}
