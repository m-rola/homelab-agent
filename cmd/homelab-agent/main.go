// Command homelab-agent watches a small server (disk, temperature, containers, DNS, backups,
// network interfaces) and reports problems to Telegram: one alert per problem, a recovery
// message when it is fixed, and a daily summary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/m-rola/homelab-agent/internal/agent"
	"github.com/m-rola/homelab-agent/internal/check"
	"github.com/m-rola/homelab-agent/internal/config"
	"github.com/m-rola/homelab-agent/internal/notify"
	"github.com/m-rola/homelab-agent/internal/server"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0"
var version = "dev"

const usage = `homelab-agent — health checks with Telegram alerts

Usage:
  homelab-agent [-config FILE] run      run continuously (systemd service)
  homelab-agent [-config FILE] check    run all checks once, print them; exit 1 if any fails
  homelab-agent [-config FILE] report   send the daily report to Telegram now
  homelab-agent [-config FILE] test     send a test message to Telegram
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
