package reconcile

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jing2uo/cellar/internal/runner"
)

// pe writes a PE file: one of Wine's (its signature at 0x40) or not.
func pe(t *testing.T, path string, wine bool) {
	t.Helper()
	b := make([]byte, 0x80)
	copy(b, "MZ")
	if wine {
		copy(b[0x40:], "Wine builtin DLL")
	} else {
		copy(b[0x40:], "\x0e\x1f\xba\x0e\x00\xb4\x09\xcd!This program cannot")
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// stalePrefix fills a win64 prefix's system directories: icu.dll and a
// driver Wine no longer has, kernel32 it has, a native DLL it lacks.
func stalePrefix(t *testing.T, pfx string) {
	t.Helper()
	os.MkdirAll(pfx, 0o755)
	os.WriteFile(filepath.Join(pfx, "system.reg"), []byte("WINE REGISTRY Version 2\n;; All keys relative to \\\\Machine\n\n#arch=win64\n"), 0o644)
	win := filepath.Join(pfx, "drive_c", "windows")
	pe(t, filepath.Join(win, "system32", "kernel32.dll"), true)
	pe(t, filepath.Join(win, "system32", "icu.dll"), true)
	pe(t, filepath.Join(win, "system32", "drivers", "old.sys"), true)
	pe(t, filepath.Join(win, "system32", "vcruntime140.dll"), false)
	pe(t, filepath.Join(win, "syswow64", "kernel32.dll"), true)
	pe(t, filepath.Join(win, "syswow64", "icu.dll"), true)
	os.WriteFile(filepath.Join(win, "system32", "notes.txt"), []byte("x"), 0o644)
}

func TestStaleBuiltins(t *testing.T) {
	pfx := t.TempDir()
	stalePrefix(t, pfx)
	both := func(string) map[string]bool { return map[string]bool{"kernel32.dll": true, "ntdll.dll": true} }
	got := staleBuiltins(pfx, both)
	want := []string{"system32/drivers/old.sys", "system32/icu.dll", "syswow64/icu.dll"}
	if !slices.Equal(got, want) {
		t.Errorf("stale %v, want %v", got, want)
	}
	// A runner whose 32-bit builtins are not found: syswow64 is left alone.
	only64 := func(arch string) map[string]bool {
		if arch == "x86_64" {
			return both(arch)
		}
		return nil
	}
	if got := staleBuiltins(pfx, only64); !slices.Equal(got, want[:2]) {
		t.Errorf("64-bit only: %v", got)
	}
	// An arch not known here: nothing.
	os.WriteFile(filepath.Join(pfx, "system.reg"), []byte("#arch=other\n"), 0o644)
	if got := staleBuiltins(pfx, both); len(got) != 0 {
		t.Errorf("unknown arch: %v", got)
	}
}

func TestRunnerBuiltins(t *testing.T) {
	dir := t.TempDir()
	r := &runner.Runner{Dir: dir}
	if r.Builtins("x86_64") != nil {
		t.Error("no lib dir: want nil")
	}
	pe(t, filepath.Join(dir, "lib/wine/x86_64-windows/ntdll.dll"), true)
	pe(t, filepath.Join(dir, "lib/wine/x86_64-windows/Kernel32.dll"), true)
	pe(t, filepath.Join(dir, "lib/wine/x86_64-windows/krnl386.exe16"), true)
	vk := filepath.Join(dir, "lib/vkd3d")
	pe(t, filepath.Join(vk, "x86_64-windows/d3d12.dll"), false)
	r.Env = map[string]string{"WINEDLLPATH": vk + ":" + filepath.Join(dir, "lib/wine")}
	b := r.Builtins("x86_64")
	if !b["ntdll.dll"] || !b["kernel32.dll"] || !b["d3d12.dll"] || !b["krnl386.exe"] || b["icu.dll"] {
		t.Errorf("builtins %v", b)
	}
	if r.Builtins("i386") != nil {
		t.Error("no i386 dir: want nil")
	}
}

// prunes lists a plan's prune changes.
func prunes(pl *Plan) []string {
	var out []string
	for _, c := range pl.Changes {
		if c.Op == "prune" {
			out = append(out, c.Name)
		}
	}
	return out
}

// staleFake is an applied fake prefix with stale builtins, its runner
// having ntdll and kernel32 of both arches.
func staleFake(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	if err := f.compute(t).Apply(quiet); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"x86_64", "i386"} {
		pe(t, filepath.Join(f.c.Runner, "lib/wine", a+"-windows", "ntdll.dll"), true)
		pe(t, filepath.Join(f.c.Runner, "lib/wine", a+"-windows", "kernel32.dll"), true)
	}
	stalePrefix(t, f.p.Pfx)
	return f
}

// Found without a Wine update, they are not the plan's: the prefix's
// clean-up offers them.
func TestPruneNotWithoutUpdate(t *testing.T) {
	f := staleFake(t)
	if pl := f.compute(t); len(pl.Changes) != 0 {
		t.Errorf("plan %v", pl.Changes)
	}
	if got := StaleBuiltins(f.p.Pfx, f.compute(t).r); len(got) != 3 {
		t.Errorf("stale %v", got)
	}
}

// With the Wine updated, they go with the update; from outside a package
// they are not looked for.
func TestPruneWithUpdate(t *testing.T) {
	f := staleFake(t)
	st, _ := f.p.State()
	st.Wine = "wine-8.0"
	if err := f.p.SaveState(st); err != nil {
		t.Fatal(err)
	}

	f.p.External = true
	if got := prunes(f.compute(t)); len(got) != 0 {
		t.Errorf("outside: %v", got)
	}
	f.p.External = false

	pl := f.compute(t)
	if got := prunes(pl); !slices.Equal(got, []string{"system32/drivers/old.sys", "system32/icu.dll", "syswow64/icu.dll"}) {
		t.Fatalf("plan %v", pl.Changes)
	}
	if pl.Changes[0].Op != "update" || pl.Changes[1].Op != "prune" {
		t.Errorf("order %v", pl.Changes)
	}
	if pl.NeedsIdle() != true {
		t.Error("an update needs the prefix idle")
	}
	if ids := pl.Stages(); len(ids) != 1 || ids[0].ID != StageWine {
		t.Errorf("stages %v", ids)
	}
	if err := pl.Apply(quiet); err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"system32/kernel32.dll", "system32/vcruntime140.dll", "system32/notes.txt", "syswow64/kernel32.dll"} {
		if _, err := os.Stat(filepath.Join(f.p.Pfx, "drive_c/windows", keep)); err != nil {
			t.Errorf("%s removed", keep)
		}
	}
	if got := StaleBuiltins(f.p.Pfx, f.compute(t).r); len(got) != 0 {
		t.Errorf("left %v", got)
	}
	if pl := f.compute(t); len(pl.Changes) != 0 {
		t.Errorf("after: %v", pl.Changes)
	}
}
