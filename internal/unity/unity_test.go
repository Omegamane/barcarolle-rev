package unity

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

const cache = "../../raw/UnityCache/Shared"

// TestLZ4 packs and unpacks blocks of every kind of content.
func TestLZ4(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := range 400 {
		n := r.Intn(5000)
		if i < 40 {
			n = i // the short blocks, where the end rules matter
		}
		if i%100 == 99 {
			n = blockSize
		}
		b := make([]byte, n)
		for j := range b {
			switch i % 4 {
			case 0:
				b[j] = byte(r.Intn(256))
			case 1:
				b[j] = byte(r.Intn(3))
			case 2:
				b[j] = byte(j / 700)
			case 3:
				b[j] = "the quick brown fox jumps over the lazy dog "[(j+j/90)%44]
			}
		}
		p := lz4Pack(b)
		got, err := lz4Unpack(p, n)
		if err != nil || !bytes.Equal(got, b) {
			t.Fatalf("block %d (%d bytes): %v", i, n, err)
		}
	}
}

// sample is every step'th cached bundle plus the ones the tools use as templates.
func sample(t testing.TB, step int) []string {
	raw, err := os.ReadFile("../../notes/bundle_deps.json")
	if err != nil {
		t.Skip("notes/bundle_deps.json not present")
	}
	var deps map[string]struct {
		Hash128 string `json:"hash128"`
	}
	if err := json.Unmarshal(raw, &deps); err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(n string) {
		out = append(out, filepath.Join(cache, filepath.FromSlash(n), deps[n].Hash128, "__data"))
	}
	for _, n := range []string{"ui/present.assetbundle", "global.assetbundle", "ui/common.assetbundle", "ui/equip/sale.assetbundle",
		"battle/cutin/boss/5002.assetbundle", "adventure/eventdata/eventdata0009203.evsc.assetbundle"} {
		add(n)
	}
	i := 0
	for n := range deps {
		if i++; i%step == 0 {
			add(n)
		}
	}
	if _, err := os.Stat(out[0]); err != nil {
		t.Skip("the game's bundles aren't present")
	}
	return out
}

// TestRoundTrip decodes and encodes every object of some of the game's bundles (the data must stay the same
// byte for byte), then writes the bundle and reads it again.
func TestRoundTrip(t *testing.T) {
	step := 150
	if os.Getenv("ALL_BUNDLES") != "" {
		step = 1
	}
	files := sample(t, step)
	const parts = 8
	for p := range parts {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			for i := p; i < len(files); i += parts {
				roundTrip(t, files[i])
			}
		})
	}
}

func roundTrip(t *testing.T, path string) {
	b, err := OpenFile(path)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	node, f, err := b.SerializedFile()
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	for _, o := range f.Objects {
		v, err := o.Value()
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return
		}
		old := o.Data
		if err := o.SetValue(v); err != nil || !bytes.Equal(old, o.Data) {
			t.Errorf("%s: object %d (class %d) changed: %v", path, o.PathID, o.Type.ClassID, err)
			return
		}
	}
	file, err := f.Bytes()
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	// Unity lays the file out a little differently (where the data starts, the order of the objects), so the
	// contents are compared, not the bytes.
	f2, err := ParseFile(file)
	if err != nil {
		t.Errorf("%s: written file: %v", path, err)
		return
	}
	slices.SortFunc(f.Objects, func(a, b *Object) int { return cmp.Compare(a.PathID, b.PathID) })
	if !reflect.DeepEqual(f, f2) {
		t.Errorf("%s: the serialized file's contents changed", path)
		return
	}
	b.Nodes[slices.Index(b.Nodes, node)] = NewNode(node.Name, node.Flags, file)
	data, err := b.Bytes()
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	b2, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Errorf("%s: written bundle: %v", path, err)
		return
	}
	for i, n := range b2.Nodes {
		got, err := b2.Read(n)
		want, _ := b.Read(b.Nodes[i])
		if err != nil || n.Name != b.Nodes[i].Name || !bytes.Equal(got, want) {
			t.Errorf("%s: %s differs after writing: %v", path, n.Name, err)
		}
	}
}

// FuzzOpen feeds damaged bundles to the parsers: an error is fine, a panic or a huge allocation isn't.
func FuzzOpen(f *testing.F) {
	// A small bundle of our own (the game's stay out of the repository).
	tree := &TypeNode{Type: "TextAsset", Name: "Base", Size: -1, Version: 1, Children: []*TypeNode{
		{Type: "string", Name: "m_Name", Size: -1, Version: 1, MetaFlag: metaAlign},
		{Type: "map", Name: "m", Size: -1, Version: 1, Children: []*TypeNode{{Type: "Array", Name: "Array", Size: -1, Version: 1,
			Children: []*TypeNode{{Type: "int", Name: "size", Size: 4, Version: 1}, {Type: "pair", Name: "data", Size: -1, Version: 1,
				Children: []*TypeNode{{Type: "int", Name: "first", Size: 4, Version: 1}, {Type: "UInt8", Name: "second", Size: 1, Version: 1}}}}}}}}}
	typ := &Type{ClassID: ClassTextAsset, ScriptIndex: -1, Tree: tree}
	o := &Object{PathID: 1, Type: typ}
	if err := o.SetValue(Map{"m_Name": "x", "m": []any{Pair{1, 2}, Pair{3, 4}}}); err != nil {
		f.Fatal(err)
	}
	sf := &File{EngineVersion: "2021.1.28f1", Platform: 13, Types: []*Type{typ}, Objects: []*Object{o},
		Scripts: []Script{{0, 1}}, Externals: []External{{Path: "archive:/a"}}}
	raw, err := sf.Bytes()
	if err != nil {
		f.Fatal(err)
	}
	for _, fl := range []uint32{0x43, 0xC0} {
		b := &Bundle{Version: 6, Player: "5.x.x", Engine: "2021.1.28f1", Flags: fl, BlockFlags: uint16(fl & 3),
			Nodes: []*Node{NewNode("CAB-x", 4, raw)}}
		d, err := b.Bytes()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(d)
	}
	f.Fuzz(func(t *testing.T, d []byte) {
		b, err := Open(bytes.NewReader(d), int64(len(d)))
		if err != nil {
			return
		}
		for _, n := range b.Nodes {
			b.Read(n)
		}
		_, sf, err := b.SerializedFile()
		if err != nil {
			return
		}
		for _, o := range sf.Objects {
			if v, err := o.Value(); err == nil {
				o.SetValue(v)
			}
		}
	})
}
