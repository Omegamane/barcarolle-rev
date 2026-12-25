package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

// WriteFile replaces path in one step: a reader, or a start after a crash, finds the old content or the
// new one, never a part. The data is on the disk before the swap; without that, a power loss can leave
// the new name with no content.
func WriteFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp) // a full disk: don't keep the part that fitted
		return err
	}
	// The swap itself. Not every system can sync a folder (Windows); then the old file may come back, whole.
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

const (
	backupSuffix = ".daily"
	backupEvery  = 24 * time.Hour
	backupRetry  = time.Hour // after a copy that failed
)

// backup writes b, the data just saved, beside the save file when the copy there is a day old or missing.
// A failure only costs the copy: the save itself is done.
func (s *Store) backup(b []byte) {
	now := time.Now()
	if age := now.Sub(s.backedUp); age >= 0 && age < backupEvery {
		return
	}
	s.backedUp = now
	if err := WriteFile(s.path+backupSuffix, b); err != nil {
		s.backedUp = now.Add(backupRetry - backupEvery)
		log.Printf("daily copy of %s: %v", filepath.Base(s.path), err)
	}
}

// restore loads the daily copy in place of a save file that is not readable JSON (damaged: cause). The
// damaged file is kept beside it under a new name. Without a usable copy nothing is changed.
func (s *Store) restore(damaged []byte, cause error) error {
	fail := func(err error) error {
		return fmt.Errorf("%s is damaged (%w) and the daily copy can't replace it: %w", s.path, cause, err)
	}
	b, err := os.ReadFile(s.path + backupSuffix)
	if err != nil {
		return fail(err)
	}
	data := newFileData()
	if err := json.Unmarshal(b, &data); err != nil {
		return fail(err)
	}
	if len(data.Users) == 0 {
		return fail(errors.New("it holds no account"))
	}
	aside := s.path + ".damaged-" + time.Now().Format("20060102-150405")
	if err := WriteFile(aside, damaged); err != nil {
		return fail(err)
	}
	if err := WriteFile(s.path, b); err != nil {
		return fail(err)
	}
	s.data = data
	log.Printf("WARNING: %s was damaged (%v). The copy from %s is used instead; what was played after it is lost. The damaged file is kept as %s",
		s.path, cause, s.backedUp.Format("2006-01-02 15:04"), filepath.Base(aside))
	return nil
}
