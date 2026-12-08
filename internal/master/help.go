package master

import (
	"strings"
	"time"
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
