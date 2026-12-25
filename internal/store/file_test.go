package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func age(t *testing.T, path string, d time.Duration) {
	t.Helper()
	at := time.Now().Add(-d)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func setStones(t *testing.T, s *Store, n int) {
	t.Helper()
	if err := s.Update(func() error { s.data.Users[0].Records["X"] = []Record{{"n": n}}; return nil }); err != nil {
		t.Fatal(err)
	}
}

func stones(s *Store) float64 { return s.data.Users[0].First("X")["n"].(float64) }

// TestDailyCopy: the copy is made with a new account, then again only when it is a day old.
func TestDailyCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	daily := path + backupSuffix
	s := open(t, path)
	if _, err := s.Create(1, nil); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(daily)
	if err != nil || !strings.Contains(string(first), s.data.Users[0].UserSignatureID) {
		t.Fatalf("no copy with the new account: %v", err)
	}
	setStones(t, s, 5)
	if b, _ := os.ReadFile(daily); string(b) != string(first) {
		t.Fatal("copied again the same day")
	}
	age(t, daily, 23*time.Hour)
	s = open(t, path)
	setStones(t, s, 6)
	if b, _ := os.ReadFile(daily); string(b) != string(first) {
		t.Fatal("copied after 23 hours")
	}
	age(t, daily, 25*time.Hour)
	s = open(t, path)
	setStones(t, s, 7)
	now, _ := os.ReadFile(path)
	if b, _ := os.ReadFile(daily); string(b) != string(now) {
		t.Fatal("not copied after 25 hours")
	}
	if m, _ := filepath.Glob(path + "*.tmp"); len(m) != 0 {
		t.Fatalf("left over: %v", m)
	}
	// An account moved to another device: the copy must hold the login that works now.
	if err := s.Update(func() error { s.NewCredentials(s.data.Users[0]); return nil }); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(daily); !strings.Contains(string(b), `"userSignatureId": "`+s.data.Users[0].UserSignatureID) {
		t.Fatal("the copy has the old login")
	}
}

// TestDamagedFile: a save file left empty, full of zeros or cut short gives way to the daily copy and is kept.
func TestDamagedFile(t *testing.T) {
	for name, damage := range map[string]func([]byte) []byte{
		"empty": func([]byte) []byte { return nil },
		"zeros": func(b []byte) []byte { return make([]byte, len(b)) },
		"half":  func(b []byte) []byte { return b[:len(b)/2] },
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "users.json")
			s := open(t, path)
			s.Create(1, nil)
			setStones(t, s, 5)
			age(t, path+backupSuffix, 25*time.Hour)
			s = open(t, path)
			setStones(t, s, 6) // in the copy
			setStones(t, s, 7) // not in it
			sig := s.data.Users[0].UserSignatureID
			good, _ := os.ReadFile(path)
			bad := damage(good)
			if err := os.WriteFile(path, bad, 0o644); err != nil {
				t.Fatal(err)
			}
			s = open(t, path)
			if got := stones(s); got != 6 || s.BySignature(sig) == nil || s.data.NextOwnerID != 100002 {
				t.Fatalf("got %v, next owner %d", got, s.data.NextOwnerID)
			}
			kept, _ := filepath.Glob(path + ".damaged-*")
			if len(kept) != 1 {
				t.Fatalf("damaged file kept as %v", kept)
			}
			if b, _ := os.ReadFile(kept[0]); string(b) != string(bad) {
				t.Fatal("the damaged file was changed")
			}
			if got := stones(open(t, path)); got != 6 { // written back: the next start is a normal one
				t.Fatalf("second start: %v", got)
			}
			if kept, _ := filepath.Glob(path + ".damaged-*"); len(kept) != 1 {
				t.Fatal("restored twice")
			}
		})
	}
}

// TestDamagedNoCopy: without a usable copy the start fails as before and no file is touched.
func TestDamagedNoCopy(t *testing.T) {
	for name, daily := range map[string]string{"none": "", "damaged too": "{", "no account": "{}"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "users.json")
		os.WriteFile(path, []byte("{\"users"), 0o644)
		want := 1
		if daily != "" {
			os.WriteFile(path+backupSuffix, []byte(daily), 0o644)
			want = 2
		}
		if _, err := Open(path); err == nil {
			t.Errorf("%s: opened", name)
		}
		if b, _ := os.ReadFile(path); string(b) != "{\"users" {
			t.Errorf("%s: file changed", name)
		}
		if e, _ := os.ReadDir(dir); len(e) != want {
			t.Errorf("%s: files %v", name, e)
		}
	}
	// A missing file is a new start on purpose (docs/setup.md), copy or not.
	path := filepath.Join(t.TempDir(), "users.json")
	os.WriteFile(path+backupSuffix, []byte(`{"nextOwnerId":100005,"users":[{"ownerUniqueId":100004}]}`), 0o644)
	if s := open(t, path); len(s.data.Users) != 0 {
		t.Error("a deleted file came back")
	}
}

// TestCopyFails: a copy that can't be written doesn't fail the save.
func TestCopyFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	if err := os.MkdirAll(path+backupSuffix+"/x", 0o755); err != nil { // a folder in its place
		t.Fatal(err)
	}
	s := open(t, path)
	if _, err := s.Create(1, nil); err != nil {
		t.Fatal(err)
	}
	if len(open(t, path).data.Users) != 1 {
		t.Error("not saved")
	}
}
