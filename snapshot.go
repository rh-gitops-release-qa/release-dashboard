package main

import (
	"log"
	"net/http"
	"sync/atomic"
	"time"
)

// snapshot serves the most recently loaded history. Imports stay whole-file snapshots:
// a reload builds a complete new history and swaps it in, so a request never sees a
// half-read results file, and a failed reload keeps serving the last good one.
type snapshot struct {
	load    func() (*history, error)
	current atomic.Pointer[history]
}

func newSnapshot(load func() (*history, error)) (*snapshot, error) {
	db, err := load()
	if err != nil {
		return nil, err
	}
	s := &snapshot{load: load}
	s.current.Store(db)
	return s, nil
}

func (s *snapshot) refresh() error {
	db, err := s.load()
	if err != nil {
		return err
	}
	s.current.Store(db)
	return nil
}

func (s *snapshot) every(d time.Duration) {
	for range time.Tick(d) {
		if err := s.refresh(); err != nil {
			log.Printf("reload failed, still serving the previous snapshot: %v", err)
		}
	}
}

func (s *snapshot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.current.Load().ServeHTTP(w, r)
}
