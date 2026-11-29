// Package config loads the agent configuration from YAML and resolves secrets
// from the environment or from a KEY=VALUE env file.
package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole agent configuration.
type Config struct {
	Host      string        `yaml:"host"`
	Interval  time.Duration `yaml:"interval"`
	StateFile string        `yaml:"state_file"`
	Listen    string        `yaml:"listen"`
	Telegram  Telegram      `yaml:"telegram"`
	Alerts    Alerts        `yaml:"alerts"`
	Report    Report        `yaml:"report"`
	Heartbeat Heartbeat     `yaml:"heartbeat"`
	Checks    Checks        `yaml:"checks"`
}

// Telegram holds where the bot token and chat id come from. Values are never put in the YAML file.
type Telegram struct {
	EnvFile   string `yaml:"env_file"`    // optional KEY=VALUE file, e.g. the homelab .env
	TokenVar  string `yaml:"token_var"`   // variable name holding the bot token
	ChatIDVar string `yaml:"chat_id_var"` // variable name holding the chat id

	Token  string `yaml:"-"`
	ChatID string `yaml:"-"`
}

// Alerts controls when a failing check becomes an alert.
type Alerts struct {
	FailAfter   int           `yaml:"fail_after"`   // consecutive failed runs before alerting
	RepeatEvery time.Duration `yaml:"repeat_every"` // reminder while still failing; 0 = never
}

// Report is the daily summary.
type Report struct {
	At string `yaml:"at"` // local time "HH:MM"; empty = no daily report
	// UnattendedLog: unattended-upgrades log; the report lists OS packages upgraded in the last 24 h
	UnattendedLog string `yaml:"unattended_log"`
}

// Heartbeat is a URL called after every run (e.g. an Uptime Kuma push monitor):
// if the agent stops, the monitor notices.
type Heartbeat struct {
	URL string `yaml:"url"`
}

// Checks lists what to watch. Every section is optional.
type Checks struct {
	Disk           []DiskCheck      `yaml:"disk"`
	Temperature    *TempCheck       `yaml:"temperature"`
	Load           *LoadCheck       `yaml:"load"`
	RebootRequired bool             `yaml:"reboot_required"`
	TimeSync       *TimeSyncCheck   `yaml:"time_sync"`
	Docker         *DockerCheck     `yaml:"docker"`
	DNS            []DNSCheck       `yaml:"dns"`
	Backups        []BackupCheck    `yaml:"backups"`
	Backrest       []BackrestCheck  `yaml:"backrest"`
	Interfaces     []InterfaceCheck `yaml:"interfaces"`
}

type DiskCheck struct {
	Path       string  `yaml:"path"`
	MaxPercent float64 `yaml:"max_percent"`
}

type TempCheck struct {
	Path       string  `yaml:"path"`
	MaxCelsius float64 `yaml:"max_celsius"`
}

type LoadCheck struct {
	MaxPerCPU float64 `yaml:"max_per_cpu"` // 1-minute load average divided by the CPU count
}

type TimeSyncCheck struct {
	MaxErrorMs float64 `yaml:"max_error_ms"` // 0 = only check that the clock is synchronised
}

type DockerCheck struct {
	Socket        string   `yaml:"socket"`
	ExpectRunning []string `yaml:"expect_running"` // containers that must be running; any unhealthy container fails too
}

type DNSCheck struct {
	Server string `yaml:"server"` // host:port
	Name   string `yaml:"name"`
}

type BackupCheck struct {
	Name   string        `yaml:"name"`
	Path   string        `yaml:"path"` // file or directory whose modification time is the backup time
	MaxAge time.Duration `yaml:"max_age"`
}

type BackrestCheck struct {
	Name   string        `yaml:"name"`
	URL    string        `yaml:"url"`
	Plan   string        `yaml:"plan"`
	MaxAge time.Duration `yaml:"max_age"`
}

type InterfaceCheck struct {
	Name string `yaml:"name"`
}

// Load reads, defaults and validates the configuration, then resolves the Telegram secrets.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // a typo or an option from a newer version is an error, not silently ignored
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if err := cfg.resolveSecrets(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Host == "" {
		c.Host, _ = os.Hostname()
	}
	if c.Interval == 0 {
		c.Interval = time.Minute
	}
	if c.StateFile == "" {
		c.StateFile = "/var/lib/homelab-agent/state.json"
	}
	if c.Alerts.FailAfter == 0 {
		c.Alerts.FailAfter = 3
	}
	if c.Telegram.TokenVar == "" {
		c.Telegram.TokenVar = "TELEGRAM_BOT_TOKEN"
	}
	if c.Telegram.ChatIDVar == "" {
		c.Telegram.ChatIDVar = "TELEGRAM_CHAT_ID"
	}
	if t := c.Checks.Temperature; t != nil && t.Path == "" {
		t.Path = "/sys/class/thermal/thermal_zone0/temp"
	}
	if d := c.Checks.Docker; d != nil && d.Socket == "" {
		d.Socket = "/var/run/docker.sock"
	}
}

func (c *Config) validate() error {
	var errs []error
	if c.Interval < 10*time.Second {
		errs = append(errs, errors.New("interval must be at least 10s"))
	}
	if c.Alerts.FailAfter < 1 {
		errs = append(errs, errors.New("alerts.fail_after must be at least 1"))
	}
	if c.Report.At != "" {
		if _, err := time.Parse("15:04", c.Report.At); err != nil {
			errs = append(errs, fmt.Errorf("report.at %q: want HH:MM", c.Report.At))
		}
	}
	for _, d := range c.Checks.Disk {
		if d.Path == "" || d.MaxPercent <= 0 || d.MaxPercent > 100 {
			errs = append(errs, fmt.Errorf("checks.disk %q: need path and max_percent in (0,100]", d.Path))
		}
	}
	for _, b := range c.Checks.Backups {
		if b.Name == "" || b.Path == "" || b.MaxAge <= 0 {
			errs = append(errs, fmt.Errorf("checks.backups %q: need name, path and max_age", b.Name))
		}
	}
	for _, b := range c.Checks.Backrest {
		if b.Name == "" || b.URL == "" || b.Plan == "" || b.MaxAge <= 0 {
			errs = append(errs, fmt.Errorf("checks.backrest %q: need name, url, plan and max_age", b.Name))
		}
	}
	for _, d := range c.Checks.DNS {
		if d.Server == "" || d.Name == "" {
			errs = append(errs, errors.New("checks.dns: need server and name"))
		}
	}
	return errors.Join(errs...)
}

// resolveSecrets takes the token and chat id from the process environment first,
// then from the env file. Telegram is optional: without both values nothing is sent.
func (c *Config) resolveSecrets() error {
	file := map[string]string{}
	if c.Telegram.EnvFile != "" {
		var err error
		if file, err = ReadEnvFile(c.Telegram.EnvFile); err != nil {
			return fmt.Errorf("telegram.env_file: %w", err)
		}
	}
	lookup := func(name string) string {
		if v, ok := os.LookupEnv(name); ok && v != "" {
			return v
		}
		return file[name]
	}
	c.Telegram.Token = lookup(c.Telegram.TokenVar)
	c.Telegram.ChatID = lookup(c.Telegram.ChatIDVar)
	return nil
}

// ReadEnvFile parses KEY=VALUE lines; blank lines and # comments are skipped,
// surrounding single or double quotes are removed.
func ReadEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	values := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		values[strings.TrimSpace(strings.TrimPrefix(key, "export "))] = value
	}
	return values, scanner.Err()
}
