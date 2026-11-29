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

// Kind of decision for one variable.
type Kind string

const (
	Update Kind = "UPDATE" // newer patch/minor chosen
	Major  Kind = "MAJOR"  // newer major exists — for a human
	Pinned Kind = "PINNED" // held back after a failed update (versions.local.env)
	Failed Kind = "ERROR"  // registry or tag problem
)

// Decision is the outcome for one *_VERSION variable.
type Decision struct {
	Kind  Kind
	Var   string
	Image string
	From  string
	To    string
	Note  string
}

// String is the line format read by scripts: KIND VAR IMAGE FROM TO [note].
func (d Decision) String() string {
	return strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s %s", d.Kind, d.Var, d.Image, d.From, d.To, d.Note))
}

var imageLine = regexp.MustCompile(`image:\s*["']?([a-z0-9][a-z0-9._/-]*):\$\{([A-Z0-9_]+)\}["']?`)

// ImagesFromCompose maps VERSION variables to image repositories, from lines like
// `image: pihole/pihole:${PIHOLE_VERSION}` in <dir>/*/docker-compose.yml.
func ImagesFromCompose(dir string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "docker-compose.y*ml"))
	if err != nil {
		return nil, err
	}
	images := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range imageLine.FindAllStringSubmatch(string(data), -1) {
			images[m[2]] = m[1]
		}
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
func (p Planner) Plan(ctx context.Context, current map[string]string, images map[string]string, pinned map[string]string) []Decision {
	vars := make([]string, 0, len(images))
	for v := range images {
		if _, ok := current[v]; ok {
			vars = append(vars, v)
		}
	}
	sort.Strings(vars)

	var out []Decision
	for _, v := range vars {
		image, tag := images[v], current[v]
		if pin, ok := pinned[v]; ok {
			out = append(out, Decision{Kind: Pinned, Var: v, Image: image, From: pin, To: pin})
			continue
		}
		cur, ok := Parse(tag)
		if !ok {
			out = append(out, Decision{Kind: Failed, Var: v, Image: image, From: tag, To: "-", Note: "not a numeric tag"})
			continue
		}
		tags, err := p.Registry.Tags(ctx, image)
		if err != nil {
			out = append(out, Decision{Kind: Failed, Var: v, Image: image, From: tag, To: "-", Note: err.Error()})
			continue
		}
		minor, major := cur, cur
		for _, t := range tags {
			cand, ok := Parse(t.Name)
			if !ok || cand.Prefix != cur.Prefix || p.Now().Sub(t.Pushed) < p.MinAge {
				continue
			}
			if cand.Major() == cur.Major() {
				if better(cand, minor) {
					minor = cand
				}
			} else if cand.Major() > cur.Major() && better(cand, major) {
				major = cand
			}
		}
		if minor.Tag != cur.Tag && Compare(minor, cur) >= 0 {
			out = append(out, Decision{Kind: Update, Var: v, Image: image, From: tag, To: minor.Tag})
		}
		if major.Tag != cur.Tag && major.Major() > cur.Major() {
			out = append(out, Decision{Kind: Major, Var: v, Image: image, From: tag, To: major.Tag})
		}
	}
	return out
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
// differs from versions.env, after applying the updates.
func AutoFile(base, effective map[string]string, decisions []Decision) map[string]string {
	next := map[string]string{}
	for k, v := range effective {
		next[k] = v
	}
	for _, d := range decisions {
		if d.Kind == Update {
			next[d.Var] = d.To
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

func (h DockerHub) Tags(ctx context.Context, repo string) ([]Tag, error) {
	base, client, pages := h.BaseURL, h.Client, h.Pages
	if base == "" {
		base = "https://hub.docker.com"
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	if pages == 0 {
		pages = 4
	}
	if !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	next := fmt.Sprintf("%s/v2/repositories/%s/tags?page_size=100&ordering=last_updated", strings.TrimRight(base, "/"), repo)
	var tags []Tag
	for page := 0; page < pages && next != ""; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("docker hub: %w", err)
		}
		var body struct {
			Next    string `json:"next"`
			Results []struct {
				Name          string    `json:"name"`
				TagLastPushed time.Time `json:"tag_last_pushed"`
				LastUpdated   time.Time `json:"last_updated"`
			} `json:"results"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("docker hub %s: HTTP %d", repo, resp.StatusCode)
		}
		if err != nil {
			return nil, fmt.Errorf("docker hub %s: %w", repo, err)
		}
		for _, r := range body.Results {
			pushed := r.TagLastPushed
			if pushed.IsZero() {
				pushed = r.LastUpdated
			}
			tags = append(tags, Tag{Name: r.Name, Pushed: pushed})
		}
		next = body.Next
		if next != "" {
			if u, err := url.Parse(next); err != nil || u.Host == "" {
				next = ""
			}
		}
	}
	return tags, nil
}
