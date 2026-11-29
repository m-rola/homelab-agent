package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setup creates versions.env and an empty compose dir (no images → no network access).
func setup(t *testing.T) (dir string, args []string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "versions.env"), []byte("A_VERSION=1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "compose"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, []string{
		"-versions", filepath.Join(dir, "versions.env"),
		"-compose", filepath.Join(dir, "compose"),
		"-auto", filepath.Join(dir, "versions.auto.env"),
		"-pins", filepath.Join(dir, "versions.local.env"),
	}
}

func TestUpdatesHelpExitsZero(t *testing.T) {
	if code := runUpdates([]string{"-h"}); code != 0 {
		t.Fatalf("-h exit code = %d, want 0", code)
	}
}

func TestUpdatesMissingOptionalFiles(t *testing.T) {
	dir, args := setup(t)
	if code := runUpdates(args); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	data, err := os.ReadFile(filepath.Join(dir, "versions.auto.env"))
	if err != nil || !strings.HasPrefix(string(data), "# Written by") {
		t.Fatalf("auto file not written: %q %v", data, err)
	}
}

func TestUpdatesUnreadablePinsStop(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any file")
	}
	dir, args := setup(t)
	pins := filepath.Join(dir, "versions.local.env")
	if err := os.WriteFile(pins, []byte("A_VERSION=0.9.0\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if code := runUpdates(args); code != 2 {
		t.Fatalf("unreadable pins: exit code = %d, want 2", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "versions.auto.env")); err == nil {
		t.Fatal("auto file written although the pins could not be read")
	}
}
