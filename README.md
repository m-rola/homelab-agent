# homelab-agent

[![CI](https://github.com/m-rola/homelab-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/m-rola/homelab-agent/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![License](https://img.shields.io/badge/license-MIT-blue)

A small, dependency-light health agent for a home server (built for a Raspberry Pi 5 homelab).
It watches what metrics dashboards do not — **are the backups actually fresh, is the VPN up,
does DNS answer, did a container go unhealthy** — and tells you on **Telegram**:
one alert per problem, a recovery message when it is fixed, and a short daily report.

One static binary (~6 MB), runs as a systemd service, ~10 MB RAM.

```
$ homelab-agent check
OK  Offsite backup offsite  last backup 2026-11-29 17:58 (50m0s ago)
OK  Backup local            last backup 2026-11-29 17:58 (50m0s ago)
OK  Disk /                  31% used (72.1 GB free of 109.5 GB)
OK  DNS 127.0.0.1:53        google.com → 142.250.120.138 in 3 ms
OK  Containers              11 running, all healthy
OK  Interface tailscale0    up, 3 address(es)
OK  Load                    0.16 0.15 0.16 (4 CPUs)
OK  Reboot                  not needed
OK  CPU temperature         53.5°C
```

## Why

The homelab used two cron'd shell scripts for alerts. Two failure modes made me replace them:

- **Silent failures.** A `grep` without a match under `set -o pipefail` ended a setup script quietly —
  cron was never installed and there were no backups for 18 days. Nothing noticed, because the
  monitoring was installed by the same script.
- **Alert spam.** A stateless watchdog sent the same Telegram message every 5 minutes for as long as
  a problem lasted.

This agent is explicit about errors, keeps alert state on disk, has tests, and reports its own
liveness to an external monitor (heartbeat), so "nothing is running" is itself an alert.

## Checks

| Check | Fails when |
|---|---|
| `disk` | filesystem usage ≥ `max_percent` (same formula as `df`) |
| `temperature` | thermal zone ≥ `max_celsius` |
| `load` | 1-minute load average per CPU ≥ `max_per_cpu` |
| `reboot_required` | `/var/run/reboot-required` exists |
| `time_sync` | the kernel reports the clock as not synchronised by NTP, or its estimated error exceeds `max_error_ms` (read with `adjtimex`, no privileges) |
| `docker` | an expected container is not running, or any container is `unhealthy` — via the Docker Engine API over the unix socket, no CLI parsing |
| `dns` | a name does not resolve through a given server (e.g. Pi-hole) |
| `backups` | the newest local backup is older than `max_age` |
| `backrest` | the last **successful** [Backrest](https://github.com/garethgeorge/backrest) (restic) backup of a plan is older than `max_age` — read from its API |
| `interfaces` | a network interface is missing, down or has no address (e.g. `tailscale0`) |

A check that cannot run at all (file missing, API down) reports `error`, which counts as a failure
but says that the *check* broke, not the thing it watches.

## Alerting

```
OK ──fail──▶ fail ×1 … ×(fail_after-1) ──fail──▶ ALERT ──(repeat_every)──▶ reminder
 ▲                │ ok (silent)                     │ ok
 └────────────────┴─────────────────────────────────┴──▶ RECOVERY ("OK again, was failing for 2h 5m")
```

- `fail_after` consecutive failures before alerting — no alerts for a one-off blip.
- State is saved atomically to `state_file`, so a restart neither repeats an alert nor loses the recovery.
- Telegram sending retries with exponential backoff on network errors, HTTP 429 and 5xx; errors never contain the bot token.
- The daily report can include the OS packages `unattended-upgrades` installed in the last 24 h (`report.unattended_log`).
- Unknown keys in the YAML are an error — a typo cannot silently disable a check.
- `heartbeat.url` is called after every run (`status=up`, or `down` with failing checks) — point it at an
  [Uptime Kuma](https://github.com/louislam/uptime-kuma) *Push* monitor to get alerted when the agent itself stops.

## Image updates

`homelab-agent updates` keeps pinned Docker Compose images current without any external service:

```
$ homelab-agent updates -versions versions.env -compose compose -auto versions.auto.env
UPDATE PIHOLE_VERSION pihole/pihole 2026.10.1 2026.11.0
UPDATE UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 2.5.12
MAJOR  UPTIME_KUMA_VERSION louislam/uptime-kuma 2.5.9 3.0.0
```

- Images are read from `image: repo:${SOME_VERSION}` lines in the compose files; versions from `versions.env`.
- For each image it queries Docker Hub and picks the newest **numeric tag with the same major version**,
  published at least `-min-age` ago (default 72 h); an exact tag beats a floating one (`2.6.0` over `2.6`).
- **Calendar versions** (`2026.11.0`) are one release line — a new year is not a major.
- Images on other registries (`ghcr.io/…`, `lscr.io/…`) are listed as `SKIP` (Docker Hub only for now);
  `docker.io/` prefixes are understood. Images sharing one variable get a version that exists for all of them.
- Exit code: 0 fine, 1 some images could not be checked (the rest is still written), 2 usage or file errors.
- Newer **majors are only reported**. Variables listed in `-pins` (held back after a failed update) are skipped.
- The choices go to `versions.auto.env`, which overrides `versions.env`; a manual bump in `versions.env` wins
  when it is newer. The homelab's nightly script applies the change with a backup, a health check and rollback.

## HTTP

With `listen` set: `GET /status` returns the last results as JSON (for a dashboard widget),
`GET /healthz` returns 200 while runs are recent.

## Install

```bash
# binary (linux/arm64 or linux/amd64) from Releases
curl -fsSLo homelab-agent https://github.com/m-rola/homelab-agent/releases/download/v0.4.1/homelab-agent-linux-arm64
sudo install -m 755 homelab-agent /usr/local/bin/homelab-agent

# configuration
sudo install -d /etc/homelab-agent
sudo cp config.example.yaml /etc/homelab-agent/config.yaml   # then edit it
homelab-agent -config /etc/homelab-agent/config.yaml check  # try it
homelab-agent -config /etc/homelab-agent/config.yaml test   # Telegram test message

# service
sudo cp deploy/homelab-agent.service /etc/systemd/system/
sudo systemctl enable --now homelab-agent
journalctl -u homelab-agent -f
```

Secrets are not part of the YAML: the bot token and chat id are read from the environment or from a
`KEY=VALUE` env file (`telegram.env_file`). See [config.example.yaml](config.example.yaml).

## Commands

```
homelab-agent [-config FILE] run      run continuously (systemd service)
homelab-agent [-config FILE] check    run all checks once, print them; exit 1 if any fails
homelab-agent [-config FILE] report   send the daily report now
homelab-agent [-config FILE] test     send a Telegram test message
homelab-agent updates [flags]         choose newer patch/minor image versions (see above)
homelab-agent version
```

## Development

```bash
make test     # go test -race ./...
make lint     # go vet + gofmt
make cover    # coverage summary
make release  # static linux/arm64 + linux/amd64 binaries in dist/
```

Layout: `internal/check` (one small type per check, no state) · `internal/alert` (policy + persisted state) ·
`internal/notify` (Telegram) · `internal/report` (message formatting) · `internal/server` (/status) ·
`internal/agent` (the loop) · `cmd/homelab-agent`.

Releases are built by GitHub Actions on a `v*` tag.

## License

MIT
