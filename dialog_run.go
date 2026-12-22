package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/dialog"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
)

// applyWithDialog is applyBeforeRun for `run --dialog` (and `apply
// --dialog`, force from its --force): the same apply and
// the same lines on stderr, and a window showing its stages, for a launch
// from the menu, where nobody sees stderr. The window only opens when
// there is work for it (or another apply to wait for), and only shows if
// that work takes a while (dialog.ShowAfter).
//
// Where the window cannot open (no display, no GTK, a build without its
// helper), a notification says the app is being set up, and the apply goes
// on as without --dialog.
//
// As without --dialog, failed steps the apply went past (a winetricks
// verb, the installer skipped after it) do not stop the launch: the window
// showed them, and they are retried on the next one.
func applyWithDialog(p *store.Prefix, c *config.Config, app string, force bool) error {
	var d *dialog.Dialog
	defer func() {
		if d != nil {
			d.Close()
		}
	}()
	opened := false
	// open opens the window once; on failure, tells the user otherwise.
	open := func() {
		if opened {
			return
		}
		opened = true
		var err error
		if d, err = dialog.Open(app); err != nil {
			fmt.Fprintln(os.Stderr, "cellar:", err)
			d = nil
			dialog.Notify(app)
		}
	}

	release, err := runner.TryMaintain(p.Pfx)
	if errors.Is(err, runner.ErrApplying) {
		open()
		release, err = waitMaintain(p.Pfx, d)
	}
	if err != nil {
		return err
	}
	defer release()
	// A prefix following a runner of which nothing is here yet: its
	// download comes first, in the window too (the plan needs a Wine).
	downloaded := false
	if runner.NeedsDownload(c.Runner) {
		open()
		if err := downloadRunner(p, c, d); err != nil {
			return err
		}
		downloaded = true
	}
	pl, err := reconcile.Compute(p, c, force)
	if err != nil {
		return err
	}
	if len(pl.Changes) == 0 {
		// Nothing to apply after all, but the window may be up, from the
		// wait: it may have been canceled meanwhile.
		if d != nil && closeCanceled(d) {
			return fmt.Errorf("apply before run: %w", reconcile.ErrCanceled)
		}
		return nil
	}
	stages := pl.Stages()
	if len(stages) > 0 {
		open()
	}
	// Programs of the user's may run in the prefix (an apply that does not
	// need it idle): a cancel ends only what the apply started, then.
	busy := runner.ServerUp(p.Pfx)
	var w *cancelWatch
	if d != nil {
		if downloaded {
			// The download stays listed, done, above the apply's stages.
			d.Stages(append([]reconcile.Stage{{ID: reconcile.StageRunner}}, stages...))
			d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventDone})
		} else {
			d.Stages(stages)
		}
		pl.OnEvent = d.Event
		w = watchCancel(d.Canceled(), func() { endApply(p, c, busy, d.Pid()) })
		pl.Canceled = w.Canceled
	}
	err = pl.Apply(func(s string) { fmt.Fprintln(os.Stderr, "cellar: apply:", s) })
	var partial *reconcile.PartialError
	isPartial := errors.As(err, &partial)
	fatal := err != nil && !isPartial && !errors.Is(err, reconcile.ErrBusy) && !errors.Is(err, reconcile.ErrCanceled)
	// The window goes before the app starts, and with it the last chance to
	// cancel: whatever the user did up to then counts. A fatal error keeps
	// the window, to show it (the app does not start either way).
	closeWindow := func() {}
	if d != nil && !fatal {
		closeWindow = d.Close
	}
	if w != nil && w.settle(closeWindow) {
		// What Apply started after the first sweep, before it saw the
		// cancel: Apply is over now, nothing more starts.
		endApply(p, c, busy, d.Pid())
		fmt.Fprintln(os.Stderr, "cellar: apply canceled; the app is not started, the rest is done on its next launch")
		return fmt.Errorf("apply before run: %w", reconcile.ErrCanceled)
	}
	switch {
	case errors.Is(err, reconcile.ErrBusy):
		fmt.Fprintln(os.Stderr, "cellar: apply put off: other programs are running in the prefix")
		return nil
	case isPartial:
		fmt.Fprintln(os.Stderr, "cellar: apply before run:", err)
		fmt.Fprintln(os.Stderr, "cellar: starting the app anyway; the failed steps are retried on its next launch")
		return nil
	case err != nil:
		if d != nil {
			d.Fail(err, rerunCommand(p))
		}
		return fmt.Errorf("apply before run: %w", err)
	}
	return nil
}

// downloadRunner downloads the newest release of the runner c follows,
// showing it in d (when there is one) as a stage of its own, which a
// cancel stops: then the app does not start.
func downloadRunner(p *store.Prefix, c *config.Config, d *dialog.Dialog) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := runner.InstallOptions{Log: os.Stderr}
	if d != nil {
		d.Stages([]reconcile.Stage{{ID: reconcile.StageRunner}})
		d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventStart})
		d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventDetail, Detail: c.Runner})
		last := int64(-1)
		o.Progress = func(done, total int64) {
			// Per percent: the callback comes every few KB.
			if total > 0 && done*100/total != last {
				last = done * 100 / total
				d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventProgress, Done: done, Total: total})
			}
		}
		go func() {
			select {
			case <-d.Canceled():
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	err := runner.EnsureFollowed(ctx, c.Runner, o)
	switch {
	case err == nil:
		if d != nil {
			d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventDone})
		}
		return nil
	case d != nil && closeCanceled(d):
		fmt.Fprintln(os.Stderr, "cellar: runner download canceled; the app is not started")
		return fmt.Errorf("apply before run: %w", reconcile.ErrCanceled)
	}
	err = fmt.Errorf("runner %s: %w", c.Runner, err)
	if d != nil {
		d.Event(reconcile.Event{Stage: reconcile.StageRunner, Kind: reconcile.EventFail, Reason: err.Error()})
		d.Fail(err, rerunCommand(p))
	}
	return err
}

// cancelWatch follows the user's cancel through one apply. While Apply
// runs, a cancel ends what it runs at once (onCancel) and Canceled tells
// Apply to stop. Once Apply has returned, settle decides, and a cancel
// wins over an apply that finished at the same moment: the user asked for
// no app.
type cancelWatch struct {
	canceled <-chan struct{}
	seen     atomic.Bool
	applied  chan struct{} // closed once Apply has returned
	ended    chan struct{} // closed once the watching goroutine is done
}

func watchCancel(canceled <-chan struct{}, onCancel func()) *cancelWatch {
	w := &cancelWatch{canceled: canceled, applied: make(chan struct{}), ended: make(chan struct{})}
	go func() {
		defer close(w.ended)
		// Both may be ready at once; select picks either, and settle sees
		// to the cancel if this does not.
		select {
		case <-canceled:
			w.seen.Store(true)
			onCancel()
		case <-w.applied:
		}
	}()
	return w
}

// Canceled is Plan.Canceled: whether a cancel has been seen.
func (w *cancelWatch) Canceled() bool { return w.seen.Load() }

// settle stops the watch, once Apply has returned, and runs last, which
// closes the window: after it no cancel can come. It then tells whether the
// user canceled, at any time up to there.
func (w *cancelWatch) settle(last func()) bool {
	close(w.applied)
	<-w.ended
	last()
	select {
	case <-w.canceled:
		w.seen.Store(true)
	default:
	}
	return w.seen.Load()
}

// closeCanceled closes the window, the user's last chance to cancel, and
// tells whether they took it (Dialog.Close).
func closeCanceled(d *dialog.Dialog) bool {
	d.Close()
	select {
	case <-d.Canceled():
		return true
	default:
		return false
	}
}

// maintainLock is runner.Maintain; a var for the tests.
var maintainLock = runner.Maintain

// waitMaintain waits for the apply mutex, or for the user to cancel.
func waitMaintain(pfx string, d *dialog.Dialog) (func(), error) {
	if d == nil {
		return runner.Maintain(pfx)
	}
	d.Waiting()
	return waitLock(pfx, d.Canceled())
}

// waitLock waits for the apply mutex, or until canceled. A cancel leaves
// the wait going in the background; the mutex, should it come, is let go
// at once, so that nothing holds it for an apply that will not be.
func waitLock(pfx string, canceled <-chan struct{}) (func(), error) {
	type got struct {
		release func()
		err     error
	}
	ch := make(chan got) // unbuffered: a result nobody takes stays the goroutine's
	stop := make(chan struct{})
	go func() {
		r, err := maintainLock(pfx)
		select {
		case ch <- got{r, err}:
		case <-stop:
			if err == nil {
				r()
			}
		}
	}()
	errCanceled := fmt.Errorf("apply before run: %w", reconcile.ErrCanceled)
	select {
	case g := <-ch:
		// Canceled as the mutex came: the cancel wins.
		select {
		case <-canceled:
			if g.err == nil {
				g.release()
			}
			return nil, errCanceled
		default:
		}
		return g.release, g.err
	case <-canceled:
		close(stop)
		return nil, errCanceled
	}
}

// rerunCommand applies the prefix again from a terminal, with all of its
// output, for a failure the window can only show the end of.
func rerunCommand(p *store.Prefix) string {
	if store.InPackage() {
		return "flatpak run --command=cellar " + store.PackageID() + " apply"
	}
	return "cellar apply " + p.Name
}

// endApply ends what a canceled apply runs: cellar's own children
// (winetricks and its downloads, 7-Zip, wineboot, an installer's wine), and
// the prefix's Wine, unless the user's programs were running in it before
// the apply (busy), which an apply that runs Wine tools does not start
// with (reconcile.ErrBusy). keep is the window's helper, left to close.
//
// The children are exactly the apply's: the app is not started yet, and
// this cellar runs nothing else. The prefix's Wine is not: runner.Kill
// ends every process the prefix's wineserver serves, whoever started it.
// That is the apply's own as long as nothing else starts in the prefix
// while it runs, and busy is taken once, when the apply begins. The apply
// mutex does not promise that: it serializes applies, not launches, and
// for a prefix outside a package (`cellar run <prefix> --dialog`) it is
// not taken at all. A program started in the prefix during the apply by
// another `cellar run` (whose own plan was empty, or for a local prefix,
// any), by the GUI or by hand, joins the same wineserver and is ended by a
// cancel too. Inside a package another launch waits on the mutex until
// this apply is over, so there it takes a launch that got in just before
// the apply and had no wineserver up yet when busy was read.
func endApply(p *store.Prefix, c *config.Config, busy bool, keep int) {
	// Taken at once, before any of them exits and leaves its own children
	// to init, out of reach.
	tree := descendants(os.Getpid(), keep)
	signalAll(tree, syscall.SIGTERM)
	if !busy {
		if r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs); err == nil {
			if err := r.Kill(p.Pfx, c.Env); err != nil {
				fmt.Fprintln(os.Stderr, "cellar: end the prefix's programs:", err)
			}
		}
	}
	time.Sleep(200 * time.Millisecond)
	signalAll(append(tree, descendants(os.Getpid(), keep)...), syscall.SIGKILL)
}

func signalAll(pids []int, sig syscall.Signal) {
	for _, pid := range pids {
		syscall.Kill(pid, sig)
	}
}

// descendants lists the processes under pid, from /proc, but keep and those
// under it.
func descendants(pid, keep int) []int {
	ents, _ := os.ReadDir("/proc")
	children := map[int][]int{}
	for _, e := range ents {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold anything, ")" too.
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 2 {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		children[ppid] = append(children[ppid], n)
	}
	var out []int
	var walk func(int)
	walk = func(p int) {
		for _, ch := range children[p] {
			if ch == keep {
				continue
			}
			out = append(out, ch)
			walk(ch)
		}
	}
	walk(pid)
	return out
}

// appTitle names what is being prepared, for the window: the app run, the
// prefix's name, or the prefix.
func appTitle(p *store.Prefix, c *config.Config, app, exe string) string {
	if exe == "" {
		if a, err := c.App(app); err == nil && a.Name != "" {
			return a.Name
		}
	}
	if c.Name != "" {
		return c.Name
	}
	return p.Name
}
