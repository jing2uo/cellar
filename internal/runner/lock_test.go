package runner

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// The test binary doubles as the processes the locks are about:
//
//   - CELLAR_TEST_HOLD=sh|ex: holds CELLAR_TEST_LOCK that way, says
//     "held" and keeps it until its stdin closes;
//   - CELLAR_TEST_LAUNCH=1: a cellar (inside or outside, as the
//     environment says) that starts a long wine program through Command,
//     says the program's pid, and waits to be killed;
//   - wine-proxy: cellar's proxy, which Command runs.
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
		if err := flock(f, op, false); err != nil {
			os.Exit(1)
		}
		os.Stdout.WriteString("held\n")
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	if os.Getenv("CELLAR_TEST_LAUNCH") == "1" {
		r := &Runner{Name: "fake", Wine: "/bin/sleep", Wineserver: "/bin/true"}
		cmd := r.Command(filepath.Join(store.Home(), "pfx"), nil, "60")
		if err := cmd.Start(); err != nil {
			os.Stdout.WriteString("error " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Stdout.WriteString(strconv.Itoa(cmd.Process.Pid) + "\n")
		select {}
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

// launcher starts a cellar that launches a long program (CELLAR_TEST_LAUNCH)
// and returns the cellar's process and the program's pid.
func launcher(t *testing.T) (*exec.Cmd, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "CELLAR_TEST_LAUNCH=1")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	l, _ := bufio.NewReader(out).ReadString('\n')
	pid, err := strconv.Atoi(strings.TrimSpace(l))
	if err != nil {
		cmd.Process.Kill()
		t.Fatalf("launcher: %q", l)
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL); cmd.Process.Kill(); cmd.Wait() })
	return cmd, pid
}

// outsidePackage sets up cellar outside a package (Cellar's), on a
// package whose data directory is returned; the prefix is <data>/pfx, set
// up (prefix says whether: false leaves it never set up).
func outsidePackage(t *testing.T, prefix ...bool) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "files")
	os.MkdirAll(filepath.Join(app, "share/cellar"), 0o755)
	os.WriteFile(filepath.Join(app, "share/cellar/cellar.toml"), nil, 0o644)
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "pfx"), 0o755)
	if len(prefix) == 0 || prefix[0] {
		os.WriteFile(filepath.Join(data, "pfx", "system.reg"), nil, 0o644)
	}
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
	t.Setenv("CELLAR_INSIDE_CONFIG", conf)
	t.Setenv("CELLAR_PACKAGE", "")
	t.Setenv("CELLAR_PACKAGE_ID", "")
	t.Setenv("CELLAR_HOME", data)
	os.MkdirAll(filepath.Join(data, "pfx"), 0o755)
	t.Cleanup(Finish)
}

// held tells whether someone holds path's flock: exclusive fails.
func held(t *testing.T, path string) bool {
	t.Helper()
	free, err := empty(path)
	if err != nil {
		t.Fatal(err)
	}
	return !free
}

// background runs fn on its own; its result comes on the channel once it
// returns. The result goes only through the channel, so a test that stops
// waiting never reads what fn may still be writing (go test -race).
func background[T any](fn func() T) <-chan T {
	ch := make(chan T, 1)
	go func() { ch <- fn() }()
	return ch
}

// await waits up to d for ch's value; ok is false if it did not come.
func await[T any](ch <-chan T, d time.Duration) (v T, ok bool) {
	select {
	case v = <-ch:
		return v, true
	case <-time.After(d):
		return v, false
	}
}

var fake = &Runner{Name: "fake", Wine: "/outside/bin/wine", Wineserver: "/outside/bin/wineserver"}

// The package runs (its group is in): from outside, wine commands go to
// the package's agent, through the proxy, holding nothing.
func TestOutsideWhilePackageRuns(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	release := hold(t, filepath.Join(data, "run.lock"), "sh")

	if !PackageRunning() || !ServerUp(pfx) {
		t.Fatal("package running not seen")
	}
	cmd := fake.Command(pfx, map[string]string{"LANG": "ja_JP.UTF-8"}, "tasklist", "/nh")
	self, _ := os.Executable()
	if cmd.Err != nil || cmd.Path != self || len(cmd.ExtraFiles) != 0 {
		t.Fatalf("not proxied: %s %v %v", cmd.Path, cmd.Err, cmd.ExtraFiles)
	}
	want := []string{ProxyCommand, "--agent", filepath.Join(data, "agent.sock"), "wine", "tasklist", "/nh"}
	if !slices.Equal(cmd.Args[1:], want) {
		t.Errorf("argv %q", cmd.Args)
	}
	if err := Claim(pfx, exec.Command("winetricks")); err != ErrPackageRunning {
		t.Errorf("claim: %v", err)
	}
	if held(t, filepath.Join(data, "outside.lock")) {
		t.Error("joined Cellar's group with the package in")
	}
	// No agent there: a clear error, not a second server.
	if _, err := fake.Tasks(pfx, nil); err != ErrPackageNoAgent {
		t.Errorf("tasks without an agent: %v", err)
	}

	// The package gone, the next command joins Cellar's group, runs here
	// and hands the program the lock.
	release()
	if PackageRunning() {
		t.Fatal("still running")
	}
	cmd = fake.Command(pfx, nil, "winecfg")
	if cmd.Path != fake.Wine || cmd.Err != nil || len(cmd.ExtraFiles) != 1 {
		t.Errorf("after: %s %q %v %v", cmd.Path, cmd.Args, cmd.Err, cmd.ExtraFiles)
	}
	if !held(t, filepath.Join(data, "outside.lock")) {
		t.Error("not in Cellar's group")
	}
	Finish()
	if held(t, filepath.Join(data, "outside.lock")) {
		t.Error("held past Finish with nothing started")
	}
}

// Cellar's group is in: the package's cellar waits for it, and tells the
// user once.
func TestInsideWaitsForOutside(t *testing.T) {
	data := t.TempDir()
	insidePackage(t, data)
	pfx := filepath.Join(data, "pfx")
	release := hold(t, filepath.Join(data, "outside.lock"), "sh")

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
	case <-time.After(800 * time.Millisecond):
	}
	if noticed.Load() != 1 {
		t.Errorf("noticed %d times", noticed.Load())
	}
	release()
	select {
	case cmd := <-got:
		if cmd.Path != fake.Wine || cmd.Err != nil || len(cmd.ExtraFiles) != 1 {
			t.Errorf("cmd %s %v", cmd.Path, cmd.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting")
	}
	// Shared: another of the package's instances is not kept out.
	if f, _ := os.Open(filepath.Join(data, "run.lock")); flock(f, syscall.LOCK_SH, true) != nil {
		t.Error("shared refused")
	} else {
		f.Close()
	}
	if !held(t, filepath.Join(data, "run.lock")) {
		t.Error("not held")
	}
}

// #2: the lock goes with what cellar started, not with cellar. A cellar
// killed while the program it launched (standing in for the wineserver)
// lives leaves the lock held, by the program; the program gone, it is
// free. Both sides.
func TestLockOutlivesCellar(t *testing.T) {
	for _, side := range []string{"outside", "inside"} {
		t.Run(side, func(t *testing.T) {
			data := outsidePackage(t)
			lock := filepath.Join(data, "outside.lock")
			if side == "inside" {
				insidePackage(t, data)
				lock = filepath.Join(data, "run.lock")
			}
			cellar, prog := launcher(t)
			if !held(t, lock) {
				t.Fatal("not held while it runs")
			}
			cellar.Process.Signal(syscall.SIGKILL)
			cellar.Wait()
			time.Sleep(100 * time.Millisecond)
			if !held(t, lock) {
				t.Fatal("let go with cellar killed and its program alive")
			}
			syscall.Kill(prog, syscall.SIGKILL)
			freed := false
			for i := 0; i < 50 && !freed; i++ {
				time.Sleep(50 * time.Millisecond)
				freed = !held(t, lock)
			}
			if !freed {
				t.Error("still held with the program gone")
			}
		})
	}
}

// #3: another cellar of Cellar's is in (its server up, or not): this one
// joins the group at once, and what it starts keeps the group in after
// the first one leaves, so the package cannot come in under it.
func TestOutsideJoinsOutside(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	releaseA := hold(t, filepath.Join(data, "outside.lock"), "sh")
	if PackageRunning() {
		t.Fatal("Cellar's group taken for the package")
	}
	cmd, ok := await(background(func() *exec.Cmd { return (&Runner{Wine: "/bin/sleep"}).Command(pfx, nil, "60") }), time.Second)
	if !ok {
		t.Fatal("waited for the other cellar")
	}
	if cmd.Err != nil || len(cmd.ExtraFiles) != 1 {
		t.Fatal(cmd.Err, cmd.ExtraFiles)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	// A leaves; so does this cellar. Its program is still in the group.
	releaseA()
	Finish()
	if !held(t, filepath.Join(data, "outside.lock")) {
		t.Fatal("the group emptied under a running program")
	}
	// The package cannot join until it ends.
	insidePackage(t, data)
	s := sessionFor(pfx)
	s.notice = func() {}
	joined := make(chan error, 1)
	go func() { _, err := routeOf(pfx); joined <- err }()
	select {
	case <-joined:
		t.Fatal("the package joined while Cellar's program runs")
	case <-time.After(500 * time.Millisecond):
	}
	cmd.Process.Kill()
	cmd.Wait()
	select {
	case err := <-joined:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the package never joined")
	}
}

// #3: applies take turns, whatever runs: here two from outside while the
// package runs.
func TestApplyMutex(t *testing.T) {
	data := outsidePackage(t)
	pfx := filepath.Join(data, "pfx")
	hold(t, filepath.Join(data, "run.lock"), "sh")
	// Another cellar's apply is on.
	release := hold(t, filepath.Join(data, "apply.lock"), "ex")
	// Asked without waiting, it says so (run --dialog then shows it).
	if r, err := TryMaintain(pfx); err != ErrApplying {
		t.Fatalf("try: %v", err)
	} else if r != nil {
		t.Fatal("try: a release for nothing taken")
	}
	maintain := func() func() {
		r, _ := Maintain(pfx)
		return r
	}
	second := background(maintain)
	if _, ok := await(second, 500*time.Millisecond); ok {
		t.Fatal("two applies at once")
	}
	release()
	releaseSecond, ok := await(second, 5*time.Second)
	if !ok || releaseSecond == nil {
		t.Fatal("the second apply never started")
	}
	// And within one process, two in turn.
	third := background(maintain)
	if _, ok := await(third, 300*time.Millisecond); ok {
		t.Fatal("two applies at once in one process")
	}
	releaseSecond()
	releaseThird, ok := await(third, 2*time.Second)
	if !ok || releaseThird == nil {
		t.Fatal("never got its turn")
	}
	releaseThird()
	if r, err := TryMaintain(pfx); err != nil {
		t.Fatalf("try, free: %v", err)
	} else {
		r()
	}
	// Other prefixes have no mutex.
	if r, err := Maintain(t.TempDir()); err != nil {
		t.Fatal(err)
	} else {
		r()
	}
}

// #1: from outside, no wine on a prefix the package never set up.
func TestOutsideNoPrefixYet(t *testing.T) {
	data := outsidePackage(t, false)
	pfx := filepath.Join(data, "pfx")
	if cmd := fake.Command(pfx, nil, "wineboot", "-i"); cmd.Err == nil {
		t.Error("wineboot from outside on no prefix")
	}
	if err := fake.Server(pfx, "-w"); err == nil {
		t.Error("wineserver from outside on no prefix")
	}
	if err := Hold(pfx); err != nil {
		t.Errorf("hold, to read a plan: %v", err)
	}
	if held(t, filepath.Join(data, "outside.lock")) {
		t.Error("joined")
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
	if cmd := fake.Command(other, nil, "winecfg"); cmd.Path != fake.Wine || len(cmd.ExtraFiles) != 0 {
		t.Errorf("proxied %q", cmd.Args)
	}
	t.Setenv("CELLAR_PACKAGE", "")
	t.Setenv("CELLAR_PACKAGE_ID", "")
	if sessionFor(filepath.Join(data, "pfx")) != nil {
		t.Error("session outside packaged mode")
	}
}
