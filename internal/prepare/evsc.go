package prepare

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

const opBranchDisp = 55

// scriptText is a text of an adventure script: a message (speaker, text) or a choice (its two answers).
type scriptText struct {
	at       int // index of the instruction's command
	op       int
	a, b     string
	size     int  // a message's font size
	pictured bool // after the script's first still or movie
}

// rewriteScript gives every message and choice of a compiled script (EVSC4.00) to edit, which may change a and b,
// and writes the script again. Like the game's compiler, every string gets its own copy in the table: unedited,
// the bytes stay the same (true of all 523 scripts).
func rewriteScript(src []byte, edit func(t *scriptText)) (out []byte, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("damaged adventure script: %v", x)
		}
	}()
	if len(src) < 0x2C || string(src[:8]) != "EVSC4.00" {
		return nil, fmt.Errorf("not an EVSC4.00 adventure script")
	}
	var h [9]int
	for i := range h {
		h[i] = int(binary.LittleEndian.Uint32(src[8+4*i:]))
	}
	if h[0] != 0x2C || h[5] != 0 || h[7] != 0 {
		return nil, fmt.Errorf("an adventure script with debug data or another header")
	}
	if h[0]+8*h[1] > len(src) || h[2]+h[3] > len(src) {
		return nil, fmt.Errorf("an adventure script that was cut off")
	}
	words, table := src[h[0]:h[0]+8*h[1]], src[h[2]:h[2]+h[3]]
	word := func(i int) (kind byte, v uint32) { return words[8*i], binary.LittleEndian.Uint32(words[8*i+4:]) }
	str := func(i int) string {
		kind, v := word(i)
		if kind != 3 {
			panic(fmt.Sprintf("command %d isn't a string", i))
		}
		s, _, ok := strings.Cut(string(table[v:]), "\x00")
		if !ok {
			panic("a string without an end")
		}
		return s
	}
	s := &script{}
	changed := map[int]string{}
	pictured := false
	for i := range h[1] {
		kind, v := word(i)
		switch kind {
		case 0:
			switch op, argc := int(v&0xFFFF), int(v>>16); {
			case op == opMoviePlay || op == opStillRegister:
				pictured = true
			case op == opReadMessage && argc == 5, op == opBranchDisp && argc == 2:
				t := scriptText{at: i, op: op, a: str(i + 1), b: str(i + 2), pictured: pictured}
				if op == opReadMessage {
					_, n := word(i + 3)
					t.size = int(n)
				}
				edit(&t)
				changed[i+1], changed[i+2] = t.a, t.b
			}
			s.word(kind, v)
		case 3:
			text, ok := changed[i]
			if !ok {
				text = str(i)
			}
			s.text(text)
		default:
			s.word(kind, v)
		}
	}
	b := s.bytes()
	binary.LittleEndian.PutUint32(b[8+4*8:], uint32(h[8]))
	return b, nil
}

const (
	opMoviePlay     = 59
	opStillRegister = 72
)

// stringTable is a synopsis file: STRL1.00, the count, an (id, offset of the text) per entry, the texts.
func stringTable(text string) []byte {
	b := []byte("STRL1.00")
	for _, v := range []uint32{1, 0, 20} {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return append(append(b, text...), 0)
}

func readStringTable(b []byte) (string, error) {
	if !slices.Equal(b[:min(20, len(b))], stringTable("")[:20]) {
		return "", fmt.Errorf("not a synopsis file with one text")
	}
	s, _, _ := strings.Cut(string(b[20:]), "\x00")
	return s, nil
}
