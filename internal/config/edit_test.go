package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEditorKeepsComments(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cellar.toml")
	os.WriteFile(p, []byte(`# my notes
runner = "system"  # pinned
locale = "zh_CN"

[dll_overrides]
# TAisafe kills the process on start
taisafe = "disabled"

[[apps]]
id = "a"
exe = 'C:\a.exe'
`), 0o644)
	e, err := Edit(p)
	if err != nil {
		t.Fatal(err)
	}
	e.Set("virtual_desktop", Literal("1920x1080"))
	e.Set("runner", Literal("wine-x"))
	e.SetTable("dll_overrides", map[string]string{"taisafe": "disabled", "mfc42": "native,builtin"})
	e.Set("dependencies", Literal([]string{"vcrun2022"}))
	e.AddApp(App{ID: "b", Name: "B", Exe: `C:\Program Files\B\b.exe`, Desktop: true})
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	for _, want := range []string{"# my notes", `runner = "wine-x"  # pinned`, "# TAisafe kills", `mfc42 = "native,builtin"`,
		`virtual_desktop = "1920x1080"`, `dependencies = ["vcrun2022"]`, `exe = 'C:\Program Files\B\b.exe'`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.VirtualDesktop != "1920x1080" || len(c.Apps) != 2 || c.DllOverrides["mfc42"] != "native,builtin" {
		t.Errorf("bad reload: %+v", c)
	}

	e, _ = Edit(p)
	e.SetTable("dll_overrides", nil)
	e.Set("virtual_desktop", "")
	if !e.RemoveApp("a") {
		t.Fatal("RemoveApp a")
	}
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(p)
	if c.VirtualDesktop != "" || len(c.Apps) != 1 || c.Apps[0].ID != "b" || c.DllOverrides["taisafe"] != "" {
		t.Errorf("bad reload after removal: %+v", c)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte(Template("x", "system", "zh_CN", []string{"zh-hans"})+"\n[dll_overrides]\ntaisafe = \"disabled\"\n"), 0o644)
	st, err := ReadSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	st.VirtualDesktop, st.DPI, st.WindowsVersion = "1920x1080", 144, "win7"
	if err := WriteDependencies(p, []string{"vcrun2022", "riched20"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettings(p, st); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.VirtualDesktop != "1920x1080" || c.DPI != 144 || c.WindowsVersion != "win7" ||
		len(c.Dependencies) != 2 || c.Locale != "zh_CN" {
		t.Fatalf("not applied: %+v", c)
	}
	// DLL overrides are not a setting: the file's own and the defaults'
	// stay as they were.
	if c.DllOverrides["taisafe"] != "disabled" || c.DllOverrides["winemenubuilder.exe"] != "disabled" {
		t.Fatalf("dll overrides %v", c.DllOverrides)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "# [[apps]]") {
		t.Fatal("template comments lost")
	}
	// Clearing.
	st, _ = ReadSettings(p)
	st.VirtualDesktop, st.DPI, st.WindowsVersion = "", 0, ""
	if err := WriteSettings(p, st); err != nil {
		t.Fatal(err)
	}
	c, _ = Load(p)
	if c.VirtualDesktop != "" || c.DPI != 0 || c.WindowsVersion != "win10" {
		t.Fatalf("not cleared: %+v", c)
	}
}

func TestAddAppControlChars(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("runner = \"system\"\n"), 0o644)
	e, err := Edit(p)
	if err != nil {
		t.Fatal(err)
	}
	e.AddApp(App{ID: "x", Exe: `C:\x.exe`, Args: []string{"a\x00\"b\\"}, Workdir: "C:\\dir\x00"})
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if a := c.Apps[0]; a.Args[0] != "a\x00\"b\\" || a.Workdir != "C:\\dir\x00" {
		t.Errorf("%q %q", a.Args, a.Workdir)
	}
}

func TestRenameApp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("runner = \"system\"\n"), 0o644)
	e, _ := Edit(p)
	e.AddApp(App{ID: "a", Exe: `C:\a.exe`})
	e.AddApp(App{ID: "b", Name: "B", Exe: `C:\b.exe`})
	if !e.RenameApp("a", "Alpha \"1\"") || !e.RenameApp("b", "Beta") || e.RenameApp("c", "x") {
		t.Fatal("rename result")
	}
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(p)
	if c.Apps[0].Name != "Alpha \"1\"" || c.Apps[0].ID != "a" || c.Apps[1].Name != "Beta" {
		t.Errorf("%+v", c.Apps)
	}
}

func TestDependencies(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte(Template("x", "system", "", nil)), 0o644)
	if d, err := ReadDependencies(p); err != nil || len(d) != 0 {
		t.Fatal(d, err)
	}
	WriteDependencies(p, []string{"vcrun2022", "riched20"})
	// Settings saves leave them alone.
	st, _ := ReadSettings(p)
	st.DPI = 120
	WriteSettings(p, st)
	if d, _ := ReadDependencies(p); !slices.Equal(d, []string{"vcrun2022", "riched20"}) {
		t.Fatal(d)
	}
	WriteDependencies(p, nil)
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "\ndependencies") {
		t.Fatalf("not removed:\n%s", b)
	}
}

// A new prefix may choose its English core fonts; the file still loads.
func TestWriteCoreFonts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte(Template("x", "system", "zh_CN", []string{"core"})), 0o644)
	if err := WriteCoreFonts(p, "microsoft"); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || c.Fonts.Core != "microsoft" {
		b, _ := os.ReadFile(p)
		t.Fatalf("%v %q\n%s", err, c.Fonts.Core, b)
	}
	WriteCoreFonts(p, "")
	if st, _ := ReadSettings(p); st.CoreFonts != "" {
		t.Fatal(st.CoreFonts)
	}
}

func TestWriteAddons(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte(Template("x", "system", "zh_CN", []string{"core"})), 0o644)
	if err := WriteAddons(p, true, false); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || !c.Addons.Gecko || c.Addons.Mono {
		b, _ := os.ReadFile(p)
		t.Fatalf("%v %+v\n%s", err, c.Addons, b)
	}
	st, _ := ReadSettings(p)
	st.Gecko, st.Mono = false, true
	WriteSettings(p, st)
	if st, _ := ReadSettings(p); st.Gecko || !st.Mono {
		t.Fatalf("%+v", st)
	}
	WriteAddons(p, false, false)
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "[addons]") {
		t.Fatalf("empty table kept:\n%s", b)
	}
}

func TestSetAppArgs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("runner = \"system\"\n\n[[apps]]\nid = \"a\"\nexe = 'C:\\a.exe'\nargs = [\n  \"-x\",\n  \"y\",\n]\nworkdir = 'C:\\'\n"), 0o644)
	e, _ := Edit(p)
	e.AddApp(App{ID: "b", Exe: `C:\b.exe`})
	if !e.SetAppArgs("a", []string{`C:\Program Files\x`, `"q"`}) || !e.SetAppArgs("b", []string{"-f"}) || e.SetAppArgs("c", nil) {
		t.Fatal("set result")
	}
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(p)
	if a := c.Apps[0]; len(a.Args) != 2 || a.Args[0] != `C:\Program Files\x` || a.Args[1] != `"q"` || a.Workdir != `C:\` {
		t.Errorf("a: %+v", a)
	}
	if b := c.Apps[1]; len(b.Args) != 1 || b.Args[0] != "-f" {
		t.Errorf("b: %+v", b)
	}
	e, _ = Edit(p)
	e.SetAppArgs("a", nil)
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	if c, _ = Load(p); len(c.Apps[0].Args) != 0 || c.Apps[0].Workdir != `C:\` {
		t.Errorf("cleared: %+v", c.Apps[0])
	}
}

func TestSettingsPatchedDLLs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("patched_dlls = [\"ntdll.dll\"]\n"), 0o644)
	st, err := ReadSettings(p)
	if err != nil || st.PatchedDLLs == nil || len(*st.PatchedDLLs) != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	// Settings from a GUI that does not know the field leave it.
	st.PatchedDLLs = nil
	WriteSettings(p, st)
	if c, err := Load(p); err != nil || len(c.PatchedDLLs) != 1 {
		t.Errorf("nil emptied it: %v", err)
	}
	st.PatchedDLLs = &[]string{}
	WriteSettings(p, st)
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "patched") {
		t.Errorf("none:\n%s", b)
	}
}

func TestSetPatchedDLLs(t *testing.T) {
	base := "runner = \"system\"\n\n[env]\nA = \"1\"\n"
	s, err := SetPatchedDLLs(base, []string{"kernelbase.dll", "ntdll.dll"})
	if err != nil || s != "runner = \"system\"\npatched_dlls = [\"kernelbase.dll\", \"ntdll.dll\"]\n\n[env]\nA = \"1\"\n" {
		t.Errorf("%v\n%s", err, s)
	}
	if s, err = SetPatchedDLLs(s, nil); err != nil || s != base {
		t.Errorf("none: %v\n%s", err, s)
	}
	if _, err := SetPatchedDLLs("patched_dlls = [\n  \"a.dll\",\n]\n", []string{"b.dll"}); err == nil {
		t.Error("a list over several lines was edited")
	}
}

// [fonts] windows is left alone when not set, and written either way.
func TestWindowsFontsSetting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("runner = \"system\"\n"), 0o644)
	st, err := ReadSettings(p)
	if err != nil || st.WindowsFonts != nil {
		t.Fatalf("unset: %v %v", st.WindowsFonts, err)
	}
	before, _ := Load(p)
	for _, on := range []bool{true, false} {
		st.WindowsFonts = &on
		if err := WriteSettings(p, st); err != nil {
			t.Fatal(err)
		}
		st, err = ReadSettings(p)
		if err != nil || st.WindowsFonts == nil || *st.WindowsFonts != on {
			t.Fatalf("%v: got %v %v", on, st.WindowsFonts, err)
		}
		if c, err := Load(p); err != nil || c.Hash() == before.Hash() {
			t.Errorf("%v: %v, or the hash did not change", on, err)
		}
	}
}
