package master

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"barcarolle-rev/internal/msgpack"
)

// HelpSite is where the Help table's topic pages (bodyUrl) lived: the closed official site.
const HelpSite = "https://www.grisaia-barcarolle.jp/html/help/"

// HelpPages points the Help table's topic pages at this server: HelpSite + path becomes
// base + "/help/" + path (the server's /help/ route; see internal/server/help.go). The help screen
// opens bodyUrl in a WebView, so base must be the address the device reaches the server at (the
// client's patched root, e.g. http://10.0.2.2:8080 on the emulator). The client downloads a table
// only when its versionCode rises, so the version goes up with every server start (start, in minutes
// since 2026): a device that cached the table from another server, with another base, gets the new
// links (one small download per start). Until 2026-12-08 it moved by crc32(base), which went down
// when switching from http://10.0.2.2:8080 to http://127.0.0.1:8080, so the help pages kept the old
// address. The 1,000,000 keeps it above those versions. Returns the number of rows changed.
func (s *Set) HelpPages(base string, start time.Time) (int, error) {
	t := s.Get("Help")
	if t == nil {
		return 0, nil
	}
	base = strings.TrimRight(base, "/")
	n := 0
	if err := s.Override("Help", func(r map[string]any) {
		if u, _ := r["bodyUrl"].(string); strings.HasPrefix(u, HelpSite) {
			r["bodyUrl"] = base + "/help/" + strings.TrimPrefix(u, HelpSite)
			n++
		}
	}); err != nil {
		return 0, err
	}
	t.VersionCode += helpVersionBump(start)
	return n, nil
}

// helpVersionBump is 1,000,000 plus the minutes from 2026-01-01 (UTC) to start.
func helpVersionBump(start time.Time) int {
	m := int(start.Sub(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)).Minutes())
	return 1_000_000 + max(m, 0)
}

// LanguageHelp is the path under /help/ of the page where the player chooses the game's language.
const LanguageHelp = "language.html"

// AddLanguageTopic puts that page at the top of the help screen: a category (help ids 10 and 11; the game's own start
// at 100) with one topic, in both languages. Call it after HelpPages, which raises the table's version at every start.
func (s *Set) AddLanguageTopic(base string) error {
	t := s.Get("Help")
	if t == nil {
		return fmt.Errorf("table Help not loaded")
	}
	recs, err := t.Decode()
	if err != nil {
		return err
	}
	if len(recs) < 2 {
		return fmt.Errorf("table Help is empty")
	}
	add := func(id, parent int, title, url string) []any {
		row := slices.Clone(recs[1].([]any)) // a category that is always open: only its texts and ids change
		for i, f := range headerOf(recs) {
			switch f {
			case "helpId":
				row[i] = id
			case "parentHelpId":
				row[i] = parent
			case "caption", "title":
				row[i] = title
			case "bodyUrl":
				row[i] = url
			}
		}
		return row
	}
	recs = slices.Insert(recs, 1,
		any(add(10, 0, "言語 / Language", "")),
		any(add(11, 10, "日本語 / English", strings.TrimRight(base, "/")+"/help/"+LanguageHelp)))
	b, err := msgpack.Marshal(recs)
	if err != nil {
		return err
	}
	t.Records, t.Rows = msgpack.Raw(b), len(recs)-1
	t.VersionCode++
	return nil
}
