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

// Switched on a running server, plain and rotating tables change their texts back and forth, and every published
// version is higher than the one before; a restart in either language doesn't go down either.
func TestTranslateSwitch(t *testing.T) {
	state := filepath.Join(t.TempDir(), "translation.json")
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	texts := translation.Master{
		"Unit":      {"name": {translation.Hash("元"): "One"}},
		"RaidEvent": {"name": {translation.Hash("元"): "One"}},
	}
	start := func(x translation.Master) *Set {
		t.Helper()
		plain, err := msgpack.Marshal([]any{[]any{"id", "name"}, []any{int64(1), "元"}})
		if err != nil {
			t.Fatal(err)
		}
		event, err := msgpack.Marshal([]any{[]any{"id", "name", "openStartTime", "openEndTime"},
			[]any{int64(1), "元", float64(RotationStart), float64(RotationStart + 7*86400)}})
		if err != nil {
			t.Fatal(err)
		}
		s := &Set{Tables: map[int]*Table{5: {Type: 5, Name: "Unit", VersionCode: 3, Records: plain, Rows: 1},
			6: {Type: 6, Name: "RaidEvent", VersionCode: 3, Records: event, Rows: 1}}}
		if _, _, err := s.Translate(x, state, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Rotate(now.Unix()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	last := map[string]int{}
	check := func(what string, s *Set, want string, rises bool) {
		t.Helper()
		for _, n := range []string{"Unit", "RaidEvent"} {
			tb := s.Get(n)
			rows, err := tb.RowMaps()
			if err != nil {
				t.Fatal(err)
			}
			if rows[0]["name"] != want {
				t.Errorf("%s: %s is %v, want %s", what, n, rows[0]["name"], want)
			}
			if tb.VersionCode < last[n] || (tb.VersionCode > last[n]) != rises {
				t.Errorf("%s: %s version %d after %d", what, n, tb.VersionCode, last[n])
			}
			last[n] = tb.VersionCode
			if at, _ := toInt64(rows[0]["openStartTime"]); n == "RaidEvent" && at <= RotationStart {
				t.Errorf("%s: the event didn't rotate", what)
			}
		}
	}
	s := start(texts)
	check("start", s, "One", true)
	for i, x := range []translation.Master{nil, texts, texts, nil} {
		changed, _, err := s.Translate(x, state, now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Rotate(now.Unix()); err != nil {
			t.Fatal(err)
		}
		want := "元"
		if x != nil {
			want = "One"
		}
		if (len(changed) == 2) != (i != 2) {
			t.Errorf("switch %d changed %v", i, changed)
		}
		check("switch", s, want, i != 2)
		for _, n := range []string{"Unit", "RaidEvent"} {
			if got, err := s.OriginalTexts(n, "name"); err != nil || len(got) != 1 || got[0] != "元" {
				t.Errorf("switch %d: original names of %s: %v, %v", i, n, got, err)
			}
		}
	}
	check("restart", start(nil), "元", false)
	check("restart, translated", start(texts), "One", true)
}

// A damaged state file (a power loss) must not stop the server, and the versions go on above the old ones.
func TestTranslateDamagedState(t *testing.T) {
	texts := translation.Master{"Unit": {"name": {translation.Hash("元"): "One"}}}
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	run := func(state string, x translation.Master, at time.Time) int {
		t.Helper()
		b, err := msgpack.Marshal([]any{[]any{"unitId", "name"}, []any{int64(1), "元"}})
		if err != nil {
			t.Fatal(err)
		}
		s := &Set{Tables: map[int]*Table{5: {Type: 5, Name: "Unit", VersionCode: 3, Records: b, Rows: 1}}}
		if _, _, err := s.Translate(x, state, at); err != nil {
			t.Fatal(err)
		}
		return s.Get("Unit").VersionCode
	}
	for _, damaged := range []string{"", "{\"Unit\": {", "[]", "null"} {
		state := filepath.Join(t.TempDir(), "translation.json")
		before := run(state, texts, now)
		if err := os.WriteFile(state, []byte(damaged), 0o644); err != nil {
			t.Fatal(err)
		}
		run(state, nil, now) // starts without a translation, too
		if after := run(state, texts, now.Add(time.Hour)); after <= before {
			t.Errorf("%q: version %d after %d", damaged, after, before)
		}
	}
}

// A translation can't send the game to another web address.
func TestTranslateKeepsAddresses(t *testing.T) {
	const url = "http://127.0.0.1:8080/help/x.html"
	b, err := msgpack.Marshal([]any{[]any{"helpId", "title", "bodyUrl"}, []any{int64(1), "元", url}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Set{Tables: map[int]*Table{5: {Type: 5, Name: "Help", VersionCode: 3, Records: b, Rows: 1}}}
	texts := translation.Master{"Help": {"bodyUrl": {translation.Hash(url): "https://example.com/"}, "title": {translation.Hash("元"): "One"}}}
	if _, _, err := s.Translate(texts, filepath.Join(t.TempDir(), "translation.json"), time.Now()); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get("Help").RowMaps()
	if err != nil {
		t.Fatal(err)
	}
	if r[0]["bodyUrl"] != url || r[0]["title"] != "One" {
		t.Errorf("%v", r[0])
	}
}
