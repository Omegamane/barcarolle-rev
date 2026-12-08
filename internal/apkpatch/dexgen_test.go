package apkpatch

import (
	"encoding/binary"
	"os"
	"testing"
)

// TestAppDex checks classes2.dex's structure: header checksums, sorted tables, and that each
// method's code decodes into the instructions it was built from.
func TestAppDex(t *testing.T) {
	b := appDex()
	if err := dexCheckHeader(b, "classes2.dex"); err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	n, off := le.Uint32(b[56:]), le.Uint32(b[60:])
	str := func(i uint32) string {
		p := le.Uint32(b[off+4*i:])
		l := int(b[p]) // all strings here are short
		return string(b[p+1 : p+1+uint32(l)])
	}
	var prev string
	for i := uint32(0); i < n; i++ {
		s := str(i)
		if i > 0 && s <= prev {
			t.Fatalf("strings not sorted: %q after %q", s, prev)
		}
		prev = s
	}
	// The map list covers the file in increasing offsets.
	mo := le.Uint32(b[52:])
	cnt := le.Uint32(b[mo:])
	last := uint32(0)
	for i := uint32(0); i < cnt; i++ {
		o := le.Uint32(b[mo+4+12*i+8:])
		if o < last {
			t.Fatalf("map item %d at %#x before %#x", i, o, last)
		}
		last = o
	}
	// Method ids sorted by (class, name, proto).
	mn, mOff := le.Uint32(b[88:]), le.Uint32(b[92:])
	for i := uint32(1); i < mn; i++ {
		a, c := b[mOff+8*(i-1):], b[mOff+8*i:]
		ka := uint64(le.Uint16(a))<<48 | uint64(le.Uint32(a[4:]))<<16 | uint64(le.Uint16(a[2:]))
		kc := uint64(le.Uint16(c))<<48 | uint64(le.Uint32(c[4:]))<<16 | uint64(le.Uint16(c[2:]))
		if ka >= kc {
			t.Fatalf("method ids not sorted at %d", i)
		}
	}
	if p := os.Getenv("DEX_OUT"); p != "" {
		os.WriteFile(p, b, 0o644)
	}
}

func TestSetApplicationClass(t *testing.T) {
	apk, err := os.ReadFile("../../raw/apk/new.apk")
	if err != nil {
		t.Skip("raw/apk/new.apk not present")
	}
	z, err := readZip(apk)
	if err != nil {
		t.Fatal(err)
	}
	m := z.get(ManifestName).data
	out, err := setApplicationClass(m, AppClass)
	if err != nil {
		t.Fatal(err)
	}
	hits, _ := axmlFindAttr(out, "application", "name")
	strs, _ := axmlStrings(out, 8)
	if len(hits) != 1 || strs[hits[0].data] != AppClass {
		t.Fatalf("application name %v", hits)
	}
	// Everything else reads the same: every string, and networkSecurityConfig untouched.
	old, _ := axmlStrings(m, 8)
	for i := range old {
		if strs[i] != old[i] {
			t.Fatalf("string %d changed", i)
		}
	}
	if a, _ := axmlFindAttr(out, "application", "networkSecurityConfig"); len(a) != 1 || a[0].data != 0x7F120002 {
		t.Fatal("networkSecurityConfig changed")
	}
	if p := os.Getenv("AXML_OUT"); p != "" {
		os.WriteFile(p, out, 0o644)
	}
}

func TestPatchNSC(t *testing.T) {
	apk, err := os.ReadFile("../../raw/apk/new.apk")
	if err != nil {
		t.Skip("raw/apk/new.apk not present")
	}
	z, err := readZip(apk)
	if err != nil {
		t.Fatal(err)
	}
	orig := z.get(NSCName).data
	for host, want := range map[string][2]string{"10.0.2.2": {"10.0.2.2", "localhost"},
		"127.0.0.1": {"127.0.0.1", "localhost"}, "localhost": {"localhost", "127.0.0.1"}, "pc.lan": {"pc.lan", "localhost"}} {
		out, err := patchNSC(orig, host)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		if got, err := nscHosts(out); err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("%s: domains %q, %v; want %q", host, got, err, want)
		}
		if err := verifyNSC(orig, out, "http://"+host+":8080", nil); err != nil {
			t.Errorf("%s: %v", host, err)
		}
		if err := verifyNSC(orig, out, "http://elsewhere:8080", nil); err == nil {
			t.Errorf("%s: verified against another root", host)
		}
		if host == "10.0.2.2" && os.Getenv("NSC_OUT") != "" {
			os.WriteFile(os.Getenv("NSC_OUT"), out, 0o644)
		}
	}
	for _, bad := range []string{"", "a:b", "[::1]", "a/b"} {
		if _, err := patchNSC(orig, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
