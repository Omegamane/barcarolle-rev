// Package apkpatch patches the Grisaia Barcarolle X APK (v1.23.0, or v1.0.5) to talk to our own server.
// It is the Go port of tools/patch_client.py (same patches, same checks, same signing key layout), so the
// desktop program needs neither Python nor openssl. notes/protocol.md, "Client patches needed", explains
// each patch; every one checks the original bytes first and fails on any mismatch.
package apkpatch

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"strconv"
	"strings"
)

// Entry names of the patched files.
const (
	LibName      = "lib/arm64-v8a/libil2cpp.so"
	MetaName     = "assets/bin/Data/Managed/Metadata/global-metadata.dat"
	BootName     = "assets/bin/Data/boot.config"
	ManifestName = "AndroidManifest.xml"
	NSCName      = "res/xml/network_security_config.xml"
	DexName      = "classes.dex"

	DefaultRoot = "http://10.0.2.2:8080"
)

var (
	libOld  = []byte{0x29, 0x00, 0x80, 0x52} // mov w9, #1 (AuthenticationType.DMM)
	libNew  = []byte{0x49, 0x00, 0x80, 0x52} // mov w9, #2 (AuthenticationType.Guest)
	metaOld = []byte("https://game.grisaia-barcarolle.jp")
)

const ()

// Error is a patch or verification failure.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

type dexPatch struct {
	off      int
	old, new []byte
	what     string
}

func hx(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// Offsets from `dexdump -d` of the v1.0.5 classes.dex.
var dexPatches105 = []dexPatch{
	{0x31F918, hx("5540 1f74 7110 4786 0000"), hx("0000 0000 0000 0000 0000"),
		"DmmMainActivity.complete@0x20: iget-boolean isGuestPlay; invoke-static DmmSdk.sendPv -> nop x5"},
	{0x320038, hx("2200 4110 1201 7030 0d88 3001 2202 3010 7030 e287 3204 6e30 0e88 1002"),
		hx("0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000"),
		"DmmMainActivity.onCreate@0x24: new InitializeEndpointsJob(...).start(...) -> nop x14"},
	{0x32007E, hx("6e10 3588 0300 0c04 7110 f08b 0400 0a04 3804 0600 7100 a386 0000 2804 7100 a186 0000"),
		hx("7010 2d88 0300 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000 0000"),
		"DmmMainActivity.onCreate@0x47: isFirstBoot/AiadSdkWrapper.boot -> invoke-direct {this} complete(); nop x14"},
	// NativePlugin getters read state only the skipped DMM boot fills in and throw; the C# side then calls
	// NativePlugin.reboot (System.exit). Each returns "{}": const-string v0, "{}"; return-object v0.
	{0x32CAB4, hx("2200 fc10 1201"), hx("1a00 cba5 1100"), `NativePlugin.getLoginInfoAsJson -> return "{}"`},
	{0x32CB6C, hx("2200 fe10 1201"), hx("1a00 cba5 1100"), `NativePlugin.getSdkSettingsAsJson -> return "{}"`},
	{0x32CC20, hx("2200 0111 1201"), hx("1a00 cba5 1100"), `NativePlugin.getSocialApiInfoAsJson -> return "{}"`},
	{0x32CA48, hx("2200 fa10 1201"), hx("1a00 cba5 1100"), `NativePlugin.getCommunityInfoAsJson -> return "{}"`},
}

// v1.23.0: the same code, every site 0x30 bytes earlier; the "{}" string id is 0xA5CA (was 0xA5CB).
var dexPatches1230 = func() []dexPatch {
	out := make([]dexPatch, len(dexPatches105))
	for i, p := range dexPatches105 {
		n := bytes.Replace(p.new, hx("1a00 cba5"), hx("1a00 caa5"), 1)
		out[i] = dexPatch{p.off - 0x30, p.old, n, p.what}
	}
	return out
}()

// Profile is one supported client build.
type Profile struct {
	Name   string
	libOff int
	dex    []dexPatch
}

var profiles = []Profile{
	{"1.0.5", 0xDF2218, dexPatches105},
	{"1.23.0", 0xEA4B6C, dexPatches1230},
}

// detectProfile picks the build whose original (or, if patched, replacement) bytes match.
func detectProfile(lib, dex []byte, patched bool) (*Profile, error) {
	want := libOld
	if patched {
		want = libNew
	}
	for i := range profiles {
		p := &profiles[i]
		if p.libOff+4 > len(lib) || !bytes.Equal(lib[p.libOff:p.libOff+4], want) {
			continue
		}
		ok := true
		for _, d := range p.dex {
			x := d.old
			if patched {
				x = d.new
			}
			if d.off+len(x) > len(dex) || !bytes.Equal(dex[d.off:d.off+len(x)], x) {
				ok = false
				break
			}
		}
		if ok {
			return p, nil
		}
	}
	return nil, errf("unknown APK build: no profile matches its libil2cpp.so / classes.dex")
}

// ---------------------------------------------------------------------------- libil2cpp.so

func patchLib(p *Profile, data []byte, skipBattles bool) ([]byte, error) {
	if !bytes.Equal(data[p.libOff:p.libOff+4], libOld) {
		return nil, errf("%s @%#x: expected %x got %x", LibName, p.libOff, libOld, data[p.libOff:p.libOff+4])
	}
	b := bytes.Clone(data)
	copy(b[p.libOff:], libNew)
	if p.Name == "1.23.0" {
		if err := libExtras1230(b, skipBattles); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// ---------------------------------------------------------------------------- global-metadata.dat

type literalTable struct{ slOff, n, sldOff int }

func metadataLiteralTable(d []byte) (literalTable, error) {
	if len(d) < 24 {
		return literalTable{}, errf("%s: too short", MetaName)
	}
	magic := binary.LittleEndian.Uint32(d)
	ver := int32(binary.LittleEndian.Uint32(d[4:]))
	if magic != 0xFAB11BAF {
		return literalTable{}, errf("%s: bad magic %#x", MetaName, magic)
	}
	if ver != 27 {
		return literalTable{}, errf("%s: expected metadata v27, got %d", MetaName, ver)
	}
	return literalTable{
		slOff:  int(int32(binary.LittleEndian.Uint32(d[8:]))),
		n:      int(int32(binary.LittleEndian.Uint32(d[12:]))) / 8,
		sldOff: int(int32(binary.LittleEndian.Uint32(d[16:]))),
	}, nil
}

type literalHit struct{ idx, entryOff, strOff, ln int }

func (t literalTable) entry(d []byte, i int) (ln, di int) {
	o := t.slOff + i*8
	return int(binary.LittleEndian.Uint32(d[o:])), int(int32(binary.LittleEndian.Uint32(d[o+4:])))
}

func findLiterals(d []byte, value []byte) ([]literalHit, error) {
	t, err := metadataLiteralTable(d)
	if err != nil {
		return nil, err
	}
	var hits []literalHit
	for i := 0; i < t.n; i++ {
		ln, di := t.entry(d, i)
		s := t.sldOff + di
		if ln == len(value) && s >= 0 && s+ln <= len(d) && bytes.Equal(d[s:s+ln], value) {
			hits = append(hits, literalHit{i, t.slOff + i*8, s, ln})
		}
	}
	return hits, nil
}

func patchMetadata(data []byte, root []byte) ([]byte, error) {
	hits, err := findLiterals(data, metaOld)
	if err != nil {
		return nil, err
	}
	if len(hits) != 1 {
		return nil, errf("%s: expected exactly 1 literal %q, found %d", MetaName, metaOld, len(hits))
	}
	if c := bytes.Count(data, metaOld); c != 1 {
		return nil, errf("%s: %q occurs %d times in the raw file", MetaName, metaOld, c)
	}
	h := hits[0]
	if len(root) > h.ln {
		return nil, errf("new root is %d bytes; at most %d fit in place", len(root), h.ln)
	}
	t, _ := metadataLiteralTable(data)
	for j := 0; j < t.n; j++ { // no other literal may share these bytes (the unused tail is zeroed)
		l2, d2 := t.entry(data, j)
		if j != h.idx && t.sldOff+d2 < h.strOff+h.ln && t.sldOff+d2+l2 > h.strOff {
			return nil, errf("%s: literal #%d overlaps the root literal #%d", MetaName, j, h.idx)
		}
	}
	b := bytes.Clone(data)
	copy(b[h.strOff:], root)
	for i := h.strOff + len(root); i < h.strOff+h.ln; i++ {
		b[i] = 0
	}
	binary.LittleEndian.PutUint32(b[h.entryOff:], uint32(len(root)))
	return b, nil
}

// ---------------------------------------------------------------------------- AndroidManifest.xml

func axmlStrings(d []byte, off int) ([]string, error) {
	if off+28 > len(d) {
		return nil, errf("%s: truncated string pool", ManifestName)
	}
	hsz := int(binary.LittleEndian.Uint16(d[off+2:]))
	n := int(binary.LittleEndian.Uint32(d[off+8:]))
	flags := binary.LittleEndian.Uint32(d[off+16:])
	so := int(binary.LittleEndian.Uint32(d[off+20:]))
	utf8 := flags&0x100 != 0
	if n < 0 || hsz < 0 || n > (len(d)-off-hsz)/4 { // counts come from the file: check before allocating
		return nil, errf("%s: bad string pool", ManifestName)
	}
	out := make([]string, n)
	for i := 0; i < n; i++ {
		p := off + so + int(binary.LittleEndian.Uint32(d[off+hsz+4*i:]))
		if utf8 {
			if d[p]&0x80 != 0 { // UTF-16 length, skipped
				p += 2
			} else {
				p++
			}
			l := int(d[p])
			if l&0x80 != 0 {
				l = (l&0x7f)<<8 | int(d[p+1])
				p += 2
			} else {
				p++
			}
			out[i] = string(d[p : p+l])
		} else {
			l := int(binary.LittleEndian.Uint16(d[p:]))
			p += 2
			if l&0x8000 != 0 {
				l = (l&0x7fff)<<16 | int(binary.LittleEndian.Uint16(d[p:]))
				p += 2
			}
			if l > (len(d)-p)/2 {
				return nil, errf("%s: bad string %d", ManifestName, i)
			}
			u := make([]rune, l)
			for k := 0; k < l; k++ {
				u[k] = rune(binary.LittleEndian.Uint16(d[p+2*k:]))
			}
			out[i] = string(u)
		}
	}
	return out, nil
}

type axmlAttr struct {
	pos      int // file offset of Res_value.data
	dataType byte
	data     uint32
}

func axmlFindAttr(d []byte, element, attr string) ([]axmlAttr, error) {
	if len(d) < 8 || binary.LittleEndian.Uint16(d) != 0x0003 || binary.LittleEndian.Uint16(d[2:]) != 8 {
		return nil, errf("%s: not binary XML", ManifestName)
	}
	var S []string
	var out []axmlAttr
	for off := 8; off+8 <= len(d); {
		t := binary.LittleEndian.Uint16(d[off:])
		csz := int(binary.LittleEndian.Uint32(d[off+4:]))
		if csz <= 0 {
			return nil, errf("%s: bad chunk size at %#x", ManifestName, off)
		}
		switch t {
		case 0x0001:
			var err error
			if S, err = axmlStrings(d, off); err != nil {
				return nil, err
			}
		case 0x0102:
			name := int(int32(binary.LittleEndian.Uint32(d[off+20:])))
			aoff := int(binary.LittleEndian.Uint16(d[off+24:]))
			asz := int(binary.LittleEndian.Uint16(d[off+26:]))
			acnt := int(binary.LittleEndian.Uint16(d[off+28:]))
			if name >= 0 && name < len(S) && S[name] == element {
				for i := 0; i < acnt; i++ {
					a := off + 16 + aoff + i*asz
					an := int(int32(binary.LittleEndian.Uint32(d[a+4:])))
					if an >= 0 && an < len(S) && S[an] == attr {
						out = append(out, axmlAttr{a + 16, d[a+15], binary.LittleEndian.Uint32(d[a+16:])})
					}
				}
			}
		}
		off += csz
	}
	return out, nil
}

// axmlTexts returns the file offsets of every text node's string index (ResXMLTree_cdataExt.data).
func axmlTexts(d []byte) ([]int, error) {
	if len(d) < 8 || binary.LittleEndian.Uint16(d) != 0x0003 {
		return nil, errf("%s: not binary XML", NSCName)
	}
	var out []int
	for off := 8; off+8 <= len(d); {
		t, csz := binary.LittleEndian.Uint16(d[off:]), int(binary.LittleEndian.Uint32(d[off+4:]))
		if csz < 8 || off+csz > len(d) {
			return nil, errf("%s: bad chunk size at %#x", NSCName, off)
		}
		if t == 0x0104 && csz >= 20 {
			out = append(out, off+16)
		}
		off += csz
	}
	return out, nil
}

// nscDomains are the domains the game's network_security_config.xml allows cleartext HTTP to, in file order.
var nscDomains = [2]string{"dmm.com", "dmm.co.jp"}

// patchNSC points the two cleartext domains of res/xml/network_security_config.xml at the server's host and at
// localhost (127.0.0.1 when the host is localhost: Android refuses a domain listed twice). The game then may use
// plain HTTP to our server only; before 2026-12-08 the manifest was pointed at app_network_security_config.xml,
// whose base-config allows cleartext to every host.
func patchNSC(d []byte, host string) ([]byte, error) {
	if host == "" || len(host) > 0x7f || strings.ContainsAny(host, "/:[] ") {
		return nil, errf("%s: %q is not a host name or IPv4 address", NSCName, host)
	}
	second := "localhost"
	if host == second {
		second = "127.0.0.1"
	}
	S, err := axmlStrings(d, 8)
	if err != nil {
		return nil, err
	}
	texts, err := axmlTexts(d)
	if err != nil {
		return nil, err
	}
	var got []string
	for _, p := range texts {
		if i := int(binary.LittleEndian.Uint32(d[p:])); i < len(S) {
			got = append(got, S[i])
		}
	}
	if len(got) != 2 || got[0] != nscDomains[0] || got[1] != nscDomains[1] {
		return nil, errf("%s: expected the domains %v, found %q", NSCName, nscDomains, got)
	}
	b, k1, err := axmlAppendString(d, host)
	if err != nil {
		return nil, err
	}
	b, k2, err := axmlAppendString(b, second)
	if err != nil {
		return nil, err
	}
	if texts, err = axmlTexts(b); err != nil || len(texts) != 2 {
		return nil, errf("%s: text nodes lost after the string pool grew", NSCName)
	}
	binary.LittleEndian.PutUint32(b[texts[0]:], uint32(k1))
	binary.LittleEndian.PutUint32(b[texts[1]:], uint32(k2))
	return b, nil
}

// nscHosts reads the two cleartext domains of a network_security_config.xml (for Verify).
func nscHosts(d []byte) ([]string, error) {
	S, err := axmlStrings(d, 8)
	if err != nil {
		return nil, err
	}
	texts, err := axmlTexts(d)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range texts {
		i := int(binary.LittleEndian.Uint32(d[p:]))
		if i >= len(S) {
			return nil, errf("%s: bad string index", NSCName)
		}
		out = append(out, S[i])
	}
	return out, nil
}

func dexCheckHeader(d []byte, what string) error {
	if len(d) < 0x70 || string(d[:4]) != "dex\n" {
		return errf("%s: not a dex file", what)
	}
	if int(binary.LittleEndian.Uint32(d[32:])) != len(d) {
		return errf("%s: file_size field disagrees", what)
	}
	if s := sha1.Sum(d[32:]); !bytes.Equal(d[12:32], s[:]) {
		return errf("%s: SHA-1 signature mismatch", what)
	}
	if binary.LittleEndian.Uint32(d[8:]) != adler32.Checksum(d[12:]) {
		return errf("%s: Adler-32 checksum mismatch", what)
	}
	return nil
}

func patchDex(p *Profile, data []byte) ([]byte, error) {
	if err := dexCheckHeader(data, "original "+DexName); err != nil {
		return nil, err
	}
	b := bytes.Clone(data)
	for _, d := range p.dex {
		if !bytes.Equal(b[d.off:d.off+len(d.old)], d.old) {
			return nil, errf("%s @%#x (%s): expected %x got %x", DexName, d.off, d.what, d.old, b[d.off:d.off+len(d.old)])
		}
		copy(b[d.off:], d.new)
	}
	s := sha1.Sum(b[32:])
	copy(b[12:32], s[:])
	binary.LittleEndian.PutUint32(b[8:], adler32.Checksum(b[12:]))
	if err := dexCheckHeader(b, "patched "+DexName); err != nil {
		return nil, err
	}
	return b, nil
}

// axmlAppendString adds s at the end of the manifest's string pool and returns the new document and
// the string's index. Existing indexes don't move, so nothing else needs renumbering (strings tied to
// attribute resource ids sit at the start of the pool).
func axmlAppendString(d []byte, s string) ([]byte, int, error) {
	off := 8
	if off+28 > len(d) || binary.LittleEndian.Uint16(d[off:]) != 0x0001 {
		return nil, 0, errf("%s: no string pool after the header", ManifestName)
	}
	le := binary.LittleEndian
	hsz := int(le.Uint16(d[off+2:]))
	csz := int(le.Uint32(d[off+4:]))
	n := int(le.Uint32(d[off+8:]))
	styles := int(le.Uint32(d[off+12:]))
	flags := le.Uint32(d[off+16:])
	so := int(le.Uint32(d[off+20:]))
	if styles != 0 {
		return nil, 0, errf("%s: string pool has styles", ManifestName)
	}
	var enc []byte
	if flags&0x100 != 0 { // UTF-8: UTF-16 length, byte length, bytes, NUL
		u16 := len([]rune(s))
		if u16 > 0x7f || len(s) > 0x7f {
			return nil, 0, errf("%s: string too long", ManifestName)
		}
		enc = append([]byte{byte(u16), byte(len(s))}, s...)
		enc = append(enc, 0)
	} else {
		r := []rune(s)
		enc = le.AppendUint16(nil, uint16(len(r)))
		for _, c := range r {
			enc = le.AppendUint16(enc, uint16(c))
		}
		enc = append(enc, 0, 0)
	}
	data := d[off+so : off+csz]
	var pool []byte
	pool = append(pool, d[off:off+hsz]...)
	pool = append(pool, d[off+hsz:off+hsz+4*n]...)
	pool = le.AppendUint32(pool, uint32(len(data)))
	pool = append(pool, data...)
	pool = append(pool, enc...)
	for len(pool)%4 != 0 {
		pool = append(pool, 0)
	}
	le.PutUint32(pool[4:], uint32(len(pool)))
	le.PutUint32(pool[8:], uint32(n+1))
	le.PutUint32(pool[20:], uint32(so+4))
	out := append(append(append([]byte{}, d[:off]...), pool...), d[off+csz:]...)
	le.PutUint32(out[4:], uint32(len(out)))
	return out, n, nil
}

// setApplicationClass points <application android:name> at class (for the server-in-the-APK build).
func setApplicationClass(d []byte, class string) ([]byte, error) {
	out, idx, err := axmlAppendString(d, class)
	if err != nil {
		return nil, err
	}
	hits, err := axmlFindAttr(out, "application", "name")
	if err != nil {
		return nil, err
	}
	if len(hits) != 1 || hits[0].dataType != 0x03 {
		return nil, errf("%s: expected one string <application android:name>, found %d", ManifestName, len(hits))
	}
	p := hits[0].pos
	binary.LittleEndian.PutUint32(out[p-8:], uint32(idx)) // rawValue
	binary.LittleEndian.PutUint32(out[p:], uint32(idx))   // typed value data
	return out, nil
}

// bootBuildDate splits boot.config around its buildDate value and returns the value for root.
// Unity extracts global-metadata.dat to Android/data/<package>/files/il2cpp/ and only extracts it again
// when buildDate (kept in il2cpp/unity.ver) changes: without a new buildDate a device keeps the server
// address of the first patched APK it ran.
func bootBuildDate(d []byte, root string) (pre []byte, old int64, post []byte, newDate int64, err error) {
	i := bytes.Index(d, []byte("\nbuildDate="))
	if i < 0 {
		return nil, 0, nil, 0, errf("%s: no buildDate line", BootName)
	}
	a := i + len("\nbuildDate=")
	b := bytes.IndexByte(d[a:], '\n')
	if b < 0 {
		return nil, 0, nil, 0, errf("%s: unterminated buildDate", BootName)
	}
	old, err = strconv.ParseInt(string(d[a:a+b]), 10, 64)
	if err != nil {
		return nil, 0, nil, 0, errf("%s: buildDate %q", BootName, d[a:a+b])
	}
	return d[:a], old, d[a+b:], old + 1 + int64(crc32.ChecksumIEEE([]byte(root))), nil
}

// UnityNames are the engine libraries, one per ABI.
var UnityNames = []string{"lib/arm64-v8a/libunity.so", "lib/armeabi-v7a/libunity.so"}

// unityOption is the start-up option behind CVE-2025-59489: in Unity before 2021.1.29f1, any app on the phone
// could start the game with -xrsdk-pre-init-library <path> and have it load that library as its own code.
const unityOption = "xrsdk-pre-init-library\x00" // with its end

// patchUnity makes the option impossible to give. Unity's own patcher for finished APKs changes the same byte (x to 8);
// 0xC0, which it uses for the mono option, can't come from another app at all: Java strings never encode to it
// before an 'r'. The game doesn't use the option (boot.config doesn't name it).
func patchUnity(d []byte) ([]byte, error) {
	name := []byte(unityOption)
	if n := bytes.Count(d, name); n != 1 {
		return nil, errf("libunity.so: %d copies of the option of CVE-2025-59489, expected 1", n)
	}
	out := bytes.Clone(d)
	out[bytes.Index(d, name)] = 0xC0
	return out, nil
}

func patchBootConfig(d []byte, root string) ([]byte, error) {
	pre, _, post, n, err := bootBuildDate(d, root)
	if err != nil {
		return nil, err
	}
	return append(append(append([]byte{}, pre...), strconv.FormatInt(n, 10)...), post...), nil
}

// addQueries declares packages in a <queries> element before <application>: from Android 11, an app sees
// (and may look up) only the other packages it names there. The server-in-the-APK build names the data
// apps (DataPackages). It is no permission and changes nothing else.
func addQueries(d []byte, pkgs []string) ([]byte, error) {
	S, err := axmlStrings(d, 8)
	if err != nil {
		return nil, err
	}
	out := d
	index := func(s string) (uint32, error) {
		for i, x := range S {
			if x == s {
				return uint32(i), nil
			}
		}
		var i int
		var err error
		if out, i, err = axmlAppendString(out, s); err != nil {
			return 0, err
		}
		S = append(S, s)
		return uint32(i), nil
	}
	qi, err := index("queries")
	if err != nil {
		return nil, err
	}
	pi, err := index("package")
	if err != nil {
		return nil, err
	}
	var pkgIdx []uint32
	for _, p := range pkgs {
		i, err := index(p)
		if err != nil {
			return nil, err
		}
		pkgIdx = append(pkgIdx, i)
	}
	hits, err := axmlFindAttr(out, "application", "name")
	if err != nil {
		return nil, err
	}
	if len(hits) != 1 {
		return nil, errf("%s: expected one <application android:name>, found %d", ManifestName, len(hits))
	}
	le := binary.LittleEndian
	a := hits[0].pos - 16 // the attribute record: namespace, name, raw value, Res_value
	nsIdx, nameIdx := le.Uint32(out[a:]), le.Uint32(out[a+4:])
	app := -1 // the <application> start element
	for off := 8; off+8 <= len(out); {
		t, csz := le.Uint16(out[off:]), int(le.Uint32(out[off+4:]))
		if csz <= 0 {
			return nil, errf("%s: bad chunk size at %#x", ManifestName, off)
		}
		if t == 0x0102 && off < a && a < off+csz {
			app = off
			break
		}
		off += csz
	}
	if app < 0 {
		return nil, errf("%s: no <application> element", ManifestName)
	}
	line := le.Uint32(out[app+8:])
	const none = 0xFFFFFFFF
	node := func(typ uint16, size int, name uint32) []byte {
		var c []byte
		c = le.AppendUint16(c, typ)
		c = le.AppendUint16(c, 16)
		c = le.AppendUint32(c, uint32(size))
		c = le.AppendUint32(c, line)
		c = le.AppendUint32(c, none)
		c = le.AppendUint32(c, none)
		return le.AppendUint32(c, name)
	}
	start := func(name uint32, attrs int) []byte {
		c := node(0x0102, 36+20*attrs, name)
		c = le.AppendUint16(c, 20)
		c = le.AppendUint16(c, 20)
		c = le.AppendUint16(c, uint16(attrs))
		return append(c, 0, 0, 0, 0, 0, 0)
	}
	q := start(qi, 0)
	for _, p := range pkgIdx {
		q = append(q, start(pi, 1)...)
		q = le.AppendUint32(q, nsIdx)
		q = le.AppendUint32(q, nameIdx)
		q = le.AppendUint32(q, p)
		q = le.AppendUint16(q, 8)
		q = append(q, 0, 0x03)
		q = le.AppendUint32(q, p)
		q = append(q, node(0x0103, 24, pi)...)
	}
	q = append(q, node(0x0103, 24, qi)...)
	res := append(append(append([]byte{}, out[:app]...), q...), out[app:]...)
	le.PutUint32(res[4:], uint32(len(res)))
	return res, nil
}

// standaloneManifest is the manifest of the server-in-the-APK build.
func standaloneManifest(d []byte) ([]byte, error) {
	m, err := setApplicationClass(d, AppClass)
	if err != nil {
		return nil, err
	}
	return addQueries(m, DataPackages)
}
