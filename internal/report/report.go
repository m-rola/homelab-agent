// Package report formats the Telegram messages: alerts, reminders, recoveries and the daily report.
package report

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/m-rola/homelab-agent/internal/alert"
	"github.com/m-rola/homelab-agent/internal/check"
)

// Event formats one alert, reminder or recovery.
func Event(host string, e alert.Event, now time.Time) string {
	r := e.Result
	switch e.Kind {
	case alert.Recovery:
		return fmt.Sprintf("✅ %s — %s: OK again (was failing for %s)\n%s",
			host, r.Name, duration(now.Sub(e.Since)), r.Summary)
	case alert.Reminder:
		return fmt.Sprintf("🔁 %s — %s: still failing (since %s)\n%s",
			host, r.Name, e.Since.Local().Format("Jan 2 15:04"), r.Summary)
	default:
		icon := "🔴"
		if r.Status == check.Error {
			icon = "⚠️"
		}
		return fmt.Sprintf("%s %s — %s\n%s", icon, host, r.Name, r.Summary)
	}
}

// Daily is the morning summary: failing checks first, then everything else.
// extra lines (e.g. OS updates) are added after the system line.
func Daily(host string, results []check.Result, sys SystemInfo, extra ...string) string {
	var b strings.Builder
	failing := 0
	for _, r := range results {
		if r.Failed() {
			failing++
		}
	}
	head := "📊"
	if failing > 0 {
		head = "🚨"
	}
	fmt.Fprintf(&b, "%s %s — daily report\n", head, host)
	if sys.Uptime > 0 {
		fmt.Fprintf(&b, "⏱ up %s", duration(sys.Uptime))
	}
	if sys.MemTotal > 0 {
		fmt.Fprintf(&b, " · RAM %.0f%% of %.1f GB", 100*float64(sys.MemTotal-sys.MemAvailable)/float64(sys.MemTotal),
			float64(sys.MemTotal)/(1<<30))
	}
	b.WriteString("\n")
	for _, line := range extra {
		b.WriteString(line + "\n")
	}
	if failing > 0 {
		fmt.Fprintf(&b, "\n%d problem(s):\n", failing)
		for _, r := range results {
			if r.Failed() {
				fmt.Fprintf(&b, "🔴 %s: %s\n", r.Name, r.Summary)
			}
		}
	}
	b.WriteString("\n")
	for _, r := range results {
		if !r.Failed() {
			fmt.Fprintf(&b, "🟢 %s: %s\n", r.Name, r.Summary)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// SystemInfo is read from /proc for the daily report.
type SystemInfo struct {
	Uptime       time.Duration
	MemTotal     uint64 // bytes
	MemAvailable uint64 // bytes
}

// ReadSystemInfo reads /proc/uptime and /proc/meminfo; missing values stay zero.
func ReadSystemInfo(procDir string) SystemInfo {
	var info SystemInfo
	if raw, err := os.ReadFile(procDir + "/uptime"); err == nil {
		if f := strings.Fields(string(raw)); len(f) > 0 {
			if sec, err := strconv.ParseFloat(f[0], 64); err == nil {
				info.Uptime = time.Duration(sec) * time.Second
			}
		}
	}
	if raw, err := os.ReadFile(procDir + "/meminfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			kb, err := strconv.ParseUint(f[1], 10, 64)
			if err != nil {
				continue
			}
			switch f[0] {
			case "MemTotal:":
				info.MemTotal = kb * 1024
			case "MemAvailable:":
				info.MemAvailable = kb * 1024
			}
		}
	}
	return info
}

func duration(d time.Duration) string {
	if d < time.Minute {
		return "under a minute"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
