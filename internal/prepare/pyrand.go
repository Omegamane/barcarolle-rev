package prepare

import (
	"crypto/sha512"
	"encoding/binary"
)

// pyRandom is Python's random.Random seeded with a string: the ids of new objects come from it, as in
// the Python tool this package replaced, so a rebuilt bundle keeps the same ids.
type pyRandom struct {
	mt [624]uint32
	i  int
}

func newPyRandom(seed string) *pyRandom {
	// The seed is the text and its SHA-512 as one big-endian number, cut into words from its low end.
	sum := sha512.Sum512([]byte(seed))
	b := append([]byte(seed), sum[:]...)
	for len(b)%4 != 0 {
		b = append([]byte{0}, b...)
	}
	var key []uint32
	for p := len(b) - 4; p >= 0; p -= 4 {
		key = append(key, binary.BigEndian.Uint32(b[p:]))
	}
	for len(key) > 1 && key[len(key)-1] == 0 {
		key = key[:len(key)-1]
	}
	r := &pyRandom{i: 624}
	m := &r.mt
	m[0] = 19650218
	for i := 1; i < 624; i++ {
		m[i] = 1812433253*(m[i-1]^m[i-1]>>30) + uint32(i)
	}
	i, j := 1, 0
	step := func() {
		if i++; i >= 624 {
			m[0] = m[623]
			i = 1
		}
	}
	for k := max(624, len(key)); k > 0; k-- {
		m[i] = (m[i] ^ (m[i-1]^m[i-1]>>30)*1664525) + key[j] + uint32(j)
		step()
		if j++; j >= len(key) {
			j = 0
		}
	}
	for k := 623; k > 0; k-- {
		m[i] = (m[i] ^ (m[i-1]^m[i-1]>>30)*1566083941) - uint32(i)
		step()
	}
	m[0] = 0x80000000
	return r
}

func (r *pyRandom) word() uint32 {
	if r.i == 624 {
		m := &r.mt
		for k := range 624 {
			y := m[k]&0x80000000 | m[(k+1)%624]&0x7fffffff
			m[k] = m[(k+397)%624] ^ y>>1 ^ (y&1)*0x9908b0df
		}
		r.i = 0
	}
	y := r.mt[r.i]
	r.i++
	y ^= y >> 11
	y ^= y << 7 & 0x9d2c5680
	y ^= y << 15 & 0xefc60000
	return y ^ y>>18
}

// int64 is randrange(-2**63, 2**63): 65 random bits, again until they are below 2**64.
func (r *pyRandom) int64() int64 {
	for {
		lo, hi := r.word(), r.word()
		if r.word()>>31 == 0 {
			return int64((uint64(hi)<<32 | uint64(lo)) ^ 1<<63)
		}
	}
}
