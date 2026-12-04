package packages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeCLI is a package's cellar that says script's lines on stderr.
func fakeCLI(t *testing.T, script string) *Package {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "cellar")
	os.WriteFile(cli, []byte("#!/bin/sh\n[ \"$1 $2\" = 'runner update' ] || exit 9\n"+script), 0o755)
	return &Package{ID: "com.example.App", CLI: cli, Data: t.TempDir(), State: OK}
}

func TestUpdateRunner(t *testing.T) {
	p := fakeCLI(t, "echo 'soda: 11.0-40' >&2\necho '  10%' >&2\necho '  20%' >&2\necho 'checksum ok' >&2\n")
	var log []string
	var prog []float64
	err := p.UpdateRunner(context.Background(), func(l string) { log = append(log, l) }, func(f float64) { prog = append(prog, f) })
	if err != nil || strings.Join(log, "|") != "soda: 11.0-40|checksum ok" || len(prog) != 2 || prog[1] != 0.2 {
		t.Errorf("err %v, log %q, progress %v", err, log, prog)
	}

	// A failure: its last word is the error.
	p = fakeCLI(t, "echo 'download x' >&2\necho 'cellar: GET x: 404 Not Found' >&2\nexit 1\n")
	if err := p.UpdateRunner(context.Background(), func(string) {}, func(float64) {}); err == nil || err.Error() != "GET x: 404 Not Found" {
		t.Errorf("failure: %v", err)
	}

	// Canceled: the package's cellar is told to stop.
	p = fakeCLI(t, "trap 'exit 3' TERM\necho start >&2\nwhile :; do sleep 0.05; done\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- p.UpdateRunner(ctx, func(string) { cancel() }, func(float64) {}) }()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop it")
	}
}
