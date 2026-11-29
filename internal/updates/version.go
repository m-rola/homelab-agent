// Package updates finds newer image versions for pinned Docker Compose services:
// patch and minor updates (same major, published at least MinAge ago) are chosen
// automatically, newer majors are only reported.
package updates

import (
	"regexp"
	"strconv"
	"strings"
)

// Version is a numeric tag such as 2.5.9, v1.104.4, 2026.10.1 or 6.3.0.111.
type Version struct {
	Tag    string
	Prefix string // "v" or ""
	Parts  []int
}

var numericTag = regexp.MustCompile(`^(v?)(\d+(?:\.\d+)*)$`)

// Parse accepts only plain numeric tags; "latest", "2.5.9-beta", "stable-alpine" are not versions.
func Parse(tag string) (Version, bool) {
	m := numericTag.FindStringSubmatch(tag)
	if m == nil {
		return Version{}, false
	}
	v := Version{Tag: tag, Prefix: m[1]}
	for _, p := range strings.Split(m[2], ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return Version{}, false
		}
		v.Parts = append(v.Parts, n)
	}
	return v, true
}

// Calendar reports date-based versioning (2026.10.1, 2025.1): the first component is a year.
func (v Version) Calendar() bool { return len(v.Parts) >= 2 && v.Parts[0] >= 1000 }

// Major is the release line within which updates are applied automatically. For semantic
// versions it is the first component; for calendar versions a new year is just the next
// release, not a breaking change, so all of them share one line.
func (v Version) Major() int {
	if v.Calendar() {
		return 0
	}
	return v.Parts[0]
}

// Compare returns -1, 0 or 1; missing components count as 0 (2.6 == 2.6.0).
func Compare(a, b Version) int {
	n := max(len(a.Parts), len(b.Parts))
	for i := 0; i < n; i++ {
		x, y := 0, 0
		if i < len(a.Parts) {
			x = a.Parts[i]
		}
		if i < len(b.Parts) {
			y = b.Parts[i]
		}
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

// better reports whether candidate should replace best: higher version, or the same version with
// more components (2.6.0 over the floating 2.6 — an exact tag does not move).
func better(candidate, best Version) bool {
	if c := Compare(candidate, best); c != 0 {
		return c > 0
	}
	return len(candidate.Parts) > len(best.Parts)
}
