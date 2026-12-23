// Package unity reads and writes the game's Unity asset bundles: the UnityFS container (bundle.go, lz4.go),
// the serialized file inside it (serialized.go) and the objects' type trees (typetree.go). It knows only what
// the game's bundles use (Unity 2021.1.28f1: container version 6 or 7 without encryption, LZ4 or stored,
// serialized file version 22, little endian, type trees on) and refuses anything else.
//
// The files come from the player's own copy of the game, but may be damaged: every size and offset is
// checked, and the parsers return an error, never a panic (FuzzOpen).
package unity

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// Container flags (the header's and each block's low 6 bits are the compression).
const (
	compMask     = 0x3F
	compNone     = 0
	compLZ4      = 2
	compLZ4HC    = 3
	flagCombined = 0x40  // the block list includes the directory
	flagAtEnd    = 0x80  // the block list is at the end of the file
	flagEncrypt  = 0x200 // in this Unity version; later ones use it for padding

	blockSize = 128 << 10 // LZ4 blocks
	maxFile   = 1 << 30   // a bundle's unpacked size; the game's largest is far below
)

type block struct {
	usize, csize uint32
	flags        uint16
	off, uoff    int64 // where it starts in the file and in the unpacked data
}

// Node is one file inside a bundle.
type Node struct {
	Name  string
	Flags uint32
	off   int64
	size  int64
	data  []byte // set by a caller building a bundle, or read by Bundle.Read
	have  bool
}

// NewNode is a file for a bundle to be written.
func NewNode(name string, flags uint32, data []byte) *Node {
	return &Node{Name: name, Flags: flags, data: data, size: int64(len(data)), have: true}
}

// Bundle is an open asset bundle. Its files are unpacked when they are read, so listing a bundle's objects
// doesn't touch its textures.
type Bundle struct {
	Version        uint32
	Player, Engine string
	Flags          uint32 // header
	BlockFlags     uint16 // of the first block
	Nodes          []*Node
	r              io.ReaderAt
	blocks         []block
	usize          int64
	last           int // the block held in lastData, -1 if none
	lastData       []byte
}

var errShort = errors.New("the bundle ends too early")

// guard turns a parser panic (a bad offset caught by Go's bounds checks) into an error.
func guard(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("damaged bundle: %v", r)
	}
}

// Open reads a bundle's header and directory. r must stay open while its files are read.
func Open(r io.ReaderAt, size int64) (b *Bundle, err error) {
	defer guard(&err)
	head := make([]byte, min(size, 256))
	if _, err := r.ReadAt(head, 0); err != nil && err != io.EOF {
		return nil, err
	}
	d := &dec{b: head, big: true}
	if s := d.cstr(); s != "UnityFS" {
		return nil, errors.New("not a UnityFS bundle")
	}
	b = &Bundle{r: r, last: -1}
	b.Version = d.u32()
	b.Player, b.Engine = d.cstr(), d.cstr()
	if b.Version != 6 && b.Version != 7 {
		return nil, fmt.Errorf("container version %d isn't supported", b.Version)
	}
	total := d.i64()
	csize, usize := int64(d.u32()), int64(d.u32())
	b.Flags = d.u32()
	if b.Version >= 7 {
		d.align(16)
	}
	if total != size {
		return nil, fmt.Errorf("the bundle is %d bytes, its header says %d", size, total)
	}
	if b.Flags&flagEncrypt != 0 || b.Flags&flagCombined == 0 {
		return nil, fmt.Errorf("container flags %#x aren't supported", b.Flags)
	}
	start := int64(d.p)
	infoOff, dataOff := start, start+csize
	if b.Flags&flagAtEnd != 0 {
		infoOff, dataOff = size-csize, start
	}
	if csize > size-start || infoOff < start || usize > 64<<20 {
		return nil, errShort
	}
	raw := make([]byte, csize)
	if _, err := r.ReadAt(raw, infoOff); err != nil && err != io.EOF {
		return nil, err
	}
	info, err := unpack(raw, int(usize), b.Flags)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	d = &dec{b: info, big: true}
	d.bytes(16) // a hash Unity leaves at zero
	n := d.count(10)
	for i := 0; i < n; i++ {
		bl := block{usize: d.u32(), csize: d.u32(), flags: d.u16(), off: dataOff, uoff: b.usize}
		dataOff += int64(bl.csize)
		b.usize += int64(bl.usize)
		if dataOff > size || b.usize > maxFile {
			return nil, errShort
		}
		b.blocks = append(b.blocks, bl)
	}
	if n > 0 {
		b.BlockFlags = b.blocks[0].flags
	}
	n = d.count(21)
	for i := 0; i < n; i++ {
		nd := &Node{off: d.i64(), size: d.i64(), Flags: d.u32(), Name: d.cstr()}
		if nd.off < 0 || nd.size < 0 || nd.size > b.usize || nd.off > b.usize-nd.size {
			return nil, errShort
		}
		b.Nodes = append(b.Nodes, nd)
	}
	return b, nil
}

// OpenFile opens the bundle at path into memory.
func OpenFile(path string) (*Bundle, error) {
	d, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Open(bytes.NewReader(d), int64(len(d)))
}

// Read returns a file's contents. The caller must not change them.
func (b *Bundle) Read(n *Node) ([]byte, error) {
	if n.have {
		return n.data, nil
	}
	out := make([]byte, 0, n.size)
	for i, bl := range b.blocks {
		from, to := max(n.off, bl.uoff), min(n.off+n.size, bl.uoff+int64(bl.usize))
		if from >= to {
			continue
		}
		if bl.flags&compMask == compNone { // stored: only the part needed
			if bl.csize != bl.usize {
				return nil, errShort
			}
			at := len(out)
			out = out[:at+int(to-from)]
			if _, err := b.r.ReadAt(out[at:], bl.off+from-bl.uoff); err != nil && err != io.EOF {
				return nil, err
			}
			continue
		}
		if b.last != i { // neighbouring files share a block
			raw := make([]byte, bl.csize)
			if _, err := b.r.ReadAt(raw, bl.off); err != nil && err != io.EOF {
				return nil, err
			}
			u, err := unpack(raw, int(bl.usize), uint32(bl.flags))
			if err != nil {
				return nil, fmt.Errorf("block %d: %w", i, err)
			}
			b.last, b.lastData = i, u
		}
		out = append(out, b.lastData[from-bl.uoff:to-bl.uoff]...)
	}
	if int64(len(out)) != n.size {
		return nil, errShort
	}
	n.data, n.have = out, true
	return out, nil
}

func unpack(raw []byte, usize int, flags uint32) ([]byte, error) {
	switch c := flags & compMask; c {
	case compNone:
		if len(raw) != usize {
			return nil, errShort
		}
		return raw, nil
	case compLZ4, compLZ4HC:
		return lz4Unpack(raw, usize)
	default:
		return nil, fmt.Errorf("compression %d isn't supported", c)
	}
}

func pack(raw []byte, flags uint32) ([]byte, error) {
	switch c := flags & compMask; c {
	case compNone:
		return raw, nil
	case compLZ4, compLZ4HC:
		return lz4Pack(raw), nil
	default:
		return nil, fmt.Errorf("compression %d isn't supported", c)
	}
}

// Bytes writes the bundle with its own header and block flags.
func (b *Bundle) Bytes() ([]byte, error) {
	var data []byte
	dir := &enc{big: true}
	for _, n := range b.Nodes {
		d, err := b.Read(n)
		if err != nil {
			return nil, err
		}
		dir.i64(int64(len(data)))
		dir.i64(int64(len(d)))
		dir.u32(n.Flags)
		dir.cstr(n.Name)
		data = append(data, d...)
	}
	info := &enc{big: true}
	info.b = append(info.b, make([]byte, 16)...)
	comp := uint32(b.BlockFlags) & compMask
	var body []byte
	if comp == compNone {
		info.u32(1)
		info.u32(uint32(len(data)))
		info.u32(uint32(len(data)))
		info.u16(b.BlockFlags)
		body = data
	} else {
		info.u32(uint32((len(data) + blockSize - 1) / blockSize))
		for p := 0; p < len(data); p += blockSize {
			chunk := data[p:min(p+blockSize, len(data))]
			c, err := pack(chunk, comp)
			if err != nil {
				return nil, err
			}
			fl := b.BlockFlags
			if len(c) >= len(chunk) { // doesn't shrink: stored
				c, fl = chunk, fl&^compMask
			}
			info.u32(uint32(len(chunk)))
			info.u32(uint32(len(c)))
			info.u16(fl)
			body = append(body, c...)
		}
	}
	info.u32(uint32(len(b.Nodes)))
	info.b = append(info.b, dir.b...)
	pinfo, err := pack(info.b, b.Flags)
	if err != nil {
		return nil, err
	}
	w := &enc{big: true}
	w.cstr("UnityFS")
	w.u32(b.Version)
	w.cstr(b.Player)
	w.cstr(b.Engine)
	sizeAt := len(w.b)
	w.i64(0)
	w.u32(uint32(len(pinfo)))
	w.u32(uint32(len(info.b)))
	w.u32(b.Flags)
	if b.Version >= 7 {
		w.align(16)
	}
	if b.Flags&flagAtEnd != 0 {
		w.b = append(append(w.b, body...), pinfo...)
	} else {
		w.b = append(append(w.b, pinfo...), body...)
	}
	binary.BigEndian.PutUint64(w.b[sizeAt:], uint64(len(w.b)))
	return w.b, nil
}
