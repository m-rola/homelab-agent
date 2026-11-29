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

func TestParseAndCompare(t *testing.T) {
	for _, tag := range []string{"latest", "2.5.9-beta", "stable", "v", "1.2.x", ""} {
		if _, ok := Parse(tag); ok {
			t.Errorf("%q parsed as a version", tag)
		}
	}
	v := func(s string) Version {
		x, ok := Parse(s)
		if !ok {
			t.Fatalf("parse %q", s)
		}
		return x
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"2.5.9", "2.5.12", -1}, {"2.6", "2.6.0", 0}, {"v1.104.4", "v1.104", 1},
		{"2026.10.1", "2026.11.0", -1}, {"6.3.0.111", "6.3.0.112", -1}, {"26.10.28", "26.10", 1},
	}
	for _, c := range cases {
		if got := Compare(v(c.a), v(c.b)); got != c.want {
			t.Errorf("Compare(%s,%s)=%d want %d", c.a, c.b, got, c.want)
		}
	}
	if !better(v("2.6.0"), v("2.6")) || better(v("2.6"), v("2.6.0")) {
		t.Error("exact tag should beat the floating one")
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

func TestPlan(t *testing.T) {
	now := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)
	fresh := now.Add(-24 * time.Hour)
	reg := fakeRegistry{
		"louislam/uptime-kuma":     {{"2.5.12", old}, {"2.6.0", fresh}, {"2.5", old}, {"3.0.0", old}, {"latest", old}, {"2.6.0-beta", old}},
		"tailscale/tailscale":      {{"v1.104.4", old}, {"v1.106.0", old}, {"1.106.0", old}, {"v1.104", old}},
		"jokobsk/netalertx":        {{"26.10.28", old}, {"26.10", old}, {"26", old}, {"latest", old}},
		"pihole/pihole":            {{"2026.11.0", old}, {"2027.01.0", old}},
		"jc21/nginx-proxy-manager": {{"2.16.0", old}},
	}
	images := map[string]string{
		"UPTIME_KUMA_VERSION": "louislam/uptime-kuma", "TAILSCALE_VERSION": "tailscale/tailscale",
		"NETALERTX_VERSION": "jokobsk/netalertx", "PIHOLE_VERSION": "pihole/pihole",
		"NPM_VERSION": "jc21/nginx-proxy-manager", "BESZEL_VERSION": "henrygd/beszel",
		"UNUSED_VERSION": "x/unused",
	}
	current := map[string]string{
		"UPTIME_KUMA_VERSION": "2.5.9", "TAILSCALE_VERSION": "v1.104.4", "NETALERTX_VERSION": "26.10",
		"PIHOLE_VERSION": "2026.10.1", "NPM_VERSION": "2.16.0", "BESZEL_VERSION": "0.21.2",
	}
	pinned := map[string]string{"BESZEL_VERSION": "0.21.1"}

	got := Planner{Registry: reg, MinAge: 72 * time.Hour, Now: func() time.Time { return now }}.
		Plan(context.Background(), current, images, pinned)
	var lines []string
	for _, d := range got {
		lines = append(lines, d.String())
	}
	want := []string{
		"PINNED BESZEL_VERSION henrygd/beszel 0.21.1 0.21.1",
		"UPDATE NETALERTX_VERSION jokobsk/netalertx 26.10 26.10.28",
		"UPDATE PIHOLE_VERSION pihole/pihole 2026.10.1 2026.11.0",
		"MAJOR PIHOLE_VERSION pihole/pihole 2026.10.1 2027.01.0",
		"UPDATE TAILSCALE_VERSION tailscale/tailscale v1.104.4 v1.106.0",
		"UPDATE UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 2.5.12", // 2.6.0 is too fresh, betas ignored
		"MAJOR UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 3.0.0",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("plan:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestPlanRegistryError(t *testing.T) {
	got := Planner{Registry: fakeRegistry{}, MinAge: time.Hour, Now: time.Now}.
		Plan(context.Background(), map[string]string{"A_VERSION": "1.0.0"}, map[string]string{"A_VERSION": "a/a"}, nil)
	if len(got) != 1 || got[0].Kind != Failed {
		t.Fatalf("got %v", got)
	}
}

func TestEffectiveAndAutoFile(t *testing.T) {
	base := map[string]string{"A_VERSION": "1.2.0", "B_VERSION": "2.0.0", "C_VERSION": "3.0.0"}
	auto := map[string]string{"A_VERSION": "1.3.0", "B_VERSION": "1.9.0", "GONE_VERSION": "9.9.9"}
	eff := Effective(base, auto)
	if eff["A_VERSION"] != "1.3.0" || eff["B_VERSION"] != "2.0.0" || eff["GONE_VERSION"] != "" {
		t.Fatalf("effective = %v (newer wins, removed variables dropped)", eff)
	}
	next := AutoFile(base, eff, []Decision{{Kind: Update, Var: "C_VERSION", To: "3.1.0"}, {Kind: Major, Var: "B_VERSION", To: "3.0.0"}})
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
	for name, body := range map[string]string{
		"pihole":  "services:\n  pihole:\n    image: pihole/pihole:${PIHOLE_VERSION}\n",
		"unbound": "services:\n  unbound:\n    image: \"mvance/unbound-rpi:${UNBOUND_VERSION}\"\n",
		"beszel":  "services:\n  a:\n    image: henrygd/beszel:${BESZEL_VERSION}\n  b:\n    image: henrygd/beszel-agent:${BESZEL_VERSION}\n",
		"fixed":   "services:\n  x:\n    image: alpine:3.20\n",
	} {
		_ = os.MkdirAll(filepath.Join(dir, name), 0o755)
		_ = os.WriteFile(filepath.Join(dir, name, "docker-compose.yml"), []byte(body), 0o644)
	}
	images, err := ImagesFromCompose(dir)
	if err != nil {
		t.Fatal(err)
	}
	if images["PIHOLE_VERSION"] != "pihole/pihole" || images["UNBOUND_VERSION"] != "mvance/unbound-rpi" || len(images) != 3 {
		t.Fatalf("images = %v", images)
	}
	if b := images["BESZEL_VERSION"]; b != "henrygd/beszel" && b != "henrygd/beszel-agent" {
		t.Fatalf("beszel = %q", b)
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
	tags, err := DockerHub{BaseURL: srv.URL, Client: srv.Client()}.Tags(context.Background(), "alpine")
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 2 || tags[1].Name != "3.20" || tags[1].Pushed.IsZero() {
		t.Fatalf("tags = %+v", tags)
	}
}
