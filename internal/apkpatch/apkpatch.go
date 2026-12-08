package apkpatch

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Options for Build.
type Options struct {
	APK         string    // original APK, v1.23.0 or v1.0.5 (read only)
	Out         string    // patched APK path
	Root        string    // server root URL, e.g. http://10.0.2.2:8080 (at most 34 bytes)
	KeyDir      string    // key.pem + cert.pem (created on first use)
	SkipBattles bool      // v1.23.0: skip the prologue's two training battles
	Log         io.Writer // progress lines (nil: none)
}

func logf(w io.Writer, format string, a ...any) {
	if w != nil {
		fmt.Fprintf(w, format+"\n", a...)
	}
}

// Build patches opts.APK, signs it (v1 + v2) and verifies the result.
func Build(opts Options) error {
	root := opts.Root
	if !(strings.HasPrefix(root, "http://") || strings.HasPrefix(root, "https://")) || strings.HasSuffix(root, "/") {
		return errf("the root must be like http://host:port (no trailing slash)")
	}
	if a, _ := filepath.Abs(opts.APK); a != "" {
		if o, _ := filepath.Abs(opts.Out); o == a {
			return errf("refusing to overwrite the original APK")
		}
	}
	key, created, err := LoadOrCreateKey(opts.KeyDir)
	if err != nil {
		return err
	}
	if created {
		logf(opts.Log, "created signing key in %s", opts.KeyDir)
	}
	orig, err := os.ReadFile(opts.APK)
	if err != nil {
		return err
	}
	zin, err := readZip(orig)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range zin.entries {
		if seen[e.name] {
			return errf("duplicate zip entry names")
		}
		seen[e.name] = true
	}
	for _, need := range []string{LibName, MetaName, ManifestName, DexName} {
		if !seen[need] {
			return errf("%s not in APK", need)
		}
	}
	prof, err := detectProfile(zin.get(LibName).data, zin.get(DexName).data, false)
	if err != nil {
		return err
	}
	logf(opts.Log, "  client profile: v%s", prof.Name)
	patchers := map[string]func([]byte) ([]byte, error){
		LibName:      func(d []byte) ([]byte, error) { return patchLib(prof, d, opts.SkipBattles) },
		MetaName:     func(d []byte) ([]byte, error) { return patchMetadata(d, []byte(root)) },
		ManifestName: patchManifest,
		DexName:      func(d []byte) ([]byte, error) { return patchDex(prof, d) },
	}
	var entries []*entry
	var sigSlots []int
	for _, e := range zin.entries {
		if isSignatureFile(e.name) {
			sigSlots = append(sigSlots, len(entries))
			logf(opts.Log, "  drop old signature file %s", e.name)
			continue
		}
		ne := *e
		if p := patchers[e.name]; p != nil {
			d, err := p(e.data)
			if err != nil {
				return err
			}
			ne.data, ne.raw = d, d
			if e.method == 8 {
				ne.raw = deflate(d)
			}
			logf(opts.Log, "  patched %s", e.name)
		}
		entries = append(entries, &ne)
	}
	mf, sf, rs := v1Files(entries, key)
	pos := 1
	if len(sigSlots) > 0 {
		pos = sigSlots[0]
	}
	ref := entries[0]
	var signed []*entry
	for _, f := range []struct {
		name string
		blob []byte
	}{{"META-INF/MANIFEST.MF", mf}, {"META-INF/CERT.SF", sf}, {"META-INF/CERT.RSA", rs}} {
		signed = append(signed, &entry{name: f.name, nameRaw: []byte(f.name), madeBy: ref.madeBy, extractVer: 20,
			method: 8, dtime: ref.dtime, ddate: ref.ddate, raw: deflate(f.blob), data: f.blob})
	}
	entries = append(entries[:pos], append(signed, entries[pos:]...)...)
	apk, err := v2Sign(writeZip(entries), key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(opts.Out), 0o755); err != nil {
		return err
	}
	tmp := opts.Out + ".tmp"
	if err := os.WriteFile(tmp, apk, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, opts.Out); err != nil {
		return err
	}
	logf(opts.Log, "wrote %s (%d bytes), root %s", opts.Out, len(apk), root)
	return Verify(opts.Out, opts.APK, root, opts.Log)
}

type span struct{ a, b int }

func diffRanges(x, y []byte) ([]span, bool) {
	if len(x) != len(y) {
		return nil, false
	}
	var out []span
	for i := 0; i < len(x); {
		if x[i] != y[i] {
			j := i
			for j < len(x) && x[j] != y[j] {
				j++
			}
			out = append(out, span{i, j})
			i = j
		} else {
			i++
		}
	}
	return out, true
}

// Verify checks a patched APK against its original: the same entries (methods, CRCs, alignment), only
// the expected bytes changed in the four patched files, and valid v1 and v2 signatures. root may be "".
func Verify(path, origPath, root string, log io.Writer) error {
	logf(log, "verifying %s", path)
	apk, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	ob, err := os.ReadFile(origPath)
	if err != nil {
		return err
	}
	z, err := readZip(apk)
	if err != nil {
		return err
	}
	zo, err := readZip(ob)
	if err != nil {
		return err
	}
	prof, err := detectProfile(zo.get(LibName).data, zo.get(DexName).data, false)
	if err != nil {
		return err
	}
	logf(log, "  client profile: v%s", prof.Name)
	newE := map[string]*entry{}
	for _, e := range z.entries {
		newE[e.name] = e
	}
	oldE := map[string]*entry{}
	for _, e := range zo.entries {
		if !isSignatureFile(e.name) {
			oldE[e.name] = e
		}
	}
	extra := 0
	for n := range newE {
		if _, ok := oldE[n]; !ok {
			switch n {
			case "META-INF/MANIFEST.MF", "META-INF/CERT.SF", "META-INF/CERT.RSA":
				extra++
			default:
				return errf("entry list differs from the original (%s)", n)
			}
		}
	}
	if len(newE)-extra != len(oldE) {
		return errf("entry list differs from the original")
	}
	patched := map[string]bool{LibName: true, MetaName: true, ManifestName: true, DexName: true}
	for n, oi := range oldE {
		ni := newE[n]
		if ni == nil {
			return errf("%s missing", n)
		}
		if ni.method != oi.method {
			return errf("%s: compression method changed", n)
		}
		if !patched[n] && ni.crc != oi.crc {
			return errf("%s: content changed", n)
		}
		if ni.method == 0 {
			align := 4
			if strings.HasSuffix(n, ".so") {
				align = 4096
			}
			if off := z.dataOffset(ni); off%align != 0 {
				return errf("%s: stored data at %d is not aligned", n, off)
			}
		}
	}
	logf(log, "  %d entries match the original (methods, CRCs); stored entries aligned", len(oldE))

	lo, ln := zo.get(LibName).data, z.get(LibName).data
	form := ""
	ok := false
	for _, f := range []struct {
		label string
		skip  bool
	}{{"", false}, {", tutorial battles skipped", true}} {
		if want, err := patchLib(prof, lo, f.skip); err == nil && bytes.Equal(want, ln) {
			form, ok = f.label, true
			break
		}
	}
	dl, _ := diffRanges(lo, ln)
	if !ok {
		return errf("%s: unexpected diff (%d ranges)", LibName, len(dl))
	}
	logf(log, "  %s: exactly the expected patches (%d ranges; @%#x now % x%s)", LibName, len(dl), prof.libOff, libNew, form)

	mo, mn := zo.get(MetaName).data, z.get(MetaName).data
	hits, err := findLiterals(mo, metaOld)
	if err != nil || len(hits) != 1 {
		return errf("%s: root literal not found in the original", MetaName)
	}
	h := hits[0]
	t, err := metadataLiteralTable(mn)
	if err != nil {
		return err
	}
	newLen, di := t.entry(mn, h.idx)
	lit := mn[t.sldOff+di : t.sldOff+di+newLen]
	dm, same := diffRanges(mo, mn)
	if !same {
		return errf("%s: size changed", MetaName)
	}
	for _, r := range dm {
		inEntry := h.entryOff <= r.a && r.b <= h.entryOff+4
		inStr := h.strOff <= r.a && r.b <= h.strOff+h.ln
		if !inEntry && !inStr {
			return errf("%s: unexpected diff %#x-%#x", MetaName, r.a, r.b)
		}
	}
	if root != "" && string(lit) != root {
		return errf("%s: literal #%d is %q, expected %q", MetaName, h.idx, lit, root)
	}
	logf(log, "  %s: literal #%d = %q (len %d); no other bytes changed", MetaName, h.idx, lit, newLen)

	xo, xn := zo.get(ManifestName).data, z.get(ManifestName).data
	attrs, err := axmlFindAttr(xn, "application", "networkSecurityConfig")
	if err != nil || len(attrs) != 1 {
		return errf("%s: networkSecurityConfig not found", ManifestName)
	}
	dx, _ := diffRanges(xo, xn)
	bad := attrs[0].data != nscNew || len(dx) == 0
	for _, r := range dx {
		if !(attrs[0].pos <= r.a && r.b <= attrs[0].pos+4) {
			bad = true
		}
	}
	if bad {
		return errf("%s: unexpected state value=%#x diff=%v", ManifestName, attrs[0].data, dx)
	}
	logf(log, "  %s: <application networkSecurityConfig> = @0x%08x; no other bytes changed", ManifestName, attrs[0].data)

	do, dn := zo.get(DexName).data, z.get(DexName).data
	if err := dexCheckHeader(dn, "output "+DexName); err != nil {
		return err
	}
	allowed := []span{{8, 32}}
	for _, p := range prof.dex {
		allowed = append(allowed, span{p.off, p.off + len(p.new)})
	}
	dd, _ := diffRanges(do, dn)
	for _, r := range dd {
		in := false
		for _, a := range allowed {
			if a.a <= r.a && r.b <= a.b {
				in = true
			}
		}
		if !in {
			return errf("%s: unexpected diff %#x-%#x", DexName, r.a, r.b)
		}
	}
	for _, p := range prof.dex {
		if !bytes.Equal(dn[p.off:p.off+len(p.new)], p.new) {
			return errf("%s @%#x: patch not present", DexName, p.off)
		}
	}
	logf(log, "  %s: %d DmmMainActivity patches present, header checksums valid; no other bytes changed", DexName, len(prof.dex))

	cert, err := v2Verify(apk)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(cert.Raw)
	logf(log, "  v2 signature OK (cert sha256 %x...)", sum[:8])
	if err := v1Verify(z); err != nil {
		return err
	}
	logf(log, "  v1 (JAR) signature OK")
	logf(log, "all checks passed")
	return nil
}

// RootFits reports whether root fits in place of the original server URL.
func RootFits(root string) bool { return len(root) <= len(metaOld) }
