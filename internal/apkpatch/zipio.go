package apkpatch

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"io"
	"strings"
)

// entry is one zip entry, read straight from the central directory so every field the original
// carries (version made by, flags, internal attributes...) is written back as it was.
type entry struct {
	name         string
	nameRaw      []byte
	madeBy       uint16 // create_version | create_system << 8
	extractVer   uint16
	flags        uint16
	method       uint16
	dtime, ddate uint16
	crc          uint32
	csize, usize uint32
	internalAttr uint16
	externalAttr uint32
	localOff     uint32
	raw          []byte // compressed bytes as stored
	data         []byte // uncompressed
}

type zipFile struct {
	b                     []byte
	entries               []*entry
	eocdPos, cdOff, cdLen int
}

func findEOCD(b []byte) (pos, cdOff, cdSize int, err error) {
	lo := len(b) - 65557
	if lo < 0 {
		lo = 0
	}
	pos = bytes.LastIndex(b[lo:], []byte("PK\x05\x06"))
	if pos < 0 {
		return 0, 0, 0, errf("no EOCD")
	}
	pos += lo
	if pos+22 > len(b) {
		return 0, 0, 0, errf("truncated EOCD")
	}
	cdSize = int(binary.LittleEndian.Uint32(b[pos+12:]))
	cdOff = int(binary.LittleEndian.Uint32(b[pos+16:]))
	return pos, cdOff, cdSize, nil
}

// maxUnzipped bounds the unpacked size of all entries together (v1.23.0's APK: 144 MB).
const maxUnzipped = 2 << 30

// readZip parses an APK and inflates every entry, checking its CRC.
func readZip(b []byte) (*zipFile, error) {
	pos, cdOff, cdSize, err := findEOCD(b)
	if err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint16(b[pos+10:]))
	z := &zipFile{b: b, eocdPos: pos, cdOff: cdOff, cdLen: cdSize}
	p := cdOff
	var total int64
	for i := 0; i < n; i++ {
		if p+46 > len(b) || binary.LittleEndian.Uint32(b[p:]) != 0x02014B50 {
			return nil, errf("bad central directory entry %d", i)
		}
		le := binary.LittleEndian
		e := &entry{
			madeBy: le.Uint16(b[p+4:]), extractVer: le.Uint16(b[p+6:]), flags: le.Uint16(b[p+8:]),
			method: le.Uint16(b[p+10:]), dtime: le.Uint16(b[p+12:]), ddate: le.Uint16(b[p+14:]),
			crc: le.Uint32(b[p+16:]), csize: le.Uint32(b[p+20:]), usize: le.Uint32(b[p+24:]),
			internalAttr: le.Uint16(b[p+36:]), externalAttr: le.Uint32(b[p+38:]), localOff: le.Uint32(b[p+42:]),
		}
		nl, xl, cl := int(le.Uint16(b[p+28:])), int(le.Uint16(b[p+30:])), int(le.Uint16(b[p+32:]))
		if p+46+nl+xl+cl > len(b) {
			return nil, errf("bad central directory entry %d", i)
		}
		e.nameRaw = bytes.Clone(b[p+46 : p+46+nl])
		e.name = string(e.nameRaw)
		p += 46 + nl + xl + cl
		lo := int(e.localOff)
		if lo+30 > len(b) || le.Uint32(b[lo:]) != 0x04034B50 {
			return nil, errf("bad local header for %s", e.name)
		}
		start := lo + 30 + int(le.Uint16(b[lo+26:])) + int(le.Uint16(b[lo+28:]))
		if int64(start)+int64(e.csize) > int64(len(b)) {
			return nil, errf("%s: data past the end of the file", e.name)
		}
		if total += int64(e.usize); total > maxUnzipped {
			return nil, errf("entries add up to more than %d bytes unpacked: not an APK this program can patch", int64(maxUnzipped))
		}
		e.raw = b[start : start+int(e.csize)]
		switch e.method {
		case 0:
			e.data = e.raw
		case 8:
			// at most the declared size (+1 to notice more): a crafted entry can't inflate without bound
			d, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(e.raw)), int64(e.usize)+1))
			if err != nil {
				return nil, errf("%s: inflate: %v", e.name, err)
			}
			e.data = d
		default:
			return nil, errf("%s: unsupported method %d", e.name, e.method)
		}
		if uint32(len(e.data)) != e.usize || crc32.ChecksumIEEE(e.data) != e.crc {
			return nil, errf("%s: CRC or size mismatch", e.name)
		}
		z.entries = append(z.entries, e)
	}
	return z, nil
}

func (z *zipFile) get(name string) *entry {
	for _, e := range z.entries {
		if e.name == name {
			return e
		}
	}
	return nil
}

// dataOffset is where an entry's stored bytes start in the file.
func (z *zipFile) dataOffset(e *entry) int {
	lo := int(e.localOff)
	return lo + 30 + int(binary.LittleEndian.Uint16(z.b[lo+26:])) + int(binary.LittleEndian.Uint16(z.b[lo+28:]))
}

func isSignatureFile(name string) bool {
	if !strings.HasPrefix(name, "META-INF/") || strings.Contains(name[9:], "/") {
		return false
	}
	base := strings.ToUpper(name[9:])
	return base == "MANIFEST.MF" || strings.HasPrefix(base, "SIG-") ||
		strings.HasSuffix(base, ".SF") || strings.HasSuffix(base, ".RSA") ||
		strings.HasSuffix(base, ".DSA") || strings.HasSuffix(base, ".EC")
}

func deflate(data []byte) []byte {
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestCompression)
	w.Write(data)
	w.Close()
	return buf.Bytes()
}

// writeZip lays the entries out as tools/patch_client.py does: sizes and CRC in the local header (no data
// descriptor), stored entries aligned to 4 bytes (4096 for .so) with the 0xD935 extra field zipalign -p uses.
func writeZip(entries []*entry) []byte {
	var out, central bytes.Buffer
	le := binary.LittleEndian
	for _, e := range entries {
		flags := e.flags &^ 0x0008
		crc := crc32.ChecksumIEEE(e.data)
		var extra []byte
		if e.method == 0 {
			align := 4
			if strings.HasSuffix(e.name, ".so") {
				align = 4096
			}
			dataOff := out.Len() + 30 + len(e.nameRaw)
			if dataOff%align != 0 {
				elen := 6
				for (dataOff+elen)%align != 0 {
					elen++
				}
				extra = make([]byte, elen)
				le.PutUint16(extra, 0xD935)
				le.PutUint16(extra[2:], uint16(elen-4))
				le.PutUint16(extra[4:], uint16(align))
			}
		}
		localOff := uint32(out.Len())
		h := make([]byte, 30)
		le.PutUint32(h, 0x04034B50)
		le.PutUint16(h[4:], e.extractVer)
		le.PutUint16(h[6:], flags)
		le.PutUint16(h[8:], e.method)
		le.PutUint16(h[10:], e.dtime)
		le.PutUint16(h[12:], e.ddate)
		le.PutUint32(h[14:], crc)
		le.PutUint32(h[18:], uint32(len(e.raw)))
		le.PutUint32(h[22:], uint32(len(e.data)))
		le.PutUint16(h[26:], uint16(len(e.nameRaw)))
		le.PutUint16(h[28:], uint16(len(extra)))
		out.Write(h)
		out.Write(e.nameRaw)
		out.Write(extra)
		out.Write(e.raw)
		c := make([]byte, 46)
		le.PutUint32(c, 0x02014B50)
		le.PutUint16(c[4:], e.madeBy)
		le.PutUint16(c[6:], e.extractVer)
		le.PutUint16(c[8:], flags)
		le.PutUint16(c[10:], e.method)
		le.PutUint16(c[12:], e.dtime)
		le.PutUint16(c[14:], e.ddate)
		le.PutUint32(c[16:], crc)
		le.PutUint32(c[20:], uint32(len(e.raw)))
		le.PutUint32(c[24:], uint32(len(e.data)))
		le.PutUint16(c[28:], uint16(len(e.nameRaw)))
		le.PutUint16(c[36:], e.internalAttr)
		le.PutUint32(c[38:], e.externalAttr)
		le.PutUint32(c[42:], localOff)
		central.Write(c)
		central.Write(e.nameRaw)
	}
	cdOff := out.Len()
	out.Write(central.Bytes())
	eocd := make([]byte, 22)
	le.PutUint32(eocd, 0x06054B50)
	le.PutUint16(eocd[8:], uint16(len(entries)))
	le.PutUint16(eocd[10:], uint16(len(entries)))
	le.PutUint32(eocd[12:], uint32(central.Len()))
	le.PutUint32(eocd[16:], uint32(cdOff))
	out.Write(eocd)
	return out.Bytes()
}
