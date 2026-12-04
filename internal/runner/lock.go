package runner

// A package's prefix must have one wineserver. Flatpak apps do not share
// /tmp, where the server's socket is, so a wine started by Cellar (running
// the package's cellar in its own sandbox, store.External) does not find a
// server the package started, and starts a second one on the same prefix;
// the two write the registry over each other. The data directory both see
// holds locks, flock(2), which work across the sandboxes.
//
// The two sides are two groups that exclude each other. Each has a lock its
// members hold shared: run.lock the package's processes, outside.lock
// Cellar's. Joining a group takes gate.lock first and, under it, checks the
// other group is empty (its lock can be taken exclusive); the other group
// can only grow through the gate, so once in, the other side stays out
// until every member is gone. Within a group anything goes: two launches of
// the package share its server, two commands of Cellar share Cellar's.
//
// A member is not just the cellar process. The lock's file is handed, not
// closed on exec, to every wine cellar starts (Command, Server, winetricks:
// inherit), and Wine keeps it through to the wineserver it spawns and the
// programs it runs. flock belongs to the open file, so the lock stays held
// while any of them lives, whatever becomes of cellar: killed, crashed,
// gone after starting a program. When the last of them exits, the kernel
// lets go. cellar itself only ever closes its copy, never unlocks: an
// unlock would release it for all of them.
//
// A cellar outside that finds the package's group in holds no lock: its
// wine commands go to the package's agent (agent.go), which runs them as a
// member of the package's group.
//
// apply.lock is something else: changing the prefix's state (Compute and
// Apply, Maintain) is one at a time, whichever side, whatever runs.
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

// ErrNoPrefixYet: from outside, wine is not what makes a package's prefix;
// the package does, with its own Wine, on its first launch.
var ErrNoPrefixYet = errors.New("the app has not set up its prefix yet: start it once from its launcher")

type session struct {
	pfx                                string
	own, other, gate, apply, agentPath string // lock files: this side's group, the other's, the gate, the apply mutex
	role                               role

	mu sync.Mutex
	f  *os.File // this side's group lock, held shared once in

	// notice tells the user the package waits for Cellar; a field for the tests.
	notice func()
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
	s := &session{pfx: pfx, gate: store.GateLock(), apply: store.ApplyLock(), agentPath: store.AgentSocket(),
		role: ro, notice: noticeWaiting}
	s.own, s.other = store.RunLock(), store.OutsideLock()
	if ro == outside {
		s.own, s.other = s.other, s.own
	}
	sessions[key] = s
	return s
}

// Finish closes this process's copies of the locks. What it started under
// them keeps them (see above). main calls it before exiting.
func Finish() {
	sessMu.Lock()
	ss := make([]*session, 0, len(sessions))
	for k, s := range sessions {
		ss = append(ss, s)
		delete(sessions, k)
	}
	sessMu.Unlock()
	for _, s := range ss {
		s.mu.Lock()
		if s.f != nil {
			s.f.Close() // not LOCK_UN: that would free it for the wine holding it too
			s.f = nil
		}
		s.mu.Unlock()
	}
}

func openLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

// flock takes how on f; nb: without waiting.
func flock(f *os.File, how int, nb bool) error {
	if nb {
		how |= syscall.LOCK_NB
	}
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// empty tells whether nobody holds path: it can be taken exclusive. Only
// asked under the gate, so the moment it is held tells nobody anything.
func empty(path string) (bool, error) {
	f, err := openLock(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := flock(f, syscall.LOCK_EX, true); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return false, err
	}
	return true, nil // closing lets go
}

// gated runs fn holding the gate.
func (s *session) gated(fn func() error) error {
	g, err := openLock(s.gate)
	if err != nil {
		return err
	}
	defer g.Close()
	if err := flock(g, syscall.LOCK_EX, false); err != nil {
		return err
	}
	return fn()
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
		return routeHere, s.joinInside()
	}
	if s.f != nil {
		return routeHere, nil
	}
	if !initialized(s.pfx) {
		return routeHere, ErrNoPrefixYet
	}
	joined := false
	err := s.gated(func() error {
		free, err := empty(s.other)
		if err != nil || !free {
			return err // the package runs: nothing to join
		}
		joined = true
		return s.join()
	})
	if err != nil {
		return routeHere, err
	}
	if !joined {
		return routePackage, nil
	}
	return routeHere, nil
}

// join takes this side's group lock shared; under the gate.
func (s *session) join() error {
	f, err := openLock(s.own)
	if err != nil {
		return err
	}
	// A package waiting on the gate's far side may hold it exclusive for
	// a moment (joinInside): wait it out.
	if err := flock(f, syscall.LOCK_SH, false); err != nil {
		f.Close()
		return err
	}
	s.f = f
	return nil
}

// joinInside joins the package's group, waiting while Cellar's is in, and
// telling the user so once.
func (s *session) joinInside() error {
	if s.f != nil {
		return nil
	}
	noticed := false
	for {
		joined := false
		err := s.gated(func() error {
			free, err := empty(s.other)
			if err != nil || !free {
				return err
			}
			joined = true
			return s.join()
		})
		if err != nil || joined {
			return err
		}
		if !noticed {
			noticed = true
			s.notice()
		}
		// Wait for Cellar's group to empty, then try the gate again: a
		// new member may have come in meanwhile.
		o, err := openLock(s.other)
		if err != nil {
			return err
		}
		err = flock(o, syscall.LOCK_EX, false)
		o.Close()
		if err != nil {
			return err
		}
	}
}

// initialized: the prefix has been set up (system.reg is there).
func initialized(pfx string) bool {
	_, err := os.Stat(filepath.Join(pfx, "system.reg"))
	return err == nil
}

// inherit hands the group lock this process holds for prefix to cmd, which
// keeps it (and so do the programs it starts: Wine does not close it) for
// as long as it runs. Nothing for other prefixes, nor before the lock is
// taken.
func inherit(cmd *exec.Cmd, prefix string) {
	s := sessionFor(prefix)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, s.f)
	}
}

// PackageRunning tells whether the package cellar runs for runs wine now:
// its group (run.lock) has members. Read only. False outside packaged
// mode.
func PackageRunning() bool {
	s := sessionFor(filepath.Join(store.Home(), "pfx"))
	if s == nil {
		return false
	}
	running := false
	err := s.gated(func() error {
		free, err := empty(store.RunLock())
		running = !free
		return err
	})
	if s.role == inside {
		// Ourselves among them, maybe: anyone but us is not knowable here.
		s.mu.Lock()
		if s.f != nil {
			running = true
		}
		s.mu.Unlock()
	}
	return err == nil && running
}

// Hold takes the run lock now, as the next wine command would: what is
// read of the prefix to decide what to run (a plan) is then not read while
// the other side changes it. From outside with the package running, it
// takes nothing; the commands go to the package. From outside with no
// prefix yet, nothing: only reading it is asked, and wine refuses later.
func Hold(prefix string) error {
	_, err := routeOf(prefix)
	if errors.Is(err, ErrNoPrefixYet) {
		return nil
	}
	return err
}

// Claim takes the prefix for a wine program cellar starts on its own (not
// through Command), such as winetricks, and hands cmd the lock. A package
// running has the prefix.
func Claim(prefix string, cmd *exec.Cmd) error {
	how, err := routeOf(prefix)
	if err == nil && how == routePackage {
		return ErrPackageRunning
	}
	if err == nil {
		inherit(cmd, prefix)
	}
	return err
}

// Maintain takes the prefix's apply mutex for a Compute and the Apply that
// follows it, waiting for another's to end: two applies, from Cellar or
// the package, never interleave their steps on the prefix and its state.
// For other prefixes it takes nothing.
func Maintain(prefix string) (release func(), err error) {
	return maintain(prefix, false)
}

// ErrApplying: TryMaintain found another apply under way on the prefix.
var ErrApplying = errors.New("another apply is under way on the prefix")

// TryMaintain is Maintain without the wait: ErrApplying if another apply
// holds the mutex, so the caller can say it waits before it does.
func TryMaintain(prefix string) (release func(), err error) {
	return maintain(prefix, true)
}

func maintain(prefix string, nb bool) (release func(), err error) {
	s := sessionFor(prefix)
	if s == nil {
		return func() {}, nil
	}
	f, err := openLock(s.apply)
	if err != nil {
		return nil, err
	}
	if err := flock(f, syscall.LOCK_EX, nb); err != nil {
		f.Close()
		if nb && errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrApplying
		}
		return nil, err
	}
	return func() { f.Close() }, nil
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
