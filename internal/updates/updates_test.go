package updates

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, s string) Version {
	t.Helper()
	v, ok := Parse(s)
	if !ok {
		t.Fatalf("parse %q", s)
	}
	return v
}

func TestParseAndCompare(t *testing.T) {
	for _, tag := range []string{"latest", "2.5.9-beta", "stable", "v", "1.2.x", ""} {
		if _, ok := Parse(tag); ok {
			t.Errorf("%q parsed as a version", tag)
		}
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"2.5.9", "2.5.12", -1}, {"2.6", "2.6.0", 0}, {"v1.104.4", "v1.104", 1},
		{"2026.10.1", "2026.11.0", -1}, {"6.3.0.111", "6.3.0.112", -1}, {"26.10.28", "26.10", 1},
	}
	for _, c := range cases {
		if got := Compare(mustParse(t, c.a), mustParse(t, c.b)); got != c.want {
			t.Errorf("Compare(%s,%s)=%d want %d", c.a, c.b, got, c.want)
		}
	}
	if !better(mustParse(t, "2.6.0"), mustParse(t, "2.6")) || better(mustParse(t, "2.6"), mustParse(t, "2.6.0")) {
		t.Error("exact tag should beat the floating one")
	}
}

func TestCalendarVersions(t *testing.T) {
	if !mustParse(t, "2026.12.0").Calendar() || mustParse(t, "26.10.28").Calendar() || mustParse(t, "2026").Calendar() {
		t.Fatal("calendar detection")
	}
	if mustParse(t, "2026.12.0").Major() != mustParse(t, "2027.01.0").Major() {
		t.Fatal("a new year must not be a new major")
	}
}

type fakeRegistry map[string][]Tag

func (f fakeRegistry) Tags(_ context.Context, repo string) ([]Tag, error) {
	tags, ok := f[repo]
	if !ok {
		return nil, errors.New("not found")
	}
	return tags, nil
}

// hubOnly wraps a fake registry with Docker Hub's Supports rule.
type hubOnly struct{ fakeRegistry }

func (hubOnly) Supports(ref string) (bool, string) { return DockerHub{}.Supports(ref) }

func lines(ds []Decision) string {
	var out []string
	for _, d := range ds {
		out = append(out, d.String())
	}
	return strings.Join(out, "\n")
}

func TestPlan(t *testing.T) {
	now := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)
	fresh := now.Add(-24 * time.Hour)
	reg := hubOnly{fakeRegistry{
		"louislam/uptime-kuma":     {{"2.5.12", old}, {"2.6.0", fresh}, {"2.5", old}, {"3.0.0", old}, {"latest", old}, {"2.6.0-beta", old}},
		"tailscale/tailscale":      {{"v1.104.4", old}, {"v1.106.0", old}, {"1.106.0", old}, {"v1.104", old}},
		"jokobsk/netalertx":        {{"26.10.28", old}, {"26.10", old}, {"26", old}, {"latest", old}},
		"pihole/pihole":            {{"2026.11.0", old}, {"2027.01.0", old}, {"5.8", old}, {"v5.8.1", old}},
		"jc21/nginx-proxy-manager": {{"2.16.0", old}},
		// hub and agent: 0.22.0 exists for both, 0.23.0 only for the hub
		"henrygd/beszel":       {{"0.22.0", old}, {"0.23.0", old}},
		"henrygd/beszel-agent": {{"0.22.0", old}},
	}}
	images := map[string][]string{
		"UPTIME_KUMA_VERSION": {"louislam/uptime-kuma"}, "TAILSCALE_VERSION": {"tailscale/tailscale"},
		"NETALERTX_VERSION": {"jokobsk/netalertx"}, "PIHOLE_VERSION": {"pihole/pihole"},
		"NPM_VERSION": {"jc21/nginx-proxy-manager"}, "BESZEL_VERSION": {"henrygd/beszel", "henrygd/beszel-agent"},
		"HA_VERSION": {"ghcr.io/home-assistant/home-assistant"}, "UNUSED_VERSION": {"x/unused"},
		"KEPT_VERSION": {"x/kept"},
	}
	current := map[string]string{
		"UPTIME_KUMA_VERSION": "2.5.9", "TAILSCALE_VERSION": "v1.104.4", "NETALERTX_VERSION": "26.10",
		"PIHOLE_VERSION": "2026.10.1", "NPM_VERSION": "2.16.0", "BESZEL_VERSION": "0.21.2",
		"HA_VERSION": "2026.11.1", "KEPT_VERSION": "1.2.0",
	}
	pinned := map[string]string{"KEPT_VERSION": "1.1.0"}

	got := Planner{Registry: reg, MinAge: 72 * time.Hour, Now: func() time.Time { return now }}.
		Plan(context.Background(), current, images, pinned)
	want := strings.Join([]string{
		"UPDATE BESZEL_VERSION henrygd/beszel+henrygd/beszel-agent 0.21.2 0.22.0",
		"SKIP HA_VERSION ghcr.io/home-assistant/home-assistant 2026.11.1 - registry ghcr.io is not supported (Docker Hub only)",
		"PINNED KEPT_VERSION x/kept 1.2.0 1.1.0 held back after a failed update",
		"UPDATE NETALERTX_VERSION jokobsk/netalertx 26.10 26.10.28",
		"UPDATE PIHOLE_VERSION pihole/pihole 2026.10.1 2027.01.0", // calendar: a new year is not a major
		"UPDATE TAILSCALE_VERSION tailscale/tailscale v1.104.4 v1.106.0",
		"UPDATE UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 2.5.12", // 2.6.0 too fresh, betas ignored
		"MAJOR UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 3.0.0",
	}, "\n")
	if lines(got) != want {
		t.Fatalf("plan:\n%s\nwant:\n%s", lines(got), want)
	}
}

func TestPlanRegistryError(t *testing.T) {
	got := Planner{Registry: fakeRegistry{}, MinAge: time.Hour, Now: time.Now}.
		Plan(context.Background(), map[string]string{"A_VERSION": "1.0.0"}, map[string][]string{"A_VERSION": {"a/a"}}, nil)
	if len(got) != 1 || got[0].Kind != Failed {
		t.Fatalf("got %v", got)
	}
}

func TestEffectiveAndAutoFile(t *testing.T) {
	base := map[string]string{"A_VERSION": "1.2.0", "B_VERSION": "2.0.0", "C_VERSION": "3.0.0", "P_VERSION": "5.0.0"}
	auto := map[string]string{"A_VERSION": "1.3.0", "B_VERSION": "1.9.0", "GONE_VERSION": "9.9.9", "P_VERSION": "5.1.0"}
	eff := Effective(base, auto)
	if eff["A_VERSION"] != "1.3.0" || eff["B_VERSION"] != "2.0.0" || eff["GONE_VERSION"] != "" || eff["P_VERSION"] != "5.1.0" {
		t.Fatalf("effective = %v (newer wins, removed variables dropped)", eff)
	}
	next := AutoFile(base, eff, []Decision{
		{Kind: Update, Var: "C_VERSION", To: "3.1.0"},
		{Kind: Major, Var: "B_VERSION", To: "3.0.0"},
		{Kind: Pinned, Var: "P_VERSION", To: "5.0.0"}, // 5.1.0 failed: not kept as an automatic choice
	})
	if len(next) != 2 || next["A_VERSION"] != "1.3.0" || next["C_VERSION"] != "3.1.0" {
		t.Fatalf("auto file = %v", next)
	}

	path := filepath.Join(t.TempDir(), "versions.auto.env")
	if err := WriteEnv(path, "# header\n", next); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "# header\nA_VERSION=1.3.0\nC_VERSION=3.1.0\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestImagesFromCompose(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"pihole/docker-compose.yml":  "services:\n  pihole:\n    image: pihole/pihole:${PIHOLE_VERSION}\n",
		"unbound/docker-compose.yml": "services:\n  unbound:\n    image: \"mvance/unbound-rpi:${UNBOUND_VERSION}\"\n",
		"beszel/docker-compose.yml": "services:\n  a:\n    image: henrygd/beszel:${BESZEL_VERSION}\n  b:\n" +
			"    image: henrygd/beszel-agent:${BESZEL_VERSION}\n",
		"fixed/docker-compose.yml":    "services:\n  x:\n    image: alpine:3.20\n",
		"newstyle/compose.yaml":       "services:\n  app:\n    image: 'acme/app:${APP_VERSION:-1.2.3}'\n",
		"registry/docker-compose.yml": "services:\n  t:\n    image: localhost:5000/tool:${TOOL_VERSION}\n",
		// a commented-out line must not replace the real image
		"commented/docker-compose.yml": "services:\n  w:\n    image: real/web:${WEB_VERSION}\n    # image: old/web:${WEB_VERSION}\n",
	}
	for name, body := range files {
		_ = os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
	}
	images, err := ImagesFromCompose(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PIHOLE_VERSION":  "pihole/pihole",
		"UNBOUND_VERSION": "mvance/unbound-rpi",
		"BESZEL_VERSION":  "henrygd/beszel+henrygd/beszel-agent",
		"APP_VERSION":     "acme/app",
		"TOOL_VERSION":    "localhost:5000/tool",
		"WEB_VERSION":     "real/web",
	}
	if len(images) != len(want) {
		t.Fatalf("images = %v", images)
	}
	for v, repos := range want {
		if got := strings.Join(images[v], "+"); got != repos {
			t.Errorf("%s = %q, want %q", v, got, repos)
		}
	}
}

func TestHubRepo(t *testing.T) {
	cases := map[string]string{
		"nginx": "library/nginx", "docker.io/library/nginx": "library/nginx", "docker.io/pihole/pihole": "pihole/pihole",
		"index.docker.io/louislam/uptime-kuma": "louislam/uptime-kuma", "pihole/pihole": "pihole/pihole",
	}
	for in, want := range cases {
		if got, ok := hubRepo(in); !ok || got != want {
			t.Errorf("hubRepo(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, other := range []string{"ghcr.io/home-assistant/home-assistant", "lscr.io/linuxserver/sonarr", "quay.io/x/y", "localhost:5000/tool"} {
		if _, ok := hubRepo(other); ok {
			t.Errorf("%q treated as Docker Hub", other)
		}
	}
}

func TestDockerHubPaging(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/repositories/library/alpine/tags" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.URL.Query().Get("page") == "" {
			fmt.Fprintf(w, `{"next":"%s/v2/repositories/library/alpine/tags?page=2","results":[{"name":"3.21","tag_last_pushed":"2026-11-01T00:00:00Z"}]}`, srv.URL)
			return
		}
		fmt.Fprint(w, `{"next":null,"results":[{"name":"3.20","last_updated":"2026-10-01T00:00:00Z"}]}`)
	}))
	defer srv.Close()
	tags, err := DockerHub{BaseURL: srv.URL, Client: srv.Client()}.Tags(context.Background(), "docker.io/alpine")
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 || tags[1].Name != "3.20" || tags[1].Pushed.IsZero() {
		t.Fatalf("tags = %+v", tags)
	}
}
