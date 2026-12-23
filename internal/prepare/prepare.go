// Package prepare makes the server's asset files from the player's own copy of the game: the list of cached
// bundles (inventory.go), which bundles need which (deps.go) and the asset manifest the client loads first
// (manifest.go). It also rebuilds the screens that were never cached
// (rebuild.go).
package prepare

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
)

// Bundle is a bundle's entry in bundle_deps.json (and, for rebuilt ones, bundles.json). The fields are in
// alphabetical order, as the Python tools write them.
type Bundle struct {
	Name  *string  `json:"bundle_name,omitempty"`
	CAB   *string  `json:"cab"`
	Deps  []string `json:"deps"`
	Error string   `json:"error,omitempty"`
	Hash  string   `json:"hash128"`
	From  string   `json:"rebuilt_from,omitempty"` // the cached bundle a rebuilt one was made from
}

// writeJSON writes v with one value per line and no indentation, replacing path in one step.
func writeJSON(path string, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSuffix(b.Bytes(), []byte("\n")), "", ""); err != nil {
		return err
	}
	return replaceFile(path, out.Bytes())
}

func replaceFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// dataPath is a bundle version's file in the Unity cache.
func dataPath(cache, name, hash string) string {
	return filepath.Join(cache, filepath.FromSlash(name), hash, "__data")
}
