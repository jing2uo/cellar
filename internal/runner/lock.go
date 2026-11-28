package runner

// A package's prefix must have one wineserver. Flatpak apps do not share
// /tmp, where the server's socket is, so a wine started by Cellar (running
// the package's cellar in its own sandbox, store.External) does not find a
// server the package started, and starts a second one on the same prefix;
// the two write the registry over each other. The data directory both see
// holds a lock, flock(2), which does work across the sandboxes:
//
//   - the package's cellar holds it shared while it runs wine and until its
//     server is gone; a cellar outside holding it waits;
//   - a cellar outside takes it exclusive without waiting. Taken, its wine
//     runs here, and it is held until the server here is gone too (the
//     server lingers past the last program). Not taken, the package runs:
//     the command is handed to the package's agent (agent.go), over a
//     socket in the data directory.
//
// Command, Server, Kill and ServerUp ask the session (route) for the
// package's prefix; other prefixes are not concerned.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

type role int

const (
	inside  role = iota + 1 // the package's own cellar
	outside                 // a cellar outside the package (Cellar's)
)

type route int

const (
	routeHere    route = iota // run it here (as for any prefix: agent.go's serverOwner)
	routePackage              // hand it to the package's agent
)

// ErrPackageRunning: what needs the prefix to itself cannot run while the
// package does.
var ErrPackageRunning = errors.New("the app is running; close it first")

// ErrPackageNoAgent is a wine command for a running package that no agent
// of the package took.
var ErrPackageNoAgent = errors.New("the app is running but takes no requests from outside: close it, or update it")

type session struct {
	pfx, lockPath, probePath, agentPath string
	role                                role

	mu   sync.Mutex
	f    *os.File // the run lock, once taken
	how  int      // syscall.LOCK_SH or LOCK_EX, as taken
	wait bool     // hold it until the server here is gone (Finish)

	// up tells whether the server here still serves the prefix (Finish
	// waits on it); a field for the tests.
	up func() bool
	// notice tells the user the package waits for Cellar; a field for the tests.
	notice func()
	// poll is how often waits look again.
	poll time.Duration
}

var (
	sessMu   sync.Mutex
	sessions = map[string]*session{}
)

// sessionFor is the session for prefix, nil unless it is the prefix of the
// package cellar runs for.
func sessionFor(prefix string) *session {
	if prefix == "" || !store.Packaged() {
		return nil
	}
	pfx := filepath.Join(store.Home(), "pfx")
	if filepath.Clean(prefix) != pfx {
		return nil
	}
	ro := inside
	if store.External() {
		ro = outside
	}
	key := fmt.Sprint(ro, pfx)
	sessMu.Lock()
	defer sessMu.Unlock()
	if s := sessions[key]; s != nil {
		return s
	}
	s := &session{pfx: pfx, lockPath: store.RunLock(), probePath: filepath.Join(store.Home(), "probe.lock"),
		agentPath: store.AgentSocket(), role: ro, notice: noticeWaiting, poll: 200 * time.Millisecond}
	if ro == inside {
		s.up = func() bool { return serverOwner(pfx) == localServer }
	} else {
		// Anything visible in this /tmp is this side's.
		s.up = func() bool { return serverUpHere(pfx) }
	}
	sessions[key] = s
	return s
}

// Finish releases the run lock, once the server started under it is gone.
// main calls it before exiting.
func Finish() {
	sessMu.Lock()
	ss := make([]*session, 0, len(sessions))
	for k, s := range sessions {
		ss = append(ss, s)
		delete(sessions, k)
	}
	sessMu.Unlock()
	for _, s := range ss {
		s.finish()
	}
}

func (s *session) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return
	}
	if s.wait {
		waitWhile(s.up, s.poll)
	}
	syscall.Flock(int(s.f.Fd()), syscall.LOCK_UN)
	s.f.Close()
	s.f, s.how = nil, 0
}

// waitWhile returns once cond is false.
func waitWhile(cond func() bool, every time.Duration) {
	for cond() {
		time.Sleep(every)
	}
}

func openLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

// routeOf is how a wine command for prefix runs.
func routeOf(prefix string) (route, error) {
	s := sessionFor(prefix)
	if s == nil {
		return routeHere, nil
	}
	return s.route()
}

func (s *session) route() (route, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.role == inside {
		return routeHere, s.takeShared()
	}
	if s.how == syscall.LOCK_EX {
		return routeHere, nil
	}
	noted := time.Now().Add(2 * time.Second)
	for {
		st, f, err := s.probe(true)
		if err != nil {
			return routeHere, err
		}
		switch st {
		case lockFree:
			// Nothing of the prefix runs anywhere: its server will be ours.
			s.f, s.how, s.wait = f, syscall.LOCK_EX, true
			return routeHere, nil
		case lockShared:
			return routePackage, nil
		}
		// Another cellar on this side has it. Its server, when up, is in
		// this /tmp and held for until it goes: join it. Not up yet (or no
		// more), wait for the lock.
		if serverUpHere(s.pfx) {
			return routeHere, nil
		}
		if !noted.IsZero() && time.Now().After(noted) {
			fmt.Fprintln(os.Stderr, "cellar: waiting for another cellar working on this prefix")
			noted = time.Time{}
		}
		time.Sleep(s.poll)
	}
}

// takeShared takes the run lock shared, waiting while a cellar outside
// holds it.
func (s *session) takeShared() error {
	if s.f != nil {
		return nil
	}
	f, err := openLock(s.lockPath)
	if err != nil {
		return err
	}
	// A server already up is another instance's or another command's, held
	// by its own lock; one coming up after is likely ours to wait for.
	wait := !s.up()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return err
		}
		// A probe holds it for a moment only; tell the user once the wait
		// is a real one.
		t := time.AfterFunc(time.Second, s.notice)
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
		t.Stop()
		if err != nil {
			f.Close()
			return err
		}
		wait = !s.up()
	}
	s.f, s.how, s.wait = f, syscall.LOCK_SH, wait
	return nil
}

type lockState int

const (
	lockFree   lockState = iota // nobody holds it
	lockShared                  // the package holds it: it runs
	lockOther                   // another cellar outside holds it
)

// probe tells who holds the run lock. It tries exclusive, then shared,
// which only a lock held exclusive refuses. A probe holds the lock for a
// moment, which another probe would take for the package running, so
// probes take turns on a lock of their own (the package takes no part).
// keep: if free, the lock is returned held exclusive.
func (s *session) probe(keep bool) (lockState, *os.File, error) {
	g, err := openLock(s.probePath)
	if err != nil {
		return 0, nil, err
	}
	defer g.Close()
	if err := syscall.Flock(int(g.Fd()), syscall.LOCK_EX); err != nil {
		return 0, nil, err
	}
	f, err := openLock(s.lockPath)
	if err != nil {
		return 0, nil, err
	}
	fd := int(f.Fd())
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		if keep {
			return lockFree, f, nil
		}
		f.Close()
		return lockFree, nil, nil
	}
	defer f.Close()
	if syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		return lockShared, nil, nil
	}
	return lockOther, nil, nil
}

// PackageRunning tells whether the package cellar runs for runs wine now:
// its cellar holds the run lock shared. Read only: it leaves the lock as
// it found it. False outside packaged mode.
func PackageRunning() bool {
	s := sessionFor(filepath.Join(store.Home(), "pfx"))
	if s == nil {
		return false
	}
	if s.role == inside {
		// Ourselves among them; ask as a cellar outside would.
		s = &session{lockPath: s.lockPath, probePath: s.probePath}
	} else {
		s.mu.Lock()
		held := s.how == syscall.LOCK_EX
		s.mu.Unlock()
		if held {
			return false
		}
	}
	st, _, err := s.probe(false)
	return err == nil && st == lockShared
}

// Hold takes the run lock now, as the next wine command would: what is
// read of the prefix to decide what to run (a plan) is then not read while
// the other side changes it. From outside with the package running, it
// takes nothing; the commands go to the package.
func Hold(prefix string) error {
	_, err := routeOf(prefix)
	return err
}

// Claim takes the prefix for a wine program cellar starts on its own (not
// through Command): winetricks. A package running has the prefix.
func Claim(prefix string) error {
	how, err := routeOf(prefix)
	if err == nil && how == routePackage {
		return ErrPackageRunning
	}
	return err
}

// noticeWaiting tells the user, started from the menu with no terminal,
// why the app does not open yet.
func noticeWaiting() {
	title, text := "Cellar is working on this app", "It opens once Cellar is done."
	if lang := os.Getenv("LANG"); len(lang) >= 2 && lang[:2] == "zh" {
		title, text = "Cellar 正在维护这个应用", "维护完成后应用会自动打开。"
	}
	fmt.Fprintln(os.Stderr, "cellar:", title+";", text)
	if p, err := exec.LookPath("notify-send"); err == nil {
		exec.Command(p, "--icon", "dialog-information", title, text).Run()
	}
}
