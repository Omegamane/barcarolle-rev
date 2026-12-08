package msgpack

import "testing"

// FuzzDecode: whatever a client sends, decoding returns a value or an error, never a panic or a huge allocation.
func FuzzDecode(f *testing.F) {
	for _, seed := range [][]byte{{0x80}, {0x93, 1, 2, 3}, {0xdd, 0x7f, 0xff, 0xff, 0xff}, {0xc6, 0xff, 0xff, 0xff, 0xff},
		{0xdb, 0x7f, 0xff, 0xff, 0xff, 'a'}, {0xc9, 0xff, 0xff, 0xff, 0xff, 1}, {0x81, 0xa1, 'k', 0x91, 0xc0}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v, n, err := Decode(b)
		if err != nil {
			return
		}
		if n > len(b) {
			t.Fatalf("used %d of %d bytes", n, len(b))
		}
		if _, err := Marshal(v); err != nil {
			t.Fatalf("decoded %#v but can't encode it: %v", v, err)
		}
		if m, err := Skip(b); err != nil || m != n {
			t.Fatalf("Skip: %d, %v; Decode used %d", m, err, n)
		}
	})
}
