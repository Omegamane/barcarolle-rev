package unity

import (
	"encoding/binary"
	"errors"
)

var errLZ4 = errors.New("damaged LZ4 data")

// lz4Unpack decodes one LZ4 block of a known unpacked size.
func lz4Unpack(src []byte, size int) ([]byte, error) {
	if size < 0 || size > maxFile || size > len(src)*255+16 { // LZ4 can't shrink more than that
		return nil, errLZ4
	}
	out := make([]byte, 0, size)
	p := 0
	length := func(n int) (int, bool) {
		if n != 15 {
			return n, true
		}
		for {
			if p >= len(src) {
				return 0, false
			}
			b := src[p]
			p++
			if n += int(b); b != 255 {
				return n, true
			}
		}
	}
	for p < len(src) {
		tok := src[p]
		p++
		lit, ok := length(int(tok >> 4))
		if !ok || lit > len(src)-p || lit > size-len(out) {
			return nil, errLZ4
		}
		out = append(out, src[p:p+lit]...)
		p += lit
		if p == len(src) { // the last sequence has no match
			break
		}
		if len(src)-p < 2 {
			return nil, errLZ4
		}
		off := int(binary.LittleEndian.Uint16(src[p:]))
		p += 2
		n, ok := length(int(tok & 15))
		n += 4
		if !ok || off == 0 || off > len(out) || n > size-len(out) {
			return nil, errLZ4
		}
		from := len(out) - off
		if off >= n {
			out = append(out, out[from:from+n]...)
		} else { // the match overlaps what it writes
			for i := 0; i < n; i++ {
				out = append(out, out[from+i])
			}
		}
	}
	if len(out) != size {
		return nil, errLZ4
	}
	return out, nil
}

const (
	lz4HashBits  = 15
	lz4Window    = 65535
	lz4Attempts  = 256
	lz4LastBytes = 5  // a block ends with at least 5 literals
	lz4MatchEnd  = 12 // and no match starts in its last 12 bytes
)

// lz4Pack encodes one LZ4 block: hash chains with one step of lazy matching, close to lz4hc's size.
func lz4Pack(src []byte) []byte {
	out := make([]byte, 0, len(src)/2+16)
	var head [1 << lz4HashBits]int32 // position + 1
	prev := make([]int32, len(src))
	next := 0 // positions below are in the chains
	hash := func(i int) uint32 { return binary.LittleEndian.Uint32(src[i:]) * 2654435761 >> (32 - lz4HashBits) }
	limit := len(src) - lz4LastBytes
	find := func(i int) (pos, n int) {
		for ; next <= i; next++ {
			h := hash(next)
			prev[next] = head[h]
			head[h] = int32(next + 1)
		}
		c := int(prev[i]) - 1
		for try := 0; c >= 0 && i-c <= lz4Window && try < lz4Attempts; try++ {
			if n == 0 || (i+n < limit && src[c+n] == src[i+n]) {
				l := 0
				for i+l < limit && src[c+l] == src[i+l] {
					l++
				}
				if l >= 4 && l > n {
					pos, n = c, l
				}
			}
			c = int(prev[c]) - 1
		}
		return
	}
	putLen := func(n int) {
		for n -= 15; n >= 255; n -= 255 {
			out = append(out, 255)
		}
		out = append(out, byte(n))
	}
	anchor, i := 0, 0
	for i < len(src)-lz4MatchEnd {
		pos, n := find(i)
		if n == 0 {
			i++
			continue
		}
		for i+1 < len(src)-lz4MatchEnd { // a longer match one byte on is better
			p2, n2 := find(i + 1)
			if n2 <= n+1 {
				break
			}
			i, pos, n = i+1, p2, n2
		}
		lit := i - anchor
		out = append(out, byte(min(lit, 15)<<4|min(n-4, 15)))
		if lit >= 15 {
			putLen(lit)
		}
		out = append(out, src[anchor:i]...)
		out = binary.LittleEndian.AppendUint16(out, uint16(i-pos))
		if n-4 >= 15 {
			putLen(n - 4)
		}
		i += n
		anchor = i
	}
	lit := len(src) - anchor
	out = append(out, byte(min(lit, 15)<<4))
	if lit >= 15 {
		putLen(lit)
	}
	return append(out, src[anchor:]...)
}
