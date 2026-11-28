package runner

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// The test binary doubles as the processes the lock is about: run with
// CELLAR_TEST_HOLD=sh|ex it holds the run lock (CELLAR_TEST_LOCK) that way,
// says "held" and keeps it until its stdin closes; run as `wine-proxy` it
// is cellar's proxy, which Command runs.
func TestMain(m *testing.M) {
	if how := os.Getenv("CELLAR_TEST_HOLD"); how != "" {
		f, err := openLock(os.Getenv("CELLAR_TEST_LOCK"))
		if err != nil {
			os.Exit(1)
		}
		op := syscall.LOCK_SH
		if how == "ex" {
			op = syscall.LOCK_EX
		}
		if err := syscall.Flock(int(f.Fd()), op); err != nil {
			os.Exit(1)
		}
		os.Stdout.WriteString("held\n")
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == ProxyCommand {
		os.Exit(Proxy(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// hold starts a process holding lock (sh or ex) and returns its release.
func hold(t *testing.T, lock, how string) (release func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "CELLAR_TEST_HOLD="+how, "CELLAR_TEST_LOCK="+lock)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if l, _ := bufio.NewReader(out).ReadString('\n'); l != "held\n" {
		t.Fatalf("holder: %q", l)
	}
	var done atomic.Bool
	release = func() {
		if done.Swap(true) {
			return
		}
		in.Close()
		cmd.Wait()
	}
	t.Cleanup(release)
	return release
}

// outsidePackage sets up cellar outside a package (Cellar's), on a
// package whose data directory is returned; the prefix is <data>/pfx.
func outsidePackage(t *testing.T) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "files")
	os.MkdirAll(filepath.Join(app, "share/cellar"), 0o755)
	os.WriteFile(filepath.Join(app, "share/cellar/cellar.toml"), nil, 0o644)
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "pfx"), 0o755)
	t.Setenv("CELLAR_PACKAGE", app)
	t.Setenv("CELLAR_PACKAGE_ID", "com.example.App")
	t.Setenv("CELLAR_HOME", data)
	t.Cleanup(Finish)
	return data
}

// insidePackage sets up cellar as a package's own.
func insidePackage(t *testing.T, data string) {
	t.Helper()
	conf := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(conf, nil, 0o644)
	old := store.PackagedConfig
	store.PackagedConfig = conf
	t.Cleanup(func() { store.PackagedConfig = old })
	t.Setenv("CELLAR_PACKAGE", "")
	t.Setenv("CELLAR_PACKAGE_ID", "")
	t.Setenv("CELLAR_HOME", data)
	os.MkdirAll(filepath.Join(data, "pfx"), 0o755)
	t.Cleanup(Finish)
}

// locked tells whether someone holds path's flock: exclusive fails.
func locked(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

var fake = &Runner{Name: "fake", Wine: "/outside/bin/wine", Wineserver: "/outside/bin/wineserver"}

// The package runs (holds the lock shared): from outside, exclusive is
// refused and wine commands go to the package's agent, through the proxy.
func TestOutsideWhilePackageRuns(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	release := hold(t, filepath.Join(data, "run.lock"), "sh")

	if !PackageRunning() || !ServerUp(pfx) {
		t.Fatal("package running not seen")
	}
	cmd := fake.Command(pfx, map[string]string{"LANG": "ja_JP.UTF-8"}, "tasklist", "/nh")
	self, _ := os.Executable()
	if cmd.Err != nil || cmd.Path != self {
		t.Fatalf("not proxied: %s %v", cmd.Path, cmd.Err)
	}
	want := []string{ProxyCommand, "--agent", filepath.Join(data, "agent.sock"), "--keep"}
	if !slices.Equal(cmd.Args[1:5], want) || !slices.Equal(cmd.Args[6:], []string{"wine", "tasklist", "/nh"}) {
		t.Errorf("argv %q", cmd.Args)
	}
	if keep := strings.Split(cmd.Args[5], ","); !slices.Contains(keep, "LANG") || !slices.Contains(keep, "WINEDEBUG") {
		t.Errorf("keep %q", keep)
	}
	if err := Claim(pfx); err != ErrPackageRunning {
		t.Errorf("claim: %v", err)
	}
	// No agent there: a clear error, not a second server.
	agentWait = 300 * time.Millisecond
	t.Cleanup(func() { agentWait = 3 * time.Second })
	if _, err := fake.Tasks(pfx, nil); err != ErrPackageNoAgent {
		t.Errorf("tasks without an agent: %v", err)
	}

	// The package gone, the next command takes the lock and runs here.
	release()
	if PackageRunning() {
		t.Fatal("still running")
	}
	cmd = fake.Command(pfx, nil, "winecfg")
	if cmd.Path != fake.Wine || cmd.Err != nil {
		t.Errorf("after: %s %q %v", cmd.Path, cmd.Args, cmd.Err)
	}
	if !locked(t, filepath.Join(data, "run.lock")) {
		t.Error("lock not held")
	}
	Finish()
	if locked(t, filepath.Join(data, "run.lock")) {
		t.Error("lock kept past Finish")
	}
}

// Cellar holds the lock exclusive: the package's cellar waits for it, and
// tells the user once.
func TestInsideWaitsForOutside(t *testing.T) {
	data := t.TempDir()
	insidePackage(t, data)
	pfx := filepath.Join(data, "pfx")
	release := hold(t, filepath.Join(data, "run.lock"), "ex")

	s := sessionFor(pfx)
	if s == nil || s.role != inside {
		t.Fatal("no inside session")
	}
	var noticed atomic.Int32
	s.notice = func() { noticed.Add(1) }
	got := make(chan *exec.Cmd)
	go func() { got <- fake.Command(pfx, nil, "foobar2000.exe") }()
	select {
	case <-got:
		t.Fatal("ran while Cellar holds the lock")
	case <-time.After(1500 * time.Millisecond):
	}
	if noticed.Load() != 1 {
		t.Errorf("noticed %d times", noticed.Load())
	}
	release()
	select {
	case cmd := <-got:
		if cmd.Path != fake.Wine || cmd.Err != nil {
			t.Errorf("cmd %s %v", cmd.Path, cmd.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting")
	}
	// Shared: another of the package's instances is not kept out, Cellar is.
	if f, _ := os.Open(filepath.Join(data, "run.lock")); syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		t.Error("shared refused")
	} else {
		f.Close()
	}
	if !locked(t, filepath.Join(data, "run.lock")) {
		t.Error("not held")
	}
}

// Exclusive from outside is held past the last command, while the server
// started under it is up.
func TestOutsideHoldsUntilServerGone(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	if how, err := routeOf(pfx); how != routeHere || err != nil {
		t.Fatal(how, err)
	}
	s := sessionFor(pfx)
	var up atomic.Bool
	up.Store(true)
	s.up, s.poll = up.Load, 10*time.Millisecond
	done := make(chan struct{})
	go func() { Finish(); close(done) }()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("released with the server up")
	default:
	}
	if !locked(t, filepath.Join(data, "run.lock")) {
		t.Fatal("not held while the server is up")
	}
	up.Store(false)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("not released")
	}
	if locked(t, filepath.Join(data, "run.lock")) {
		t.Error("held after the server went")
	}
}

// Another cellar outside holds it (a second command of Cellar's): this one
// is not the package's to hand over to; it waits for the lock.
func TestOutsideWaitsForOutside(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	release := hold(t, filepath.Join(data, "run.lock"), "ex")
	if PackageRunning() || ServerUp(pfx) {
		t.Fatal("another cellar outside taken for the package")
	}
	s := sessionFor(pfx)
	s.poll = 20 * time.Millisecond
	got := make(chan route)
	go func() { r, _ := routeOf(pfx); got <- r }()
	select {
	case <-got:
		t.Fatal("did not wait")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if r := <-got; r != routeHere {
		t.Errorf("route %v", r)
	}
}

// Prefixes other than the package's are not concerned, packaged or not.
func TestOtherPrefixNoSession(t *testing.T) {
	data := outsidePackage(t)
	hold(t, filepath.Join(data, "run.lock"), "sh")
	other := t.TempDir()
	if sessionFor(other) != nil {
		t.Fatal("session for another prefix")
	}
	if cmd := fake.Command(other, nil, "winecfg"); cmd.Path != fake.Wine {
		t.Errorf("proxied %q", cmd.Args)
	}
	t.Setenv("CELLAR_PACKAGE", "")
	t.Setenv("CELLAR_PACKAGE_ID", "")
	if sessionFor(filepath.Join(data, "pfx")) != nil {
		t.Error("session outside packaged mode")
	}
}
