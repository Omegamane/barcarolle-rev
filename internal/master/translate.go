package master

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"barcarolle-rev/internal/store"
	"barcarolle-rev/internal/translation"
)

// Translate puts a translation's texts into the tables; a text without one stays. The client downloads a table only
// when its versionCode rises, so a table's versions count up in the file state each time its texts change, also when
// the translation is switched off again (texts is nil then). Without the file and without texts nothing changes.
// The game's data on a device follows only one such file: a server with another one may leave it on old texts.
// Call it after ApplyOverrides and before Rotate. It may be called again while the server runs, to switch between the
// original and the translation: it always starts from the original tables. A rotating table (rotation.go) shows its new
// texts after the next Rotate. changed names the tables whose texts differ from the call before (from the file).
func (s *Set) Translate(texts translation.Master, state string, now time.Time) (changed []string, replaced int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	revs := map[string]textRevision{}
	b, err := os.ReadFile(state)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, 0, err
	default:
		// A damaged file must not keep the server from starting: on a phone that is a game that never opens again.
		// The versions then start again from the clock, above the lost ones.
		if err := json.Unmarshal(b, &revs); err != nil || revs == nil { // "null" makes it nil
			log.Printf("translation: %s is damaged (%v): starting a new one", state, err)
			revs = map[string]textRevision{}
		}
	}
	names := maps.Clone(revs)
	for n := range texts {
		names[n] = revs[n]
	}
	var tables []*Table
	for _, name := range slices.Sorted(maps.Keys(names)) {
		orig := s.original(name)
		if orig == nil {
			continue
		}
		t, hash := *orig, ""
		if fields := texts[name]; len(fields) > 0 {
			n, err := replaceTexts(&t, fields)
			if err != nil {
				return nil, 0, err
			}
			if n > 0 {
				replaced += n
				hash = translation.Hash(string(t.Records))
			}
		}
		r := revs[name]
		if hash != r.Hash {
			// Minutes, like the Help table's: a file that was lost and started again still goes up.
			r = textRevision{Hash: hash, Revision: max(r.Revision+1, helpVersionBump(now)-1_000_000)}
			revs[name], changed = r, append(changed, name)
		}
		t.VersionCode += r.Revision
		tables = append(tables, &t)
	}
	// The file first: versions a device has seen but the file hasn't would go down at the next start.
	if len(changed) > 0 {
		if b, err = json.MarshalIndent(revs, "", " "); err != nil {
			return nil, 0, err
		}
		if err := store.WriteFile(state, b); err != nil {
			return nil, 0, err
		}
	}
	for _, t := range tables {
		if st := s.rot[t.Type]; st != nil {
			st.base, st.sumK = t, -1 // published by the next Rotate
		} else {
			s.Tables[t.Type] = t
		}
	}
	return changed, replaced, nil
}

// original returns a table as it was before the first Translate (nil: no such table). The caller holds mu.
func (s *Set) original(name string) *Table {
	if t := s.orig[name]; t != nil {
		return t
	}
	for id, t := range s.Tables {
		if t.Name != name {
			continue
		}
		if st := s.rot[id]; st != nil {
			t = st.base
		}
		if s.orig == nil {
			s.orig = map[string]*Table{}
		}
		s.orig[name] = t
		return t
	}
	return nil
}

// OriginalTexts returns the texts a field has in a table before any translation (none: no such table).
func (s *Set) OriginalTexts(table, field string) (texts []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.original(table)
	if t == nil {
		return nil, nil
	}
	rows, err := t.RowMaps()
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if text, ok := r[field].(string); ok && text != "" {
			texts = append(texts, text)
		}
	}
	return texts, nil
}

type textRevision struct {
	Hash     string `json:"hash"` // of the translated table, "" with the original texts
	Revision int    `json:"revision"`
}

// replaceTexts leaves the version alone: Translate counts. Web addresses stay as they are, whatever a translation
// says: the game opens some of them (the help pages) in a browser view.
func replaceTexts(t *Table, fields map[string]map[string]string) (n int, err error) {
	version := t.VersionCode
	err = t.override(func(r map[string]any) {
		for f, texts := range fields {
			if old, ok := r[f].(string); ok && !strings.Contains(old, "://") {
				if to, ok := texts[translation.Hash(old)]; ok {
					r[f] = to
					n++
				}
			}
		}
	})
	t.VersionCode = version
	return
}
