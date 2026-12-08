package server

import (
	"os"
	"path/filepath"
	"testing"
)

// The game server listens on the LAN: a help URL must never reach outside the help folder.
func TestHelpFileStaysInFolder(t *testing.T) {
	dir := t.TempDir()
	help := filepath.Join(dir, "help")
	os.MkdirAll(filepath.Join(help, "sub"), 0o755)
	os.WriteFile(filepath.Join(help, "sub", "a.html"), []byte("ok"), 0o644)
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("secret"), 0o644)
	if err := os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(help, "link")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	s := &Server{cfg: Config{HelpDir: help}}
	if f, _ := s.helpFile("sub/a.html"); f == nil {
		t.Error("sub/a.html: not served")
	} else {
		f.Close()
	}
	for _, rel := range []string{"../secret.txt", "sub/../../secret.txt", "link", `..\secret.txt`, `sub\..\..\secret.txt`,
		"C:/secret.txt", "/etc/passwd", "sub"} {
		if f, _ := s.helpFile(rel); f != nil {
			f.Close()
			t.Errorf("%q: served", rel)
		}
	}
}
