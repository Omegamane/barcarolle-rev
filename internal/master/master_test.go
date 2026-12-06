package master

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"barcarolle-rev/internal/gamedata"
	"barcarolle-rev/internal/msgpack"
)

// Checks the raw cache against data/master/*.json (tools/decrypt_master.py output).
func TestLoadMatchesDecryptedJSON(t *testing.T) {
	dir := filepath.Join("..", "..", "raw", "w.dgs.rel.mas")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("raw/w.dgs.rel.mas not present")
	}
	types, err := LoadTypes(gamedata.MasterTypes)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir, types)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d tables, skipped %d (unknown to v1.0.5): %v", len(s.Tables), len(s.Skipped), s.Skipped)
	type docT struct {
		File     string
		Metadata []int
		Fields   []string
		Rows     []json.RawMessage
	}
	docs := map[string]docT{}
	files, _ := filepath.Glob(filepath.Join("..", "..", "data", "master", "*.json"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var d docT
		if json.Unmarshal(b, &d) == nil && d.File != "" {
			docs[d.File] = d
		}
	}
	for id, tb := range s.Tables {
		doc, ok := docs[fmt.Sprintf("m!%d", id)]
		if !ok {
			t.Errorf("%s: no decrypted JSON", tb.Name)
			continue
		}
		f, _ := tb.Fields()
		if len(doc.Rows) != tb.Rows || len(f) != len(doc.Fields) || doc.Metadata[1] != tb.VersionCode {
			t.Errorf("%s: rows %d/%d fields %d/%d version %d/%d", tb.Name, tb.Rows, len(doc.Rows),
				len(f), len(doc.Fields), tb.VersionCode, doc.Metadata[1])
		}
	}
	if r, ok := s.Records(TypeGameRedirect).([]any); !ok || len(r) != 1 {
		t.Error("GameRedirect must be header only")
	}
	vc := s.VersionCheckResponse()
	datas, _ := vc.Get("datas")
	if len(datas.([]any)) != len(s.Tables)+1 {
		t.Errorf("version check lists %d types", len(datas.([]any)))
	}
	if _, err := msgpack.Marshal(vc); err != nil {
		t.Fatal(err)
	}
}
