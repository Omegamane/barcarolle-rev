package master

import (
	"hash/crc32"
	"testing"
	"time"

	"barcarolle-rev/internal/msgpack"
)

// The client downloads a table only when its versionCode rises: every server start must publish a higher Help
// version than any before it, including the old crc32(base) ones.
func TestHelpVersionRises(t *testing.T) {
	a := helpVersionBump(time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	b := helpVersionBump(time.Date(2026, 12, 8, 10, 1, 0, 0, time.UTC))
	if b <= a {
		t.Errorf("a later start: %d, not above %d", b, a)
	}
	for _, base := range []string{"http://10.0.2.2:8080", "http://127.0.0.1:8080"} {
		if old := int(crc32.ChecksumIEEE([]byte(base)) % 1_000_000); a <= old {
			t.Errorf("%d not above the old version for %s (%d)", a, base, old)
		}
	}
	if y := helpVersionBump(time.Date(2126, 1, 1, 0, 0, 0, 0, time.UTC)); y > 1<<31-1 {
		t.Errorf("2126: %d overflows int32", y)
	}
}

func TestLanguageTopic(t *testing.T) {
	b, err := msgpack.Marshal([]any{[]any{"helpId", "parentHelpId", "caption", "title", "bodyUrl", "openEndTime"},
		[]any{int64(100), int64(0), "ゲーム概要", "ゲーム概要", "", 5.0}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Set{Tables: map[int]*Table{5: {Type: 5, Name: "Help", VersionCode: 3, Records: b, Rows: 1}}}
	if err := s.AddLanguageTopic("http://127.0.0.1:8080/"); err != nil {
		t.Fatal(err)
	}
	h := s.Get("Help")
	rows, err := h.RowMaps()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || h.Rows != 3 || h.VersionCode <= 3 || rows[2]["title"] != "ゲーム概要" || rows[0]["bodyUrl"] != "" ||
		rows[1]["bodyUrl"] != "http://127.0.0.1:8080/help/language.html" || rows[1]["openEndTime"] != 5.0 {
		t.Fatalf("version %d, rows %v", h.VersionCode, rows)
	}
}
