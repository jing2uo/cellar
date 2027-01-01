package runner

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/jing2uo/cellar/internal/store"
)

// fakeWine lays out a WoW64 build whose bin/wine answers --version.
func fakeWine(t *testing.T, dir, version string) {
	t.Helper()
	files := map[string]string{
		"bin/wine": "#!/bin/sh\necho " + version + "\n", "bin/wineserver": "server", "lib/libkrb5.so": "krb5",
		"share/wine/wine.inf": "inf", unixDir + "/ntdll.so": "so", unixDir + "/wine": "loader", unixDir + "/win32u.so": "win32u",
	}
	for _, a := range patchArches {
		files["lib/wine/"+a+"/ntdll.dll"] = "stock"
		files["lib/wine/"+a+"/user32.dll"] = "stock"
	}
	for f, s := range files {
		p := filepath.Join(dir, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("wine", filepath.Join(dir, "bin/wineboot")); err != nil {
		t.Fatal(err)
	}
}

func fakePatchSet(t *testing.T, wine, body string) {
	t.Helper()
	for m, a := range patchArches {
		p := filepath.Join(PatchLibrary(), wine, a, "ntdll.dll")
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(fakeDLL(m, wineMark, "", body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// flatpakRunner is a fake org.winehq.Wine, as flatpak installs it: active
// is a link to the commit's directory.
func flatpakRunner(t *testing.T, version string) (r *Runner, app string) {
	t.Helper()
	app = filepath.Join(t.TempDir(), "flatpak/app/org.winehq.Wine/x86_64/stable-26.08")
	fakeWine(t, filepath.Join(app, "c1/files"), version)
	if err := os.Symlink("c1", filepath.Join(app, "active")); err != nil {
		t.Fatal(err)
	}
	r, err := at("system", filepath.Join(app, "active/files"))
	if err != nil {
		t.Fatal(err)
	}
	return r, app
}

func read(t *testing.T, elem ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(elem...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPatched(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	r, app := flatpakRunner(t, "wine-11.0")
	if p, err := r.patched([]string{"ntdll.dll", "user32.dll"}); err != nil || p != r {
		t.Fatalf("no patch set: %+v %v", p, err)
	}
	fakePatchSet(t, "11.1", "other")
	if p, err := r.patched([]string{"ntdll.dll", "user32.dll"}); err != nil || p != r || r.PatchProblem([]string{"ntdll.dll"}) == nil {
		t.Fatalf("DLLs of another version only: %+v %v", p, err)
	}
	fakePatchSet(t, "11.0", "fixed")
	p, err := r.patched([]string{"ntdll.dll", "user32.dll"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Name, "system+patched-") || r.PatchProblem([]string{"ntdll.dll"}) != nil || r.Name != "system" {
		t.Errorf("name %q, base %q", p.Name, r.Name)
	}
	for _, a := range patchArches {
		if got := read(t, p.Dir, "lib/wine", a, "ntdll.dll"); !strings.HasSuffix(got, "fixed") {
			t.Errorf("%s ntdll: %q", a, got)
		}
		if got := read(t, p.Dir, "lib/wine", a, "user32.dll"); got != "stock" {
			t.Errorf("%s user32: %q", a, got)
		}
		if got := read(t, r.Dir, "lib/wine", a, "ntdll.dll"); got != "stock" {
			t.Errorf("the runner's own %s ntdll changed: %q", a, got)
		}
	}
	// Wine finds its directory by these, links resolved.
	for _, f := range []string{"bin/wine", unixDir + "/ntdll.so", unixDir + "/wine"} {
		if fi, err := os.Lstat(filepath.Join(p.Dir, f)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s is not a copy: %v %v", f, fi, err)
		}
	}
	if l, _ := os.Readlink(filepath.Join(p.Dir, "bin/wineboot")); l != "wine" {
		t.Errorf("wineboot -> %q", l)
	}
	read(t, p.Dir, "share/wine/wine.inf")
	read(t, p.Dir, "lib/libkrb5.so")
	if p.Version() != "wine-11.0" {
		t.Errorf("version %q", p.Version())
	}
	if q, _ := r.patched([]string{"ntdll.dll", "user32.dll"}); q.Dir != p.Dir {
		t.Errorf("made again: %s, %s", q.Dir, p.Dir)
	}

	// flatpak update: another commit, the old one gone.
	fakeWine(t, filepath.Join(app, "c2/files"), "wine-11.0")
	os.Remove(filepath.Join(app, "active"))
	os.Symlink("c2", filepath.Join(app, "active"))
	os.RemoveAll(filepath.Join(app, "c1"))
	q, err := r.patched([]string{"ntdll.dll", "user32.dll"})
	if err != nil || q.Dir == p.Dir || q.Name != p.Name {
		t.Fatalf("after an update: %+v %v", q, err)
	}
	read(t, q.Dir, "share/wine/wine.inf")
	if ents, _ := os.ReadDir(overlaysDir()); len(ents) != 1 {
		t.Errorf("overlays left: %v", ents)
	}

	// Only the DLLs named, in any case; a name it lacks is told.
	fakePatchSet(t, "11.0", "fixed")
	if o, err := r.patched([]string{"user32.dll"}); err != nil || o != r {
		t.Errorf("no DLL named that is there: %+v %v", o, err)
	}
	if o, err := r.patched([]string{"NTDLL.dll"}); err != nil || o.Name != q.Name {
		t.Errorf("by another case: %+v %v", o, err)
	}
	if err := r.PatchProblem([]string{"ntdll.dll", "user32.dll"}); err == nil || !strings.Contains(err.Error(), "user32.dll") || strings.Contains(err.Error(), "ntdll.dll") {
		t.Errorf("problem: %v", err)
	}

	// Another DLL: another runner; the overlay in use stays as it is.
	fakePatchSet(t, "11.0", "fixed more")
	n, err := r.patched([]string{"ntdll.dll", "user32.dll"})
	if err != nil || n.Name == q.Name || read(t, n.Dir, "lib/wine/i386-windows/ntdll.dll")[0x88:] != "fixed more" || read(t, q.Dir, "lib/wine/i386-windows/ntdll.dll")[0x88:] != "fixed" {
		t.Errorf("after a new DLL: %+v %v", n, err)
	}
}

func TestPatchable(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	old := Sources
	defer func() { Sources = old }()
	Sources = mustSources(catalogTOML, "amd64", false)
	for _, c := range []struct {
		name, version string
		ok            bool
	}{
		{"kron4ek-wow64-11.0", "wine-11.0", true},
		{"kron4ek-staging-wow64-11.0", "'wine-11.0 (Staging)'", false},
		{"ge-proton-11-1", "wine-11.0", false}, // Proton may call itself plain wine
	} {
		dir := filepath.Join(store.RunnersDir(), c.name)
		fakeWine(t, dir, c.version)
		r, err := at(c.name, dir)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := r.patchable(); (err == nil) != c.ok || c.ok && v != "11.0" {
			t.Errorf("%s: %q %v", c.name, v, err)
		}
	}
}

// fakeDLL is the start of a PE file, with Wine's mark or without, and
// wine-patch's stamp ("" for none).
func fakeDLL(machine uint16, mark, wine, body string) string {
	b := make([]byte, 0x88)
	copy(b, "MZ")
	b[0x3c] = 0x80
	copy(b[0x40:], mark)
	copy(b[0x60:], "t be run in DOS mode")
	if wine != "" {
		copy(b[0x60:], "For Wine "+wine+"\x00\x00\x00\x00\x00\x00\x00\x00")
	}
	copy(b[0x80:], "PE\x00\x00")
	b[0x84], b[0x85] = byte(machine), byte(machine>>8)
	return string(b) + body
}

const wineMark = "Wine builtin DLL"

func TestAddPatches(t *testing.T) {
	lib, src := filepath.Join(t.TempDir(), "patches"), t.TempDir()
	put := func(name, s string) string {
		p := filepath.Join(src, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dll32 := put("32/NTDLL.dll", fakeDLL(0x14c, wineMark, "", "a"))
	dll64 := put("64/ntdll.dll", fakeDLL(0x8664, wineMark, "", "b"))
	stamped := put("other/ntdll.dll", fakeDLL(0x8664, wineMark, "10.0", "c"))
	native := put("native/ntdll.dll", fakeDLL(0x8664, "This program", "", ""))

	var unknown *UnknownWineError
	if _, err := AddPatches(lib, []string{dll32, dll64, stamped}, ""); !errors.As(err, &unknown) || !slices.Equal(unknown.Names, []string{"ntdll.dll"}) {
		t.Errorf("DLLs that do not say their Wine: %v", err)
	}
	if _, err := AddPatches(lib, []string{dll64, native}, "11.0"); err == nil || len(Patches(lib)) != 0 {
		t.Errorf("Windows' own DLL: %v, library %v", err, Patches(lib))
	}
	// What a DLL says goes before what is given for the others.
	added, err := AddPatches(lib, []string{dll32, dll64, stamped}, "11.0")
	if err != nil || len(added) != 2 || added[0].Wine != "10.0" || added[1].Wine != "11.0" || len(added[1].Files) != 2 {
		t.Fatalf("%+v %v", added, err)
	}

	archive := func(name, dir string) string {
		p := filepath.Join(src, name)
		f, _ := os.Create(p)
		xw, err := xz.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(xw)
		for n, s := range map[string]string{dir + "/ntdll.dll": fakeDLL(0x8664, wineMark, "11.2", "d"), "COPYING.LIB": "text"} {
			tw.WriteHeader(&tar.Header{Name: "top/" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(s))})
			tw.Write([]byte(s))
		}
		tw.Close()
		xw.Close()
		f.Close()
		return p
	}
	for _, f := range []string{archive("other.tar.xz", "x86_64-windows"), archive("wine-patch-1.tar.xz", "lib")} {
		if _, err := AddPatches(lib, []string{f}, "11.0"); err == nil {
			t.Errorf("%s was taken", filepath.Base(f))
		}
	}
	if added, err := AddPatches(lib, []string{archive("wine-patch-11.2-3.tar.xz", "x86_64-windows")}, ""); err != nil || len(added) != 1 || added[0].Wine != "11.2" {
		t.Fatalf("%+v %v", added, err)
	}
	if ents, _ := os.ReadDir(lib); len(ents) != 3 {
		t.Errorf("library: %v", ents)
	}

	// Put there by hand, in the wrong place: listed, not used.
	hand := filepath.Join(lib, "11.0", "x86_64-windows")
	os.WriteFile(filepath.Join(hand, "ntdll.dll"), []byte(read(t, stamped)), 0o644)
	os.WriteFile(filepath.Join(hand, "user32.dll"), []byte(read(t, dll32)), 0o644)
	set := PatchesFor("11.0", []string{lib})
	if !slices.Equal(set.Files, []string{"i386-windows/ntdll.dll"}) || len(set.Wrong) != 2 || set.Wrong[0].Wine != "10.0" || set.Wrong[1].Reason != "belongs in i386-windows" {
		t.Errorf("%+v", set)
	}
}
