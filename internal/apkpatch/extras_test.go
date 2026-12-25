package apkpatch

import (
	"encoding/binary"
	"testing"
	"time"
)

// TestJapanDateTime runs the added ARM64 code in a small interpreter (written from the ARM manual, not from
// the encoder) and compares the result with Go's clock in Japan.
func TestJapanDateTime(t *testing.T) {
	run := func(x0 uint64) uint64 {
		var x [32]uint64
		x[0] = x0
		code := japanDateTime()
		for pc := 0; pc < len(code); pc += 4 {
			w := binary.LittleEndian.Uint32(code[pc:])
			rd, rn, rm := w&31, w>>5&31, w>>16&31
			val, shift := uint64(w>>5&0xFFFF), w>>21&3*16
			switch {
			case w>>23 == 0x1A5: // MOVZ (64-bit)
				x[rd] = val << shift
			case w>>23 == 0x1E5: // MOVK (64-bit)
				x[rd] = x[rd]&^(0xFFFF<<shift) | val<<shift
			case w&0xFFE0FC00 == 0x8B000000: // ADD (shifted register, LSL #0)
				x[rd] = x[rn] + x[rm]
			case w&0xFFE0FC00 == 0x9B007C00: // MUL
				x[rd] = x[rn] * x[rm]
			case w == 0xD65F03C0: // RET
				return x[0]
			default:
				t.Fatalf("unexpected instruction %08x", w)
			}
			if rd != 0 && rd != 8 {
				t.Fatalf("writes x%d", rd)
			}
		}
		t.Fatal("no return")
		return 0
	}
	japan := time.FixedZone("JST", 9*3600)
	year1 := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, want := range []time.Time{
		time.Date(1970, 1, 1, 9, 0, 0, 0, japan),
		time.Date(2026, 12, 26, 4, 59, 59, 0, japan),
		time.Date(2026, 12, 28, 5, 0, 0, 0, japan),
		time.Date(2027, 1, 1, 0, 0, 0, 0, japan),
		time.Date(2028, 2, 29, 23, 59, 59, 0, japan),
	} {
		ticks := run(uint64(want.Unix()))
		if ticks>>62 != 0 || ticks%10000000 != 0 { // the top two bits are DateTime's kind
			t.Fatalf("%v: ticks %d", want, ticks)
		}
		s := int64(ticks / 10000000)
		got := year1.AddDate(0, 0, int(s/86400)).Add(time.Duration(s%86400) * time.Second)
		if got.Format(time.DateTime) != want.Format(time.DateTime) || got.Weekday() != want.Weekday() {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}
