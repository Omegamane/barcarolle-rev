package master

import (
	"hash/crc32"
	"strings"
)

// HelpSite is where the Help table's topic pages (bodyUrl) lived: the closed official site.
const HelpSite = "https://www.grisaia-barcarolle.jp/html/help/"

// HelpPages points the Help table's topic pages at this server: HelpSite + path becomes
// base + "/help/" + path (the server's /help/ route; see internal/server/help.go). The help screen
// opens bodyUrl in a WebView, so base must be the address the device reaches the server at (the
// client's patched root, e.g. http://10.0.2.2:8080 on the emulator). versionCode also depends on
// base, so a device that cached the table for another base downloads it again. Returns the number
// of rows changed.
func (s *Set) HelpPages(base string) (int, error) {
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
	t.VersionCode += int(crc32.ChecksumIEEE([]byte(base)) % 1_000_000)
	return n, nil
}
