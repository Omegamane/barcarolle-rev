package apkpatch

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestDataApp builds a small data app and reads it back with the patcher's own zip reader and
// signature checks (both written independently of the streaming writer).
func TestDataApp(t *testing.T) {
	dir := t.TempDir()
	key, _, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{
		DataPrefix + "ui/a.assetbundle/0123": bytes.Repeat([]byte("bundle a "), 300000), // over one v2 chunk
		DataPrefix + "ui/b.assetbundle/4567": []byte("b"),
		DataPrefix + "sound/c/89ab":          {},
	}
	var files []DataFile
	for name, data := range want {
		p := filepath.Join(dir, filepath.Base(name))
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, DataFile{Name: name, Path: p, Size: int64(len(data))})
	}
	out := filepath.Join(dir, "data1.apk")
	app := DataApp{Package: DataPackages[0], Label: "Barcarolle data 1 of 1", VersionCode: 12345, Files: files}
	if err := BuildDataApp(out, app, key); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	z, err := readZip(b)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range want {
		e := z.get(name)
		if e == nil || !bytes.Equal(e.data, data) || e.method != 0 {
			t.Fatalf("%s: missing, changed or compressed", name)
		}
		if z.dataOffset(e)%4 != 0 {
			t.Errorf("%s: data not aligned", name)
		}
	}
	if _, err := v2Verify(b); err != nil {
		t.Fatal(err)
	}
	if err := v1Verify(z); err != nil {
		t.Fatal(err)
	}
	m := z.get(ManifestName).data
	for _, c := range []struct {
		el, attr string
		typ      byte
	}{{"manifest", "package", 0x03}, {"manifest", "versionCode", 0x10}, {"uses-sdk", "targetSdkVersion", 0x10},
		{"application", "hasCode", 0x12}, {"application", "label", 0x03}} {
		hits, err := axmlFindAttr(m, c.el, c.attr)
		if err != nil || len(hits) != 1 || hits[0].dataType != c.typ {
			t.Fatalf("<%s %s>: %v %v", c.el, c.attr, hits, err)
		}
	}
	S, _ := axmlStrings(m, 8)
	if hits, _ := axmlFindAttr(m, "manifest", "package"); S[hits[0].data] != DataPackages[0] {
		t.Fatalf("package = %q", S[hits[0].data])
	}
	// The same input gives the same bytes.
	out2 := filepath.Join(dir, "again.apk")
	if err := BuildDataApp(out2, app, key); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(out2); !bytes.Equal(b, b2) {
		t.Fatal("not reproducible")
	}
	// A file that isn't under DataPrefix is refused.
	bad := app
	bad.Files = []DataFile{{Name: "classes.dex", Path: files[0].Path, Size: files[0].Size}}
	if err := BuildDataApp(filepath.Join(dir, "bad.apk"), bad, key); err == nil {
		t.Fatal("classes.dex accepted")
	}
}
