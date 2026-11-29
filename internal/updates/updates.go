package updates

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Tag is one published tag of an image.
type Tag struct {
	Name   string
	Pushed time.Time
}

// Registry lists the tags of an image repository.
type Registry interface {
	Tags(ctx context.Context, repo string) ([]Tag, error)
}

// supporter is implemented by registries that can only serve some repositories.
type supporter interface {
	Supports(repo string) (ok bool, why string)
}

// Kind of decision for one variable.
type Kind string

const (
	Update Kind = "UPDATE" // newer patch/minor chosen
	Major  Kind = "MAJOR"  // newer major exists — for a human
	Pinned Kind = "PINNED" // held back after a failed update (versions.local.env)
	Skip   Kind = "SKIP"   // image on a registry this tool does not query
	Failed Kind = "ERROR"  // registry or tag problem
)

// Decision is the outcome for one *_VERSION variable.
type Decision struct {
	Kind  Kind
	Var   string
	Image string // several images sharing the variable are joined with "+"
	From  string
	To    string
	Note  string
}

// String is the line format read by scripts: KIND VAR IMAGE FROM TO [note].
func (d Decision) String() string {
	return strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s %s", d.Kind, d.Var, d.Image, d.From, d.To, d.Note))
}

// imageLine matches `image: repo:${VAR}` (also `${VAR:-default}`, quotes, a registry host with a port)
// at the start of a line, so commented-out lines are ignored.
var imageLine = regexp.MustCompile(`(?m)^[ \t]*image:[ \t]*["']?((?:[a-z0-9.-]+(?::[0-9]+)?/)?[a-z0-9][a-z0-9._/-]*):\$\{([A-Z0-9_]+)(?::?-[^}]*)?\}["']?`)

// ImagesFromCompose maps VERSION variables to the image repositories that use them, from
// <dir>/*/docker-compose.y*ml and <dir>/*/compose.y*ml. A variable may serve several images
// (e.g. a hub and its agent released together).
func ImagesFromCompose(dir string) (map[string][]string, error) {
	var files []string
	for _, pattern := range []string{"docker-compose.y*ml", "compose.y*ml"} {
		m, err := filepath.Glob(filepath.Join(dir, "*", pattern))
		if err != nil {
			return nil, err
		}
		files = append(files, m...)
	}
	sets := map[string]map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range imageLine.FindAllStringSubmatch(string(data), -1) {
			if sets[m[2]] == nil {
				sets[m[2]] = map[string]bool{}
			}
			sets[m[2]][m[1]] = true
		}
	}
	images := map[string][]string{}
	for v, set := range sets {
		for repo := range set {
			images[v] = append(images[v], repo)
		}
		sort.Strings(images[v])
	}
	return images, nil
}

// Planner decides what to update.
type Planner struct {
	Registry Registry
	MinAge   time.Duration
	Now      func() time.Time
}

// Plan looks at every variable that has an image: current is the version in use (the newer of
// versions.env and the previous automatic choice), pinned variables are skipped.
// When a variable serves several images, a version is chosen only if it exists for all of them.
func (p Planner) Plan(ctx context.Context, current map[string]string, images map[string][]string, pinned map[string]string) []Decision {
	vars := make([]string, 0, len(images))
	for v := range images {
		if _, ok := current[v]; ok {
			vars = append(vars, v)
		}
	}
	sort.Strings(vars)
	var out []Decision
	for _, v := range vars {
		out = append(out, p.planOne(ctx, v, images[v], current[v], pinned)...)
	}
	return out
}

func (p Planner) planOne(ctx context.Context, v string, repos []string, tag string, pinned map[string]string) []Decision {
	d := Decision{Var: v, Image: strings.Join(repos, "+"), From: tag, To: "-"}
	if pin, ok := pinned[v]; ok {
		d.Kind, d.To, d.Note = Pinned, pin, "held back after a failed update"
		return []Decision{d}
	}
	cur, ok := Parse(tag)
	if !ok {
		d.Kind, d.Note = Failed, "not a numeric tag"
		return []Decision{d}
	}
	if s, ok := p.Registry.(supporter); ok {
		if supported, why := allSupported(s, repos); !supported {
			d.Kind, d.Note = Skip, why
			return []Decision{d}
		}
	}
	tags, err := p.commonTags(ctx, repos)
	if err != nil {
		d.Kind, d.Note = Failed, err.Error()
		return []Decision{d}
	}
	minor, major := p.newest(cur, tags)
	var out []Decision
	if minor.Tag != cur.Tag && Compare(minor, cur) >= 0 {
		u := d
		u.Kind, u.To = Update, minor.Tag
		out = append(out, u)
	}
	if major.Tag != cur.Tag && major.Major() > cur.Major() {
		m := d
		m.Kind, m.To = Major, major.Tag
		out = append(out, m)
	}
	return out
}

// newest returns the best tag within the current major line and the best newer major,
// considering only tags with the same "v" prefix published at least MinAge ago.
func (p Planner) newest(cur Version, tags []Tag) (minor, major Version) {
	minor, major = cur, cur
	for _, t := range tags {
		cand, ok := Parse(t.Name)
		// same "v" style and the same scheme (a calendar image's old semver tags are not candidates)
		if !ok || cand.Prefix != cur.Prefix || cand.Calendar() != cur.Calendar() || p.Now().Sub(t.Pushed) < p.MinAge {
			continue
		}
		switch {
		case cand.Major() == cur.Major():
			if better(cand, minor) {
				minor = cand
			}
		case cand.Major() > cur.Major():
			if better(cand, major) {
				major = cand
			}
		}
	}
	return minor, major
}

func allSupported(s supporter, repos []string) (bool, string) {
	for _, r := range repos {
		if ok, why := s.Supports(r); !ok {
			return false, why
		}
	}
	return true, ""
}

// commonTags returns the tags present in every repository; a tag's push time is the latest one.
func (p Planner) commonTags(ctx context.Context, repos []string) ([]Tag, error) {
	var common map[string]time.Time
	for _, repo := range repos {
		tags, err := p.Registry.Tags(ctx, repo)
		if err != nil {
			return nil, err
		}
		here := map[string]time.Time{}
		for _, t := range tags {
			here[t.Name] = t.Pushed
		}
		if common == nil {
			common = here
			continue
		}
		for name, pushed := range common {
			other, ok := here[name]
			switch {
			case !ok:
				delete(common, name)
			case other.After(pushed):
				common[name] = other
			}
		}
	}
	out := make([]Tag, 0, len(common))
	for name, pushed := range common {
		out = append(out, Tag{Name: name, Pushed: pushed})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Effective merges versions.env with the previous automatic choices: for each variable the
// higher version wins (a manual bump in versions.env beats an older automatic one).
func Effective(base, auto map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, a := range auto {
		b, ok := out[k]
		if !ok {
			continue // variable no longer exists
		}
		av, aok := Parse(a)
		bv, bok := Parse(b)
		if aok && bok && Compare(av, bv) > 0 {
			out[k] = a
		}
	}
	return out
}

// AutoFile returns what to write to versions.auto.env: every variable whose effective version
// differs from versions.env, after applying the updates. Pinned variables are left out, so the
// version that failed is not kept as an automatic choice.
func AutoFile(base, effective map[string]string, decisions []Decision) map[string]string {
	next := map[string]string{}
	for k, v := range effective {
		next[k] = v
	}
	for _, d := range decisions {
		switch d.Kind {
		case Update:
			next[d.Var] = d.To
		case Pinned:
			delete(next, d.Var)
		}
	}
	out := map[string]string{}
	for k, v := range next {
		if base[k] != v {
			out[k] = v
		}
	}
	return out
}

// WriteEnv writes KEY=VALUE lines sorted by key, atomically, with a header.
func WriteEnv(path, header string, values map[string]string) error {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(header)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, values[k])
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DockerHub lists tags through the Docker Hub API (newest first, a few pages).
type DockerHub struct {
	BaseURL string // default https://hub.docker.com
	Client  *http.Client
	Pages   int // default 4 (400 tags)
}

var hubPrefixes = []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"}

// hubRepo turns an image reference into a Docker Hub repository ("nginx" → "library/nginx",
// "docker.io/pihole/pihole" → "pihole/pihole"); ok is false for other registries.
func hubRepo(ref string) (string, bool) {
	for _, p := range hubPrefixes {
		if strings.HasPrefix(ref, p) {
			ref = strings.TrimPrefix(ref, p)
			break
		}
	}
	first, rest, hasSlash := strings.Cut(ref, "/")
	if !hasSlash {
		return "library/" + ref, true
	}
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return "", false // ghcr.io/…, lscr.io/…, quay.io/…, localhost:5000/…
	}
	return first + "/" + rest, true
}

// Supports reports whether the image is on Docker Hub.
func (h DockerHub) Supports(ref string) (bool, string) {
	if _, ok := hubRepo(ref); !ok {
		registry, _, _ := strings.Cut(ref, "/")
		return false, "registry " + registry + " is not supported (Docker Hub only)"
	}
	return true, ""
}

func (h DockerHub) Tags(ctx context.Context, ref string) ([]Tag, error) {
	repo, ok := hubRepo(ref)
	if !ok {
		return nil, fmt.Errorf("%s is not a Docker Hub image", ref)
	}
	base, pages := h.BaseURL, h.Pages
	if base == "" {
		base = "https://hub.docker.com"
	}
	if pages == 0 {
		pages = 4
	}
	next := fmt.Sprintf("%s/v2/repositories/%s/tags?page_size=100&ordering=last_updated", strings.TrimRight(base, "/"), repo)
	var tags []Tag
	for page := 0; page < pages && next != ""; page++ {
		more, n, err := h.page(ctx, repo, next)
		if err != nil {
			return nil, err
		}
		tags, next = append(tags, more...), n
	}
	return tags, nil
}

// page fetches one page of tags and returns the URL of the next one ("" at the end).
func (h DockerHub) page(ctx context.Context, repo, pageURL string) ([]Tag, string, error) {
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("docker hub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("docker hub %s: HTTP %d", repo, resp.StatusCode)
	}
	var body struct {
		Next    string `json:"next"`
		Results []struct {
			Name          string    `json:"name"`
			TagLastPushed time.Time `json:"tag_last_pushed"`
			LastUpdated   time.Time `json:"last_updated"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, "", fmt.Errorf("docker hub %s: %w", repo, err)
	}
	tags := make([]Tag, 0, len(body.Results))
	for _, r := range body.Results {
		pushed := r.TagLastPushed
		if pushed.IsZero() {
			pushed = r.LastUpdated
		}
		tags = append(tags, Tag{Name: r.Name, Pushed: pushed})
	}
	next := body.Next
	if u, err := url.Parse(next); next != "" && (err != nil || u.Host == "") {
		next = ""
	}
	return tags, next, nil
}
