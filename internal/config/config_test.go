package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadWithDefaultsAndEnvFile(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, ".env", "# comment\nTELEGRAM_BOT_TOKEN=\"123:abc\"\nexport TELEGRAM_CHAT_ID=42\nOTHER=1\n")
	cfg := writeFile(t, dir, "config.yaml", `
host: rpi
telegram:
  env_file: `+env+`
report:
  at: "09:00"
checks:
  disk:
    - path: /
      max_percent: 85
  temperature:
    max_celsius: 75
  docker:
    expect_running: [pihole]
  backups:
    - name: local
      path: /backups/current
      max_age: 26h
`)
	t.Setenv("TELEGRAM_BOT_TOKEN", "") // empty env falls back to the file
	c, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Interval != time.Minute || c.Alerts.FailAfter != 3 || c.StateFile == "" {
		t.Errorf("defaults not applied: %+v", c)
	}
	if c.Telegram.Token != "123:abc" || c.Telegram.ChatID != "42" {
		t.Errorf("secrets = %q %q", c.Telegram.Token, c.Telegram.ChatID)
	}
	if c.Checks.Temperature.Path != "/sys/class/thermal/thermal_zone0/temp" || c.Checks.Docker.Socket != "/var/run/docker.sock" {
		t.Errorf("check defaults not applied")
	}
	if c.Checks.Backups[0].MaxAge != 26*time.Hour {
		t.Errorf("max_age = %v", c.Checks.Backups[0].MaxAge)
	}
}

func TestEnvironmentWinsOverFile(t *testing.T) {
	dir := t.TempDir()
	env := writeFile(t, dir, ".env", "TELEGRAM_BOT_TOKEN=fromfile\n")
	cfg := writeFile(t, dir, "c.yaml", "telegram:\n  env_file: "+env+"\n")
	t.Setenv("TELEGRAM_BOT_TOKEN", "fromenv")
	c, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c.Telegram.Token != "fromenv" {
		t.Fatalf("token = %q", c.Telegram.Token)
	}
}

func TestValidation(t *testing.T) {
	dir := t.TempDir()
	cfg := writeFile(t, dir, "bad.yaml", `
interval: 1s
report:
  at: "9am"
checks:
  disk:
    - path: /
      max_percent: 150
  backups:
    - name: x
`)
	_, err := Load(cfg)
	if err == nil {
		t.Fatal("expected validation errors")
	}
	for _, want := range []string{"interval", "report.at", "checks.disk", "checks.backups"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}

func TestUnknownFieldIsAnErrorFreeTypo(t *testing.T) {
	// yaml.v3 ignores unknown keys by default; make sure a broken file at least parses errors
	dir := t.TempDir()
	cfg := writeFile(t, dir, "c.yaml", "interval: [not a duration]\n")
	if _, err := Load(cfg); err == nil {
		t.Fatal("expected parse error")
	}
}
