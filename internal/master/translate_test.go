package master

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/translation"
)

// The client keeps a table until its versionCode rises: it must do so on every change, and never go down.
func TestTranslateVersions(t *testing.T) {
	state := filepath.Join(t.TempDir(), "translation.json")
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	run := func(text string) (version int, name string) {
		t.Helper()
		b, err := msgpack.Marshal([]any{[]any{"unitId", "name"}, []any{int64(1), "元"}, []any{int64(2), "他"}})
		if err != nil {
			t.Fatal(err)
		}
		s := &Set{Tables: map[int]*Table{5: {Type: 5, Name: "Unit", VersionCode: 3, Records: b, Rows: 2}}}
		var texts translation.Master
		if text != "" {
			texts = translation.Master{"Unit": {"name": {translation.Hash("元"): text}}, "Gone": {"x": {"y": "z"}}}
		}
		if _, _, err := s.Translate(texts, state, now); err != nil {
			t.Fatal(err)
		}
		rows, err := s.Get("Unit").RowMaps()
		if err != nil {
			t.Fatal(err)
		}
		if rows[1]["name"] != "他" {
			t.Errorf("a text without a translation became %v", rows[1]["name"])
		}
		return s.Get("Unit").VersionCode, rows[0]["name"].(string)
	}
	if v, n := run(""); v != 3 || n != "元" {
		t.Fatalf("never translated: version %d, %s", v, n)
	}
	if _, err := os.Stat(state); err == nil {
		t.Fatal("a state file without a translation")
	}
	last := 3
	for i, step := range []struct {
		text, want string
		rises      bool
	}{{"One", "One", true}, {"One", "One", false}, {"Two", "Two", true}, {"", "元", true}, {"", "元", false}, {"One", "One", true}} {
		v, n := run(step.text)
		if n != step.want || v < last || (v > last) != step.rises {
			t.Errorf("step %d: %q, version %d after %d", i, n, v, last)
		}
		last = v
	}
}
