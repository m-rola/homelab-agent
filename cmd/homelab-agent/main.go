// Command homelab-agent watches a small server (disk, temperature, containers, DNS, backups,
// network interfaces) and reports problems to Telegram: one alert per problem, a recovery
// message when it is fixed, and a daily summary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/m-rola/homelab-agent/internal/agent"
	"github.com/m-rola/homelab-agent/internal/check"
	"github.com/m-rola/homelab-agent/internal/config"
	"github.com/m-rola/homelab-agent/internal/notify"
	"github.com/m-rola/homelab-agent/internal/server"
	"github.com/m-rola/homelab-agent/internal/updates"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0"
var version = "dev"

const usage = `homelab-agent — health checks with Telegram alerts

Usage:
  homelab-agent [-config FILE] run      run continuously (systemd service)
  homelab-agent [-config FILE] check    run all checks once, print them; exit 1 if any fails
  homelab-agent [-config FILE] report   send the daily report to Telegram now
  homelab-agent [-config FILE] test     send a test message to Telegram
  homelab-agent updates [flags]         pick newer patch/minor image versions (see: updates -h)
  homelab-agent version
`

func main() {
	configPath := flag.String("config", "/etc/homelab-agent/config.yaml", "configuration file")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()

	cmd := flag.Arg(0)
	if cmd == "" {
		cmd = "run"
	}
	if cmd == "version" {
		fmt.Println(version)
		return
	}
	if cmd == "updates" {
		os.Exit(runUpdates(flag.Args()[1:]))
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := &agent.Agent{
		Cfg:     cfg,
		Checks:  agent.BuildChecks(cfg.Checks),
		Store:   &server.Store{},
		Version: version,
		Now:     time.Now,
		ProcDir: "/proc",
		Log:     log,
	}
	tg := &notify.Telegram{Token: cfg.Telegram.Token, ChatID: cfg.Telegram.ChatID}
	if tg.Enabled() {
		a.Notifier = tg
	} else {
		log.Warn("telegram not configured — messages are only logged")
	}

	switch cmd {
	case "run":
		os.Exit(run(ctx, a, cfg, log))
	case "check":
		os.Exit(checkOnce(ctx, a))
	case "report":
		if err := a.SendReport(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "test":
		if !tg.Enabled() {
			fmt.Fprintln(os.Stderr, "telegram is not configured (token or chat id missing)")
			os.Exit(1)
		}
		if err := tg.Send(ctx, fmt.Sprintf("👋 homelab-agent %s on %s: test message", version, cfg.Host)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("sent")
	default:
		flag.Usage()
		os.Exit(2)
	}
}

func run(ctx context.Context, a *agent.Agent, cfg *config.Config, log *slog.Logger) int {
	log.Info("starting", "version", version, "host", cfg.Host, "checks", len(a.Checks), "interval", cfg.Interval)
	if cfg.Listen != "" {
		srv := &http.Server{
			Addr:              cfg.Listen,
			Handler:           server.Handler(a.Store, 3*cfg.Interval, time.Now),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("http server", "err", err)
			}
		}()
		defer srv.Close()
		log.Info("status endpoint", "url", "http://"+cfg.Listen+"/status")
	}
	if err := a.Run(ctx); err != nil {
		log.Error("agent", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

func checkOnce(ctx context.Context, a *agent.Agent) int {
	results := check.RunAll(ctx, a.Checks, agent.CheckTimeout, time.Now)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	failed := 0
	for _, r := range results {
		mark := "OK"
		if r.Failed() {
			mark = "FAIL"
			if r.Status == check.Error {
				mark = "ERROR"
			}
			failed++
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", mark, r.Name, r.Summary)
	}
	w.Flush()
	if failed > 0 {
		return 1
	}
	return 0
}

const autoHeader = `# Written by "homelab-agent updates" — newer patch/minor image versions chosen automatically.
# Overrides versions.env; do not edit by hand (copy a version into versions.env to keep it in git).
`

// runUpdates prints one line per decision (KIND VAR IMAGE FROM TO [note]) and writes the
// automatic versions file. Majors are only reported; pinned variables are left alone.
// Exit codes: 0 all fine, 1 some images could not be checked (file still written), 2 usage or file errors.
func runUpdates(args []string) int {
	flags := flag.NewFlagSet("updates", flag.ContinueOnError)
	versionsPath := flags.String("versions", "versions.env", "pinned versions (KEY=VALUE)")
	composeDir := flags.String("compose", "compose", "directory with <service>/docker-compose.yml or compose.yaml")
	autoPath := flags.String("auto", "versions.auto.env", "file to write the automatic versions to")
	pinsPath := flags.String("pins", "versions.local.env", "versions held back after a failed update")
	minAge := flags.Duration("min-age", 72*time.Hour, "ignore tags pushed more recently than this")
	dryRun := flags.Bool("dry-run", false, "print the decisions, do not write the file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	base, err := config.ReadEnvFile(*versionsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "versions:", err)
		return 2
	}
	// the other two files are optional, but an unreadable one must stop us: treating pins as
	// empty would re-apply a version that failed, an empty auto file would lose earlier choices
	auto, err := readOptionalEnv(*autoPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "auto:", err)
		return 2
	}
	pins, err := readOptionalEnv(*pinsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pins:", err)
		return 2
	}
	images, err := updates.ImagesFromCompose(*composeDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compose:", err)
		return 2
	}
	for v := range base {
		if _, used := images[v]; strings.HasSuffix(v, "_VERSION") && !used {
			fmt.Fprintf(os.Stderr, "note: %s in %s is not used by any image line (image: repo:${%s})\n", v, *versionsPath, v)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	effective := updates.Effective(base, auto)
	decisions := updates.Planner{Registry: updates.DockerHub{}, MinAge: *minAge, Now: time.Now}.
		Plan(ctx, effective, images, pins)
	failed := false
	for _, d := range decisions {
		fmt.Println(d.String())
		failed = failed || d.Kind == updates.Failed
	}
	if !*dryRun {
		if err := updates.WriteEnv(*autoPath, autoHeader, updates.AutoFile(base, effective, decisions)); err != nil {
			fmt.Fprintln(os.Stderr, "write:", err)
			return 2
		}
	}
	if failed {
		return 1
	}
	return 0
}

func readOptionalEnv(path string) (map[string]string, error) {
	values, err := config.ReadEnvFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	return values, err
}
