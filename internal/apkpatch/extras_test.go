package apkpatch

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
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

// TestWordWrap runs the code at the start of the client's three line-breaking functions, in a small interpreter written
// from the ARM manual: Japanese texts go on to the original function with everything as it was, others come back whole.
func TestWordWrap(t *testing.T) {
	const text, over, stack, omission = 0x1000, 0x8000, 0x9000, 0xABCD
	code, newLine, overAt, molding := wordWrap(0x28F2558)
	type result struct {
		next      int // where it goes on, 0 = returned
		x         [32]uint64
		over      uint32
		cut       int // characters kept by Substring, -1 = not called
		concat    bool
		callerLR  bool
		stackBack bool
	}
	run := func(entry int, s string, columns, rows int) (r result) {
		mem := map[uint64]uint32{} // 16-bit units, by address
		chars := utf16.Encode([]rune(s))
		mem[text+0x10], mem[text+0x12] = uint32(len(chars)), 0
		for i, c := range chars {
			mem[uint64(text+0x14+2*i)] = uint32(c)
		}
		regs := map[uint64]uint64{} // 64-bit values on the stack
		x := &r.x
		for i := range x {
			x[i] = uint64(i) * 0x1111
		}
		if x[0] = text; s == "nil" {
			x[0] = 0
		}
		x[1], x[2], x[4], x[6], x[30], x[31] = uint64(columns), uint64(rows), omission, over, 0x77, stack
		r.over, r.cut = 9, -1
		var z, c bool
		sub := func(a, b uint32) uint32 { d := a - b; z, c = d == 0, a >= b; return d }
		sp := func() uint64 { return x[31] }
		get := func(i uint32) uint64 { // as an operand 31 is zero here
			if i == 31 {
				return 0
			}
			return x[i]
		}
		done := func(next int) result {
			r.next, r.callerLR, r.stackBack = next, x[30] == 0x77, sp() == stack
			return r
		}
		for pc, steps := entry, 0; steps < 10000; steps++ {
			w := binary.LittleEndian.Uint32(code[pc-0x28F2558:])
			rd, rn, rm := w&31, w>>5&31, w>>16&31
			next := pc + 4
			rel19 := pc + int(int32(w<<8)>>13)*4
			switch {
			case w == 0xD65F03C0: // RET
				return done(0)
			case w == insertNewLineOld || w == moldingOverOld || w == moldingOld:
				b := binary.LittleEndian.Uint32(code[pc+4-0x28F2558:])
				if b>>26 != 5 {
					t.Fatalf("no branch after the replaced instruction: %08x", b)
				}
				return done(pc + 4 + int(int32(b<<6)>>6)*4)
			case w>>24 == 0xB4: // CBZ (64-bit)
				if x[rd] == 0 {
					next = rel19
				}
			case w>>24 == 0x34: // CBZ (32-bit)
				if uint32(x[rd]) == 0 {
					next = rel19
				}
			case w>>24 == 0x54: // B.cond
				if map[uint32]bool{0: z, 1: !z, 2: c, 8: c && !z}[w&15] {
					next = rel19
				}
				if w&15 != 0 && w&15 != 1 && w&15 != 2 && w&15 != 8 {
					t.Fatalf("condition %d", w&15)
				}
			case w>>22 == 0x2E5: // LDR (32-bit, offset)
				at := x[rn] + uint64(w>>10&0xFFF)*4
				x[rd] = uint64(mem[at] | mem[at+2]<<16)
			case w>>21 == 0x3C2 && w>>10&3 == 1: // LDRH (post-index)
				x[rd] = uint64(mem[x[rn]])
				x[rn] += uint64(w >> 12 & 0x1FF)
			case w>>22 == 0x244: // ADD (64-bit immediate; 31 is sp)
				x[rd] = x[rn] + uint64(w>>10&0xFFF)
			case w>>23 == 0xE2: // SUBS (32-bit immediate)
				v := w >> 10 & 0xFFF
				if w>>22&1 == 1 {
					v <<= 12
				}
				if d := sub(uint32(get(rn)), v); rd != 31 {
					x[rd] = uint64(d)
				}
			case w>>22 == 0x144: // SUB (32-bit immediate)
				x[rd] = uint64(uint32(x[rn]) - w>>10&0xFFF)
			case w>>21 == 0x3D2 && w>>10&3 == 2: // CCMP (32-bit immediate)
				if w>>12&15 != 0 {
					t.Fatalf("ccmp condition %d", w>>12&15)
				}
				if z {
					sub(uint32(x[rn]), rm)
				} else {
					z, c = w>>2&1 == 1, w>>1&1 == 1
				}
			case w>>21 == 0x358 && w>>10&63 == 0: // SUBS (32-bit register)
				sub(uint32(get(rn)), uint32(get(rm)))
				if rd != 31 {
					t.Fatal("subs")
				}
			case w>>21 == 0xD8 && w>>10&63 == 31: // MUL (32-bit)
				x[rd] = uint64(uint32(x[rn]) * uint32(x[rm]))
			case w>>22 == 0x14C && w>>10&63+1 == w>>16&63: // UBFM as LSL (32-bit)
				x[rd] = uint64(uint32(x[rn]) << (31 - w>>10&63))
			case w>>22 == 0xE4: // STRB
				if x[rn]+uint64(w>>10&0xFFF) != over {
					t.Fatalf("writes a byte at %#x", x[rn])
				}
				r.over = uint32(get(rd))
			case w>>23 == 0xA5: // MOVZ (32-bit)
				x[rd] = uint64(w >> 5 & 0xFFFF)
			case w&0xFFE0FFE0 == 0x2A0003E0 || w&0xFFE0FFE0 == 0xAA0003E0: // MOV
				x[rd] = get(rm)
			case w>>22 == 0x2A6: // STP (64-bit, pre-index)
				x[rn] += uint64(int64(int32(w<<10)>>25) * 8)
				regs[x[rn]], regs[x[rn]+8] = x[rd], x[w>>10&31]
			case w>>22 == 0x2A3: // LDP (64-bit, post-index)
				x[rd], x[w>>10&31] = regs[x[rn]], regs[x[rn]+8]
				x[rn] += uint64(int64(int32(w<<10)>>25) * 8)
			case w>>22 == 0x3E4: // STR (64-bit)
				regs[x[rn]+uint64(w>>10&0xFFF)*8] = x[rd]
			case w>>22 == 0x3E5: // LDR (64-bit)
				x[rd] = regs[x[rn]+uint64(w>>10&0xFFF)*8]
			case w>>26 == 0x25: // BL
				if to := pc + int(int32(w<<6)>>6)*4; to != substringFn || x[0] != text || uint32(x[1]) != 0 || x[3] != 0 || sp()%16 != 0 {
					t.Fatalf("call of %#x with %x", to, x[:4])
				}
				r.cut = int(uint32(x[2]))
				for i := range 18 { // what a call may overwrite
					x[i] = 0xDEAD
				}
				x[0], x[30] = 0x5555, uint64(pc+4)
			case w>>26 == 5: // B
				if to := pc + int(int32(w<<6)>>6)*4; to != concatFn || x[0] != 0x5555 || x[1] != omission || x[2] != 0 {
					t.Fatalf("branch to %#x with %x", to, x[:3])
				}
				r.concat = true
				return done(0)
			default:
				t.Fatalf("%#x: unexpected instruction %08x", pc, w)
			}
			pc = next
		}
		t.Fatal("doesn't end")
		return
	}
	long := strings.Repeat("word ", 30)
	for _, c := range []struct {
		name          string
		entry, fn     int
		text          string
		columns, rows int
		orig          bool
		over, cut     int
	}{
		{"Japanese", newLine, insertNewLine, "味方全体の攻撃力アップ", 19, 0, true, 9, -1},
		{"Japanese at the end", newLine, insertNewLine, "HP 20%。", 19, 0, true, 9, -1},
		{"first Japanese character", newLine, insertNewLine, "a\u3000", 19, 0, true, 9, -1},
		{"last other character", newLine, insertNewLine, "a\u2fff", 19, 0, false, 9, -1},
		{"empty", newLine, insertNewLine, "", 19, 0, true, 9, -1},
		{"null", newLine, insertNewLine, "nil", 19, 0, true, 9, -1},
		{"English", newLine, insertNewLine, long, 19, 0, false, 9, -1},
		{"Japanese", molding, moldingString, "回復アイテム", 15, 3, true, 9, -1},
		{"English", molding, moldingString, "Restores ★ AP.\nTwice.", 15, 3, false, 9, -1},
		{"English comment", molding, moldingString, long, 14, 5, true, 9, -1},
		{"14 columns", molding, moldingString, long, 14, 3, false, 9, -1},
		{"5 rows", molding, moldingString, long, 15, 5, false, 9, -1},
		{"null", molding, moldingString, "nil", 15, 3, true, 9, -1},
		{"Japanese", overAt, moldingOverString, strings.Repeat("攻", 90), 19, 2, true, 9, -1},
		{"null", overAt, moldingOverString, "nil", 19, 2, true, 9, -1},
		{"just fits", overAt, moldingOverString, long[:76], 19, 2, false, 0, -1},
		{"one too many", overAt, moldingOverString, long[:77], 19, 2, false, 1, 73},
		{"three rows", overAt, moldingOverString, long[:115], 19, 3, false, 1, 111},
	} {
		r := run(c.entry, c.text, c.columns, c.rows)
		if want := map[bool]int{true: c.fn + 4}[c.orig]; r.next != want {
			t.Errorf("%s: goes on at %#x, want %#x", c.name, r.next, want)
		}
		if int(r.over) != c.over || r.cut != c.cut || r.concat != (c.cut >= 0) || !r.callerLR || !r.stackBack {
			t.Errorf("%s: over %d, cut %d, %+v", c.name, r.over, r.cut, r)
		}
		for i, v := range r.x { // the original function needs its arguments, the caller its registers
			if i >= 9 && i <= 11 || !c.orig && i < 18 {
				continue
			}
			want := uint64(i) * 0x1111
			switch i {
			case 0:
				if want = text; c.text == "nil" {
					want = 0
				}
			case 1:
				want = uint64(c.columns)
			case 2:
				want = uint64(c.rows)
			case 4:
				want = omission
			case 6:
				want = over
			case 30:
				want = 0x77
			case 31:
				want = stack
			}
			if v != want {
				t.Errorf("%s: x%d is %#x, want %#x", c.name, i, v, want)
			}
		}
		if !c.orig && c.cut < 0 && r.x[0] != text {
			t.Errorf("%s: returns %#x", c.name, r.x[0])
		}
	}
}
