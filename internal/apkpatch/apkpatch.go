package apkpatch

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	// Embed, if set, puts the server inside the APK (see dexgen.go): it starts with the game and
	// listens on 127.0.0.1, so Root should be http://127.0.0.1:8080.
	Embed *Embed
}

// Embed is what the server-in-the-APK build adds.
type Embed struct {
	// Server executables (static Linux builds of cmd/barcarolle): arm64 phones, 32-bit ARM phones,
	// x86_64 emulators. A nil one is left out.
	ARM64, ARM, X8664 []byte
	// Assets are the server's data files by path under assets/barcarolle/ (master/, rebuilt/,
	// manifest/DmmAndroid, help/, seed/state/... copied only where the phone has none yet).
	Assets map[string][]byte
}

// AssetsDir is where the embedded server's data lives in the APK.
const AssetsDir = "assets/barcarolle/"

// embedEntry says whether an entry name is one the server-in-the-APK build adds.
func embedEntry(n string) bool {
	switch n {
	case "classes2.dex", "lib/arm64-v8a/libbarcarolle.so", "lib/arm64-v8a/libbarcarolle_x86_64.so",
		"lib/armeabi-v7a/libbarcarolle.so":
		return true
	}
	return strings.HasPrefix(n, AssetsDir)
}

// embedEntries lists e's files as APK entries (name order), deflated like the APK's own.
func (e *Embed) entries(ref *entry) []*entry {
	files := map[string][]byte{"classes2.dex": appDex()}
	for name, b := range map[string][]byte{"lib/arm64-v8a/libbarcarolle.so": e.ARM64,
		"lib/arm64-v8a/libbarcarolle_x86_64.so": e.X8664, "lib/armeabi-v7a/libbarcarolle.so": e.ARM} {
		if b != nil {
			files[name] = b
		}
	}
	for p, b := range e.Assets {
		files[AssetsDir+p] = b
	}
	names := keys(files)
	sort.Strings(names)
	var out []*entry
	for _, n := range names {
		d := files[n]
		out = append(out, &entry{name: n, nameRaw: []byte(n), madeBy: ref.madeBy, extractVer: 20, method: 8,
			dtime: ref.dtime, ddate: ref.ddate, raw: deflate(d), data: d})
	}
	return out
}

func logf(w io.Writer, format string, a ...any) {
	if w != nil {
		fmt.Fprintf(w, format+"\n", a...)
	}
}

// Build patches opts.APK, signs it (v1 + v2) and verifies the result.
func Build(opts Options) (err error) {
	defer damaged(&err)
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
	for _, need := range append([]string{LibName, MetaName, BootName, ManifestName, DexName, NSCName}, UnityNames...) {
		if !seen[need] {
			return errf("%s not in APK", need)
		}
	}
	prof, err := detectProfile(zin.get(LibName).data, zin.get(DexName).data, false)
	if err != nil {
		return err
	}
	logf(opts.Log, "  client profile: v%s", prof.Name)
	host := rootHost(root)
	patchers := map[string]func([]byte) ([]byte, error){
		LibName:  func(d []byte) ([]byte, error) { return patchLib(prof, d, opts.SkipBattles) },
		MetaName: func(d []byte) ([]byte, error) { return patchMetadata(d, []byte(root)) },
		BootName: func(d []byte) ([]byte, error) { return patchBootConfig(d, root) },
		NSCName:  func(d []byte) ([]byte, error) { return patchNSC(d, host) },
		DexName:  func(d []byte) ([]byte, error) { return patchDex(prof, d) },
	}
	for _, n := range UnityNames {
		patchers[n] = patchUnity
	}
	if opts.Embed != nil {
		if seen["classes2.dex"] {
			return errf("the APK already has a classes2.dex")
		}
		patchers[ManifestName] = standaloneManifest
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
	if opts.Embed != nil {
		add := opts.Embed.entries(entries[0])
		entries = append(entries, add...)
		logf(opts.Log, "  added the server: classes2.dex (%s), %d more files", AppClass, len(add)-1)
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
// the expected bytes changed in the patched files, and valid v1 and v2 signatures. root may be "".
func Verify(path, origPath, root string, log io.Writer) (err error) {
	defer damaged(&err)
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
	_, embedded := newE["classes2.dex"]
	for n := range newE {
		if _, ok := oldE[n]; !ok {
			switch {
			case n == "META-INF/MANIFEST.MF", n == "META-INF/CERT.SF", n == "META-INF/CERT.RSA",
				embedded && embedEntry(n):
				extra++
			default:
				return errf("entry list differs from the original (%s)", n)
			}
		}
	}
	if len(newE)-extra != len(oldE) {
		return errf("entry list differs from the original")
	}
	patched := map[string]bool{LibName: true, MetaName: true, BootName: true, NSCName: true, DexName: true,
		ManifestName: embedded}
	for _, n := range UnityNames {
		patched[n] = true
	}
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

	for _, n := range UnityNames {
		if want, err := patchUnity(zo.get(n).data); err != nil || !bytes.Equal(want, z.get(n).data) {
			return errf("%s: the fix for CVE-2025-59489 is missing, or something else changed", n)
		}
	}
	logf(log, "  libunity.so (%d): CVE-2025-59489 closed; no other bytes changed", len(UnityNames))

	bo, bn := zo.get(BootName).data, z.get(BootName).data
	pre, oldDate, post, _, err := bootBuildDate(bo, "")
	if err != nil {
		return err
	}
	newDate, perr := strconv.ParseInt(string(bytes.TrimSuffix(bytes.TrimPrefix(bn, pre), post)), 10, 64)
	if !bytes.HasPrefix(bn, pre) || !bytes.HasSuffix(bn, post) || perr != nil || newDate == oldDate {
		return errf("%s: expected only buildDate changed", BootName)
	}
	if root != "" {
		if want, _ := patchBootConfig(bo, root); !bytes.Equal(want, bn) {
			return errf("%s: buildDate does not match root %s", BootName, root)
		}
	}
	logf(log, "  %s: buildDate %d -> %d (Unity re-extracts the metadata)", BootName, oldDate, newDate)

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
	if embedded {
		// The server-in-the-APK manifest: only the application class changed.
		m, err := standaloneManifest(xo)
		if err != nil || !bytes.Equal(m, xn) {
			return errf("%s: not the expected server-in-the-APK manifest", ManifestName)
		}
		if err := dexCheckHeader(z.get("classes2.dex").data, "classes2.dex"); err != nil {
			return err
		}
		logf(log, "  %s: <application android:name> = %s, <queries> for the data apps; classes2.dex valid", ManifestName, AppClass)
	}
	if err := verifyNSC(zo.get(NSCName).data, z.get(NSCName).data, root, log); err != nil {
		return err
	}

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
// damaged turns a panic while reading the APK into an error. The parsers take offsets from the file and rely on
// Go's bounds checks (which stop a bad offset before any memory is touched), so a damaged or crafted APK stops
// the patcher with a message, never a crash (FuzzReadZip, FuzzPatch*).
func damaged(err *error) {
	if r := recover(); r != nil {
		*err = errf("the APK is damaged or not the expected build (%v)", r)
	}
}

func RootFits(root string) bool { return len(root) <= len(metaOld) }

// verifyNSC checks the cleartext domains: the patch for root's host (for the host the new file names, when
// root is not given) and no other change.
func verifyNSC(xo, xn []byte, root string, log io.Writer) error {
	hosts, err := nscHosts(xn)
	if err != nil || len(hosts) != 2 {
		return errf("%s: cleartext domains not found (%v)", NSCName, err)
	}
	host := hosts[0]
	if root != "" && rootHost(root) != host {
		return errf("%s: cleartext allowed for %q, expected the root's host %q", NSCName, host, rootHost(root))
	}
	if want, err := patchNSC(xo, host); err != nil || !bytes.Equal(want, xn) {
		return errf("%s: not the expected patch (domains %q)", NSCName, hosts)
	}
	logf(log, "  %s: cleartext HTTP only to %s and %s (was %s, %s); no other change", NSCName, hosts[0], hosts[1],
		nscDomains[0], nscDomains[1])
	return nil
}

// rootHost is the host name of a root URL such as http://10.0.2.2:8080 ("" if it has none).
func rootHost(root string) string {
	u, err := url.Parse(root)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
