package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"barcarolle-rev/internal/drafts"
)

func TestTranslationNeedsPreparedFiles(t *testing.T) {
	l := packageLayout(t.TempDir())
	if err := runEditor(context.Background(), l, editorAddr, nil); err == nil || !strings.Contains(err.Error(), "prepare the game files first") {
		t.Errorf("editor without game files: %v", err)
	}
	if l.hasTranslation() {
		t.Error("a translation without files")
	}
	if err := os.MkdirAll(l.translated, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.translated, "bundles.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !l.hasTranslation() {
		t.Error("the built translation isn't found")
	}
}

// The drafts go out with the program: they must hold no original text, no unstamped line.
func TestDrafts(t *testing.T) {
	d, err := drafts.English()
	if err != nil {
		t.Fatal(err)
	}
	if d.Unhashed > 0 || len(d.Story) == 0 || len(d.Speakers) == 0 {
		t.Errorf("%d lines without a hash, %d stories, %d names", d.Unhashed, len(d.Story), len(d.Speakers))
	}
	if len(d.Story[93]) != 10 || d.Story[93]["248"].Text != "" {
		t.Errorf("prologue part 3 has %d lines", len(d.Story[93]))
	}
	for id := range d.Story {
		if id >= 100 && id < 1000000 {
			t.Errorf("a unit episode is in the drafts: %d", id)
		}
	}
	filepath.WalkDir("../../internal/drafts/en", func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, r := range string(b) {
			if r >= 0x3040 && r <= 0x30ff || r >= 0x4e00 && r <= 0x9fff {
				t.Errorf("%s holds Japanese text", p)
				break
			}
		}
		return err
	})
}
