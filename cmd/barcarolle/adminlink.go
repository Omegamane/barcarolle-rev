package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"

	"barcarolle-rev/internal/server"
)

// The private link opens the admin page in the phone's own browser, without a PC. The code in it is made on the PC
// with the first standalone app and kept in the settings, so later apps keep the same link. The app holds only the
// code's hash (adminLinkFile): other apps on the phone can read what an installed APK contains.
const adminLinkFile = "admin-link"

const adminLinkBase = "http://127.0.0.1:8081/admin/#"

// newAdminCode makes a code of 100 random bits: five groups of four, without letters that look alike.
func newAdminCode() string {
	const letters = "0123456789abcdefghjkmnpqrstvwxyz"
	b := make([]byte, 20)
	rand.Read(b)
	var s strings.Builder
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		s.WriteByte(letters[v%32])
	}
	return s.String()
}

// adminCode returns the data folder's code, making it the first time.
func (l layout) adminCode() (string, error) {
	c := l.loadConfig()
	if c.AdminCode == "" {
		c.AdminCode = newAdminCode()
		if err := l.saveConfig(c); err != nil {
			return "", err
		}
	}
	return c.AdminCode, nil
}

// adminLinkText tells the player about the link ("" when no app was made yet).
func (l layout) adminLinkText() string {
	c := l.loadConfig()
	if c.AdminCode == "" {
		return ""
	}
	return `
The admin page on the phone (give items, unlock things, save an account), with this private link:
    ` + adminLinkBase + c.AdminCode + `
Send it to the phone. Open the game, switch to the phone's browser and open the link there; a bookmark keeps it.
Android puts the game to sleep about a minute after you leave it: switch back to it for a moment when the page asks.
Keep it to yourself: whoever has it can change the accounts in the game on that phone.
`
}

// loadAdminLink reads the hash the app was made with, "" if it has none.
func loadAdminLink(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, adminLinkFile))
	if h := strings.TrimSpace(string(b)); err == nil && server.ValidAdminLinkHash(h) {
		return h
	}
	return ""
}
