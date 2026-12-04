package main

import (
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/reconcile"
)

// A cancel and the apply's end ready at once: the cancel wins, whichever
// the watch's select took. With one P the watching goroutine has not run
// when settle closes applied, so both are ready every time, and select
// takes each side about half the time.
func TestCancelWatchBothReady(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	tookApplied := 0
	for i := 0; i < 200; i++ {
		canceled := make(chan struct{})
		close(canceled)
		var calls atomic.Int32
		w := watchCancel(canceled, func() { calls.Add(1) })
		if !w.settle(func() {}) {
			t.Fatalf("round %d: canceled, settled as not", i)
		}
		if calls.Load() == 0 {
			tookApplied++
		}
	}
	// Not once the side the old code got wrong: the test proves nothing.
	if tookApplied == 0 {
		t.Fatal("the watch never took the apply's end over the cancel")
	}
	t.Logf("the watch took the apply's end %d times of 200", tookApplied)
}

// A cancel while the window closes (after Apply, before the launch).
func TestCancelWatchAtClose(t *testing.T) {
	canceled := make(chan struct{})
	var calls atomic.Int32
	w := watchCancel(canceled, func() { calls.Add(1) })
	if !w.settle(func() { close(canceled) }) {
		t.Fatal("canceled at close, settled as not")
	}
	if calls.Load() != 0 {
		t.Error("onCancel ran after Apply: the caller ends what is left")
	}
}

// A cancel during Apply: ended at once, and Apply told.
func TestCancelWatchDuringApply(t *testing.T) {
	canceled := make(chan struct{})
	var calls atomic.Int32
	w := watchCancel(canceled, func() { calls.Add(1) })
	if w.Canceled() {
		t.Fatal("canceled before the user did")
	}
	close(canceled)
	for i := 0; i < 200 && !w.Canceled(); i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !w.Canceled() || calls.Load() != 1 {
		t.Fatalf("canceled %v, onCancel ran %d times", w.Canceled(), calls.Load())
	}
	if !w.settle(func() {}) || calls.Load() != 1 {
		t.Errorf("settled: onCancel ran %d times", calls.Load())
	}
}

func TestCancelWatchNone(t *testing.T) {
	var calls atomic.Int32
	w := watchCancel(make(chan struct{}), func() { calls.Add(1) })
	if w.settle(func() {}) || w.Canceled() || calls.Load() != 0 {
		t.Error("not canceled, settled as canceled")
	}
}

// fakeMaintain stands in for runner.Maintain: it waits for gate, then
// hands a release that counts itself.
func fakeMaintain(t *testing.T, gate <-chan struct{}, released *atomic.Int32) {
	t.Helper()
	old := maintainLock
	t.Cleanup(func() { maintainLock = old })
	maintainLock = func(string) (func(), error) {
		<-gate
		return func() { released.Add(1) }, nil
	}
}

// waitFor polls cond for up to two seconds.
func waitFor(cond func() bool) bool {
	for i := 0; i < 400; i++ {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// Canceled while another apply holds the mutex: waitLock returns at once,
// and when that apply ends, the mutex taken in the background is let go.
func TestWaitLockCanceled(t *testing.T) {
	gate := make(chan struct{})
	var released atomic.Int32
	fakeMaintain(t, gate, &released)
	canceled := make(chan struct{})
	time.AfterFunc(50*time.Millisecond, func() { close(canceled) })
	start := time.Now()
	r, err := waitLock("pfx", canceled)
	if !errors.Is(err, reconcile.ErrCanceled) || r != nil {
		t.Fatalf("waitLock: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("returned after %v", d)
	}
	close(gate) // the other apply ends
	if !waitFor(func() bool { return released.Load() == 1 }) {
		t.Fatalf("the mutex taken after the cancel was released %d times", released.Load())
	}
}

// The mutex comes: the caller has it, and releases it.
func TestWaitLockGot(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	var released atomic.Int32
	fakeMaintain(t, gate, &released)
	r, err := waitLock("pfx", make(chan struct{}))
	if err != nil || r == nil {
		t.Fatalf("waitLock: %v", err)
	}
	if released.Load() != 0 {
		t.Fatal("released before the caller was done")
	}
	r()
	if released.Load() != 1 {
		t.Error("not released")
	}
}

// The mutex and a cancel at once: canceled, and the mutex released, once.
func TestWaitLockBothReady(t *testing.T) {
	gate := make(chan struct{})
	close(gate)
	var released atomic.Int32
	fakeMaintain(t, gate, &released)
	const n = 100
	for i := 0; i < n; i++ {
		canceled := make(chan struct{})
		close(canceled)
		if r, err := waitLock("pfx", canceled); !errors.Is(err, reconcile.ErrCanceled) || r != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
	if !waitFor(func() bool { return released.Load() == n }) {
		t.Fatalf("released %d times of %d", released.Load(), n)
	}
	time.Sleep(50 * time.Millisecond)
	if released.Load() != n {
		t.Errorf("released %d times of %d", released.Load(), n)
	}
}
