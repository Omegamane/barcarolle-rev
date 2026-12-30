package prepare

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"barcarolle-rev/internal/unity"
)

// The manifest names every bundle with its hash and dependencies; the client loads it first. The real one was
// never cached, so it is built from bundle_deps.json (and the rebuilt bundles' bundles.json) in a copy of a
// small cached bundle: its TextAsset becomes the AssetBundleManifest object.
const (
	templateName = "adventure/eventdata/eventdata0009203.evsc.assetbundle"
	manifestID   = 2 // the manifest object's path id
)

const (
	metaAlign    = 0x4000
	metaTextBase = 0x8000 // copied from the engine's own type tree, as the other flags below
)

func tn(typ, name string, size int, meta uint32, children ...*unity.TypeNode) *unity.TypeNode {
	return &unity.TypeNode{Type: typ, Name: name, Size: size, Version: 1, MetaFlag: meta, Children: children}
}

// manifestTree is the layout of AssetBundleManifest in Unity 2021.1.
func manifestTree() *unity.TypeNode {
	var hash []*unity.TypeNode
	for i := range 16 {
		hash = append(hash, tn("UInt8", fmt.Sprintf("bytes[%d]", i), 1, 0))
	}
	ints := func(name string) *unity.TypeNode {
		return tn("set", name, -1, 0, tn("Array", "Array", -1, 0, tn("int", "size", 4, 0), tn("int", "data", 4, 0)))
	}
	return tn("AssetBundleManifest", "Base", -1, metaTextBase,
		tn("string", "m_Name", -1, 0x88001,
			tn("Array", "Array", -1, 0x84001, tn("int", "size", 4, 0x80001), tn("char", "data", 1, 0x80001))),
		tn("map", "AssetBundleNames", -1, metaTextBase,
			tn("Array", "Array", -1, metaTextBase, tn("int", "size", 4, 0),
				tn("pair", "data", -1, metaTextBase, tn("int", "first", 4, 0),
					tn("string", "second", -1, metaTextBase,
						tn("Array", "Array", -1, metaAlign|1, tn("int", "size", 4, 1), tn("char", "data", 1, 1)))))),
		ints("AssetBundlesWithVariant"),
		tn("map", "AssetBundleInfos", -1, 0,
			tn("Array", "Array", -1, 0, tn("int", "size", 4, 0),
				tn("pair", "data", -1, 0, tn("int", "first", 4, 0),
					tn("AssetBundleInfo", "second", -1, 0,
						tn("Hash128", "AssetBundleHash", 16, 0, hash...), ints("AssetBundleDependencies"))))))
}

// Manifest writes the asset manifest for the bundles in the files deps and rebuilt (which may be missing).
func Manifest(deps, rebuilt, cache, out string, log io.Writer) error {
	return manifestOf(deps, []string{rebuilt}, cache, out, log)
}

// manifestOf takes several lists of rebuilt bundles; a later one's bundles replace an earlier one's.
func manifestOf(deps string, lists []string, cache, out string, log io.Writer) error {
	all := map[string]Bundle{}
	if err := readJSON(deps, &all); err != nil {
		return err
	}
	template, ok := all[templateName]
	if !ok {
		return fmt.Errorf("the game files lack the bundle %s", templateName)
	}
	for _, list := range lists {
		extra := map[string]Bundle{}
		if err := readJSON(list, &extra); err == nil {
			maps.Copy(all, extra)
			fmt.Fprintf(log, "%d rebuilt bundles from %s\n", len(extra), list)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	value, names, err := manifestValue(all)
	if err != nil {
		return err
	}
	b, err := unity.OpenFile(dataPath(cache, templateName, template.Hash))
	if err != nil {
		return err
	}
	data, cab, err := manifestBundle(b, value)
	if err != nil {
		return err
	}
	if err := checkManifest(data, all, names); err != nil {
		return fmt.Errorf("the new manifest doesn't read back: %w", err)
	}
	if err := replaceFile(out, data); err != nil {
		return err
	}
	uncached := 0
	for _, n := range names {
		if _, ok := all[n]; !ok {
			uncached++
		}
	}
	fmt.Fprintf(log, "wrote %s: %d bytes, %s, %d bundles (%d uncached deps)\n", out, len(data), cab, len(names), uncached)
	return nil
}

func manifestValue(all map[string]Bundle) (unity.Map, []string, error) {
	set := map[string]bool{}
	for n, v := range all {
		set[n] = true
		for _, d := range v.Deps {
			set[d] = true
		}
	}
	names := slices.Sorted(maps.Keys(set))
	index := make(map[string]int, len(names))
	for i, n := range names {
		index[n] = i
	}
	list, infos := make([]any, len(names)), make([]any, len(names))
	for i, n := range names {
		v := all[n]                        // none: a dependency that was never cached
		h, err := hex.DecodeString(v.Hash) // in the order of Hash128.ToString, the cache folder's name
		if err != nil || (len(h) != 16 && v.Hash != "") {
			return nil, nil, fmt.Errorf("%s: bad hash %q", n, v.Hash)
		}
		hash := unity.Map{}
		for k := range 16 {
			hash[fmt.Sprintf("bytes[%d]", k)] = 0
			if h != nil && k < len(h) {
				hash[fmt.Sprintf("bytes[%d]", k)] = int(h[k])
			}
		}
		deps := make([]any, len(v.Deps))
		for k, d := range v.Deps {
			deps[k] = index[d]
		}
		list[i] = unity.Pair{First: i, Second: n}
		infos[i] = unity.Pair{First: i, Second: unity.Map{"AssetBundleHash": hash, "AssetBundleDependencies": deps}}
	}
	return unity.Map{"m_Name": "AssetBundleManifest", "AssetBundleNames": list, "AssetBundlesWithVariant": []any{},
		"AssetBundleInfos": infos}, names, nil
}

// cabName is the name of a new bundle's serialized file. Unity refuses to load two bundles whose files have
// the same name, so it can't stay the template's.
func cabName(name string) string { return fmt.Sprintf("CAB-%x", md5.Sum([]byte(name))) }

func manifestBundle(b *unity.Bundle, value unity.Map) (data []byte, cab string, err error) {
	_, f, err := b.SerializedFile()
	if err != nil {
		return nil, "", err
	}
	ab, ta := f.ByClass(unity.ClassAssetBundle), f.ByClass(unity.ClassTextAsset)
	if ab == nil || ta == nil {
		return nil, "", fmt.Errorf("%s isn't the expected template", templateName)
	}
	t := ta.Type
	t.ClassID, t.Tree, t.OldHash, t.Deps = unity.ClassAssetBundleManifest, manifestTree(), [16]byte{}, nil
	ta.PathID = manifestID
	if err := ta.SetValue(value); err != nil {
		return nil, "", err
	}
	v, err := ab.Value()
	if err != nil {
		return nil, "", err
	}
	ptr := unity.Map{"m_FileID": 0, "m_PathID": manifestID}
	maps.Copy(v, unity.Map{
		"m_Name":         "",
		"m_PreloadTable": []any{ptr},
		"m_Container": []any{unity.Pair{First: "assetbundlemanifest",
			Second: unity.Map{"preloadIndex": 0, "preloadSize": 1, "asset": ptr}}},
		"m_MainAsset": unity.Map{"preloadIndex": 0, "preloadSize": 0,
			"asset": unity.Map{"m_FileID": 0, "m_PathID": 0}},
		"m_AssetBundleName":            "",
		"m_Dependencies":               []any{},
		"m_IsStreamedSceneAssetBundle": false,
		"m_SceneHashes":                []any{},
	})
	if err := ab.SetValue(v); err != nil {
		return nil, "", err
	}
	f.Objects = []*unity.Object{ab, ta}
	file, err := f.Bytes()
	if err != nil {
		return nil, "", err
	}
	cab = cabName(strings.ToLower("DmmAndroid"))
	b.Nodes = []*unity.Node{unity.NewNode(cab, 4, file)}
	data, err = b.Bytes()
	return data, cab, err
}

// checkManifest reads the written manifest back and compares every entry.
func checkManifest(data []byte, all map[string]Bundle, names []string) error {
	b, err := unity.Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	_, f, err := b.SerializedFile()
	if err != nil {
		return err
	}
	o := f.ByClass(unity.ClassAssetBundleManifest)
	if o == nil {
		return fmt.Errorf("no manifest object")
	}
	v, err := o.Value()
	if err != nil {
		return err
	}
	list, infos := v["AssetBundleNames"].([]any), v["AssetBundleInfos"].([]any)
	if len(list) != len(names) || len(infos) != len(names) {
		return fmt.Errorf("%d names and %d entries for %d bundles", len(list), len(infos), len(names))
	}
	for i, n := range names {
		if list[i].(unity.Pair).Second != n {
			return fmt.Errorf("entry %d isn't %s", i, n)
		}
		info := infos[i].(unity.Pair).Second.(unity.Map)
		var h []byte
		for k := range 16 {
			h = append(h, byte(info["AssetBundleHash"].(unity.Map)[fmt.Sprintf("bytes[%d]", k)].(uint64)))
		}
		if want := all[n].Hash; want != "" && hex.EncodeToString(h) != want {
			return fmt.Errorf("%s has the wrong hash", n)
		}
		if deps := info["AssetBundleDependencies"].([]any); len(deps) != len(all[n].Deps) {
			return fmt.Errorf("%s has the wrong dependencies", n)
		}
	}
	return nil
}
