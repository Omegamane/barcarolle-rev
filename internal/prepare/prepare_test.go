package prepare

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/unity"
)

const testHash = "00112233445566778899aabbccddeeff"

func str(name string) *unity.TypeNode {
	return tn("string", name, -1, 0, tn("Array", "Array", -1, metaAlign, tn("int", "size", 4, 0), tn("char", "data", 1, 0)))
}

// testBundle makes a bundle like the game's: an AssetBundle object and a TextAsset.
func testBundle(t *testing.T, name string, deps ...any) []byte {
	t.Helper()
	ptr := func(name string) *unity.TypeNode {
		return tn("PPtr<Object>", name, 12, 0, tn("int", "m_FileID", 4, 0), tn("SInt64", "m_PathID", 8, 0))
	}
	info := func(name string) *unity.TypeNode {
		return tn("AssetInfo", name, -1, 0, tn("int", "preloadIndex", 4, 0), tn("int", "preloadSize", 4, 0), ptr("asset"))
	}
	array := func(typ, name string, item *unity.TypeNode) *unity.TypeNode {
		return tn(typ, name, -1, 0, tn("Array", "Array", -1, 0, tn("int", "size", 4, 0), item))
	}
	abt := &unity.Type{ClassID: unity.ClassAssetBundle, ScriptIndex: -1, Tree: tn("AssetBundle", "Base", -1, 0,
		str("m_Name"), array("vector", "m_PreloadTable", ptr("data")),
		array("map", "m_Container", tn("pair", "data", -1, 0, str("first"), info("second"))), info("m_MainAsset"),
		str("m_AssetBundleName"), array("vector", "m_Dependencies", str("data")),
		tn("bool", "m_IsStreamedSceneAssetBundle", 1, metaAlign),
		array("map", "m_SceneHashes", tn("pair", "data", -1, 0, str("first"), str("second"))))}
	tat := &unity.Type{ClassID: unity.ClassTextAsset, ScriptIndex: -1, Tree: tn("TextAsset", "Base", -1, 0, str("m_Name"), str("m_Script"))}
	ab, ta := &unity.Object{PathID: 1, Type: abt}, &unity.Object{PathID: -5, Type: tat}
	null := unity.Map{"m_FileID": 0, "m_PathID": 0}
	if err := ab.SetValue(unity.Map{"m_Name": name, "m_PreloadTable": []any{}, "m_Container": []any{},
		"m_MainAsset": unity.Map{"preloadIndex": 0, "preloadSize": 0, "asset": null}, "m_AssetBundleName": name,
		"m_Dependencies": deps, "m_IsStreamedSceneAssetBundle": false, "m_SceneHashes": []any{}}); err != nil {
		t.Fatal(err)
	}
	if err := ta.SetValue(unity.Map{"m_Name": "x", "m_Script": "y"}); err != nil {
		t.Fatal(err)
	}
	f := &unity.File{EngineVersion: "2021.1.28f1", Platform: 13, Types: []*unity.Type{abt, tat}, Objects: []*unity.Object{ab, ta}}
	raw, err := f.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	b := &unity.Bundle{Version: 6, Player: "5.x.x", Engine: "2021.1.28f1", Flags: 0x43, BlockFlags: 3,
		Nodes: []*unity.Node{unity.NewNode(cabName(name), 4, raw)}}
	data, err := b.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func put(t *testing.T, cache, name, hash, info string, data []byte) {
	t.Helper()
	p := dataPath(cache, name, hash)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, b := range map[string][]byte{p: data, filepath.Join(filepath.Dir(p), "__info"): []byte(info)} {
		if err := os.WriteFile(f, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPrepare runs the three steps on a small made-up cache.
func TestPrepare(t *testing.T) {
	dir := t.TempDir()
	j := func(n string) string { return filepath.Join(dir, n) }
	cache := j("cache")
	old, newer := strings.Repeat("1", 32), strings.Repeat("0", 32)
	put(t, cache, templateName, testHash, "-1\n100\n1\n__data\n", testBundle(t, "event"))
	put(t, cache, "ui/a.assetbundle", old, "-1\n100\n1\n__data\n", testBundle(t, "old"))
	put(t, cache, "ui/a.assetbundle", newer, "-1\n200\n1\n__data\n", testBundle(t, "ui/a.assetbundle", "global.assetbundle"))
	put(t, cache, "ui/broken.assetbundle", old, "-1\n100\n1\n__data\n", []byte("UnityFS\x00not a bundle"))

	if err := Inventory(cache, j("inv.json"), io.Discard); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second run keeps what the first one read
		if err := Deps(j("inv.json"), cache, j("deps.json"), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	var deps map[string]Bundle
	if err := readJSON(j("deps.json"), &deps); err != nil {
		t.Fatal(err)
	}
	a := deps["ui/a.assetbundle"]
	if len(deps) != 3 || a.Hash != newer || len(a.Deps) != 1 || a.Deps[0] != "global.assetbundle" || *a.CAB != cabName("ui/a.assetbundle") {
		t.Fatalf("dependencies: %+v", deps)
	}
	if deps["ui/broken.assetbundle"].Error == "" {
		t.Error("the damaged bundle has no error")
	}
	b, _ := json.Marshal(map[string]Bundle{"ui/new.assetbundle": {Hash: testHash, Deps: []string{"ui/a.assetbundle"}}})
	if err := os.WriteFile(j("rebuilt.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Manifest reads its own output back and compares names, hashes and dependencies.
	if err := Manifest(j("deps.json"), j("rebuilt.json"), cache, j("DmmAndroid"), io.Discard); err != nil {
		t.Fatal(err)
	}
	m, err := unity.OpenFile(j("DmmAndroid"))
	if err != nil {
		t.Fatal(err)
	}
	_, f, err := m.SerializedFile()
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.ByClass(unity.ClassAssetBundleManifest).Value()
	if err != nil {
		t.Fatal(err)
	}
	if n := v["AssetBundleNames"].([]any); len(n) != 5 || n[1].(unity.Pair).Second != "global.assetbundle" {
		t.Errorf("manifest names: %v", n)
	}
}

// TestSameAsPython compares the tools with the files the Python versions made from the real game files.
func TestSameAsPython(t *testing.T) {
	const cache, notes = "../../raw/UnityCache/Shared", "../../notes/"
	if _, err := os.Stat(cache); err != nil {
		t.Skip("the game's bundles aren't present")
	}
	dir := t.TempDir()
	same := func(got, want string) {
		t.Helper()
		g, err := os.ReadFile(got)
		if err != nil {
			t.Fatal(err)
		}
		w, err := os.ReadFile(want)
		if err != nil {
			t.Skip(err)
		}
		if !bytes.Equal(g, w) {
			t.Errorf("%s differs from %s", got, want)
		}
	}
	if err := Inventory(cache, dir+"/inv.json", io.Discard); err != nil {
		t.Fatal(err)
	}
	same(dir+"/inv.json", notes+"asset_inventory.json")

	// Reading all 17,618 bundles takes half a minute: only every 40th is read again, unless ALL_BUNDLES is set.
	want := map[string]Bundle{}
	if err := readJSON(notes+"bundle_deps.json", &want); err != nil {
		t.Skip(err)
	}
	keep, i := map[string]Bundle{}, 0
	for n, v := range want {
		if i++; i%40 != 0 && os.Getenv("ALL_BUNDLES") == "" {
			keep[n] = v
		}
	}
	if err := writeJSON(dir+"/deps.json", keep); err != nil {
		t.Fatal(err)
	}
	if err := Deps(dir+"/inv.json", cache, dir+"/deps.json", io.Discard); err != nil {
		t.Fatal(err)
	}
	same(dir+"/deps.json", notes+"bundle_deps.json")
}
