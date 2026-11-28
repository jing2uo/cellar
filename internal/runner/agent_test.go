package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// longDir is a directory whose agent.sock path is past sun_path's 108
// bytes, as ~/.var/app/<long app id>/data/cellar can be.
func longDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), ".var", "app", "org.example.AVeryLongApplicationIdentifierForTesting", strings.Repeat("x", 40), "data", "cellar")
	os.MkdirAll(d, 0o755)
	if n := len(filepath.Join(d, "agent.sock")); n <= 108 {
		t.Fatalf("path only %d bytes", n)
	}
	return d
}

func TestLongSocketPath(t *testing.T) {
	sock := filepath.Join(longDir(t), "agent.sock")
	l, rm, err := listenData(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket %v %v", fi, err)
	}
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Write([]byte("hi"))
			c.Close()
		}
	}()
	c, err := dialUnix(sock, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	c.Read(b)
	c.Close()
	if string(b) != "hi" {
		t.Errorf("read %q", b)
	}
	// A second agent does not take a live socket over.
	if _, _, err := listenData(sock); err == nil {
		t.Error("took over a live socket")
	}
	l.Close()
	// Its agent gone without cleaning up: the next one replaces it.
	l2, rm2, err := listenData(sock)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	// The first one's cleanup leaves the second's socket alone.
	rm()
	if _, err := os.Stat(sock); err != nil {
		t.Error("removed the next agent's socket")
	}
	l2.Close()
	rm2()
	if _, err := os.Stat(sock); err == nil {
		t.Error("socket left")
	}
}

// agentWine is the package side's wine: it prints its argv, directory and
// environment, so the test sees what the agent ran.
func agentWine(t *testing.T) *Runner {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"argv=$0 $*\"\necho \"pwd=$(pwd)\"\n/usr/bin/env\necho err >&2\nexit 3\n"
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "wine"), []byte(script), 0o755)
	return &Runner{Name: "system", Dir: dir, Wine: filepath.Join(dir, "bin", "wine"), Wineserver: filepath.Join(dir, "bin", "wineserver")}
}

// The package's cellar serves the data directory's socket while its
// server is up; a cellar outside runs wine through it.
func TestCrossAgent(t *testing.T) {
	data := longDir(t)
	insidePackage(t, data)
	pfx := filepath.Join(data, "pfx")
	ownerOf = func(string) owner { return localServer }
	t.Cleanup(func() { ownerOf = serverOwner })

	r := agentWine(t)
	// The prefix's [env] as the agent reads cellar.toml.
	done := r.Serve(pfx, func() map[string]string { return map[string]string{"DXVK_HUD": "1", "LANG": "en_US.UTF-8"} })
	sock := filepath.Join(data, "agent.sock")
	for i := 0; ; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if i > 50 {
			t.Fatal("agent socket never came up")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The outside's environment: its sandbox's paths, its Wine's, the
	// allowed few (WINEDEBUG, WINEDLLOVERRIDES, the locale), and others.
	outside := []string{"PATH=/cellar/sandbox/bin", "LD_LIBRARY_PATH=/cellar/lib", "XDG_DATA_HOME=/cellar/data",
		"WINE=/cellar/wine", "WINEPREFIX=/somewhere/else", "WINEDEBUG=+loaddll", "WINEDLLOVERRIDES=mshtml=", "WINEARCH=win32",
		"LANG=ja_JP.UTF-8", "LC_ALL=ja_JP.UTF-8", "DXVK_HUD=0", "BASH_ENV=/cellar/x", "CELLAR_UNRELATED_TEST=x"}
	var out, errb bytes.Buffer
	code := proxyCross(sock, outside, []string{"wine", "tasklist", "/nh"}, &out, &errb)
	if code != 3 || errb.String() != "err\n" {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	env := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			env[k] = v
		}
	}
	// The agent's own wine, whatever the outside resolved.
	if env["argv"] != r.Wine+" tasklist /nh" {
		t.Errorf("argv %q", env["argv"])
	}
	// The allowed ones over the prefix's [env] (LANG), the rest of it the
	// agent's (DXVK_HUD: the outside's 0 does not count).
	for k, want := range map[string]string{"WINEPREFIX": pfx, "WINEDEBUG": "+loaddll", "WINEDLLOVERRIDES": "mshtml=",
		"LANG": "ja_JP.UTF-8", "LC_ALL": "ja_JP.UTF-8", "DXVK_HUD": "1"} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	for _, k := range []string{"WINE", "WINEARCH", "BASH_ENV", "CELLAR_UNRELATED_TEST"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s came across", k)
		}
	}
	// The agent's own in their place.
	if env["PATH"] != os.Getenv("PATH") {
		t.Errorf("PATH = %q, the agent's is %q", env["PATH"], os.Getenv("PATH"))
	}
	for _, k := range []string{"LD_LIBRARY_PATH", "XDG_DATA_HOME"} {
		if env[k] != os.Getenv(k) {
			t.Errorf("%s = %q, not the agent's", k, env[k])
		}
	}
	// Run in the outside's directory, which is here too (the same host path).
	if wd, _ := os.Getwd(); env["pwd"] != wd {
		t.Errorf("pwd %q, want %q", env["pwd"], wd)
	}

	// The server not this agent's (any more): refused, a clear error.
	ownerOf = func(string) owner { return noServer }
	agentWait = 100 * time.Millisecond
	t.Cleanup(func() { agentWait = 3 * time.Second })
	out.Reset()
	errb.Reset()
	if code := proxyCross(sock, nil, []string{"wine", "tasklist"}, &out, &errb); code != proxyNoAgent || !strings.Contains(errb.String(), ErrPackageNoAgent.Error()) {
		t.Errorf("refused: %d %q", code, errb.String())
	}

	done(false)
	if _, err := os.Stat(sock); err == nil {
		t.Error("socket left after the agent stopped")
	}
}

func TestCrossCommand(t *testing.T) {
	r := agentWine(t)
	pfx := t.TempDir()
	here := t.TempDir()
	// A directory of the outside's that is not here: the prefix.
	cmd := r.crossCommand(pfx, proxyRequest{Argv: []string{"wine", "winecfg"}, Dir: "/no/such/dir", Cross: true,
		Env: []string{"WINEDEBUG=-all", "PATH=/outside/bin", "LD_PRELOAD=/outside/x.so", "WINESERVER=/outside/wineserver", "LANG=de_DE.UTF-8"}}, nil)
	if cmd.Dir != pfx || cmd.Path != r.Wine || cmd.Err != nil {
		t.Errorf("dir %s path %s err %v", cmd.Dir, cmd.Path, cmd.Err)
	}
	if !slices.Contains(cmd.Env, "WINEDEBUG=-all") || !slices.Contains(cmd.Env, "LANG=de_DE.UTF-8") || !slices.Contains(cmd.Env, "WINEPREFIX="+pfx) {
		t.Errorf("env lost the prefix's: %q", cmd.Env)
	}
	for _, kv := range cmd.Env {
		if strings.Contains(kv, "/outside/") {
			t.Errorf("env took %s", kv)
		}
	}
	// One that is here (the prefix's drive_c, the same path on both sides).
	if cmd := r.crossCommand(pfx, proxyRequest{Argv: []string{"wineserver", "-k"}, Dir: here, Cross: true}, nil); cmd.Dir != here || cmd.Path != r.Wineserver {
		t.Errorf("dir %s path %s", cmd.Dir, cmd.Path)
	}
	// Not a path from outside: only the tools.
	if cmd := r.crossCommand(pfx, proxyRequest{Argv: []string{"/bin/sh", "-c", "x"}, Cross: true}, nil); cmd.Err == nil {
		t.Error("ran a path from outside")
	}
}

func TestCrossEnv(t *testing.T) {
	got := crossEnv([]string{"PATH=/a", "LANG=C", "LC_CTYPE=C.UTF-8", "LANGUAGE=en", "WINEDEBUG=-all", "WINEARCH=win64",
		"WINEDLLOVERRIDES=mshtml=", "WINELOADER=/x", "WINEPREFIX=/p", "XDG_RUNTIME_DIR=/run", "DXVK_HUD=1", "CELLAR_HOME=/h"})
	want := []string{"LANG=C", "LC_CTYPE=C.UTF-8", "LANGUAGE=en", "WINEDEBUG=-all", "WINEDLLOVERRIDES=mshtml="}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// #8: a peer past the protocol's limits is cut off before what it asks
// for is allocated; the frames the agent sends fit them.
func TestAgentLimits(t *testing.T) {
	data := longDir(t)
	insidePackage(t, data)
	pfx := filepath.Join(data, "pfx")
	ownerOf = func(string) owner { return localServer }
	t.Cleanup(func() { ownerOf = serverOwner })
	dir := t.TempDir()
	// The command: a lot of output, then a wait for a signal.
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "wine"), []byte("#!/bin/sh\nhead -c 300000 /dev/zero\nexec sleep 5\n"), 0o755)
	r := &Runner{Wine: filepath.Join(dir, "bin", "wine")}
	done := r.Serve(pfx, nil)
	t.Cleanup(func() { done(false) })
	sock := filepath.Join(data, "agent.sock")
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	closed := func(c net.Conn) bool {
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			if _, _, err := readFrame(c, maxFrame); err != nil {
				return !errors.Is(err, os.ErrDeadlineExceeded)
			}
		}
	}

	// A request line with no end.
	c, err := dialUnix(sock, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go c.Write(bytes.Repeat([]byte("x"), maxRequest+4096))
	if !closed(c) {
		t.Error("an endless request line kept the connection")
	}
	c.Close()

	// A good request; the output comes in frames within the limit; then a
	// frame claiming 4 GiB, and one claiming to be a signal of 2 bytes.
	for _, bad := range [][]byte{{frameSignal, 0xff, 0xff, 0xff, 0xff}, {frameSignal, 0, 0, 0, 2, 1, 1}, {frameStdout, 0, 0, 0, 1, 'x'}} {
		c, err := dialUnix(sock, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := json.Marshal(proxyRequest{Argv: []string{"wine"}, Cross: true})
		c.Write(append(req, '\n'))
		total := 0
		for total < 300000 {
			kind, p, err := readFrame(c, maxFrame)
			if err != nil {
				t.Fatalf("output: %v after %d", err, total)
			}
			if kind == frameStdout {
				total += len(p)
			}
		}
		c.Write(bad)
		if !closed(c) {
			t.Errorf("frame %v kept the connection", bad)
		}
		c.Close()
	}
	// Ours too: the client takes no frame past the limit.
	srv, cli := net.Pipe()
	go func() { srv.Write([]byte{frameStdout, 0x7f, 0xff, 0xff, 0xff}); srv.Close() }()
	if _, _, err := readFrame(cli, maxFrame); !errors.Is(err, errProtocol) {
		t.Errorf("client read: %v", err)
	}
}
