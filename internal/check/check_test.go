package check

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func expect(t *testing.T, r Result, want Status, contains string) {
	t.Helper()
	if r.Status != want || !strings.Contains(r.Summary, contains) {
		t.Fatalf("got %s %q, want %s containing %q", r.Status, r.Summary, want, contains)
	}
}

func TestTemperature(t *testing.T) {
	expect(t, Temperature{Path: write(t, "53450\n"), MaxCelsius: 75}.Run(context.Background()), OK, "53.5°C")
	expect(t, Temperature{Path: write(t, "81000"), MaxCelsius: 75}.Run(context.Background()), Fail, "81.0°C")
	expect(t, Temperature{Path: "/nonexistent", MaxCelsius: 75}.Run(context.Background()), Error, "check failed")
}

func TestLoad(t *testing.T) {
	l := Load{MaxPerCPU: 2, Path: write(t, "1.20 1.10 1.00 2/300 1234\n"), CPUs: 4}
	expect(t, l.Run(context.Background()), OK, "1.20 1.10 1.00")
	l.Path = write(t, "9.00 4.00 2.00 2/300 1234\n")
	expect(t, l.Run(context.Background()), Fail, "2.25 per CPU")
}

func TestRebootRequired(t *testing.T) {
	expect(t, RebootRequired{Path: filepath.Join(t.TempDir(), "none")}.Run(context.Background()), OK, "not needed")
	expect(t, RebootRequired{Path: write(t, "")}.Run(context.Background()), Fail, "reboot required")
}

func TestDisk(t *testing.T) {
	expect(t, Disk{Path: t.TempDir(), MaxPercent: 100}.Run(context.Background()), OK, "used")
	expect(t, Disk{Path: "/nonexistent-path", MaxPercent: 80}.Run(context.Background()), Error, "check failed")
}

func TestInterface(t *testing.T) {
	i := Interface{Iface: "tailscale0", lookup: func(string) (bool, int, error) { return true, 2, nil }}
	expect(t, i.Run(context.Background()), OK, "2 address")
	i.lookup = func(string) (bool, int, error) { return false, 0, errors.New("no such network interface") }
	expect(t, i.Run(context.Background()), Fail, "missing")
	i.lookup = func(string) (bool, int, error) { return true, 0, nil }
	expect(t, i.Run(context.Background()), Fail, "without an address")
}

func dockerServer(t *testing.T, body string) *http.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/json" || r.URL.Query().Get("all") != "1" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.Transport = rewrite{srv.URL}
	return client
}

// rewrite sends "http://docker/..." requests to the test server.
type rewrite struct{ base string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	target := strings.TrimPrefix(r.base, "http://")
	u.Host = target
	req2 := req.Clone(req.Context())
	req2.URL = &u
	req2.Host = target
	return http.DefaultTransport.RoundTrip(req2)
}

// The agent builds a new client for every run. A kept-alive connection would stay open after each of them:
// one per minute on both sides, 16,000 sockets and ~400 MB after 11 days.
func TestDockerLeavesNoConnectionOpen(t *testing.T) {
	dir, err := os.MkdirTemp("", "agent") // t.TempDir can exceed the length limit of a socket path
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var opened, open atomic.Int32
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `[{"Names":["/pihole"],"State":"running","Status":"Up 2 hours (healthy)"}]`)
		}),
		ConnState: func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				opened.Add(1)
				open.Add(1)
			case http.StateClosed:
				open.Add(-1)
			}
		},
	}
	go server.Serve(listener)
	defer server.Close()

	const runs = 5
	for range runs {
		if r := (Docker{Socket: socket, ExpectRunning: []string{"pihole"}}).Run(context.Background()); r.Status != OK {
			t.Fatalf("run: %+v", r)
		}
	}
	for deadline := time.Now().Add(3 * time.Second); open.Load() > 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if opened.Load() == 0 || open.Load() != 0 {
		t.Fatalf("%d of %d connections still open after %d runs", open.Load(), opened.Load(), runs)
	}
}

func TestDocker(t *testing.T) {
	healthy := `[{"Names":["/pihole"],"State":"running","Status":"Up 2 hours (healthy)"},
	             {"Names":["/unbound"],"State":"running","Status":"Up 2 hours"}]`
	d := Docker{ExpectRunning: []string{"pihole", "unbound"}, client: dockerServer(t, healthy)}
	expect(t, d.Run(context.Background()), OK, "2 running")

	bad := `[{"Names":["/pihole"],"State":"running","Status":"Up 5 minutes (unhealthy)"},
	         {"Names":["/unbound"],"State":"exited","Status":"Exited (1) 3 minutes ago"}]`
	d = Docker{ExpectRunning: []string{"pihole", "unbound", "tailscale"}, client: dockerServer(t, bad)}
	r := d.Run(context.Background())
	expect(t, r, Fail, "unbound (exited)")
	for _, part := range []string{"tailscale (not found)", "unhealthy: pihole"} {
		if !strings.Contains(r.Summary, part) {
			t.Errorf("summary %q lacks %q", r.Summary, part)
		}
	}
}

func TestDNS(t *testing.T) {
	d := DNS{Server: "127.0.0.1:53", Lookup: "example.com",
		resolver: func(context.Context, string, string) ([]string, error) { return []string{"93.184.215.14"}, nil }}
	expect(t, d.Run(context.Background()), OK, "example.com → 93.184.215.14")
	d.resolver = func(context.Context, string, string) ([]string, error) { return nil, errors.New("i/o timeout") }
	expect(t, d.Run(context.Background()), Fail, "does not resolve")
}

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.tar.gz"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b := Backup{Label: "local", Path: dir, MaxAge: 26 * time.Hour, Now: func() time.Time { return now }}
	expect(t, b.Run(context.Background()), OK, "ago")
	b.Now = func() time.Time { return now.Add(30 * time.Hour) }
	expect(t, b.Run(context.Background()), Fail, "expected every")
	expect(t, Backup{Label: "x", Path: t.TempDir(), MaxAge: time.Hour}.Run(context.Background()), Fail, "is empty")
	expect(t, Backup{Label: "x", Path: "/nonexistent", MaxAge: time.Hour}.Run(context.Background()), Fail, "no backup")
}

func TestBackrest(t *testing.T) {
	end := time.Date(2026, 11, 29, 3, 31, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1.Backrest/GetOperations" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprintf(w, `{"operations":[
		  {"status":"STATUS_PENDING","unixTimeStartMs":"1","operationBackup":{}},
		  {"status":"STATUS_ERROR","unixTimeEndMs":"%d","operationBackup":{}},
		  {"status":"STATUS_SUCCESS","unixTimeEndMs":"%d","operationBackup":{}},
		  {"status":"STATUS_SUCCESS","unixTimeEndMs":"%d","operationForget":{}}]}`,
			end.Add(24*time.Hour).UnixMilli(), end.UnixMilli(), end.Add(time.Hour).UnixMilli())
	}))
	defer srv.Close()

	b := Backrest{Label: "offsite", URL: srv.URL, Plan: "homelab", MaxAge: 26 * time.Hour,
		Now: func() time.Time { return end.Add(2 * time.Hour) }, client: srv.Client()}
	expect(t, b.Run(context.Background()), OK, "2h0m0s ago") // the failed and the forget operations are ignored
	b.Now = func() time.Time { return end.Add(27 * time.Hour) }
	expect(t, b.Run(context.Background()), Fail, "expected every")

	down := Backrest{Label: "offsite", URL: "http://127.0.0.1:1", Plan: "homelab", MaxAge: time.Hour}
	expect(t, down.Run(context.Background()), Error, "backrest API")
}

type slow struct{}

func (slow) ID() string   { return "slow" }
func (slow) Name() string { return "Slow" }
func (slow) Run(ctx context.Context) Result {
	<-ctx.Done()
	time.Sleep(10 * time.Millisecond)
	return Result{ID: "slow", Status: OK}
}

func TestRunAllTimeoutAndOrder(t *testing.T) {
	checks := []Check{slow{}, RebootRequired{Path: "/nonexistent"}}
	results := RunAll(context.Background(), checks, 50*time.Millisecond, time.Now)
	if results[0].ID != "reboot-required" || results[1].ID != "slow" {
		t.Fatalf("not sorted by ID: %v, %v", results[0].ID, results[1].ID)
	}
	expect(t, results[1], Error, "timed out")
	if results[0].At.IsZero() {
		t.Error("At not set")
	}
}

func TestTimeSync(t *testing.T) {
	synced := TimeSync{MaxErrorMs: 100, adjtimex: func() (int32, int64, error) { return 0x2001, 1500, nil }}
	expect(t, synced.Run(context.Background()), OK, "estimated error 1.5 ms")

	unsynced := TimeSync{adjtimex: func() (int32, int64, error) { return staUnsync, 16_000_000, nil }}
	expect(t, unsynced.Run(context.Background()), Fail, "not synchronised")

	drifting := TimeSync{MaxErrorMs: 100, adjtimex: func() (int32, int64, error) { return 0, 250_000, nil }}
	expect(t, drifting.Run(context.Background()), Fail, "250.0 ms > 100 ms")

	failing := TimeSync{adjtimex: func() (int32, int64, error) { return 0, 0, errors.New("EPERM") }}
	expect(t, failing.Run(context.Background()), Error, "check failed")
}

func TestTimeSyncReadsKernel(t *testing.T) {
	// the real syscall must work without privileges on any Linux CI runner
	r := TimeSync{}.Run(context.Background())
	if r.Status == Error {
		t.Fatalf("adjtimex read failed: %s", r.Summary)
	}
}
