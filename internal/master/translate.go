package master

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"barcarolle-rev/internal/translation"
)

// Translate puts a translation's texts into the tables; a text without one stays. The client downloads a table only
// when its versionCode rises, so a table's versions count up in the file state each time its texts change, also when
// the translation is switched off again (texts is nil then). Without the file and without texts nothing changes.
// The game's data on a device follows only one such file: a server with another one may leave it on old texts.
// Call it after ApplyOverrides and before Rotate.
func (s *Set) Translate(texts translation.Master, state string, now time.Time) (tables, replaced int, err error) {
	revs := map[string]textRevision{}
	b, err := os.ReadFile(state)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return 0, 0, err
	default:
		if err := json.Unmarshal(b, &revs); err != nil {
			return 0, 0, fmt.Errorf("%s: %w", state, err)
		}
	}
	changed := false
	names := maps.Clone(revs)
	for n := range texts {
		names[n] = revs[n]
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		t := s.Get(name)
		if t == nil {
			continue
		}
		hash := ""
		if fields := texts[name]; len(fields) > 0 {
			n, err := s.replaceTexts(name, fields)
			if err != nil {
				return tables, replaced, err
			}
			if n > 0 {
				tables, replaced = tables+1, replaced+n
				hash = translation.Hash(string(t.Records))
			}
		}
		r := revs[name]
		if hash != r.Hash {
			// Minutes, like the Help table's: a file that was lost and started again still goes up.
			r = textRevision{Hash: hash, Revision: max(r.Revision+1, helpVersionBump(now)-1_000_000)}
			revs[name], changed = r, true
		}
		t.VersionCode += r.Revision
	}
	if !changed {
		return tables, replaced, nil
	}
	if b, err = json.MarshalIndent(revs, "", " "); err != nil {
		return tables, replaced, err
	}
	tmp := state + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return tables, replaced, err
	}
	return tables, replaced, os.Rename(tmp, state)
}

type textRevision struct {
	Hash     string `json:"hash"` // of the translated table, "" with the original texts
	Revision int    `json:"revision"`
}

func (s *Set) replaceTexts(table string, fields map[string]map[string]string) (n int, err error) {
	version := s.Get(table).VersionCode
	err = s.Override(table, func(r map[string]any) {
		for f, texts := range fields {
			if old, ok := r[f].(string); ok {
				if to, ok := texts[translation.Hash(old)]; ok {
					r[f] = to
					n++
				}
			}
		}
	})
	s.Get(table).VersionCode = version // Translate counts
	return
}
