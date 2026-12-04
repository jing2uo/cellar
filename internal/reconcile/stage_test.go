package reconcile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/store"
)

func TestStagesSelection(t *testing.T) {
	ids := func(pl *Plan) []StageID {
		var out []StageID
		for _, s := range pl.Stages() {
			out = append(out, s.ID)
		}
		return out
	}
	if s := (&Plan{Changes: []Change{}}).Stages(); s == nil || len(s) != 0 {
		t.Errorf("empty plan: %v", s)
	}
	run := &Change{Op: "install", Name: "run", Value: "setup.exe"}
	if got := ids(&Plan{Changes: []Change{*run}, install: run}); !slices.Equal(got, []StageID{StageInstall}) {
		t.Errorf("install only: %v", got)
	}
	deferred := &Change{Op: "install", Name: "run", Value: "setup.exe", Deferred: true, Note: noteNextLaunch}
	if got := ids(&Plan{Changes: []Change{*deferred}, install: deferred}); len(got) != 0 {
		t.Errorf("deferred install: %v", got)
	}
	// From outside, with no prefix yet, everything waits for the package.
	outside := &Plan{Changes: []Change{{Op: "init", Deferred: true, Note: noteInit}, {Op: "set", Key: "k", Name: "n", Deferred: true}}}
	if got := ids(outside); len(got) != 0 {
		t.Errorf("deferred init: %v", got)
	}
	// Fonts only.
	if got := ids(&Plan{Changes: []Change{{Op: "link", Name: "a.ttf"}}}); !slices.Equal(got, []StageID{StageConfig}) {
		t.Errorf("fonts: %v", got)
	}

	f := newFake(t, "vcrun2022")
	pl := f.compute(t)
	if got := ids(pl); !slices.Equal(got, stageOrder) {
		t.Errorf("first apply: %v (changes %v)", got, pl.Changes)
	}
}

// fake is a prefix with a fake Wine: wineboot makes the files a prefix
// has, reg import is logged, winetricks records verbs (those named bad*
// fail), and the installer is a function.
type fake struct {
	p    *store.Prefix
	c    *config.Config
	runs []string // installer runs
}

func newFake(t *testing.T, deps ...string) *fake {
	t.Helper()
	home(t, "")
	fakeFcList(t, map[string]string{})
	t.Setenv("DISPLAY", "")
	t.Setenv("FAKE_WINEBOOT_FAIL", "")
	rdir := t.TempDir()
	os.MkdirAll(filepath.Join(rdir, "bin"), 0o755)
	os.WriteFile(filepath.Join(rdir, "bin", "wine"), []byte(`#!/bin/sh
case "$1" in
--version) echo wine-9.0 ;;
wineboot)
	case "$2" in -i|-u)
		[ -n "$FAKE_WINEBOOT_FAIL" ] && { echo "wineboot: boom"; exit 1; }
		mkdir -p "$WINEPREFIX/drive_c/windows/Fonts" "$WINEPREFIX/dosdevices"
		ln -sfn ../drive_c "$WINEPREFIX/dosdevices/c:"
		[ -e "$WINEPREFIX/dosdevices/z:" ] || ln -s / "$WINEPREFIX/dosdevices/z:"
		touch "$WINEPREFIX/system.reg" "$WINEPREFIX/user.reg" ;;
	esac ;;
reg) echo "$*" >> "$WINEPREFIX/reg.log" ;;
esac
`), 0o755)
	os.WriteFile(filepath.Join(rdir, "bin", "wineserver"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	tools := t.TempDir()
	os.WriteFile(filepath.Join(tools, "winetricks"), []byte(`#!/bin/sh
case "$2" in bad*) echo "$2: download failed"; exit 1 ;; esac
echo "$2" >> "$WINEPREFIX/winetricks.log"
`), 0o755)
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))

	dir := t.TempDir()
	p := &store.Prefix{Name: "t", Dir: dir, Config: filepath.Join(dir, "cellar.toml"), Pfx: filepath.Join(dir, "pfx")}
	os.WriteFile(filepath.Join(dir, "setup.exe"), []byte("MZ"), 0o644)
	var q []string
	for _, d := range deps {
		q = append(q, fmt.Sprintf("%q", d))
	}
	toml := fmt.Sprintf(`runner = %q
font_sets = []
dependencies = [%s]

[drives]
d = %q

[install]
source = "setup.exe"
method = "run"
args = ["/S"]
`, rdir, strings.Join(q, ", "), t.TempDir())
	os.WriteFile(p.Config, []byte(toml), 0o644)
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	return &fake{p: p, c: c}
}

func (f *fake) compute(t *testing.T) *Plan {
	t.Helper()
	pl, err := Compute(f.p, f.c, false)
	if err != nil {
		t.Fatal(err)
	}
	pl.RunProgram = func(exe string, args []string) error {
		f.runs = append(f.runs, filepath.Base(exe)+" "+strings.Join(args, " "))
		return nil
	}
	return pl
}

// record follows an apply's events as "stage kind[ text]" lines; at each
// stage's end it notes whether state.json has been written by then.
func (f *fake) record(pl *Plan) *[]string {
	var evs []string
	pl.OnEvent = func(e Event) {
		s := string(e.Stage) + " " + string(e.Kind)
		switch e.Kind {
		case EventDetail:
			s += " " + e.Detail
		case EventProgress:
			s += fmt.Sprintf(" %d/%d", e.Done, e.Total)
		case EventFail, EventSkip:
			s += " " + strings.SplitN(e.Reason, "\n", 2)[0]
		}
		if e.Kind == EventDone || e.Kind == EventFail || e.Kind == EventSkip {
			if _, err := os.Stat(filepath.Join(f.p.Dir, "state.json")); err == nil {
				s += " [state]"
			}
		}
		evs = append(evs, s)
	}
	return &evs
}

func quiet(string) {}

func TestApplyEvents(t *testing.T) {
	f := newFake(t, "vcrun2022", "corefonts")
	pl := f.compute(t)
	evs := f.record(pl)
	if err := pl.Apply(quiet); err != nil {
		t.Fatal(err)
	}
	// Details are what Apply logs; the registry line's counts depend on
	// the defaults, so only its start is compared.
	var got []string
	for _, e := range *evs {
		if strings.HasPrefix(e, "config detail registry:") {
			e = "config detail registry:"
		}
		if strings.HasPrefix(e, "config detail drive d:") {
			e = "config detail drive d:"
		}
		got = append(got, e)
	}
	want := []string{
		"wine start",
		"wine detail wineboot -i (wine-9.0)",
		"wine done",
		"config start",
		"config detail registry:",
		"config detail drive d:",
		"config detail drive z: -> (removed)",
		"config done",
		"deps start",
		"deps progress 0/2",
		"deps detail winetricks vcrun2022",
		"deps progress 1/2",
		"deps detail winetricks corefonts",
		"deps progress 2/2",
		"deps done",
		"install start",
		"install detail run installer setup.exe /S",
		// The last stage ends once the state is recorded.
		"install done [state]",
	}
	// Drives come out of a map: either order.
	if len(got) == len(want) && got[5] != want[5] {
		got[5], got[6] = got[6], got[5]
	}
	if !slices.Equal(got, want) {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(f.runs, []string{"setup.exe /S"}) {
		t.Errorf("installer runs %v", f.runs)
	}
	if _, err := os.Stat(filepath.Join(f.p.Pfx, initMark)); !os.IsNotExist(err) {
		t.Errorf("init mark left: %v", err)
	}
	if pl := f.compute(t); len(pl.Changes) != 0 || len(pl.Stages()) != 0 {
		t.Errorf("applied, still: %v", pl.Changes)
	}
}

// A verb failing does not stop the apply: deps fails, the installer is
// skipped for the next launch, and the skip comes once the (partial) state
// is recorded.
func TestApplyDepsFail(t *testing.T) {
	f := newFake(t, "badverb", "corefonts")
	pl := f.compute(t)
	evs := f.record(pl)
	err := pl.Apply(quiet)
	if err == nil || !strings.HasPrefix(err.Error(), "failed: badverb (the rest was applied)") {
		t.Fatalf("apply: %v", err)
	}
	want := []string{
		"deps detail winetricks corefonts",
		"deps progress 2/2",
		"deps fail failed: badverb",
		"install skip " + ReasonDepsFailed + " [state]",
	}
	if len(*evs) < len(want) || !slices.Equal((*evs)[len(*evs)-len(want):], want) {
		t.Errorf("events end:\n%s", strings.Join(*evs, "\n"))
	}
	if len(f.runs) != 0 {
		t.Errorf("installer ran: %v", f.runs)
	}
	for _, e := range *evs {
		if strings.HasPrefix(e, "install start") {
			t.Errorf("install started: %s", e)
		}
	}
	// The failed verb and the installer stay in the next plan.
	next := f.compute(t)
	if !slices.Equal(next.deps, []string{"badverb"}) || next.install == nil {
		t.Errorf("next plan %v", next.Changes)
	}
}

// A failure that stops the apply fails the stage under way, and nothing
// after it is told; the half-made prefix is made again next time.
func TestApplyFatal(t *testing.T) {
	f := newFake(t, "corefonts")
	t.Setenv("FAKE_WINEBOOT_FAIL", "1")
	// wineboot fails after writing system.reg, as one cut short may.
	os.MkdirAll(f.p.Pfx, 0o755)
	pl := f.compute(t)
	evs := f.record(pl)
	os.WriteFile(filepath.Join(f.p.Pfx, "system.reg"), nil, 0o644)
	if err := pl.Apply(quiet); err == nil {
		t.Fatal("no error")
	}
	want := []string{"wine start", "wine detail wineboot -i (wine-9.0)", "wine fail wineboot -i: exit status 1"}
	if !slices.Equal(*evs, want) {
		t.Errorf("events:\n%s", strings.Join(*evs, "\n"))
	}
	if f.p.Initialized() {
		t.Error("a prefix whose wineboot failed reads as made")
	}
	t.Setenv("FAKE_WINEBOOT_FAIL", "")
	if next := f.compute(t); len(next.Changes) == 0 || next.Changes[0].Op != "init" {
		t.Errorf("next plan %v", next.Changes)
	}
}

// Canceled between verbs: Apply stops, records nothing and tells nothing
// more; the next plan has what was left (the verb not run, the installer,
// the registry values) and not what was done.
func TestApplyCanceled(t *testing.T) {
	f := newFake(t, "vcrun2022", "corefonts")
	pl := f.compute(t)
	evs := f.record(pl)
	pl.Canceled = func() bool { return slices.Contains(*evs, "deps progress 1/2") }
	if err := pl.Apply(quiet); !errors.Is(err, ErrCanceled) {
		t.Fatalf("apply: %v", err)
	}
	if last := (*evs)[len(*evs)-1]; last != "deps progress 1/2" {
		t.Errorf("last event %q", last)
	}
	if _, err := os.Stat(filepath.Join(f.p.Dir, "state.json")); !os.IsNotExist(err) {
		t.Errorf("state written: %v", err)
	}
	next := f.compute(t)
	ops := map[string]bool{}
	for _, c := range next.Changes {
		ops[c.Op] = true
	}
	if ops["init"] || !ops["set"] || !slices.Equal(next.deps, []string{"corefonts"}) || next.install == nil {
		t.Errorf("next plan %v", next.Changes)
	}
}

// Canceled during the prefix's wineboot: the mark stays, and the next plan
// makes the prefix again.
func TestApplyCanceledInit(t *testing.T) {
	f := newFake(t)
	pl := f.compute(t)
	f.record(pl)
	pl.Canceled = func() bool { return true }
	if err := pl.Apply(quiet); !errors.Is(err, ErrCanceled) {
		t.Fatalf("apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.p.Pfx, "system.reg")); err != nil {
		t.Fatal("wineboot did not run")
	}
	if next := f.compute(t); len(next.Changes) == 0 || next.Changes[0].Op != "init" {
		t.Errorf("next plan %v", next.Changes)
	}
}

// With programs running in the prefix, an apply that needs it idle is put
// off: no events, nothing for a display to show.
func TestApplyBusyTellsNothing(t *testing.T) {
	f := newFake(t, "corefonts")
	os.MkdirAll(f.p.Pfx, 0o755)
	os.WriteFile(filepath.Join(f.p.Pfx, "system.reg"), nil, 0o644)
	// A wineserver's socket, where Wine puts it for this prefix.
	var st syscall.Stat_t
	if err := syscall.Stat(f.p.Pfx, &st); err != nil {
		t.Fatal(err)
	}
	sdir := filepath.Join("/tmp", fmt.Sprintf(".wine-%d", os.Getuid()), fmt.Sprintf("server-%x-%x", st.Dev, st.Ino))
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(sdir) })
	os.WriteFile(filepath.Join(sdir, "socket"), nil, 0o600)
	pl := f.compute(t)
	evs := f.record(pl)
	if err := pl.Apply(quiet); !errors.Is(err, ErrBusy) {
		t.Fatalf("apply: %v", err)
	}
	if len(*evs) != 0 {
		t.Errorf("events %v", *evs)
	}
}

// No OnEvent: Apply logs exactly as it did.
func TestApplyLogUnchanged(t *testing.T) {
	f := newFake(t, "vcrun2022")
	var a []string
	if err := f.compute(t).Apply(func(s string) { a = append(a, s) }); err != nil {
		t.Fatal(err)
	}
	g := newFake(t, "vcrun2022")
	pl := g.compute(t)
	f.record(pl)
	var b []string
	if err := pl.Apply(func(s string) { b = append(b, s) }); err != nil {
		t.Fatal(err)
	}
	norm := func(xs []string) []string {
		var out []string
		for _, x := range xs {
			if strings.HasPrefix(x, "drive d:") {
				x = "drive d:"
			}
			out = append(out, x)
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(norm(a), norm(b)) {
		t.Errorf("log with events differs:\n%v\n%v", a, b)
	}
}

// A prefix whose init was cut short has its z: already: planned once.
func TestInterruptedInitPlan(t *testing.T) {
	f := newFake(t)
	os.MkdirAll(filepath.Join(f.p.Pfx, "dosdevices"), 0o755)
	os.Symlink("/", filepath.Join(f.p.Pfx, "dosdevices", "z:"))
	os.WriteFile(filepath.Join(f.p.Pfx, "system.reg"), nil, 0o644)
	os.WriteFile(filepath.Join(f.p.Pfx, initMark), nil, 0o644)
	pl := f.compute(t)
	n := 0
	for _, c := range pl.Changes {
		if c.Op == "unmap" && c.Name == "z" {
			n++
		}
	}
	if pl.Changes[0].Op != "init" || n != 1 {
		t.Errorf("plan %v", pl.Changes)
	}
}

// A step that fails because a cancel ended it is a cancel: no fail event.
func TestApplyCanceledStepFails(t *testing.T) {
	f := newFake(t)
	t.Setenv("FAKE_WINEBOOT_FAIL", "1")
	pl := f.compute(t)
	evs := f.record(pl)
	pl.Canceled = func() bool { return len(*evs) >= 2 }
	if err := pl.Apply(quiet); !errors.Is(err, ErrCanceled) {
		t.Fatalf("apply: %v", err)
	}
	for _, e := range *evs {
		if strings.Contains(e, " fail") {
			t.Errorf("fail told: %s", e)
		}
	}
}
