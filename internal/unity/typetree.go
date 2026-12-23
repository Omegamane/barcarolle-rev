package unity

import (
	"fmt"
	"math"
	"strings"
)

// TypeNode is a field in a type tree: how an object of the type is laid out.
type TypeNode struct {
	Type, Name string
	Size       int
	Version    int
	TypeFlags  byte
	MetaFlag   uint32
	RefHash    uint64
	Children   []*TypeNode
}

const metaAlign = 0x4000 // the field is followed by padding to 4 bytes

// commonStrings is the engine's table of frequent names: a tree refers to them by their offset in it.
const commonStrings = "AABB\x00AnimationClip\x00AnimationCurve\x00AnimationState\x00Array\x00Base\x00BitField\x00" +
	"bitset\x00bool\x00char\x00ColorRGBA\x00Component\x00data\x00deque\x00double\x00dynamic_array\x00" +
	"FastPropertyName\x00first\x00float\x00Font\x00GameObject\x00Generic Mono\x00GradientNEW\x00GUID\x00" +
	"GUIStyle\x00int\x00list\x00long long\x00map\x00Matrix4x4f\x00MdFour\x00MonoBehaviour\x00MonoScript\x00" +
	"m_ByteSize\x00m_Curve\x00m_EditorClassIdentifier\x00m_EditorHideFlags\x00m_Enabled\x00m_ExtensionPtr\x00" +
	"m_GameObject\x00m_Index\x00m_IsArray\x00m_IsStatic\x00m_MetaFlag\x00m_Name\x00m_ObjectHideFlags\x00" +
	"m_PrefabInternal\x00m_PrefabParentObject\x00m_Script\x00m_StaticEditorFlags\x00m_Type\x00m_Version\x00" +
	"Object\x00pair\x00PPtr<Component>\x00PPtr<GameObject>\x00PPtr<Material>\x00PPtr<MonoBehaviour>\x00" +
	"PPtr<MonoScript>\x00PPtr<Object>\x00PPtr<Prefab>\x00PPtr<Sprite>\x00PPtr<TextAsset>\x00PPtr<Texture>\x00" +
	"PPtr<Texture2D>\x00PPtr<Transform>\x00Prefab\x00Quaternionf\x00Rectf\x00RectInt\x00RectOffset\x00second\x00" +
	"set\x00short\x00size\x00SInt16\x00SInt32\x00SInt64\x00SInt8\x00staticvector\x00string\x00TextAsset\x00" +
	"TextMesh\x00Texture\x00Texture2D\x00Transform\x00TypelessData\x00UInt16\x00UInt32\x00UInt64\x00UInt8\x00" +
	"unsigned int\x00unsigned long long\x00unsigned short\x00vector\x00Vector2f\x00Vector3f\x00Vector4f\x00" +
	"m_ScriptingClassIdentifier\x00Gradient\x00Type*\x00int2_storage\x00int3_storage\x00BoundsInt\x00" +
	"m_CorrespondingSourceObject\x00m_PrefabInstance\x00m_PrefabAsset\x00FileSize\x00Hash128\x00"

var commonOffset = func() map[string]uint32 {
	m, off := map[string]uint32{}, uint32(0)
	for _, s := range strings.Split(strings.TrimSuffix(commonStrings, "\x00"), "\x00") {
		m[s] = off
		off += uint32(len(s)) + 1
	}
	return m
}()

const (
	nodeSize = 32
	maxDepth = 100
)

func readTree(d *dec) *TypeNode {
	n := d.count(nodeSize)
	strSize := d.i32()
	nodes := &dec{b: d.bytes(n * nodeSize)}
	strs := d.bytes(strSize)
	str := func(v uint32) string {
		if v&0x80000000 != 0 {
			return (&dec{b: []byte(commonStrings), p: int(v &^ 0x80000000)}).cstr()
		}
		return (&dec{b: strs, p: int(v)}).cstr()
	}
	var stack []*TypeNode // the open node at each level
	for i := 0; i < n; i++ {
		t := &TypeNode{Version: int(nodes.u16())}
		level := int(nodes.u8())
		t.TypeFlags = nodes.u8()
		t.Type, t.Name = str(nodes.u32()), str(nodes.u32())
		t.Size = nodes.i32()
		nodes.u32() // its index
		t.MetaFlag, t.RefHash = nodes.u32(), nodes.u64()
		if (i == 0) != (level == 0) || level > len(stack) || level > maxDepth {
			panic(fmt.Errorf("bad type tree"))
		}
		stack = append(stack[:level], t)
		if level > 0 {
			stack[level-1].Children = append(stack[level-1].Children, t)
		}
	}
	if n == 0 {
		panic(fmt.Errorf("empty type tree"))
	}
	return stack[0]
}

func writeTree(w *enc, root *TypeNode) {
	nodes, strs := &enc{}, &enc{}
	off := map[string]uint32{}
	str := func(s string) uint32 {
		o, ok := off[s]
		if !ok {
			if c := commonOffset[s]; c != 0 {
				o = c | 0x80000000
			} else {
				o = uint32(len(strs.b))
				strs.cstr(s)
			}
			off[s] = o
		}
		return o
	}
	n := 0
	var walk func(t *TypeNode, level int)
	walk = func(t *TypeNode, level int) {
		nodes.u16(uint16(t.Version))
		nodes.u8(byte(level))
		nodes.u8(t.TypeFlags)
		nodes.u32(str(t.Type))
		nodes.u32(str(t.Name))
		nodes.i32(t.Size)
		nodes.i32(n)
		nodes.u32(t.MetaFlag)
		nodes.u64(t.RefHash)
		n++
		for _, c := range t.Children {
			walk(c, level+1)
		}
	}
	walk(root, 0)
	w.i32(n)
	w.i32(len(strs.b))
	w.raw(nodes.b)
	w.raw(strs.b)
}

// Values decoded with a type tree:
//
//	Map      a class or struct, by field name
//	Pair     a map entry
//	[]any    an array
//	[]byte   TypelessData and arrays of bytes
//	string   raw bytes, UTF-8 or not
//	int64, uint64, float32, float64, bool
type (
	Map  = map[string]any
	Pair struct{ First, Second any }
)

// Value decodes the object. All of its data must be used.
func (o *Object) Value() (v Map, err error) {
	defer guard(&err)
	d := &dec{b: o.Data}
	x := readValue(d, o.Type.Tree)
	if d.p != len(o.Data) {
		return nil, fmt.Errorf("object %d: %d of %d bytes read", o.PathID, d.p, len(o.Data))
	}
	v, ok := x.(Map)
	if !ok {
		return nil, fmt.Errorf("object %d isn't a class", o.PathID)
	}
	return v, nil
}

// SetValue encodes v as the object's new data.
func (o *Object) SetValue(v Map) error {
	w := &enc{}
	if err := writeValue(w, o.Type.Tree, v); err != nil {
		return fmt.Errorf("object %d: %w", o.PathID, err)
	}
	o.Data = w.b
	return nil
}

// element is an array node's item type (nil if t is no array).
func element(t *TypeNode) (item *TypeNode, align bool) {
	if len(t.Children) == 1 && t.Children[0].Type == "Array" && len(t.Children[0].Children) == 2 {
		return t.Children[0].Children[1], t.Children[0].MetaFlag&metaAlign != 0
	}
	return nil, false
}

func isByte(t *TypeNode) bool {
	return (t.Type == "UInt8" || t.Type == "char") && t.MetaFlag&metaAlign == 0
}

func readValue(d *dec, t *TypeNode) (v any) {
	align := t.MetaFlag&metaAlign != 0
	switch t.Type {
	case "SInt8":
		v = int64(int8(d.u8()))
	case "UInt8", "char":
		v = uint64(d.u8())
	case "bool":
		v = d.u8() != 0
	case "short", "SInt16":
		v = int64(int16(d.u16()))
	case "unsigned short", "UInt16":
		v = uint64(d.u16())
	case "int", "SInt32":
		v = int64(d.i32())
	case "unsigned int", "UInt32", "Type*":
		v = uint64(d.u32())
	case "long long", "SInt64":
		v = d.i64()
	case "unsigned long long", "UInt64", "FileSize":
		v = d.u64()
	case "float":
		v = math.Float32frombits(d.u32())
	case "double":
		v = math.Float64frombits(d.u64())
	case "string":
		v = string(d.bytes(d.i32()))
		align = true
	case "TypelessData":
		v = d.bytes(d.i32())
	case "pair":
		if len(t.Children) != 2 {
			panic(fmt.Errorf("bad pair type"))
		}
		first := readValue(d, t.Children[0])
		v = Pair{first, readValue(d, t.Children[1])}
	default:
		if item, a := element(t); item != nil {
			align = align || a
			if isByte(item) {
				v = d.bytes(d.i32())
				break
			}
			list := make([]any, d.count(1))
			for i := range list {
				list[i] = readValue(d, item)
			}
			v = list
			break
		}
		if len(t.Children) == 0 || t.Type == "Array" {
			panic(fmt.Errorf("unknown type %q", t.Type))
		}
		m := make(Map, len(t.Children))
		for _, c := range t.Children {
			m[c.Name] = readValue(d, c)
		}
		v = m
	}
	if align {
		for d.p%4 != 0 {
			d.u8()
		}
	}
	return v
}

// Int is a decoded number or bool as an integer.
func Int(v any) (int64, bool) { return toInt(v) }

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	n, ok := toInt(v)
	return float64(n), ok
}

func writeValue(w *enc, t *TypeNode, v any) error {
	align := t.MetaFlag&metaAlign != 0
	bad := func() error { return fmt.Errorf("%s: a %T doesn't fit %s", t.Name, v, t.Type) }
	n, isInt := toInt(v)
	var size int
	switch t.Type {
	case "SInt8", "UInt8", "char", "bool":
		size = 1
	case "short", "SInt16", "unsigned short", "UInt16":
		size = 2
	case "int", "SInt32", "unsigned int", "UInt32", "Type*":
		size = 4
	case "long long", "SInt64", "unsigned long long", "UInt64", "FileSize":
		size = 8
	}
	switch {
	case size > 0:
		if !isInt {
			return bad()
		}
		if lim := int64(1) << (size*8 - 1); size < 8 && (n < -lim || n >= 2*lim) {
			return fmt.Errorf("%s: %d is too large for %s", t.Name, n, t.Type)
		}
		switch size {
		case 1:
			w.u8(byte(n))
		case 2:
			w.u16(uint16(n))
		case 4:
			w.u32(uint32(n))
		default:
			w.i64(n)
		}
	case t.Type == "float" || t.Type == "double":
		f, ok := toFloat(v)
		if !ok {
			return bad()
		}
		if x, is32 := v.(float32); is32 && t.Type == "float" {
			w.f32(x) // keeps a NaN's bits
		} else if t.Type == "float" {
			w.f32(float32(f))
		} else {
			w.u64(math.Float64bits(f))
		}
	case t.Type == "string":
		s, ok := v.(string)
		if !ok {
			return bad()
		}
		w.i32(len(s))
		w.b = append(w.b, s...)
		align = true
	case t.Type == "TypelessData":
		b, ok := v.([]byte)
		if !ok {
			return bad()
		}
		w.i32(len(b))
		w.raw(b)
	case t.Type == "pair":
		p, ok := v.(Pair)
		if !ok || len(t.Children) != 2 {
			return bad()
		}
		if err := writeValue(w, t.Children[0], p.First); err != nil {
			return err
		}
		if err := writeValue(w, t.Children[1], p.Second); err != nil {
			return err
		}
	default:
		if item, a := element(t); item != nil {
			align = align || a
			if b, ok := v.([]byte); ok && isByte(item) {
				w.i32(len(b))
				w.raw(b)
				break
			}
			list, ok := v.([]any)
			if !ok {
				return bad()
			}
			w.i32(len(list))
			for _, x := range list {
				if err := writeValue(w, item, x); err != nil {
					return fmt.Errorf("%s: %w", t.Name, err)
				}
			}
			break
		}
		m, ok := v.(Map)
		if !ok || len(t.Children) == 0 {
			return bad()
		}
		for _, c := range t.Children {
			x, ok := m[c.Name]
			if !ok {
				return fmt.Errorf("%s.%s is missing", t.Name, c.Name)
			}
			if err := writeValue(w, c, x); err != nil {
				return fmt.Errorf("%s: %w", t.Name, err)
			}
		}
	}
	if align {
		w.align(4)
	}
	return nil
}
