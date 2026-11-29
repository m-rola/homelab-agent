package report

import (
	"strings"
	"testing"
	"time"

	"github.com/m-rola/homelab-agent/internal/alert"
	"github.com/m-rola/homelab-agent/internal/check"
)

func TestEventMessages(t *testing.T) {
	since := time.Date(2026, 11, 29, 10, 0, 0, 0, time.Local)
	r := check.Result{Name: "Disk /", Status: check.Fail, Summary: "91% used"}
	if got := Event("rpi", alert.Event{Kind: alert.Alert, Result: r}, since); got != "🔴 rpi — Disk /\n91% used" {
		t.Errorf("alert = %q", got)
	}
	r.Status = check.Error
	if got := Event("rpi", alert.Event{Kind: alert.Alert, Result: r}, since); !strings.HasPrefix(got, "⚠️") {
		t.Errorf("check error should use ⚠️: %q", got)
	}
	r.Status, r.Summary = check.OK, "60% used"
	got := Event("rpi", alert.Event{Kind: alert.Recovery, Result: r, Since: since}, since.Add(90*time.Minute))
	if !strings.Contains(got, "OK again (was failing for 1h 30m)") {
		t.Errorf("recovery = %q", got)
	}
}

func TestDailyFailingFirst(t *testing.T) {
	results := []check.Result{
		{Name: "Disk /", Status: check.OK, Summary: "40% used"},
		{Name: "Backup local", Status: check.Fail, Summary: "last backup 2d ago"},
	}
	got := Daily("rpi", results, SystemInfo{Uptime: 50 * time.Hour})
	if !strings.HasPrefix(got, "🚨 rpi — daily report") {
		t.Errorf("header = %q", got)
	}
	if strings.Index(got, "Backup local") > strings.Index(got, "Disk /") {
		t.Errorf("failing check not listed first:\n%s", got)
	}
	if !strings.Contains(got, "up 2d 2h") {
		t.Errorf("uptime missing:\n%s", got)
	}
}
