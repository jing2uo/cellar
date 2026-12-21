package cleanup

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
)

func write(t *testing.T, path string, b []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// builtin is a PE file with Wine's signature.
func builtin() []byte {
	b := make([]byte, 0x80)
	copy(b, "MZ")
	copy(b[0x40:], "Wine builtin DLL")
	return b
}

func TestScanClean(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	dir := t.TempDir()
	p := &store.Prefix{Name: "t", Dir: dir, Pfx: filepath.Join(dir, "pfx")}
	write(t, filepath.Join(p.Pfx, "system.reg"), []byte("#arch=win64\n"))
	win := filepath.Join(p.Pfx, "drive_c", "windows")
	write(t, filepath.Join(win, "system32", "icu.dll"), builtin())
	write(t, filepath.Join(win, "system32", "kernel32.dll"), builtin())
	temp := filepath.Join(p.Pfx, "drive_c", "users", "u", "AppData", "Local", "Temp")
	write(t, filepath.Join(temp, "HevoSetup", "big.7z"), make([]byte, 5000))
	write(t, filepath.Join(temp, "log.txt"), []byte("x"))
	write(t, filepath.Join(win, "temp", "a.tmp"), []byte("x"))
	write(t, filepath.Join(p.RunsDir(), "20260101-000000.000", "meta.json"), []byte(`{"id":"20260101-000000.000","argv":["wine"]}`))
	write(t, filepath.Join(p.RunsDir(), "20260102-000000.000", "wine.log"), []byte("running: no meta yet"))

	rdir := t.TempDir()
	write(t, filepath.Join(rdir, "lib/wine/x86_64-windows/ntdll.dll"), builtin())
	write(t, filepath.Join(rdir, "lib/wine/x86_64-windows/kernel32.dll"), builtin())
	r := &runner.Runner{Dir: rdir}

	items := Scan(p, r)
	if len(items) != 3 {
		t.Fatalf("items %+v", items)
	}
	paths := map[Kind][]string{}
	for _, it := range items {
		paths[it.Kind] = it.Paths
	}
	if !slices.Equal(paths[Stale], []string{`C:\windows\system32\icu.dll`}) {
		t.Errorf("stale %v", paths[Stale])
	}
	if !slices.Equal(paths[Temp], []string{`C:\users\u\AppData\Local\Temp\HevoSetup`, `C:\users\u\AppData\Local\Temp\log.txt`, `C:\windows\temp\a.tmp`}) {
		t.Errorf("temp %v", paths[Temp])
	}
	if items[1].Bytes != 5002 {
		t.Errorf("temp bytes %d", items[1].Bytes)
	}
	if !slices.Equal(paths[Runs], []string{"20260101-000000.000"}) {
		t.Errorf("runs %v", paths[Runs])
	}
	// No runner known: no stale builtins told.
	if it := Scan(p, nil)[0]; len(it.Paths) != 0 {
		t.Errorf("no runner: %v", it.Paths)
	}

	done, err := Clean(p, r, []Kind{Stale, Temp})
	if err != nil || len(done) != 2 {
		t.Fatal(done, err)
	}
	for _, gone := range []string{filepath.Join(win, "system32", "icu.dll"), filepath.Join(temp, "HevoSetup"), filepath.Join(win, "temp", "a.tmp")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still there", gone)
		}
	}
	for _, kept := range []string{filepath.Join(win, "system32", "kernel32.dll"), temp, filepath.Join(win, "temp"),
		filepath.Join(p.RunsDir(), "20260101-000000.000"), filepath.Join(p.RunsDir(), "20260102-000000.000")} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s removed", kept)
		}
	}
	if _, err := Clean(p, r, []Kind{Runs}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.RunsDir(), "20260101-000000.000")); !os.IsNotExist(err) {
		t.Error("finished run kept")
	}
	if _, err := os.Stat(filepath.Join(p.RunsDir(), "20260102-000000.000")); err != nil {
		t.Error("running run removed")
	}
}

func TestClearCache(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	write(t, filepath.Join(cache, "winetricks", "vcrun2022", "vc_redist.x64.exe"), make([]byte, 100))
	if e := CacheEntries(); len(e) != 1 || e[0].Bytes != 100 {
		t.Errorf("entries %+v", e)
	}
	if err := ClearCache(); err != nil {
		t.Fatal(err)
	}
	if e := CacheEntries(); len(e) != 0 {
		t.Errorf("after: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(cache, "winetricks")); err != nil {
		t.Error("the cache directory itself went")
	}
	os.RemoveAll(filepath.Join(cache, "winetricks"))
	if err := ClearCache(); err != nil {
		t.Errorf("no cache: %v", err)
	}
}
