package unity

import (
	"cmp"
	"fmt"
	"slices"
)

// Class ids of the objects the tools look for.
const (
	ClassTextAsset           = 49
	ClassMonoBehaviour       = 114
	ClassAssetBundle         = 142
	ClassAssetBundleManifest = 290
)

// Type is one entry of a serialized file's type table; objects point at theirs.
type Type struct {
	ClassID     int
	Stripped    bool
	ScriptIndex int      // into File.Scripts, -1 without one
	ScriptID    [16]byte // MonoBehaviours only
	OldHash     [16]byte
	Tree        *TypeNode
	Deps        []uint32
}

// Script names a MonoScript object.
type Script struct {
	File   int
	PathID int64
}

// External is a reference to another bundle's serialized file.
type External struct {
	Empty string
	GUID  [16]byte
	Type  int
	Path  string
}

// Object is one object: its data is decoded by Value and replaced by SetValue.
type Object struct {
	PathID int64
	Type   *Type
	Data   []byte
}

// File is a bundle's serialized file.
type File struct {
	EngineVersion string
	Platform      uint32
	Unknown       int64
	Types         []*Type
	Objects       []*Object // by path id
	Scripts       []Script
	Externals     []External
	UserInfo      string
}

const serializedVersion = 22

// ParseFile reads a serialized file.
func ParseFile(b []byte) (f *File, err error) {
	defer guard(&err)
	d := &dec{b: b, big: true}
	d.bytes(8) // the sizes of older versions
	if v := d.u32(); v != serializedVersion {
		return nil, fmt.Errorf("serialized file version %d isn't supported", v)
	}
	d.bytes(4)
	if d.u8() != 0 {
		return nil, fmt.Errorf("big-endian serialized files aren't supported")
	}
	d.bytes(3)
	d.u32() // metadata size
	size, dataOff := d.i64(), d.i64()
	f = &File{Unknown: d.i64()}
	if size != int64(len(b)) || dataOff < 0 || dataOff > size {
		return nil, errShort
	}
	d.big = false
	f.EngineVersion = d.cstr()
	f.Platform = d.u32()
	if d.u8() == 0 {
		return nil, fmt.Errorf("the file has no type trees")
	}
	for i := d.count(23); i > 0; i-- {
		t := &Type{ClassID: d.i32(), Stripped: d.u8() != 0, ScriptIndex: int(int16(d.u16()))}
		if t.ClassID == ClassMonoBehaviour {
			copy(t.ScriptID[:], d.bytes(16))
		}
		copy(t.OldHash[:], d.bytes(16))
		t.Tree = readTree(d)
		for j := d.count(4); j > 0; j-- {
			t.Deps = append(t.Deps, d.u32())
		}
		f.Types = append(f.Types, t)
	}
	seen := map[int64]bool{}
	for i := d.count(24); i > 0; i-- {
		d.align(4)
		o := &Object{PathID: d.i64()}
		start, n := d.i64(), int64(d.u32())
		if start < 0 || start > size-dataOff || n > size-dataOff-start {
			return nil, errShort
		}
		o.Data = b[dataOff+start : dataOff+start+n : dataOff+start+n]
		o.Type = f.Types[d.i32()]
		if seen[o.PathID] {
			return nil, fmt.Errorf("object %d is there twice", o.PathID)
		}
		seen[o.PathID] = true
		f.Objects = append(f.Objects, o)
	}
	for i := d.count(12); i > 0; i-- {
		s := Script{File: d.i32()}
		d.align(4)
		s.PathID = d.i64()
		f.Scripts = append(f.Scripts, s)
	}
	for i := d.count(22); i > 0; i-- {
		e := External{Empty: d.cstr()}
		copy(e.GUID[:], d.bytes(16))
		e.Type = d.i32()
		e.Path = d.cstr()
		f.Externals = append(f.Externals, e)
	}
	if n := d.i32(); n != 0 {
		return nil, fmt.Errorf("%d managed reference types aren't supported", n)
	}
	f.UserInfo = d.cstr()
	return f, nil
}

// Bytes writes the file. Types no object uses are kept.
func (f *File) Bytes() ([]byte, error) {
	m, data := &enc{}, &enc{}
	m.cstr(f.EngineVersion)
	m.u32(f.Platform)
	m.u8(1)
	m.i32(len(f.Types))
	index := map[*Type]int{}
	for i, t := range f.Types {
		index[t] = i
		m.i32(t.ClassID)
		if t.Stripped {
			m.u8(1)
		} else {
			m.u8(0)
		}
		m.u16(uint16(int16(t.ScriptIndex)))
		if t.ClassID == ClassMonoBehaviour {
			m.raw(t.ScriptID[:])
		}
		m.raw(t.OldHash[:])
		writeTree(m, t.Tree)
		m.i32(len(t.Deps))
		for _, v := range t.Deps {
			m.u32(v)
		}
	}
	objs := slices.Clone(f.Objects)
	slices.SortFunc(objs, func(a, b *Object) int { return cmp.Compare(a.PathID, b.PathID) })
	m.i32(len(objs))
	for _, o := range objs {
		i, ok := index[o.Type]
		if !ok {
			return nil, fmt.Errorf("object %d has a type the file lacks", o.PathID)
		}
		m.align(4)
		m.i64(o.PathID)
		m.i64(int64(len(data.b)))
		m.u32(uint32(len(o.Data)))
		m.i32(i)
		data.raw(o.Data)
		data.align(8)
	}
	m.i32(len(f.Scripts))
	for _, s := range f.Scripts {
		m.i32(s.File)
		m.align(4)
		m.i64(s.PathID)
	}
	m.i32(len(f.Externals))
	for _, e := range f.Externals {
		m.cstr(e.Empty)
		m.raw(e.GUID[:])
		m.i32(e.Type)
		m.cstr(e.Path)
	}
	m.i32(0) // managed reference types
	m.cstr(f.UserInfo)

	const header = 48
	dataOff := (header + len(m.b) + 15) / 16 * 16
	w := &enc{big: true}
	w.u64(0)
	w.u32(serializedVersion)
	w.u64(0) // the old data offset; little endian (0) and 3 reserved bytes
	w.u32(uint32(len(m.b)))
	w.i64(int64(dataOff + len(data.b)))
	w.i64(int64(dataOff))
	w.i64(f.Unknown)
	w.raw(m.b)
	w.align(16)
	w.raw(data.b)
	return w.b, nil
}

// SerializedFile finds and parses the bundle's serialized file.
func (b *Bundle) SerializedFile() (*Node, *File, error) {
	for _, n := range b.Nodes {
		if n.Flags&4 == 0 { // 4 marks serialized files; the others are .resS and .resource data
			continue
		}
		d, err := b.Read(n)
		if err != nil {
			return nil, nil, err
		}
		f, err := ParseFile(d)
		return n, f, err
	}
	return nil, nil, fmt.Errorf("the bundle has no serialized file")
}

// ByClass returns the first object of a class.
func (f *File) ByClass(id int) *Object {
	for _, o := range f.Objects {
		if o.Type.ClassID == id {
			return o
		}
	}
	return nil
}
