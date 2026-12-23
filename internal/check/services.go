package check

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Docker talks to the Docker Engine API over its unix socket (no docker CLI, no text parsing):
// it fails when an expected container is not running or when any container reports "unhealthy".
type Docker struct {
	Socket        string
	ExpectRunning []string
	client        *http.Client // replaced in tests
}

func (d Docker) ID() string   { return "docker" }
func (d Docker) Name() string { return "Containers" }

type container struct {
	Names  []string `json:"Names"`
	State  string   `json:"State"`  // running, exited, restarting, paused…
	Status string   `json:"Status"` // "Up 2 hours (healthy)"
}

func (d Docker) Run(ctx context.Context) Result {
	client := d.client
	if client == nil {
		client = unixClient(d.Socket)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/json?all=1", nil)
	if err != nil {
		return broken(d, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return broken(d, fmt.Errorf("docker API: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return broken(d, fmt.Errorf("docker API: HTTP %d", resp.StatusCode))
	}
	var list []container
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return broken(d, fmt.Errorf("docker API: %w", err))
	}

	state := map[string]container{}
	running, unhealthy := 0, []string{}
	for _, c := range list {
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		state[name] = c
		if c.State == "running" {
			running++
		}
		if strings.Contains(c.Status, "(unhealthy)") {
			unhealthy = append(unhealthy, name)
		}
	}
	var missing []string
	for _, want := range d.ExpectRunning {
		if c, found := state[want]; !found {
			missing = append(missing, want+" (not found)")
		} else if c.State != "running" {
			missing = append(missing, want+" ("+c.State+")")
		}
	}
	sort.Strings(unhealthy)
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "not running: "+strings.Join(missing, ", "))
	}
	if len(unhealthy) > 0 {
		problems = append(problems, "unhealthy: "+strings.Join(unhealthy, ", "))
	}
	if len(problems) > 0 {
		return fail(d, "%s", strings.Join(problems, "; "))
	}
	return ok(d, "%d running, all healthy", running)
}

// unixClient closes its connection after each response: every run gets a new client, so a kept-alive
// connection would never be reused, only left open (here and in dockerd).
func unixClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
}

// DNS resolves Name through one specific server (e.g. Pi-hole on 127.0.0.1:53).
type DNS struct {
	Server   string
	Lookup   string
	resolver func(ctx context.Context, server, name string) ([]string, error) // replaced in tests
}

func (d DNS) ID() string   { return "dns:" + d.Server }
func (d DNS) Name() string { return "DNS " + d.Server }

func (d DNS) Run(ctx context.Context) Result {
	resolve := d.resolver
	if resolve == nil {
		resolve = resolveVia
	}
	start := time.Now()
	addrs, err := resolve(ctx, d.Server, d.Lookup)
	if err != nil {
		return fail(d, "%s does not resolve: %v", d.Lookup, err)
	}
	if len(addrs) == 0 {
		return fail(d, "%s: empty answer", d.Lookup)
	}
	return ok(d, "%s → %s in %d ms", d.Lookup, addrs[0], time.Since(start).Milliseconds())
}

func resolveVia(ctx context.Context, server, name string) ([]string, error) {
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
	return r.LookupHost(ctx, name)
}

// Backup fails when the newest backup (modification time of Path) is older than MaxAge.
type Backup struct {
	Label  string
	Path   string
	MaxAge time.Duration
	Now    func() time.Time
}

func (b Backup) ID() string   { return "backup:" + b.Label }
func (b Backup) Name() string { return "Backup " + b.Label }

func (b Backup) Run(context.Context) Result {
	info, err := os.Stat(b.Path)
	if err != nil {
		return fail(b, "no backup at %s: %v", b.Path, err)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(b.Path)
		if err != nil {
			return broken(b, err)
		}
		if len(entries) == 0 {
			return fail(b, "%s is empty", b.Path)
		}
	}
	return freshness(b, info.ModTime(), b.MaxAge, nowOr(b.Now))
}

// Backrest asks a Backrest instance (restic web UI) when the plan last finished a backup successfully.
type Backrest struct {
	Label  string
	URL    string
	Plan   string
	MaxAge time.Duration
	Now    func() time.Time
	client *http.Client
}

func (b Backrest) ID() string   { return "backrest:" + b.Label }
func (b Backrest) Name() string { return "Offsite backup " + b.Label }

type backrestOps struct {
	Operations []struct {
		Status          string          `json:"status"`
		UnixTimeEndMs   string          `json:"unixTimeEndMs"`
		OperationBackup json.RawMessage `json:"operationBackup"`
	} `json:"operations"`
}

func (b Backrest) Run(ctx context.Context) Result {
	client := b.client
	if client == nil {
		client = &http.Client{}
	}
	body, _ := json.Marshal(map[string]any{"selector": map[string]string{"planId": b.Plan}, "lastN": 100})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(b.URL, "/")+"/v1.Backrest/GetOperations", bytes.NewReader(body))
	if err != nil {
		return broken(b, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return broken(b, fmt.Errorf("backrest API: %w", err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return broken(b, fmt.Errorf("backrest API: HTTP %d %s", resp.StatusCode, bytes.TrimSpace(msg)))
	}
	var ops backrestOps
	if err := json.NewDecoder(resp.Body).Decode(&ops); err != nil {
		return broken(b, fmt.Errorf("backrest API: %w", err))
	}
	var last int64
	for _, op := range ops.Operations {
		if op.OperationBackup == nil || op.Status != "STATUS_SUCCESS" {
			continue
		}
		if ms, err := strconv.ParseInt(op.UnixTimeEndMs, 10, 64); err == nil && ms > last {
			last = ms
		}
	}
	if last == 0 {
		return fail(b, "no successful backup of plan %q in the recent history", b.Plan)
	}
	return freshness(b, time.UnixMilli(last), b.MaxAge, nowOr(b.Now))
}

func freshness(c Check, at time.Time, maxAge time.Duration, now time.Time) Result {
	age := now.Sub(at)
	when := at.Local().Format("2006-01-02 15:04")
	if age > maxAge {
		return fail(c, "last backup %s (%s ago), expected every %s", when, roundAge(age), roundAge(maxAge))
	}
	return ok(c, "last backup %s (%s ago)", when, roundAge(age))
}

func roundAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return d.Round(time.Minute).String()
}

func nowOr(f func() time.Time) time.Time {
	if f != nil {
		return f()
	}
	return time.Now()
}
