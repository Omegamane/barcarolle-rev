// Package store keeps per-player data in one JSON file (rewritten atomically on every change), with one
// copy a day beside it that takes over if the file is ever damaged (file.go).
//
// Player data is stored generically: Records maps a client UserData class name
// (e.g. "UnitUserData") to its rows, each a field-name map. The server encodes rows with the
// field list and kinds from internal/gamedata/userdata.json, so a new kind of user data
// needs no schema change here. Fine for a personal server; swap for SQLite if it grows.
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Record is one user data row (field name -> value). Numbers come back from JSON as float64;
// the encoder converts them by field kind.
type Record map[string]any

// User is one guest account.
type User struct {
	OwnerUniqueID     int                 `json:"ownerUniqueId"`
	UserSignatureID   string              `json:"userSignatureId"`
	CipherToken       string              `json:"cipherToken"` // hex, 48 bytes
	LoginSessionToken string              `json:"loginSessionToken"`
	CreatedAt         int64               `json:"createdAt"`
	Records           map[string][]Record `json:"records"`
	NextID            map[string]int      `json:"nextId"`

	// Owner reset (the title screen's "delete account", internal/server/transfer.go): the device's
	// pending token, the guest made for it, and when the reset finished (the account is kept).
	ResetToken    string `json:"resetToken,omitempty"`
	ResetNewOwner int    `json:"resetNewOwner,omitempty"`
	ResetAt       int64  `json:"resetAt,omitempty"`
}

// NewCredentials gives u a new cipherToken, userSignatureId and loginSessionToken, so a device
// holding the old ones can no longer sign in (account transfer). Call it inside Update.
func (s *Store) NewCredentials(u *User) {
	s.data.RetiredSignatures = append(s.data.RetiredSignatures, u.UserSignatureID)
	s.backedUp = time.Time{} // the daily copy must know the device's new login
	u.UserSignatureID, u.CipherToken, u.LoginSessionToken = s.randHex(16), s.randHex(48), s.randHex(16)
}

// Token returns the decoded cipherToken.
func (u *User) Token() []byte {
	b, _ := hex.DecodeString(u.CipherToken)
	return b
}

// NewID allocates the next unique id for a class (starting at 1).
func (u *User) NewID(class string) int {
	if u.NextID == nil {
		u.NextID = map[string]int{}
	}
	u.NextID[class]++
	return u.NextID[class]
}

// Add appends a record to a class.
func (u *User) Add(class string, r Record) {
	if u.Records == nil {
		u.Records = map[string][]Record{}
	}
	u.Records[class] = append(u.Records[class], r)
}

// First returns the first record of a class, or nil.
func (u *User) First(class string) Record {
	if rs := u.Records[class]; len(rs) > 0 {
		return rs[0]
	}
	return nil
}

type fileData struct {
	NextOwnerID int     `json:"nextOwnerId"`
	Users       []*User `json:"users"`
	// RetiredSignatures are the userSignatureIds that stopped working on purpose: the account moved to
	// another device or was deleted. Any other unknown one may belong to data restored later.
	RetiredSignatures []string `json:"retiredSignatures,omitempty"`
}

// Store is the user database.
type Store struct {
	mu   sync.Mutex
	path string // empty: in memory only (OpenMemory)
	data fileData
	rand io.Reader

	backedUp time.Time // when the daily copy was made; zero: make one at the next save
}

func newFileData() fileData { return fileData{NextOwnerID: 100001} }

// Open loads (or creates) the store at path. A damaged file is replaced by its daily copy.
func Open(path string) (*Store, error) {
	s := &Store{path: path, data: newFileData(), rand: rand.Reader}
	if st, err := os.Stat(path + backupSuffix); err == nil {
		s.backedUp = st.ModTime()
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		if err := s.restore(b, err); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// OpenMemory is an empty store that is never written to disk (replays).
func OpenMemory() *Store {
	return &Store{data: newFileData(), rand: rand.Reader}
}

// SetRand replaces the source of new credentials (crypto/rand); replays fix a seed.
func (s *Store) SetRand(r io.Reader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rand = r
}

func (s *Store) save() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(&s.data, "", " ")
	if err != nil {
		return err
	}
	if err := WriteFile(s.path, b); err != nil {
		return err
	}
	s.backup(b)
	return nil
}

// BySignature finds a user by userSignatureId.
func (s *Store) BySignature(id string) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if u.UserSignatureID == id {
			return u
		}
	}
	return nil
}

// Retired reports whether this userSignatureId was replaced by a transfer or deleted with its account.
func (s *Store) Retired(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.data.RetiredSignatures, id)
}

// BySession finds a user by loginSessionToken.
func (s *Store) BySession(tok string) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if u.LoginSessionToken == tok {
			return u
		}
	}
	return nil
}

// ByOwner finds a user by ownerUniqueId.
func (s *Store) ByOwner(id int) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if u.OwnerUniqueID == id {
			return u
		}
	}
	return nil
}

func (s *Store) randHex(n int) string {
	b := make([]byte, n)
	if _, err := io.ReadFull(s.rand, b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Create makes a new guest with fresh credentials; seed fills its starter data.
func (s *Store) Create(now int64, seed func(*User)) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := &User{
		OwnerUniqueID:     s.data.NextOwnerID,
		UserSignatureID:   s.randHex(16),
		CipherToken:       s.randHex(48),
		LoginSessionToken: s.randHex(16),
		CreatedAt:         now,
		Records:           map[string][]Record{},
		NextID:            map[string]int{},
	}
	s.data.NextOwnerID++
	if seed != nil {
		seed(u)
	}
	s.data.Users = append(s.data.Users, u)
	s.backedUp = time.Time{} // the daily copy must know the new login
	return u, s.save()
}

// Users returns every stored user (a snapshot of the list; the users themselves are shared).
func (s *Store) Users() []*User {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*User(nil), s.data.Users...)
}

// Update runs fn under the store lock and saves.
func (s *Store) Update(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := fn(); err != nil {
		return err
	}
	return s.save()
}

// NewSessionToken issues a new loginSessionToken for u and saves.
func (s *Store) NewSessionToken(u *User) error {
	return s.Update(func() error {
		u.LoginSessionToken = s.randHex(16)
		return nil
	})
}

// Delete removes the user with this ownerUniqueId and saves. It reports whether one was found.
// The owner id is never reused (NextOwnerID only grows).
func (s *Store) Delete(ownerID int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, u := range s.data.Users {
		if u.OwnerUniqueID == ownerID {
			s.data.Users = append(s.data.Users[:i], s.data.Users[i+1:]...)
			s.data.RetiredSignatures = append(s.data.RetiredSignatures, u.UserSignatureID)
			return true, s.save()
		}
	}
	return false, nil
}

// View runs fn under the store lock without saving (for reading records handlers may change).
func (s *Store) View(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}
