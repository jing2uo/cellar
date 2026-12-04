package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jing2uo/cellar/internal/dialog"
	"github.com/jing2uo/cellar/internal/reconcile"
)

// cmdDialogDemo runs the progress window through an apply of made-up
// events, touching no prefix: for screenshots, and to see the window on a
// system. Not in the usage.
//
//	--wait  first wait for another apply, a while
//	--fail  the installer fails: the window stays with the error
//	--slow  every step takes longer, for a screenshot
//
// Without --fail a dependency fails, which skips the installer and ends
// the demo as an apply going past it does: the window closes.
func cmdDialogDemo(args []string) error {
	fs := flag.NewFlagSet("__dialog-demo", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "wait for another apply first")
	fail := fs.Bool("fail", false, "end with a failure that stops the apply")
	slow := fs.Bool("slow", false, "slower steps")
	if _, _, err := parse(fs, args); err != nil {
		return err
	}
	step := 700 * time.Millisecond
	if *slow {
		step = 3 * time.Second
	}
	app := "Notepad++"
	d, err := dialog.Open(app)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cellar:", err)
		dialog.Notify(app)
	}
	canceled := make(chan struct{})
	if d != nil {
		defer d.Close()
		go func() {
			<-d.Canceled()
			close(canceled)
		}()
	}
	// pause waits a step, or for the user to cancel.
	pause := func(n int) error {
		select {
		case <-time.After(time.Duration(n) * step):
			return nil
		case <-canceled:
			return reconcile.ErrCanceled
		}
	}
	emit := func(stage reconcile.StageID, kind reconcile.EventKind, detail string) {
		e := reconcile.Event{Stage: stage, Kind: kind}
		switch kind {
		case reconcile.EventFail, reconcile.EventSkip:
			e.Reason = detail
		default:
			e.Detail = detail
		}
		fmt.Fprintf(os.Stderr, "demo: %s %s %s\n", stage, kind, detail)
		if d != nil {
			d.Event(e)
		}
	}
	progress := func(done, total int64) {
		fmt.Fprintf(os.Stderr, "demo: deps progress %d/%d\n", done, total)
		if d != nil {
			d.Event(reconcile.Event{Stage: reconcile.StageDeps, Kind: reconcile.EventProgress, Done: done, Total: total})
		}
	}

	if *wait && d != nil {
		d.Waiting()
		if err := pause(4); err != nil {
			return err
		}
	}
	stages := []reconcile.Stage{{ID: reconcile.StageWine}, {ID: reconcile.StageConfig}, {ID: reconcile.StageDeps}, {ID: reconcile.StageInstall}}
	if d != nil {
		d.Stages(stages)
	}
	W, C, D, I := reconcile.StageWine, reconcile.StageConfig, reconcile.StageDeps, reconcile.StageInstall
	S, X, Ok := reconcile.EventStart, reconcile.EventDetail, reconcile.EventDone
	script := []func() error{
		func() error { emit(W, S, ""); emit(W, X, "wineboot -i (wine-11.0)"); return pause(3) },
		func() error {
			emit(W, Ok, "")
			emit(C, S, "")
			emit(C, X, "registry: 31 set, 0 delete")
			return pause(1)
		},
		func() error { emit(C, X, "font NotoSansCJK-Regular.ttc"); return pause(1) },
		func() error { emit(C, X, "drive z: -> (removed)"); return pause(1) },
		func() error {
			emit(C, Ok, "")
			emit(D, S, "")
			progress(0, 3)
			emit(D, X, "winetricks vcrun2022")
			return pause(3)
		},
		func() error { progress(1, 3); emit(D, X, "winetricks corefonts"); return pause(2) },
		func() error { progress(2, 3); emit(D, X, "winetricks d3dx9"); return pause(2) },
	}
	for _, f := range script {
		if err := f(); err != nil {
			return fmt.Errorf("demo: %w", err)
		}
	}
	progress(3, 3)
	if !*fail {
		// corefonts failed: the installer waits for the next launch, and
		// the app starts (here: the demo ends).
		e := reconcile.Event{Stage: D, Kind: reconcile.EventFail, Reason: "failed: corefonts", Failed: []string{"corefonts"}}
		fmt.Fprintln(os.Stderr, "demo: deps fail corefonts")
		if d != nil {
			d.Event(e)
		}
		emit(I, reconcile.EventSkip, reconcile.ReasonDepsFailed)
		return pause(2)
	}
	emit(D, Ok, "")
	emit(I, S, "")
	emit(I, X, "run installer npp.8.8.Installer.x64.exe /S")
	if err := pause(3); err != nil {
		return fmt.Errorf("demo: %w", err)
	}
	ferr := errors.New("install: installer exited 2 (log: ~/.var/app/org.example.App/data/cellar/runs/20261203-101500.log)")
	emit(I, reconcile.EventFail, ferr.Error())
	if d != nil {
		d.Fail(ferr, "flatpak run --command=cellar org.example.App apply")
	}
	return ferr
}
