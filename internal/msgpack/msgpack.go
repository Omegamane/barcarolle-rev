// Package msgpack is a small MessagePack codec for the game's API payloads.
//
// It encodes the way Python's msgpack.packb(use_bin_type=True) does (smallest int form,
// unsigned forms for non-negative ints, str8 for strings, float64 for float64), so payloads
// can be checked byte for byte against tools/apicodec.py. Maps keep their key order (Map).
//
// Decoded values: nil, bool, int64 (uint64 above MaxInt64), float32, float64, string,
// []byte, []any, Map.
package msgpack

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
)

// KV is one map entry.
type KV struct {
	Key   any
	Value any
}

// Map is an ordered MessagePack map.
type Map []KV

// Get returns the value for a string key.
func (m Map) Get(key string) (any, bool) {
	for _, kv := range m {
		if k, ok := kv.Key.(string); ok && k == key {
			return kv.Value, true
		}
	}
	return nil, false
}

// Raw is an already encoded MessagePack value, written as is.
type Raw []byte

// Marshal encodes v.
func Marshal(v any) ([]byte, error) {
	var e encoder
	if err := e.encode(v); err != nil {
		return nil, err
	}
	return e.b, nil
}

type encoder struct{ b []byte }

func (e *encoder) u8(c byte) { e.b = append(e.b, c) }
func (e *encoder) u16(c byte, v uint16) {
	e.b = append(e.b, c)
	e.b = binary.BigEndian.AppendUint16(e.b, v)
}
func (e *encoder) u32(c byte, v uint32) {
	e.b = append(e.b, c)
	e.b = binary.BigEndian.AppendUint32(e.b, v)
}
func (e *encoder) u64(c byte, v uint64) {
	e.b = append(e.b, c)
	e.b = binary.BigEndian.AppendUint64(e.b, v)
}

func (e *encoder) int(v int64) {
	if v >= 0 {
		e.uint(uint64(v))
		return
	}
	switch {
	case v >= -32:
		e.u8(byte(v))
	case v >= math.MinInt8:
		e.b = append(e.b, 0xd0, byte(v))
	case v >= math.MinInt16:
		e.u16(0xd1, uint16(v))
	case v >= math.MinInt32:
		e.u32(0xd2, uint32(v))
	default:
		e.u64(0xd3, uint64(v))
	}
}

func (e *encoder) uint(v uint64) {
	switch {
	case v < 0x80:
		e.u8(byte(v))
	case v <= math.MaxUint8:
		e.b = append(e.b, 0xcc, byte(v))
	case v <= math.MaxUint16:
		e.u16(0xcd, uint16(v))
	case v <= math.MaxUint32:
		e.u32(0xce, uint32(v))
	default:
		e.u64(0xcf, v)
	}
}

func (e *encoder) str(s string) {
	n := len(s)
	switch {
	case n < 32:
		e.u8(0xa0 | byte(n))
	case n <= math.MaxUint8:
		e.b = append(e.b, 0xd9, byte(n))
	case n <= math.MaxUint16:
		e.u16(0xda, uint16(n))
	default:
		e.u32(0xdb, uint32(n))
	}
	e.b = append(e.b, s...)
}

func (e *encoder) bin(b []byte) {
	n := len(b)
	switch {
	case n <= math.MaxUint8:
		e.b = append(e.b, 0xc4, byte(n))
	case n <= math.MaxUint16:
		e.u16(0xc5, uint16(n))
	default:
		e.u32(0xc6, uint32(n))
	}
	e.b = append(e.b, b...)
}

func (e *encoder) arrayHeader(n int) {
	switch {
	case n < 16:
		e.u8(0x90 | byte(n))
	case n <= math.MaxUint16:
		e.u16(0xdc, uint16(n))
	default:
		e.u32(0xdd, uint32(n))
	}
}

func (e *encoder) mapHeader(n int) {
	switch {
	case n < 16:
		e.u8(0x80 | byte(n))
	case n <= math.MaxUint16:
		e.u16(0xde, uint16(n))
	default:
		e.u32(0xdf, uint32(n))
	}
}

func (e *encoder) encode(v any) error {
	switch x := v.(type) {
	case nil:
		e.u8(0xc0)
	case bool:
		if x {
			e.u8(0xc3)
		} else {
			e.u8(0xc2)
		}
	case int:
		e.int(int64(x))
	case int8:
		e.int(int64(x))
	case int16:
		e.int(int64(x))
	case int32:
		e.int(int64(x))
	case int64:
		e.int(x)
	case uint:
		e.uint(uint64(x))
	case uint8:
		e.uint(uint64(x))
	case uint16:
		e.uint(uint64(x))
	case uint32:
		e.uint(uint64(x))
	case uint64:
		e.uint(x)
	case float32:
		e.u32(0xca, math.Float32bits(x))
	case float64:
		e.u64(0xcb, math.Float64bits(x))
	case string:
		e.str(x)
	case []byte:
		e.bin(x)
	case Raw:
		e.b = append(e.b, x...)
	case Map:
		e.mapHeader(len(x))
		for _, kv := range x {
			if err := e.encode(kv.Key); err != nil {
				return err
			}
			if err := e.encode(kv.Value); err != nil {
				return err
			}
		}
	case []any:
		e.arrayHeader(len(x))
		for _, it := range x {
			if err := e.encode(it); err != nil {
				return err
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		e.mapHeader(len(x))
		for _, k := range keys {
			e.str(k)
			if err := e.encode(x[k]); err != nil {
				return err
			}
		}
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			e.arrayHeader(rv.Len())
			for i := 0; i < rv.Len(); i++ {
				if err := e.encode(rv.Index(i).Interface()); err != nil {
					return err
				}
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			e.int(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			e.uint(rv.Uint())
		case reflect.String:
			e.str(rv.String())
		default:
			return fmt.Errorf("msgpack: can't encode %T", v)
		}
	}
	return nil
}

var errShort = errors.New("msgpack: unexpected end of data")

// Unmarshal decodes exactly one value that must fill b.
func Unmarshal(b []byte) (any, error) {
	v, n, err := Decode(b)
	if err != nil {
		return nil, err
	}
	if n != len(b) {
		return nil, fmt.Errorf("msgpack: %d trailing bytes", len(b)-n)
	}
	return v, nil
}

// Decode decodes the first value in b and returns it with the number of bytes used.
func Decode(b []byte) (any, int, error) {
	d := decoder{b: b}
	v, err := d.value(0)
	return v, d.p, err
}

// Skip returns the length of the first encoded value in b without building it.
func Skip(b []byte) (int, error) {
	d := decoder{b: b, skip: true}
	_, err := d.value(0)
	return d.p, err
}

type decoder struct {
	b    []byte
	p    int
	skip bool
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || n > len(d.b)-d.p { // not d.p+n: that overflows on 32-bit ARM
		return nil, errShort
	}
	s := d.b[d.p : d.p+n]
	d.p += n
	return s, nil
}

func (d *decoder) uintN(n int) (uint64, error) {
	s, err := d.take(n)
	if err != nil {
		return 0, err
	}
	var v uint64
	for _, c := range s {
		v = v<<8 | uint64(c)
	}
	return v, nil
}

func (d *decoder) value(depth int) (any, error) {
	if depth > 512 {
		return nil, errors.New("msgpack: nesting too deep")
	}
	s, err := d.take(1)
	if err != nil {
		return nil, err
	}
	c := s[0]
	switch {
	case c <= 0x7f:
		return int64(c), nil
	case c >= 0xe0:
		return int64(int8(c)), nil
	case c&0xf0 == 0x80:
		return d.mapN(int(c&0x0f), depth)
	case c&0xf0 == 0x90:
		return d.arrayN(int(c&0x0f), depth)
	case c&0xe0 == 0xa0:
		return d.strN(int(c & 0x1f))
	}
	switch c {
	case 0xc0:
		return nil, nil
	case 0xc2:
		return false, nil
	case 0xc3:
		return true, nil
	case 0xc4, 0xc5, 0xc6:
		n, err := d.uintN(1 << (c - 0xc4))
		if err != nil {
			return nil, err
		}
		s, err := d.take(int(n))
		if err != nil || d.skip {
			return nil, err
		}
		return append([]byte(nil), s...), nil
	case 0xc7, 0xc8, 0xc9: // ext: keep as raw bytes (type byte + data)
		n, err := d.uintN(1 << (c - 0xc7))
		if err != nil {
			return nil, err
		}
		s, err := d.take(int(n) + 1)
		if err != nil || d.skip {
			return nil, err
		}
		return Raw(append([]byte{c}, s...)), nil
	case 0xca:
		v, err := d.uintN(4)
		return math.Float32frombits(uint32(v)), err
	case 0xcb:
		v, err := d.uintN(8)
		return math.Float64frombits(v), err
	case 0xcc, 0xcd, 0xce, 0xcf:
		v, err := d.uintN(1 << (c - 0xcc))
		if err != nil {
			return nil, err
		}
		if v > math.MaxInt64 {
			return v, nil
		}
		return int64(v), nil
	case 0xd0:
		v, err := d.uintN(1)
		return int64(int8(v)), err
	case 0xd1:
		v, err := d.uintN(2)
		return int64(int16(v)), err
	case 0xd2:
		v, err := d.uintN(4)
		return int64(int32(v)), err
	case 0xd3:
		v, err := d.uintN(8)
		return int64(v), err
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8: // fixext
		s, err := d.take(1 + 1<<(c-0xd4))
		if err != nil || d.skip {
			return nil, err
		}
		return Raw(append([]byte{c}, s...)), nil
	case 0xd9, 0xda, 0xdb:
		n, err := d.uintN(1 << (c - 0xd9))
		if err != nil {
			return nil, err
		}
		return d.strN(int(n))
	case 0xdc, 0xdd:
		n, err := d.uintN(2 << (c - 0xdc))
		if err != nil {
			return nil, err
		}
		return d.arrayN(int(n), depth)
	case 0xde, 0xdf:
		n, err := d.uintN(2 << (c - 0xde))
		if err != nil {
			return nil, err
		}
		return d.mapN(int(n), depth)
	}
	return nil, fmt.Errorf("msgpack: bad type byte 0x%02x at %d", c, d.p-1)
}

func (d *decoder) strN(n int) (any, error) {
	s, err := d.take(n)
	if err != nil || d.skip {
		return nil, err
	}
	return string(s), nil
}

func (d *decoder) arrayN(n int, depth int) (any, error) {
	if n > len(d.b)-d.p {
		return nil, errShort
	}
	var out []any
	if !d.skip {
		out = make([]any, 0, n)
	}
	for i := 0; i < n; i++ {
		v, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if !d.skip {
			out = append(out, v)
		}
	}
	return out, nil
}

func (d *decoder) mapN(n int, depth int) (any, error) {
	if n > len(d.b)-d.p {
		return nil, errShort
	}
	var out Map
	if !d.skip {
		out = make(Map, 0, n)
	}
	for i := 0; i < n; i++ {
		k, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		v, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if !d.skip {
			out = append(out, KV{k, v})
		}
	}
	return out, nil
}

// MarshalJSON writes the map as a JSON object in key order (for logs).
func (m Map) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, kv := range m {
		if i > 0 {
			out = append(out, ',')
		}
		var k string
		switch x := kv.Key.(type) {
		case string:
			k = x
		default:
			k = fmt.Sprint(x)
		}
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(JSONable(kv.Value))
		if err != nil {
			return nil, err
		}
		out = append(append(append(out, kb...), ':'), vb...)
	}
	return append(out, '}'), nil
}

// JSONable converts a decoded value for encoding/json: []byte becomes {"$bin": hex}
// (like tools/logserver.py), NaN/Inf floats become strings.
func JSONable(v any) any {
	switch x := v.(type) {
	case []byte:
		return map[string]string{"$bin": hex.EncodeToString(x)}
	case Raw:
		return map[string]string{"$raw": hex.EncodeToString(x)}
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = JSONable(it)
		}
		return out
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return strconv.FormatFloat(x, 'g', -1, 64)
		}
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return strconv.FormatFloat(float64(x), 'g', -1, 32)
		}
	}
	return v
}

// Int converts a decoded integer (or float) to int64.
func Int(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case uint64:
		return int64(x), true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	case float32:
		return int64(x), true
	}
	return 0, false
}
