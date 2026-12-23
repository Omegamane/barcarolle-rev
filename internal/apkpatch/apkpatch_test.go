package apkpatch

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestMatchesPython patches the real APK and compares the result with tools/patch_client.py's output
// (build/barcarolle-x-patched.apk, same root and key): every entry's content and the v1 signature files
// must be byte-identical (deflate output may differ, so compressed bytes are not compared).
func TestMatchesPython(t *testing.T) {
	orig, pyOut, keyDir := "../../raw/apk/new.apk", "../../build/barcarolle-x-patched.apk", "../../build/debug-key"
	for _, p := range []string{orig, pyOut, keyDir} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("needs %s", p)
		}
	}
	out := filepath.Join(t.TempDir(), "go.apk")
	if err := Build(Options{APK: orig, Out: out, Root: DefaultRoot, KeyDir: keyDir}); err != nil {
		t.Fatal(err)
	}
	gb, _ := os.ReadFile(out)
	pb, _ := os.ReadFile(pyOut)
	g, err := readZip(gb)
	if err != nil {
		t.Fatal(err)
	}
	p, err := readZip(pb)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.entries) != len(p.entries) {
		t.Fatalf("%d entries, python %d", len(g.entries), len(p.entries))
	}
	for i, ge := range g.entries {
		pe := p.entries[i]
		if ge.name != pe.name || ge.method != pe.method || ge.madeBy != pe.madeBy || ge.extractVer != pe.extractVer ||
			ge.flags != pe.flags || ge.dtime != pe.dtime || ge.ddate != pe.ddate ||
			ge.internalAttr != pe.internalAttr || ge.externalAttr != pe.externalAttr {
			t.Fatalf("entry %d: header differs: %+v vs %+v", i, *ge, *pe)
		}
		if !bytes.Equal(ge.data, pe.data) {
			t.Errorf("%s: content differs from the python build", ge.name)
		}
	}
	if _, err := v2Verify(pb); err != nil {
		t.Errorf("python build fails the Go v2 check: %v", err)
	}
	if err := v1Verify(p); err != nil {
		t.Errorf("python build fails the Go v1 check: %v", err)
	}
}

func TestMfLine(t *testing.T) {
	long := "Name: " + string(bytes.Repeat([]byte("a"), 70)) + "é" + string(bytes.Repeat([]byte("b"), 80))
	got := mfLine(long)
	for _, l := range bytes.Split(bytes.TrimSuffix(got, []byte("\r\n")), []byte("\r\n")) {
		if len(l) > 72 {
			t.Fatalf("line too long: %d", len(l))
		}
	}
	joined := bytes.ReplaceAll(bytes.TrimSuffix(got, []byte("\r\n")), []byte("\r\n "), nil)
	if string(joined) != long {
		t.Fatalf("round trip: %q", joined)
	}
}

// TestPatchUnity checks the fix for CVE-2025-59489: one byte, and no second or missing option accepted.
func TestPatchUnity(t *testing.T) {
	in := []byte("abc\x00xrsdk-pre-init-library\x00XRSDK")
	out, err := patchUnity(in)
	if err != nil || string(out) != "abc\x00\xc0rsdk-pre-init-library\x00XRSDK" {
		t.Fatalf("%q, %v", out, err)
	}
	if in[4] != 'x' {
		t.Fatal("the input was changed")
	}
	for _, bad := range [][]byte{nil, out, append(append([]byte{}, in...), in...)} {
		if _, err := patchUnity(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
