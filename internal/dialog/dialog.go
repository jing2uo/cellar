// Package dialog shows an apply's progress in a small window, for a
// launch from the desktop menu, which has no terminal to print to: one line
// a stage (reconcile.Stages), each waiting, under way, done, failed or
// skipped, with what it is doing in small print.
//
// The window is drawn by a helper program, gtkdialog, that cellar carries
// embedded (embed_*.go) and runs from memory; see gtkdialog for why it is
// a program of its own. A build without it, or a system where it cannot
// open a window, gets an error from Open: the caller tells the user some
// other way (Notify).
package dialog

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jing2uo/cellar/internal/dialog/proto"
	"github.com/jing2uo/cellar/internal/reconcile"
)

// ShowAfter is how long the window waits to appear: an apply done by then
// is not worth a window flashing up.
var ShowAfter = time.Second

// ErrNoHelper: this build carries no window helper (built without make).
var ErrNoHelper = errors.New("this build has no progress window (gtkdialog not embedded)")

// Dialog is the window, as cellar drives it. Its methods may be called
// from any goroutine.
type Dialog struct {
	text text
	cmd  *exec.Cmd

	mu      sync.Mutex
	in      io.WriteCloser
	timer   *time.Timer // the delayed show, once started
	shown   bool
	quit    bool
	details map[reconcile.StageID]*rowText

	canceled chan struct{} // closed when the user cancels
	closed   chan struct{} // closed when the user closes it after an error
	exited   chan struct{} // closed when the helper is gone
}

// rowText is a row's small print: what it does, how far along.
type rowText struct {
	detail      string
	done, total int64
}

// Open starts the window, not yet shown, titled after app. It fails when
// the helper is missing or cannot open a window (no display, no GTK 3).
func Open(app string) (*Dialog, error) {
	bin, err := helper()
	if err != nil {
		return nil, err
	}
	path, cleanup, err := executable(bin)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	d := &Dialog{
		text:     words(zh(), app),
		details:  map[reconcile.StageID]*rowText{},
		canceled: make(chan struct{}),
		closed:   make(chan struct{}),
		exited:   make(chan struct{}),
	}
	d.cmd = exec.Command(path)
	d.cmd.Args[0] = "cellar-dialog"
	// No accessibility bus in a sandbox, usually: GTK would wait for it,
	// then complain.
	d.cmd.Env = append(os.Environ(), "NO_AT_BRIDGE=1")
	if d.in, err = d.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := d.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// GTK's own chatter is kept to explain a failed start, not passed on
	// into the app's output.
	var stderr tailBuffer
	d.cmd.Stderr = &stderr
	if err := d.cmd.Start(); err != nil {
		return nil, fmt.Errorf("progress window: %w", err)
	}
	ready := make(chan bool, 1)
	go d.read(out, ready)
	select {
	case ok := <-ready:
		if ok {
			d.send(proto.Msg{Op: proto.OpSetup, Title: d.text.title, Note: d.text.note,
				Text: d.text.cancel, Action: proto.Cancel})
			return d, nil
		}
	case <-time.After(15 * time.Second):
		d.cmd.Process.Kill()
	}
	<-d.exited
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = d.cmd.ProcessState.String()
	}
	return nil, fmt.Errorf("progress window: %s", msg)
}

// read follows the helper's answers until it exits.
func (d *Dialog) read(out io.Reader, ready chan<- bool) {
	sc := bufio.NewScanner(out)
	started, canceled, closed := false, false, false
	for sc.Scan() {
		switch sc.Text() {
		case proto.Ready:
			started = true
			ready <- true
		case proto.Cancel:
			if canceled {
				continue
			}
			canceled = true
			// Ending what runs takes a moment: the button says so, and
			// cannot be pressed again.
			d.send(proto.Msg{Op: proto.OpButton, Text: d.text.canceling})
			close(d.canceled)
		case proto.Close:
			if !closed {
				closed = true
				close(d.closed)
			}
		}
	}
	d.cmd.Wait()
	if !started {
		ready <- false
	}
	close(d.exited)
}

func (d *Dialog) send(m proto.Msg) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sendLocked(m)
}

// sendLocked writes m, unless the window is gone: then there is nobody to
// tell, and the apply goes on regardless.
func (d *Dialog) sendLocked(m proto.Msg) {
	if d.quit {
		return
	}
	b, _ := json.Marshal(m)
	d.in.Write(append(b, '\n'))
}

// showSoon starts the delayed show, once.
func (d *Dialog) showSoon() {
	if d.timer == nil && !d.quit {
		d.timer = time.AfterFunc(ShowAfter, func() { d.show() })
	}
}

func (d *Dialog) show() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shown = true
	d.sendLocked(proto.Msg{Op: proto.OpShow})
}

// Waiting shows one line: another cellar is applying to the prefix, this
// one waits its turn. Stages replaces it.
func (d *Dialog) Waiting() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sendLocked(proto.Msg{Op: proto.OpRows, Rows: []proto.Row{{ID: "lock", Name: d.text.waiting}}})
	d.sendLocked(proto.Msg{Op: proto.OpRow, ID: "lock", State: proto.Run})
	d.showSoon()
}

// Stages lists the apply's stages, all waiting.
func (d *Dialog) Stages(stages []reconcile.Stage) {
	rows := []proto.Row{}
	for _, s := range stages {
		rows = append(rows, proto.Row{ID: string(s.ID), Name: d.text.stage(s.ID)})
	}
	d.send(proto.Msg{Op: proto.OpRows, Rows: rows})
}

// Event shows an apply's event (reconcile.Plan.OnEvent).
func (d *Dialog) Event(e reconcile.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.showSoon()
	rt := d.details[e.Stage]
	if rt == nil {
		rt = &rowText{}
		d.details[e.Stage] = rt
	}
	m := proto.Msg{Op: proto.OpRow, ID: string(e.Stage)}
	switch e.Kind {
	case reconcile.EventStart:
		*rt = rowText{}
		m.State = proto.Run
	case reconcile.EventDetail:
		rt.detail = e.Detail
		m.State, m.Detail = proto.Run, rt.line()
	case reconcile.EventProgress:
		rt.done, rt.total = e.Done, e.Total
		m.State, m.Detail = proto.Run, rt.line()
	case reconcile.EventDone:
		m.State = proto.OK
	case reconcile.EventFail:
		m.State, m.Detail = proto.Fail, d.text.failed(e)
	case reconcile.EventSkip:
		m.State, m.Detail = proto.Skip, d.text.reason(e.Reason)
	default:
		return
	}
	d.sendLocked(m)
}

// line is the small print: the step, and how far the stage is. Steps
// read as the one in hand ("2/3" while the second runs; the event counts
// those done), bytes as a share.
func (rt *rowText) line() string {
	if rt.total <= 0 {
		return rt.detail
	}
	n := fmt.Sprintf("%d/%d", min(rt.done+1, rt.total), rt.total)
	if rt.total > 1000 { // bytes, not steps
		n = fmt.Sprintf("%d%%", rt.done*100/rt.total)
	}
	if rt.detail == "" {
		return n
	}
	return n + "  " + rt.detail
}

// Pid is the helper's process, which is cellar's child.
func (d *Dialog) Pid() int { return d.cmd.Process.Pid }

// Canceled is closed when the user cancels (the button, or closing the
// window while the apply runs).
func (d *Dialog) Canceled() <-chan struct{} { return d.canceled }

// Close closes the window at once: the apply is over and the app is to
// start, or nobody is left to see it.
//
// Once it returns, the helper is gone and every answer it gave has been
// read: a cancel the user made before then has closed Canceled, and none
// can come after. Calling it again does nothing more.
func (d *Dialog) Close() {
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.sendLocked(proto.Msg{Op: proto.OpQuit})
	d.quit = true
	d.in.Close()
	d.mu.Unlock()
	select {
	case <-d.exited:
	case <-time.After(5 * time.Second):
		d.cmd.Process.Kill()
		<-d.exited
	}
}

// Fail shows what stopped the apply (the failed stage has its event
// already) and waits for the user to close the window. rerun, if not "", is
// a command that applies again in a terminal, with all of its output.
func (d *Dialog) Fail(err error, rerun string) {
	text := err.Error()
	if rerun != "" {
		text += "\n\n" + d.text.rerun + "\n" + rerun
	}
	d.mu.Lock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.sendLocked(proto.Msg{Op: proto.OpFooter, Text: text, Note: d.text.failNote})
	d.sendLocked(proto.Msg{Op: proto.OpButton, Text: d.text.close, Action: proto.Close, Enabled: true})
	d.shown = true
	d.sendLocked(proto.Msg{Op: proto.OpShow})
	d.mu.Unlock()
	select {
	case <-d.closed:
	case <-d.exited:
	}
	d.Close()
}

// Notify is the fallback, when Open fails: a notification that the app is
// being set up, so a launch that takes minutes does not look like nothing
// happened. Without notify-send, a line on stderr only.
func Notify(app string) {
	t := words(zh(), app)
	fmt.Fprintln(os.Stderr, "cellar:", t.title+";", t.notice)
	if p, err := exec.LookPath("notify-send"); err == nil {
		exec.Command(p, "--icon", "dialog-information", t.title, t.notice).Run()
	}
}

// zh: the window speaks Chinese, by the rule of cellar's other messages
// (packaged.go's alertNoWine).
func zh() bool { return strings.HasPrefix(os.Getenv("LANG"), "zh") }

// helper is the embedded gtkdialog for this architecture, unpacked.
func helper() ([]byte, error) {
	gz, err := helperFS.ReadFile(helperFile)
	if helperFile == "" || err != nil || len(gz) == 0 {
		return nil, ErrNoHelper
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// executable puts bin where it can be run: an anonymous memory file, or, if
// the kernel refuses one, a file in the runtime directory, removed once
// started.
func executable(bin []byte) (path string, cleanup func(), err error) {
	if fd, err := unix.MemfdCreate("cellar-dialog", unix.MFD_CLOEXEC); err == nil {
		f := os.NewFile(uintptr(fd), "cellar-dialog")
		if _, err := f.Write(bin); err == nil {
			// The child execs /proc/self/fd/N: its copy of the descriptor,
			// closed by that exec.
			return fmt.Sprintf("/proc/self/fd/%d", fd), func() { f.Close() }, nil
		}
		f.Close()
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "cellar-dialog-*")
	if err != nil {
		return "", nil, err
	}
	name := f.Name()
	_, err = f.Write(bin)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o755)
	}
	if err != nil {
		os.Remove(name)
		return "", nil, err
	}
	return name, func() { os.Remove(name) }, nil
}

// tailBuffer keeps the last 4 KiB written to it.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
