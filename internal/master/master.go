// Package master loads the client's master-data cache files (w.dgs.rel.mas/m!N, copied to
// raw/w.dgs.rel.mas) and serves them back to the client.
//
// A cache file is AES-256-CBC with a fixed key (see tools/decrypt_master.py):
//
//	0x01 | msgpack [structVersion, datasVersion] | msgpack records (row 0 = field names) | bin(32) SHA-256
//
// The records array is kept as the original msgpack bytes, so MasterDataDownload returns exactly
// what the original server sent (int widths, float64 times). versionCode = datasVersion: it is
// the value the client writes into the cache metadata after a download
// (MasterDatasDownloadTask.onMasterDataDownloadApiSucceed, from PublicMasterData.versionCode).
package master

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"barcarolle-rev/internal/msgpack"
)

// Special master data types.
const (
	TypePublic       = -1
	TypeGameRedirect = 114
)

// GameRedirectFields is GameRedirectMasterData.fieldNameArray (.cctor 0x10F2978).
var GameRedirectFields = []any{"gameRedirectId", "platformType", "appVersionCode", "fromServerType", "toServerType"}

// PublicFields is PublicMasterData.fieldNameArray (.cctor 0x10A9AE0).
var PublicFields = []any{"masterDataType", "versionCode", "hashBinary", "datasBinary"}

var cacheToken = mustHex("4ffc8898ebf8fbe10c3d4a2f9153f41ba753ddfaa8de743b6e8774f77dd38c78" +
	"1ad5968bb1552ee237f676c16c65a79a")

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// App.WorkDataMap<T>.unpackToken.
func cacheKeyIV() (key, iv []byte) {
	key, iv = make([]byte, 32), make([]byte, 16)
	for n, i := 0, 6; n < 32; n, i = n+1, (i+3)%32 {
		key[n] = cacheToken[i] ^ 0xA7
	}
	for n, i := 0, 5; n < 16; n, i = n+1, (i+3)%16 {
		iv[n] = cacheToken[32+i] ^ 0x8D
	}
	return
}

// Table is one master data table.
type Table struct {
	Type          int
	Name          string
	StructVersion int
	VersionCode   int
	Records       msgpack.Raw // the records array, row 0 = field names
	Rows          int
}

// Fields returns the header row.
func (t *Table) Fields() ([]string, error) {
	recs, err := t.Decode()
	if err != nil {
		return nil, err
	}
	return headerOf(recs), nil
}

func headerOf(recs []any) []string {
	if len(recs) == 0 {
		return nil
	}
	h, _ := recs[0].([]any)
	out := make([]string, len(h))
	for i, f := range h {
		out[i], _ = f.(string)
	}
	return out
}

// Decode decodes the records array.
func (t *Table) Decode() ([]any, error) {
	v, err := msgpack.Unmarshal(t.Records)
	if err != nil {
		return nil, err
	}
	recs, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: records is %T", t.Name, v)
	}
	return recs, nil
}

// RowMaps returns the rows as field-name maps.
func (t *Table) RowMaps() ([]map[string]any, error) {
	recs, err := t.Decode()
	if err != nil {
		return nil, err
	}
	h := headerOf(recs)
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs[min(1, len(recs)):] {
		row, _ := r.([]any)
		m := make(map[string]any, len(h))
		for i, f := range h {
			if i < len(row) {
				m[f] = row[i]
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Set is all tables the server offers.
type Set struct {
	Tables map[int]*Table
	Types  map[int]string // every MasterDataType the client (v1.23.0) knows
	// Skipped lists cache files whose type the client doesn't know (newer build).
	Skipped []string

	// mu guards Tables once the server runs: Rotate swaps in new *Table values (a published Table is
	// never modified), and so does Translate. Load and ApplyOverrides run before serving and don't lock.
	mu  sync.RWMutex
	rot map[int]*rotState // event rotation state (rotation.go)
	cal Calendar          // calendar shift for opening an event on demand (rotation.go)

	orig map[string]*Table // the tables Translate changes, as they were before (translate.go)
}

// LoadTypes reads internal/gamedata/master_types.json ({"id": "name"}).
func LoadTypes(b []byte) (map[int]string, error) {
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	out := make(map[int]string, len(raw))
	for k, v := range raw {
		id, err := strconv.Atoi(k)
		if err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, nil
}

// Load reads every m!N file in dir. Types the client doesn't know are skipped.
func Load(dir string, types map[int]string) (*Set, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	key, iv := cacheKeyIV()
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	s := &Set{Tables: map[int]*Table{}, Types: types}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "m!") {
			continue
		}
		id, err := strconv.Atoi(name[2:])
		if err != nil {
			continue
		}
		tname, known := types[id]
		if !known || id == TypeGameRedirect {
			s.Skipped = append(s.Skipped, name)
			continue
		}
		enc, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		t, err := parseCache(blk, iv, enc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		t.Type, t.Name = id, tname
		s.Tables[id] = t
	}
	sort.Strings(s.Skipped)
	return s, nil
}

func parseCache(blk cipher.Block, iv, enc []byte) (*Table, error) {
	if len(enc) == 0 || len(enc)%16 != 0 {
		return nil, fmt.Errorf("bad size %d", len(enc))
	}
	p := make([]byte, len(enc))
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(p, enc)
	pad := int(p[len(p)-1])
	if pad < 1 || pad > 16 || !bytes.Equal(p[len(p)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
		return nil, fmt.Errorf("bad padding")
	}
	p = p[:len(p)-pad]
	if len(p) < 2 || p[0] != 1 {
		return nil, fmt.Errorf("unknown format byte")
	}
	off := 1
	meta, n, err := msgpack.Decode(p[off:])
	if err != nil {
		return nil, fmt.Errorf("metadata: %w", err)
	}
	off += n
	n, err = msgpack.Skip(p[off:])
	if err != nil {
		return nil, fmt.Errorf("records: %w", err)
	}
	t := &Table{Records: msgpack.Raw(append([]byte(nil), p[off:off+n]...))}
	if m, ok := meta.([]any); ok && len(m) >= 2 {
		sv, _ := msgpack.Int(m[0])
		vc, _ := msgpack.Int(m[1])
		t.StructVersion, t.VersionCode = int(sv), int(vc)
	}
	recs, err := t.Decode()
	if err != nil {
		return nil, err
	}
	t.Rows = max(0, len(recs)-1)
	return t, nil
}

// Get returns a table by name.
func (s *Set) Get(name string) *Table {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.Tables {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// VersionCheckResponse builds the MasterDataVersionCheck reply: {header, datas} of PublicMasterData.
// GameRedirect (114) is always listed: the server always provides it (empty).
func (s *Set) VersionCheckResponse() msgpack.Map {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return msgpack.Map{{Key: "header", Value: PublicFields}, {Key: "datas", Value: s.publicRows()}}
}

func (s *Set) publicRows() []any {
	ids := make([]int, 0, len(s.Tables)+1)
	for id := range s.Tables {
		ids = append(ids, id)
	}
	if _, ok := s.Tables[TypeGameRedirect]; !ok {
		ids = append(ids, TypeGameRedirect)
	}
	sort.Ints(ids)
	rows := make([]any, 0, len(ids))
	for _, id := range ids {
		vc := 1
		if t, ok := s.Tables[id]; ok {
			vc = t.VersionCode
		}
		rows = append(rows, []any{id, vc, []byte{}, []byte{}})
	}
	return rows
}

// TableByType returns the published table of a MasterDataType.
func (s *Set) TableByType(typ int) (*Table, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.Tables[typ]
	return t, ok
}

// Records returns the records array for MasterDataDownload, or nil if the type isn't offered.
func (s *Set) Records(typ int) any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch typ {
	case TypeGameRedirect:
		return []any{GameRedirectFields} // header only, always: no active row means no redirect
	case TypePublic:
		return append([]any{PublicFields}, s.publicRows()...)
	}
	if t, ok := s.Tables[typ]; ok {
		return t.Records
	}
	return nil
}
