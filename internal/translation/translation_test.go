package translation

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadWriteLoad(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) string {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	h := Hash("元")
	story := put("story/12.tsv", "# note\n\n90\t"+h+"\tOne\\ntwo\n102\tnot stamped\n")
	put("speakers.tsv", h+"\tKazuki\n")
	put("master/Unit.tsv", "name\t"+h+"\tSakaki\n")
	put("ui/ui+unit+detail.tsv", "-5\t"+h+"\tDetails\n")
	put("tools/other.tsv", "whatever\n")

	lines, err := Read(story)
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{{Note: "# note"}, {}, {Key: "90", Hash: h, Text: "One\ntwo"}, {Key: "102", Text: "not stamped"}}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("Read = %+v", lines)
	}
	if err := Write(story, lines); err != nil {
		t.Fatal(err)
	}
	if again, err := Read(story); err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("after Write: %+v, %v", again, err)
	}
	x, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if x.Unhashed != 1 || len(x.Story[12]) != 1 || x.Story[12]["90"].Text != "One\ntwo" || x.Speakers[h] != "Kazuki" ||
		x.Master["Unit"]["name"][h] != "Sakaki" || x.UI["ui/unit/detail.assetbundle"][-5].Text != "Details" {
		t.Fatalf("Load = %+v", x)
	}
	put("story/13.tsv", "one column\n")
	if _, err := Load(dir); err == nil {
		t.Fatal("a line without tabs was accepted")
	}
}
