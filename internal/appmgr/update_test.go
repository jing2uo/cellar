package appmgr

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
)

func fakeRunner(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Join(store.RunnersDir(), name, "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "wine"), []byte("#!/bin/sh\necho wine-test\n"), 0o755)
}

func runners() string {
	return strings.Join(runner.List(), " ")
}

func TestUpdateRunners(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("FLATPAK_ID", "")
	// Unrecorded installs go by when they were unpacked: oldest first.
	for _, n := range []string{"soda-11.0-1", "soda-11.0-2", "soda-11.0-3", "soda-11.0-4"} {
		fakeRunner(t, n)
		os.Chtimes(filepath.Join(store.RunnersDir(), n), timeOf(n), timeOf(n))
	}
	fakeRunner(t, "kron4ek-wow64-11.20")
	for name, rn := range map[string]string{"follows": "soda", "pinned": "soda-11.0-1", "other": "kron4ek-wow64-11.20"} {
		if _, err := store.Create(name, rn, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(Followed(), " "); got != "soda" {
		t.Fatalf("Followed: %s", got)
	}
	if got := strings.Join(RunnerUsers("soda-11.0-4"), " "); got != "follows" {
		t.Errorf("users of the newest soda: %q", got)
	}

	findRelease = func(id string) (*runner.Release, error) {
		return &runner.Release{ID: "soda@11.0-5", Source: "soda", Version: "11.0-5"}, nil
	}
	installRelease = func(ctx context.Context, id string, o runner.InstallOptions) (string, error) {
		fakeRunner(t, "soda-11.0-5")
		return "soda-11.0-5", nil
	}
	defer func() { findRelease, installRelease = runner.Find, runner.InstallID }()

	var log bytes.Buffer
	got, err := UpdateRunners(context.Background(), &log, nil)
	if err != nil || strings.Join(got, " ") != "soda-11.0-5" {
		t.Fatalf("update: %v %v\n%s", got, err, log.String())
	}
	// Kept: the two newest, the one a prefix names; the unfollowed source
	// is not touched.
	if got := runners(); got != "kron4ek-wow64-11.20 soda-11.0-1 soda-11.0-4 soda-11.0-5" {
		t.Errorf("after update: %s\n%s", got, log.String())
	}
	if target, _, _ := runner.Target("soda"); target != "soda-11.0-5" {
		t.Errorf("soda now stands for %s", target)
	}
}

func timeOf(name string) (t0 time.Time) {
	n := name[len(name)-1] - '0'
	return time.Date(2026, 1, int(n), 0, 0, 0, 0, time.UTC)
}
