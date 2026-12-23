package unity

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
)

// dec reads b from p on. Reading past the end panics; the exported functions turn that into an error (guard).
type dec struct {
	b   []byte
	p   int
	big bool
}

func (d *dec) bytes(n int) []byte {
	if n < 0 || n > len(d.b)-d.p {
		panic(errShort)
	}
	d.p += n
	return d.b[d.p-n : d.p : d.p]
}

func (d *dec) order() binary.ByteOrder {
	if d.big {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

func (d *dec) u8() byte    { return d.bytes(1)[0] }
func (d *dec) u16() uint16 { return d.order().Uint16(d.bytes(2)) }
func (d *dec) u32() uint32 { return d.order().Uint32(d.bytes(4)) }
func (d *dec) u64() uint64 { return d.order().Uint64(d.bytes(8)) }
func (d *dec) i32() int    { return int(int32(d.u32())) }
func (d *dec) i64() int64  { return int64(d.u64()) }

func (d *dec) cstr() string {
	i := bytes.IndexByte(d.b[d.p:], 0)
	if i < 0 {
		panic(errShort)
	}
	s := string(d.b[d.p : d.p+i])
	d.p += i + 1
	return s
}

// align skips to the next multiple of n (a file may end before it).
func (d *dec) align(n int) { d.p = min((d.p+n-1)/n*n, len(d.b)) }

// count reads a number of items that take at least size bytes each, so a bad one can't ask for much memory.
func (d *dec) count(size int) int {
	n := d.i32()
	if n < 0 || n > (len(d.b)-d.p)/size {
		panic(fmt.Errorf("a list of %d items doesn't fit", n))
	}
	return n
}

type enc struct {
	b   []byte
	big bool
}

func (e *enc) order() binary.AppendByteOrder {
	if e.big {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

func (e *enc) u8(v byte)     { e.b = append(e.b, v) }
func (e *enc) u16(v uint16)  { e.b = e.order().AppendUint16(e.b, v) }
func (e *enc) u32(v uint32)  { e.b = e.order().AppendUint32(e.b, v) }
func (e *enc) u64(v uint64)  { e.b = e.order().AppendUint64(e.b, v) }
func (e *enc) i32(v int)     { e.u32(uint32(int32(v))) }
func (e *enc) i64(v int64)   { e.u64(uint64(v)) }
func (e *enc) f32(v float32) { e.u32(math.Float32bits(v)) }
func (e *enc) raw(v []byte)  { e.b = append(e.b, v...) }
func (e *enc) cstr(s string) { e.b = append(append(e.b, s...), 0) }
func (e *enc) align(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}
