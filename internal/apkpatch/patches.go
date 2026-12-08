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
	"strings"
)

// Entry names of the patched files.
const (
	LibName      = "lib/arm64-v8a/libil2cpp.so"
	MetaName     = "assets/bin/Data/Managed/Metadata/global-metadata.dat"
	ManifestName = "AndroidManifest.xml"
	DexName      = "classes.dex"

	DefaultRoot = "http://10.0.2.2:8080"
)

var (
	libOld  = []byte{0x29, 0x00, 0x80, 0x52} // mov w9, #1 (AuthenticationType.DMM)
	libNew  = []byte{0x49, 0x00, 0x80, 0x52} // mov w9, #2 (AuthenticationType.Guest)
	metaOld = []byte("https://game.grisaia-barcarolle.jp")
)

const (
	nscOld = 0x7F120002 // @xml/network_security_config (cleartext only for dmm.com / dmm.co.jp)
	nscNew = 0x7F120000 // @xml/app_network_security_config (base-config cleartext allowed)
)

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

func patchManifest(data []byte) ([]byte, error) {
	hits, err := axmlFindAttr(data, "application", "networkSecurityConfig")
	if err != nil {
		return nil, err
	}
	if len(hits) != 1 {
		return nil, errf("%s: expected 1 <application networkSecurityConfig>, found %d", ManifestName, len(hits))
	}
	h := hits[0]
	if h.dataType != 0x01 || h.data != nscOld {
		return nil, errf("%s: networkSecurityConfig is type %#x value %#x, expected reference %#x",
			ManifestName, h.dataType, h.data, nscOld)
	}
	b := bytes.Clone(data)
	binary.LittleEndian.PutUint32(b[h.pos:], nscNew)
	return b, nil
}

// ---------------------------------------------------------------------------- classes.dex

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
