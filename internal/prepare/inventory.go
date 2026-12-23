package prepare

import (
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"slices"

	"barcarolle-rev/internal/apicodec"
)

// Item is one cached bundle version in asset_inventory.json.
type Item struct {
	Name string `json:"name"`
	Hash string `json:"hash128"`
	Size int64  `json:"size"`
	Path string `json:"cdn_path"`
}

// Inventory lists the Unity cache (<name>/<hash128>/__data) into the file out.
func Inventory(cache, out string, log io.Writer) error {
	items := []Item{}
	err := filepath.WalkDir(cache, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "__data" {
			return err
		}
		rel, err := filepath.Rel(cache, filepath.Dir(p))
		if err != nil {
			return err
		}
		name, hash := path.Split(filepath.ToSlash(rel))
		if name == "" {
			return nil // not a bundle folder
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name = path.Clean(name)
		items = append(items, Item{Name: name, Hash: hash, Size: info.Size(), Path: apicodec.AssetBundleFilePath(name)})
		return nil
	})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("no bundles in %s", cache)
	}
	slices.SortFunc(items, func(a, b Item) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Hash, b.Hash)) })
	versions, total := map[string]int{}, int64(0)
	for _, it := range items {
		versions[it.Name]++
		total += it.Size
	}
	multi := 0
	for _, n := range versions {
		if n > 1 {
			multi++
		}
	}
	fmt.Fprintf(log, "%d cached bundle versions, %d unique bundles, %d with >1 version, %.2f GB\n",
		len(items), len(versions), multi, float64(total)/1e9)
	return writeJSON(out, items)
}
