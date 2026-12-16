package apkpatch

// Data apps: code-free APKs that carry the game's bundles, so a phone gets them without a network or a
// cable. Android 11+ lets no other app write into the game's Android/data folder, but any app may read
// an installed app's APK. The game (the server inside it) finds the data apps through PackageManager
// (DataPackages, declared in its manifest's <queries>), copies their bundles into its Unity cache, and
// the player uninstalls them afterwards.
//
// A data app is written as a stream (each part is up to about 1.9 GB): entries stored as they are (the
// bundles are compressed already), CRCs patched in afterwards, then signed v1 and v2 from the file.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sort"
	"strings"
)

// DataPackages are the data apps' package names, in order. The game's manifest declares them all, and
// its start-up code passes each one installed to the server.
var DataPackages = []string{"barcarolle.data1", "barcarolle.data2", "barcarolle.data3", "barcarolle.data4"}

// DataPrefix is where a data app keeps the bundles: DataPrefix + "<bundle name>/<hash128>".
const DataPrefix = "assets/bundles/"

// MaxDataPart is the most a data app may hold: under 2 GB, which chat apps and cloud drives commonly
// accept for one file, and far from the 4 GB a zip can address without Zip64.
const MaxDataPart = 1900 << 20

// DataFile is one file in a data app.
type DataFile struct {
	Name string // path in the APK
	Path string // file to read it from
	Size int64
}

// DataApp describes one data app.
type DataApp struct {
	Package, Label string
	VersionCode    int
	Files          []DataFile
}

const (
	attrLabel            = 0x01010001
	attrHasCode          = 0x0101000c
	attrMinSdkVersion    = 0x0101020c
	attrVersionCode      = 0x0101021b
	attrVersionName      = 0x0101021c
	attrTargetSdkVersion = 0x01010270
	androidNS            = "http://schemas.android.com/apk/res/android"
)

// dataManifest is the binary AndroidManifest.xml of a data app:
//
//	<manifest package=PKG android:versionCode=N android:versionName="N">
//	    <uses-sdk android:minSdkVersion="23" android:targetSdkVersion="30"/>
//	    <application android:label=LABEL android:hasCode="false"/>
//	</manifest>
func dataManifest(pkg, label string, versionCode int) []byte {
	// Attribute names tied to resource ids come first in the pool, in the resource map's order.
	ids := []uint32{attrLabel, attrHasCode, attrMinSdkVersion, attrVersionCode, attrVersionName, attrTargetSdkVersion}
	strs := []string{"label", "hasCode", "minSdkVersion", "versionCode", "versionName", "targetSdkVersion",
		"android", androidNS, "package", "manifest", "uses-sdk", "application", pkg, fmt.Sprint(versionCode), label}
	idx := map[string]uint32{}
	for i, s := range strs {
		idx[s] = uint32(i)
	}
	le := binary.LittleEndian
	var pool []byte
	var offs []uint32
	for _, s := range strs {
		offs = append(offs, uint32(len(pool)))
		r := []rune(s)
		pool = le.AppendUint16(pool, uint16(len(r)))
		for _, c := range r {
			pool = le.AppendUint16(pool, uint16(c))
		}
		pool = append(pool, 0, 0)
	}
	for len(pool)%4 != 0 {
		pool = append(pool, 0)
	}
	var sp []byte
	sp = le.AppendUint16(sp, 0x0001)
	sp = le.AppendUint16(sp, 28)
	sp = le.AppendUint32(sp, uint32(28+4*len(strs)+len(pool)))
	sp = le.AppendUint32(sp, uint32(len(strs)))
	sp = le.AppendUint32(sp, 0) // styles
	sp = le.AppendUint32(sp, 0) // flags: UTF-16
	sp = le.AppendUint32(sp, uint32(28+4*len(strs)))
	sp = le.AppendUint32(sp, 0)
	for _, o := range offs {
		sp = le.AppendUint32(sp, o)
	}
	sp = append(sp, pool...)

	var rm []byte
	rm = le.AppendUint16(rm, 0x0180)
	rm = le.AppendUint16(rm, 8)
	rm = le.AppendUint32(rm, uint32(8+4*len(ids)))
	for _, id := range ids {
		rm = le.AppendUint32(rm, id)
	}

	const none = 0xFFFFFFFF
	node := func(typ uint16, size int, line uint32, a, b uint32) []byte {
		var c []byte
		c = le.AppendUint16(c, typ)
		c = le.AppendUint16(c, 16)
		c = le.AppendUint32(c, uint32(size))
		c = le.AppendUint32(c, line)
		c = le.AppendUint32(c, none) // comment
		c = le.AppendUint32(c, a)
		return le.AppendUint32(c, b)
	}
	type attr struct {
		ns, name, raw uint32
		typ           byte
		data          uint32
	}
	str := func(name, v string) attr { return attr{idx[androidNS], idx[name], idx[v], 0x03, idx[v]} }
	num := func(name string, v int) attr { return attr{idx[androidNS], idx[name], none, 0x10, uint32(v)} }
	start := func(line uint32, name string, attrs ...attr) []byte {
		c := node(0x0102, 36+20*len(attrs), line, none, idx[name])
		c = le.AppendUint16(c, 20)
		c = le.AppendUint16(c, 20)
		c = le.AppendUint16(c, uint16(len(attrs)))
		c = append(c, 0, 0, 0, 0, 0, 0) // id, class and style attribute indexes
		for _, a := range attrs {
			c = le.AppendUint32(c, a.ns)
			c = le.AppendUint32(c, a.name)
			c = le.AppendUint32(c, a.raw)
			c = le.AppendUint16(c, 8)
			c = append(c, 0, a.typ)
			c = le.AppendUint32(c, a.data)
		}
		return c
	}
	end := func(line uint32, name string) []byte { return node(0x0103, 24, line, none, idx[name]) }

	var body []byte
	body = append(body, sp...)
	body = append(body, rm...)
	body = append(body, node(0x0100, 24, 1, idx["android"], idx[androidNS])...)
	// Attributes with resource ids sorted by id, then the rest, as aapt writes them.
	body = append(body, start(1, "manifest", num("versionCode", versionCode), str("versionName", fmt.Sprint(versionCode)),
		attr{none, idx["package"], idx[pkg], 0x03, idx[pkg]})...)
	body = append(body, start(2, "uses-sdk", num("minSdkVersion", 23), num("targetSdkVersion", 30))...)
	body = append(body, end(2, "uses-sdk")...)
	body = append(body, start(3, "application", str("label", label),
		attr{idx[androidNS], idx["hasCode"], none, 0x12, 0})...)
	body = append(body, end(3, "application")...)
	body = append(body, end(4, "manifest")...)
	body = append(body, node(0x0101, 24, 4, idx["android"], idx[androidNS])...)

	var out []byte
	out = le.AppendUint16(out, 0x0003)
	out = le.AppendUint16(out, 8)
	out = le.AppendUint32(out, uint32(8+len(body)))
	return append(out, body...)
}

// countWriter counts what it writes.
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type dataEntry struct {
	name         string
	method       uint16
	crc          uint32
	csize, usize int64
	localOff     int64
	digest       string // base64 SHA-256 (v1 signature)
	patchCRC     bool   // CRC written as 0 in the local header, patched in afterwards
}

// BuildDataApp writes a data app to out (via out+".tmp"), signed with k.
func BuildDataApp(out string, app DataApp, k *Key) (err error) {
	var total int64
	for _, f := range app.Files {
		if !strings.HasPrefix(f.Name, DataPrefix) || strings.Contains(f.Name, `\`) || strings.Contains(f.Name, "..") {
			return errf("data app: bad entry name %q", f.Name)
		}
		total += f.Size
	}
	if total > MaxDataPart {
		return errf("data app %s: %d bytes, more than %d", app.Package, total, MaxDataPart)
	}
	if len(app.Files)+4 > 0xFFFF {
		return errf("data app %s: too many files", app.Package)
	}
	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	w := &countWriter{w: bw}
	le := binary.LittleEndian
	var entries []*dataEntry

	header := func(e *dataEntry, extra []byte) {
		h := make([]byte, 30)
		le.PutUint32(h, 0x04034B50)
		le.PutUint16(h[4:], 20)
		le.PutUint16(h[8:], e.method)
		le.PutUint16(h[12:], 0x0021) // 1980-01-01: the same bytes on every build
		le.PutUint32(h[14:], e.crc)
		le.PutUint32(h[18:], uint32(e.csize))
		le.PutUint32(h[22:], uint32(e.usize))
		le.PutUint16(h[26:], uint16(len(e.name)))
		le.PutUint16(h[28:], uint16(len(extra)))
		w.Write(h)
		io.WriteString(w, e.name)
		w.Write(extra)
	}
	small := func(name string, data []byte, compress bool) {
		e := &dataEntry{name: name, crc: crc32.ChecksumIEEE(data), usize: int64(len(data)), localOff: w.n}
		raw := data
		if compress {
			e.method, raw = 8, deflate(data)
		}
		e.csize = int64(len(raw))
		h := sha256.Sum256(data)
		e.digest = base64.StdEncoding.EncodeToString(h[:])
		header(e, nil)
		w.Write(raw)
		entries = append(entries, e)
	}

	small(ManifestName, dataManifest(app.Package, app.Label, app.VersionCode), true)
	files := append([]DataFile(nil), app.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, df := range files {
		e := &dataEntry{name: df.Name, csize: df.Size, usize: df.Size, localOff: w.n, patchCRC: true}
		var extra []byte // align the data to 4 bytes, as zipalign does
		if d := (w.n + 30 + int64(len(e.name))) % 4; d != 0 {
			n := 6
			for (w.n+30+int64(len(e.name))+int64(n))%4 != 0 {
				n++
			}
			extra = make([]byte, n)
			le.PutUint16(extra, 0xD935)
			le.PutUint16(extra[2:], uint16(n-4))
			le.PutUint16(extra[4:], 4)
		}
		header(e, extra)
		in, err := os.Open(df.Path)
		if err != nil {
			return err
		}
		c, s := crc32.NewIEEE(), sha256.New()
		n, err := io.Copy(io.MultiWriter(w, c, s), io.LimitReader(in, df.Size+1))
		in.Close()
		if err != nil {
			return err
		}
		if n != df.Size {
			return errf("%s: %d bytes, expected %d (changed while being packed?)", df.Path, n, df.Size)
		}
		e.crc, e.digest = c.Sum32(), base64.StdEncoding.EncodeToString(s.Sum(nil))
		entries = append(entries, e)
	}

	var names, digests []string
	for _, e := range entries {
		names, digests = append(names, e.name), append(digests, e.digest)
	}
	mf, sf := v1TextDigests(names, digests)
	small("META-INF/MANIFEST.MF", mf, true)
	small("META-INF/CERT.SF", sf, true)
	small("META-INF/CERT.RSA", pkcs7Detached(k, sf), true)

	if err := bw.Flush(); err != nil {
		return err
	}
	cdOff := w.n
	for _, e := range entries {
		if e.patchCRC {
			if _, err := f.WriteAt(le.AppendUint32(nil, e.crc), e.localOff+14); err != nil {
				return err
			}
		}
	}
	var cd bytes.Buffer
	for _, e := range entries {
		c := make([]byte, 46)
		le.PutUint32(c, 0x02014B50)
		le.PutUint16(c[4:], 20)
		le.PutUint16(c[6:], 20)
		le.PutUint16(c[10:], e.method)
		le.PutUint16(c[14:], 0x0021)
		le.PutUint32(c[16:], e.crc)
		le.PutUint32(c[20:], uint32(e.csize))
		le.PutUint32(c[24:], uint32(e.usize))
		le.PutUint16(c[28:], uint16(len(e.name)))
		le.PutUint32(c[42:], uint32(e.localOff))
		cd.Write(c)
		cd.WriteString(e.name)
	}
	eocd := make([]byte, 22)
	le.PutUint32(eocd, 0x06054B50)
	le.PutUint16(eocd[8:], uint16(len(entries)))
	le.PutUint16(eocd[10:], uint16(len(entries)))
	le.PutUint32(eocd[12:], uint32(cd.Len()))
	le.PutUint32(eocd[16:], uint32(cdOff))

	var d v2Digest
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := d.section(bufio.NewReaderSize(io.LimitReader(f, cdOff), 1<<20)); err != nil {
		return err
	}
	d.section(bytes.NewReader(cd.Bytes()))
	d.section(bytes.NewReader(eocd))
	block := v2Block(d.sum(), k)
	if cdOff+int64(len(block))+int64(cd.Len())+22 >= 1<<32 {
		return errf("data app %s: over 4 GB", app.Package)
	}
	le.PutUint32(eocd[16:], uint32(cdOff+int64(len(block))))
	if _, err := f.Seek(cdOff, io.SeekStart); err != nil {
		return err
	}
	for _, b := range [][]byte{block, cd.Bytes(), eocd} {
		if _, err := f.Write(b); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, out)
}
