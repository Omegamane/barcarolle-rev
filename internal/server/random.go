package server

import (
	"barcarolle-rev/internal/store"
	"encoding/binary"
	"encoding/hex"
	"io"
	mrand "math/rand/v2"
)

// randBytes reads n bytes from Config.Rand: crypto/rand normally, a fixed-seed stream in replays
// (internal/replay), so every token and roll repeats run after run.
func (s *Server) randBytes(n int) []byte {
	b := make([]byte, n)
	s.randMu.Lock()
	defer s.randMu.Unlock()
	if _, err := io.ReadFull(s.cfg.Rand, b); err != nil {
		panic(err)
	}
	return b
}

// randToken is a 32-hex-digit token (login sessions, battle sessions).
func (s *Server) randToken() string { return hex.EncodeToString(s.randBytes(16)) }

// newRng is a generator for one request's rolls (drops, gacha, lotteries), seeded from Config.Rand.
func (s *Server) newRng() *mrand.Rand {
	b := s.randBytes(16)
	return mrand.New(mrand.NewPCG(binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])))
}

// Store is the player database (replays read the replayed owners' credentials from it).
func (s *Server) Store() *store.Store { return s.store }
