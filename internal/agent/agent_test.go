package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m-rola/homelab-agent/internal/check"
	"github.com/m-rola/homelab-agent/internal/config"
	"github.com/m-rola/homelab-agent/internal/server"
)

type fakeNotifier struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeNotifier) Send(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	return nil
}

// toggle is a check whose status the test controls.
type toggle struct{ failing *bool }

func (toggle) ID() string   { return "toggle" }
func (toggle) Name() string { return "Toggle" }
func (t toggle) Run(context.Context) check.Result {
	if *t.failing {
		return check.Result{ID: "toggle", Name: "Toggle", Status: check.Fail, Summary: "broken"}
	}
	return check.Result{ID: "toggle", Name: "Toggle", Status: check.OK, Summary: "fine"}
}

func newAgent(t *testing.T, failing *bool, now *time.Time, heartbeat string) (*Agent, *fakeNotifier) {
	t.Helper()
	proc := t.TempDir()
	_ = os.WriteFile(filepath.Join(proc, "uptime"), []byte("90061.5 0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(proc, "meminfo"), []byte("MemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n"), 0o644)
	n := &fakeNotifier{}
	a := &Agent{
		Cfg: &config.Config{
			Host: "rpi", Interval: time.Minute, StateFile: filepath.Join(t.TempDir(), "state.json"),
			Alerts:    config.Alerts{FailAfter: 2},
			Report:    config.Report{At: "09:00", UnattendedLog: "/nonexistent/unattended.log"},
			Heartbeat: config.Heartbeat{URL: heartbeat},
		},
		Checks:   []check.Check{toggle{failing}},
		Notifier: n,
		Store:    &server.Store{},
		Now:      func() time.Time { return *now },
		ProcDir:  proc,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return a, n
}

func TestTickAlertRecoveryAndDailyReport(t *testing.T) {
	failing := false
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.Local)
	var beats []string
	var mu sync.Mutex
	hb := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		beats = append(beats, r.URL.Query().Get("status"))
		mu.Unlock()
	}))
	defer hb.Close()
	a, n := newAgent(t, &failing, &now, hb.URL+"/api/push/abc")
	ctx := context.Background()

	a.Tick(ctx) // 08:00 OK, no report yet
	failing = true
	now = now.Add(time.Minute)
	a.Tick(ctx) // first failure: silent
	if len(n.sent) != 0 {
		t.Fatalf("sent too early: %v", n.sent)
	}
	now = now.Add(time.Minute)
	a.Tick(ctx) // second failure: alert
	if len(n.sent) != 1 || !strings.Contains(n.sent[0], "🔴 rpi — Toggle") {
		t.Fatalf("alert: %v", n.sent)
	}

	failing = false
	now = time.Date(2026, 11, 30, 9, 0, 30, 0, time.Local)
	a.Tick(ctx) // recovery + daily report (09:00 reached)
	if len(n.sent) != 3 || !strings.Contains(n.sent[1], "OK again") || !strings.Contains(n.sent[2], "daily report") {
		t.Fatalf("recovery/report: %q", n.sent)
	}
	if !strings.Contains(n.sent[2], "OS updates (24 h): none") {
		t.Errorf("report lacks OS updates line: %q", n.sent[2])
	}
	if !strings.Contains(n.sent[2], "up 1d 1h") || !strings.Contains(n.sent[2], "RAM 50%") {
		t.Errorf("report lacks system info: %q", n.sent[2])
	}

	now = now.Add(time.Hour)
	a.Tick(ctx) // the report is sent once a day
	if len(n.sent) != 3 {
		t.Fatalf("report repeated: %q", n.sent)
	}

	snap := a.Store.Get()
	if snap.Total != 1 || snap.Failing != 0 || snap.Host != "rpi" {
		t.Errorf("snapshot: %+v", snap)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(beats) != 5 || beats[1] != "down" || beats[4] != "up" {
		t.Errorf("heartbeats: %v", beats)
	}
}

func TestStatePersistsAcrossRestart(t *testing.T) {
	failing := true
	now := time.Date(2026, 11, 30, 7, 0, 0, 0, time.Local)
	a, n := newAgent(t, &failing, &now, "")
	a.Tick(context.Background())
	a.Tick(context.Background())
	if len(n.sent) != 1 {
		t.Fatalf("want 1 alert, got %v", n.sent)
	}
	// "restart": a new agent with the same state file
	b, n2 := newAgent(t, &failing, &now, "")
	b.Cfg.StateFile = a.Cfg.StateFile
	b.Tick(context.Background())
	if len(n2.sent) != 0 {
		t.Fatalf("alert repeated after restart: %v", n2.sent)
	}
}

func TestBuildChecks(t *testing.T) {
	checks := BuildChecks(config.Checks{
		Disk:           []config.DiskCheck{{Path: "/", MaxPercent: 80}},
		Temperature:    &config.TempCheck{Path: "/x", MaxCelsius: 70},
		Load:           &config.LoadCheck{MaxPerCPU: 2},
		RebootRequired: true,
		TimeSync:       &config.TimeSyncCheck{MaxErrorMs: 100},
		Docker:         &config.DockerCheck{Socket: "/s"},
		DNS:            []config.DNSCheck{{Server: "127.0.0.1:53", Name: "a"}},
		Backups:        []config.BackupCheck{{Name: "l", Path: "/b", MaxAge: time.Hour}},
		Backrest:       []config.BackrestCheck{{Name: "o", URL: "http://x", Plan: "p", MaxAge: time.Hour}},
		Interfaces:     []config.InterfaceCheck{{Name: "tailscale0"}},
	})
	if len(checks) != 10 {
		t.Fatalf("got %d checks", len(checks))
	}
	ids := map[string]bool{}
	for _, c := range checks {
		if ids[c.ID()] {
			t.Errorf("duplicate id %s", c.ID())
		}
		ids[c.ID()] = true
	}
}
