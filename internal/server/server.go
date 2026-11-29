// Package server exposes the latest results over HTTP: /status (JSON, e.g. for a Homepage
// widget) and /healthz (200 while the agent loop is alive).
package server

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/m-rola/homelab-agent/internal/check"
)

// Snapshot is what /status returns.
type Snapshot struct {
	Host    string         `json:"host"`
	Version string         `json:"version"`
	RunAt   time.Time      `json:"run_at"`
	Failing int            `json:"failing"`
	Total   int            `json:"total"`
	Checks  []check.Result `json:"checks"`
}

// Store holds the latest snapshot; the agent writes, HTTP handlers read.
type Store struct {
	mu   sync.RWMutex
	snap Snapshot
}

// Set replaces the snapshot.
func (s *Store) Set(snap Snapshot) {
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
}

// Get returns the current snapshot.
func (s *Store) Get() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap
}

// Handler serves /status and /healthz. staleAfter: /healthz fails when the last run is older.
func Handler(store *Store, staleAfter time.Duration, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(store.Get())
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		snap := store.Get()
		if snap.RunAt.IsZero() || now().Sub(snap.RunAt) > staleAfter {
			http.Error(w, "no recent run", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
