package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/m-rola/homelab-agent/internal/check"
)

func TestStatusAndHealthz(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store := &Store{}
	h := Handler(store, 3*time.Minute, func() time.Time { return now })

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("healthz before first run = %d", rec.Code)
	}

	store.Set(Snapshot{Host: "rpi", RunAt: now.Add(-time.Minute), Failing: 1, Total: 2,
		Checks: []check.Result{{ID: "disk:/", Status: check.Fail}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var snap Snapshot
	if err := json.NewDecoder(rec.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if snap.Host != "rpi" || snap.Failing != 1 || len(snap.Checks) != 1 {
		t.Fatalf("status = %+v", snap)
	}

	store.Set(Snapshot{RunAt: now.Add(-10 * time.Minute)})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stale healthz = %d", rec.Code)
	}
}
