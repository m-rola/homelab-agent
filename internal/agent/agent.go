// Package agent wires everything together: build checks from the config, run them on an
// interval, apply the alert policy, notify, send the daily report and call the heartbeat.
package agent

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/m-rola/homelab-agent/internal/alert"
	"github.com/m-rola/homelab-agent/internal/check"
	"github.com/m-rola/homelab-agent/internal/config"
	"github.com/m-rola/homelab-agent/internal/notify"
	"github.com/m-rola/homelab-agent/internal/report"
	"github.com/m-rola/homelab-agent/internal/server"
)

// CheckTimeout bounds a single check run.
const CheckTimeout = 20 * time.Second

// Agent is one running instance.
type Agent struct {
	Cfg      *config.Config
	Checks   []check.Check
	Notifier notify.Notifier // nil = log only
	Store    *server.Store
	Version  string
	Now      func() time.Time
	ProcDir  string // /proc, replaced in tests
	Log      *slog.Logger
	HTTP     *http.Client

	state *alert.State
}

// BuildChecks turns the configuration into checks.
func BuildChecks(c config.Checks) []check.Check {
	var out []check.Check
	for _, d := range c.Disk {
		out = append(out, check.Disk{Path: d.Path, MaxPercent: d.MaxPercent})
	}
	if t := c.Temperature; t != nil {
		out = append(out, check.Temperature{Path: t.Path, MaxCelsius: t.MaxCelsius})
	}
	if l := c.Load; l != nil {
		out = append(out, check.Load{MaxPerCPU: l.MaxPerCPU})
	}
	if c.RebootRequired {
		out = append(out, check.RebootRequired{})
	}
	if t := c.TimeSync; t != nil {
		out = append(out, check.TimeSync{MaxErrorMs: t.MaxErrorMs})
	}
	if d := c.Docker; d != nil {
		out = append(out, check.Docker{Socket: d.Socket, ExpectRunning: d.ExpectRunning})
	}
	for _, d := range c.DNS {
		out = append(out, check.DNS{Server: d.Server, Lookup: d.Name})
	}
	for _, b := range c.Backups {
		out = append(out, check.Backup{Label: b.Name, Path: b.Path, MaxAge: b.MaxAge})
	}
	for _, b := range c.Backrest {
		out = append(out, check.Backrest{Label: b.Name, URL: b.URL, Plan: b.Plan, MaxAge: b.MaxAge})
	}
	for _, i := range c.Interfaces {
		out = append(out, check.Interface{Iface: i.Name})
	}
	return out
}

// Run loops until ctx is cancelled. The first run happens immediately.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.loadState(); err != nil {
		return err
	}
	ticker := time.NewTicker(a.Cfg.Interval)
	defer ticker.Stop()
	for {
		a.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Tick is one cycle: run checks, notify, maybe report, heartbeat, save state.
func (a *Agent) Tick(ctx context.Context) []check.Result {
	if a.state == nil {
		if err := a.loadState(); err != nil {
			a.Log.Error("state", "err", err)
			a.state = alert.NewState()
		}
	}
	now := a.Now()
	results := check.RunAll(ctx, a.Checks, CheckTimeout, a.Now)

	policy := alert.Policy{FailAfter: a.Cfg.Alerts.FailAfter, RepeatEvery: a.Cfg.Alerts.RepeatEvery}
	for _, e := range policy.Apply(a.state, results, now) {
		a.Log.Info("notify", "kind", e.Kind, "check", e.Result.ID, "summary", e.Result.Summary)
		a.send(ctx, report.Event(a.Cfg.Host, e, now))
	}

	if a.reportDue(now) {
		a.send(ctx, a.daily(results))
		a.state.LastReportDate = now.Format(time.DateOnly)
	}

	failing := 0
	for _, r := range results {
		if r.Failed() {
			failing++
			a.Log.Warn("check failing", "check", r.ID, "status", r.Status, "summary", r.Summary)
		}
	}
	if a.Store != nil {
		a.Store.Set(server.Snapshot{Host: a.Cfg.Host, Version: a.Version, RunAt: now,
			Failing: failing, Total: len(results), Checks: results})
	}
	a.heartbeat(ctx, failing)

	if err := alert.Save(a.Cfg.StateFile, a.state); err != nil {
		a.Log.Error("save state", "err", err)
	}
	return results
}

// SendReport sends the daily report now (the "report" command).
func (a *Agent) SendReport(ctx context.Context) error {
	results := check.RunAll(ctx, a.Checks, CheckTimeout, a.Now)
	if a.Notifier == nil {
		a.Log.Info(a.daily(results))
		return nil
	}
	return a.Notifier.Send(ctx, a.daily(results))
}

func (a *Agent) daily(results []check.Result) string {
	var extra []string
	if path := a.Cfg.Report.UnattendedLog; path != "" {
		u, err := report.ReadUnattended(path, a.Now().Add(-24*time.Hour))
		if err != nil {
			extra = append(extra, "⚠️ OS updates: cannot read "+path+": "+err.Error())
		} else {
			extra = append(extra, u.Line(8))
		}
	}
	return report.Daily(a.Cfg.Host, results, report.ReadSystemInfo(a.ProcDir), extra...)
}

func (a *Agent) reportDue(now time.Time) bool {
	if a.Cfg.Report.At == "" {
		return false
	}
	at, _ := time.Parse("15:04", a.Cfg.Report.At)
	due := time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), 0, 0, now.Location())
	return !now.Before(due) && a.state.LastReportDate != now.Format(time.DateOnly)
}

func (a *Agent) send(ctx context.Context, text string) {
	if a.Notifier == nil {
		a.Log.Info("message (no notifier configured)", "text", text)
		return
	}
	if err := a.Notifier.Send(ctx, text); err != nil {
		a.Log.Error("notify failed", "err", err)
	}
}

// heartbeat calls the push URL after every run; with failing checks it reports "down" so
// a push monitor (Uptime Kuma) shows the problem too.
func (a *Agent) heartbeat(ctx context.Context, failing int) {
	if a.Cfg.Heartbeat.URL == "" {
		return
	}
	client := a.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Cfg.Heartbeat.URL, nil)
	if err != nil {
		a.Log.Error("heartbeat", "err", err)
		return
	}
	q := req.URL.Query()
	if failing > 0 {
		q.Set("status", "down")
		q.Set("msg", "failing checks: "+strconv.Itoa(failing))
	} else {
		q.Set("status", "up")
		q.Set("msg", "OK")
	}
	req.URL.RawQuery = q.Encode()
	resp, err := client.Do(req)
	if err != nil {
		a.Log.Warn("heartbeat", "err", err)
		return
	}
	resp.Body.Close()
}

func (a *Agent) loadState() error {
	s, err := alert.Load(a.Cfg.StateFile)
	if err != nil {
		return err
	}
	a.state = s
	return nil
}
