package apicodec

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"barcarolle-rev/internal/msgpack"
)

// testdata/vectors.json is written by tools/gen_codec_vectors.py from tools/apicodec.py.
type vectors struct {
	Seal []struct {
		Token, Plain, D, H string
	}
	Hash []struct {
		Text, Salt string
		Loop       int
		Hex        string
	}
	AssetPath []struct{ Name, Path string } `json:"asset_path"`
	B64       []struct{ Raw, Enc string }
}

func load(t *testing.T) vectors {
	t.Helper()
	b, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenMatchesPython(t *testing.T) {
	for i, v := range load(t).Seal {
		tok, plain := unhex(t, v.Token), unhex(t, v.Plain)
		d, h, err := Seal(plain, tok)
		if err != nil {
			t.Fatal(err)
		}
		if d != v.D || h != v.H {
			t.Errorf("#%d seal mismatch", i)
		}
		got, err := Open(v.D, v.H, tok, true)
		if err != nil {
			t.Fatalf("#%d open: %v", i, err)
		}
		if !bytes.Equal(got, plain) {
			t.Errorf("#%d open mismatch", i)
		}
		// form round trip
		d2, h2, err := DecodeForm(EncodeForm(d, h))
		if err != nil || d2 != d || h2 != h {
			t.Errorf("#%d form round trip failed: %v", i, err)
		}
	}
}

func TestMsgpackRoundTripMatchesPython(t *testing.T) {
	for i, v := range load(t).Seal {
		plain := unhex(t, v.Plain)
		val, err := msgpack.Unmarshal(plain)
		if err != nil {
			t.Fatalf("#%d decode: %v", i, err)
		}
		re, err := msgpack.Marshal(val)
		if err != nil {
			t.Fatalf("#%d encode: %v", i, err)
		}
		if !bytes.Equal(re, plain) {
			t.Errorf("#%d re-encoded msgpack differs from Python's (%d vs %d bytes)", i, len(re), len(plain))
		}
		n, err := msgpack.Skip(plain)
		if err != nil || n != len(plain) {
			t.Errorf("#%d skip = %d, %v", i, n, err)
		}
	}
}

func TestSealValueOrderedMap(t *testing.T) {
	v := load(t).Seal[1] // {"token": ..., "platformType": 3, ...} with the default token
	m := msgpack.Map{
		{Key: "token", Value: "00000000-1111-4222-8333-444444444444"},
		{Key: "platformType", Value: 3},
		{Key: "ipAddress", Value: ""},
		{Key: "fetchPolicy", Value: 0},
		{Key: "supportDataFormat", Value: 2},
	}
	d, h, err := SealValue(m, DefaultToken)
	if err != nil {
		t.Fatal(err)
	}
	if v.Token != hex.EncodeToString(DefaultToken) || d != v.D || h != v.H {
		t.Fatal("SealValue of an ordered map differs from Python's seal()")
	}
	got, err := OpenValue(d, h, DefaultToken)
	if err != nil {
		t.Fatal(err)
	}
	if tok, _ := got.(msgpack.Map).Get("token"); tok != "00000000-1111-4222-8333-444444444444" {
		t.Fatalf("decoded token = %v", tok)
	}
}

func TestOpenRejects(t *testing.T) {
	v := load(t).Seal[1]
	if _, err := Open(v.D, "00", unhex(t, v.Token), true); err != ErrHash {
		t.Errorf("bad hash: err = %v", err)
	}
	if _, err := Open(v.D, v.H, make([]byte, 48), true); err == nil {
		t.Error("wrong token accepted")
	}
}

func TestHashes(t *testing.T) {
	vs := load(t)
	for _, v := range vs.Hash {
		if got := MakeSHA256Hash(v.Text, v.Salt, v.Loop); got != v.Hex {
			t.Errorf("MakeSHA256Hash(%q,%q,%d) = %s, want %s", v.Text, v.Salt, v.Loop, got, v.Hex)
		}
	}
	for _, v := range vs.AssetPath {
		if got := AssetBundleFilePath(v.Name); got != v.Path {
			t.Errorf("AssetBundleFilePath(%q) = %s, want %s", v.Name, got, v.Path)
		}
	}
	for _, v := range vs.B64 {
		raw := unhex(t, v.Raw)
		if got := B64Encode(raw); got != v.Enc {
			t.Errorf("B64Encode(%x) = %s, want %s", raw, got, v.Enc)
		}
		back, err := B64Decode(v.Enc)
		if err != nil || !bytes.Equal(back, raw) {
			t.Errorf("B64Decode(%s) = %x, %v", v.Enc, back, err)
		}
	}
	if MasterCacheToken(114, 3) != "114.3" {
		t.Error("MasterCacheToken")
	}
}
