package server

// Events (Phase 6): raid events, ranking events, box gachas and campaign login bonuses. They ran
// on fixed dates in 2022–23; master.Rotate replays that 50-week timeline forever (see
// internal/master/rotation.go), and rotateEvents keeps the server's decoded rows in step.

import (
	"fmt"
	"log"
	"strings"
)

// rotateEvents moves the event tables to the current instance of the rotation (cheap when nothing
// moved). Called on MasterDataVersionCheck, which the client sends at boot and on scene changes.
func (s *Server) rotateEvents(c *call) {
	names, err := s.master.Rotate(s.cfg.Now().Unix())
	if err != nil {
		log.Printf("event rotation: %v", err)
	}
	if len(names) == 0 {
		return
	}
	s.dropRows(names...)
	if c != nil {
		c.note = strings.TrimSpace(c.note + " " + fmt.Sprintf("event rotation moved %s", strings.Join(names, ", ")))
	}
}

// dropRows forgets the decoded rows of tables that were republished.
func (s *Server) dropRows(names ...string) {
	s.gd.mu.Lock()
	defer s.gd.mu.Unlock()
	for _, n := range names {
		delete(s.gd.rows, n)
		delete(s.gd.byID, n)
	}
}
