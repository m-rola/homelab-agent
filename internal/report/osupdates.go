package report

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// OSUpdates summarises what unattended-upgrades did in a time window.
type OSUpdates struct {
	Packages []string // upgraded packages (unique, sorted)
	Errors   int      // ERROR lines
	Runs     int      // "Packages that will be upgraded" lines
}

const unattendedTimeLayout = "2006-01-02 15:04:05"

// ParseUnattended reads unattended-upgrades.log lines such as
//
//	2026-11-30 06:25:01,123 INFO Packages that will be upgraded: libc6 openssl
//	2026-11-30 06:27:40,555 ERROR dpkg returned an error
//
// and keeps those at or after since (log timestamps are local time).
func ParseUnattended(r io.Reader, since time.Time) (OSUpdates, error) {
	var out OSUpdates
	seen := map[string]bool{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if len(line) < len(unattendedTimeLayout) {
			continue
		}
		at, err := time.ParseInLocation(unattendedTimeLayout, line[:len(unattendedTimeLayout)], since.Location())
		if err != nil || at.Before(since) {
			continue
		}
		rest := line[len(unattendedTimeLayout):]
		if i := strings.IndexByte(rest, ' '); i >= 0 {
			rest = rest[i+1:] // drop ",123"
		}
		switch {
		case strings.HasPrefix(rest, "ERROR"):
			out.Errors++
		case strings.Contains(rest, "Packages that will be upgraded:"):
			out.Runs++
			_, list, _ := strings.Cut(rest, "Packages that will be upgraded:")
			for _, p := range strings.Fields(list) {
				if !seen[p] {
					seen[p] = true
					out.Packages = append(out.Packages, p)
				}
			}
		}
	}
	sort.Strings(out.Packages)
	return out, scanner.Err()
}

// ReadUnattended parses the log file; a missing file means nothing happened.
func ReadUnattended(path string, since time.Time) (OSUpdates, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return OSUpdates{}, nil
	}
	if err != nil {
		return OSUpdates{}, err
	}
	defer f.Close()
	return ParseUnattended(f, since)
}

// Line formats the summary for the daily report.
func (u OSUpdates) Line(maxNames int) string {
	switch {
	case u.Errors > 0:
		return fmt.Sprintf("⚠️ OS updates (24 h): %d package(s), %d error(s) — check /var/log/unattended-upgrades", len(u.Packages), u.Errors)
	case len(u.Packages) == 0:
		return "📦 OS updates (24 h): none"
	}
	names := u.Packages
	more := ""
	if len(names) > maxNames {
		more = fmt.Sprintf(" (+%d)", len(names)-maxNames)
		names = names[:maxNames]
	}
	return fmt.Sprintf("📦 OS updates (24 h): %d package(s) — %s%s", len(u.Packages), strings.Join(names, ", "), more)
}
