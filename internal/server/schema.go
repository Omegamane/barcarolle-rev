package server

import (
	"encoding/hex"
	"encoding/json"
	"strings"

	"barcarolle-rev/internal/msgpack"
	"barcarolle-rev/internal/store"
)

// Field is one user data field: name, wire kind (int, bool, string, float, double, time, bin,
// unknown) and C# type, from internal/gamedata/userdata.json.
type Field struct{ Name, Kind, Type string }

// Schemas maps a UserData class to its fields in fieldNameArray order.
type Schemas map[string][]Field

// LoadSchemas parses userdata.json.
func LoadSchemas(b []byte) (Schemas, error) {
	var raw map[string][][3]string
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	out := make(Schemas, len(raw))
	for c, fs := range raw {
		for _, f := range fs {
			out[c] = append(out[c], Field{f[0], f[1], f[2]})
		}
	}
	return out, nil
}

// RespSpec is what an extract function reads: its keys and [Out] parameters.
type RespSpec struct {
	Keys []string    `json:"keys"`
	Outs [][2]string `json:"outs"` // [C# type, name]
}

// LoadResponses parses responses.json.
func LoadResponses(b []byte) (map[string]RespSpec, error) {
	var out map[string]RespSpec
	return out, json.Unmarshal(b, &out)
}

// Header returns the field names as a header row.
func (s Schemas) Header(class string) []any {
	fs := s[class]
	h := make([]any, len(fs))
	for i, f := range fs {
		h[i] = f.Name
	}
	return h
}

// Row encodes a record as an array in field order.
func (s Schemas) Row(class string, r store.Record) []any {
	fs := s[class]
	row := make([]any, len(fs))
	for i, f := range fs {
		row[i] = encodeValue(f.Kind, r[f.Name])
	}
	return row
}

// Map encodes a record as an ordered map. Binary fields without a value are left out so the
// client keeps its default.
func (s Schemas) Map(class string, r store.Record) msgpack.Map {
	fs := s[class]
	m := make(msgpack.Map, 0, len(fs))
	for _, f := range fs {
		v, ok := r[f.Name]
		if f.Kind == "bin" && (!ok || v == nil) {
			continue
		}
		m = append(m, msgpack.KV{Key: f.Name, Value: encodeValue(f.Kind, v)})
	}
	return m
}

func encodeValue(kind string, v any) any {
	switch kind {
	case "bool":
		b, _ := v.(bool)
		return b
	case "string":
		s, _ := v.(string)
		return s
	case "float":
		return float32(toFloat(v))
	case "double", "time":
		return toFloat(v)
	case "bin":
		switch x := v.(type) {
		case []byte:
			return x
		case string: // stored as hex in the JSON store
			b, _ := hex.DecodeString(x)
			return b
		}
		return []byte{}
	default: // int and unknown
		if b, ok := v.(bool); ok {
			if b {
				return int64(1)
			}
			return int64(0)
		}
		n, _ := msgpack.Int(v)
		return n
	}
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	}
	n, _ := msgpack.Int(v)
	return float64(n)
}

// singleton returns the user's record of a class, or a default one with the owner id and the
// primary key (first field, xxxUniqueId) set to the owner id.
func (s Schemas) singleton(class string, u *store.User) store.Record {
	if u != nil {
		if r := u.First(class); r != nil {
			return r
		}
	}
	r := store.Record{}
	if u == nil {
		return r
	}
	fs := s[class]
	for i, f := range fs {
		if f.Name == "ownerUniqueId" || (i == 0 && strings.HasSuffix(f.Name, "UniqueId")) {
			r[f.Name] = u.OwnerUniqueID
		}
	}
	return r
}

// shapeResponse builds a reply for any endpoint from its extract function's keys:
//
//	xxxHeader / header -> field names of the matching [Out] class
//	xxxDatas  / datas  -> the user's records of that class (lists with one class only)
//	data               -> the user's (or a default) record of the single [Out] class
//
// Unrecognised scalar keys get a zero value and are reported in the note.
func (s *Server) shapeResponse(ep string, u *store.User) (msgpack.Map, string) {
	spec, ok := s.responses[ep]
	if !ok {
		return msgpack.Map{}, ""
	}
	type out struct {
		class, name string
		list        bool
	}
	var outs []out
	classCount := map[string]int{}
	for _, o := range spec.Outs {
		c := strings.TrimSuffix(o[0], "[]")
		outs = append(outs, out{c, strings.ToLower(o[1]), strings.HasSuffix(o[0], "[]")})
		classCount[c]++
	}
	classFor := func(prefix string, list bool) (out, bool) {
		prefix = strings.ToLower(prefix)
		var cands []out
		for _, o := range outs {
			if o.list == list {
				cands = append(cands, o)
			}
		}
		if len(cands) == 1 {
			return cands[0], true
		}
		for _, o := range cands {
			if prefix != "" && strings.Contains(o.name, prefix) {
				return o, true
			}
		}
		if len(cands) > 0 {
			return cands[0], true
		}
		return out{}, false
	}
	m := msgpack.Map{}
	var notes []string
	for _, k := range spec.Keys {
		lk := strings.ToLower(k)
		switch {
		case strings.HasSuffix(lk, "header"):
			o, ok := classFor(k[:len(k)-6], true)
			h := []any{}
			if ok {
				h = s.schemas.Header(o.class)
			}
			m = append(m, msgpack.KV{Key: k, Value: h})
		case strings.HasSuffix(lk, "datas"):
			o, ok := classFor(k[:len(k)-5], true)
			rows := []any{}
			if ok && u != nil && classCount[o.class] == 1 {
				for _, r := range u.Records[o.class] {
					if o.class == "PresentUserData" || o.class == "PresentHistoryUserData" {
						r = s.presentRecord(r)
					}
					rows = append(rows, s.schemas.Row(o.class, r))
				}
			}
			m = append(m, msgpack.KV{Key: k, Value: rows})
		case k == "data":
			o, ok := classFor("", false)
			if !ok {
				m = append(m, msgpack.KV{Key: k, Value: msgpack.Map{}})
				notes = append(notes, "data: no [Out] class")
				continue
			}
			m = append(m, msgpack.KV{Key: k, Value: s.schemas.Map(o.class, s.schemas.singleton(o.class, u))})
		case k == "started":
			m = append(m, msgpack.KV{Key: k, Value: false})
		default:
			m = append(m, msgpack.KV{Key: k, Value: 0})
			notes = append(notes, k+"=0 (guessed)")
		}
	}
	return m, strings.Join(notes, "; ")
}
