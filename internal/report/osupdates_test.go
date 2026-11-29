package report

import (
	"strings"
	"testing"
	"time"
)

const unattendedLog = `2026-11-28 06:20:01,100 INFO Starting unattended upgrades script
2026-11-28 06:20:05,200 INFO Packages that will be upgraded: oldpkg
2026-11-30 06:25:01,123 INFO Starting unattended upgrades script
2026-11-30 06:25:03,456 INFO Packages that will be upgraded: openssl libc6 libssl3t64
2026-11-30 06:26:40,000 INFO All upgrades installed
2026-11-30 06:40:00,000 INFO Packages that will be upgraded: docker-ce libc6
garbage line
`

func TestParseUnattended(t *testing.T) {
	since := time.Date(2026, 11, 29, 9, 0, 0, 0, time.Local)
	u, err := ParseUnattended(strings.NewReader(unattendedLog), since)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docker-ce", "libc6", "libssl3t64", "openssl"}
	if strings.Join(u.Packages, ",") != strings.Join(want, ",") || u.Runs != 2 || u.Errors != 0 {
		t.Fatalf("got %+v, want packages %v from 2 runs (old entries skipped)", u, want)
	}
	if got := u.Line(3); got != "📦 OS updates (24 h): 4 package(s) — docker-ce, libc6, libssl3t64 (+1)" {
		t.Errorf("line = %q", got)
	}
}

func TestParseUnattendedErrorsAndEmpty(t *testing.T) {
	since := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	u, _ := ParseUnattended(strings.NewReader("2026-11-30 06:25:03,456 ERROR dpkg returned an error code (1)\n"), since)
	if u.Errors != 1 || !strings.HasPrefix(u.Line(5), "⚠️") {
		t.Fatalf("errors not reported: %+v %q", u, u.Line(5))
	}
	if got := (OSUpdates{}).Line(5); got != "📦 OS updates (24 h): none" {
		t.Errorf("empty line = %q", got)
	}
	if u, err := ReadUnattended("/nonexistent/unattended.log", since); err != nil || len(u.Packages) != 0 {
		t.Errorf("missing file: %+v %v", u, err)
	}
}
