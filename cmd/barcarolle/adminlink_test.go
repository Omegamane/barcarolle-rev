package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"barcarolle-rev/internal/server"
)

func TestAdminLinkCode(t *testing.T) {
	dir := t.TempDir()
	l := layout{conf: filepath.Join(dir, "state", "desktop.json")}
	if l.adminLinkText() != "" {
		t.Error("a link before any app was made")
	}
	code, err := l.adminCode()
	if err != nil || !regexp.MustCompile(`^([0-9a-hjkmnp-tv-z]{4}-){4}[0-9a-hjkmnp-tv-z]{4}$`).MatchString(code) {
		t.Fatalf("code %q, %v", code, err)
	}
	if again, _ := l.adminCode(); again != code {
		t.Errorf("another app gets another link: %q, %q", code, again)
	}
	if newAdminCode() == code {
		t.Error("the code isn't random")
	}
	if !strings.Contains(l.adminLinkText(), adminLinkBase+code) {
		t.Error("the text lacks the link")
	}
	if st, err := os.Stat(l.conf); err != nil || st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("other users can read the code: %v, %v", st.Mode(), err)
	}

	// The phone's side: only a whole hash counts.
	if loadAdminLink(dir) != "" {
		t.Error("a link without the file")
	}
	for text, want := range map[string]string{server.AdminLinkHash(code) + "\n": server.AdminLinkHash(code), code: "", "": ""} {
		os.WriteFile(filepath.Join(dir, adminLinkFile), []byte(text), 0o600)
		if got := loadAdminLink(dir); got != want {
			t.Errorf("%q: got %q", text, got)
		}
	}
}
