package reconcile

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wrapper hands wine its arguments untouched, with WINEARCH set again
// (winetricks unsets it), quoted against the shell.
func TestWineWrapper(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "it's wine")
	os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s|%s|%s\\n' \"$WINEARCH\" \"$1\" \"$2\"\n"), 0o755)
	w, cleanup, err := wineWrapper(fake, "wow64")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(w, `C:\a b.exe`, "/q")
	cmd.Env = append(os.Environ(), "WINEARCH=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != `wow64|C:\a b.exe|/q` {
		t.Errorf("got %q", got)
	}
	cleanup()
	if _, err := os.Stat(w); !os.IsNotExist(err) {
		t.Errorf("wrapper left behind: %v", err)
	}
}

func TestWinetricksPath(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	for _, c := range []struct {
		runner, env map[string]string
		want        string
	}{
		{nil, nil, "/usr/bin"},
		{map[string]string{"PATH": "/wine/bin:/usr/bin"}, nil, "/wine/bin:/usr/bin"},
		{map[string]string{"PATH": "/wine/bin"}, map[string]string{"PATH": "/mine"}, "/mine"},
	} {
		if got := winetricksPath(c.runner, c.env); got != c.want {
			t.Errorf("winetricksPath(%v, %v) = %q, want %q", c.runner, c.env, got, c.want)
		}
	}
}
