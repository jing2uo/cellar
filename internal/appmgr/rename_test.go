package appmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/desktop"
	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/store"
)

func TestRenamePrefix(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("FLATPAK_ID", "")
	p, err := store.Create("old", "system", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("taken", "system", "", nil); err != nil {
		t.Fatal(err)
	}
	e, _ := config.Edit(p.Config)
	e.AddApp(config.App{ID: "a", Exe: `C:\a.exe`, Icon: "icons/a.png"})
	e.AddApp(config.App{ID: "b", Exe: `C:\b.exe`})
	if err := e.Save(); err != nil {
		t.Fatal(err)
	}
	c, _ := p.Load()
	desktop.Install("/bin/cellar", p, &c.Apps[0]) // a has a launcher, b none
	pr := prefs.Load()
	pr.UI.Order = []string{"taken", "old"}
	pr.UI.Icons = map[string]string{"old": "app:a", "taken": "🎮"}
	if err := prefs.Save(pr); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(p.RunsDir(), "20261203-120000.000")
	os.MkdirAll(run, 0o755)
	os.WriteFile(filepath.Join(run, "wine.log"), []byte("hello\n"), 0o644)
	os.WriteFile(filepath.Join(run, "meta.json"), []byte(`{"id":"20261203-120000.000","log":"`+filepath.Join(run, "wine.log")+`"}`), 0o644)

	for _, bad := range []string{"taken", "-x", "a b", ""} {
		if _, err := RenamePrefix("/bin/cellar", p, bad); err == nil {
			t.Errorf("rename to %q: no error", bad)
		}
	}
	if _, err := os.Stat(p.Dir); err != nil {
		t.Fatalf("a refused rename moved the prefix: %v", err)
	}

	np, err := RenamePrefix("/bin/cellar", p, "new")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Dir); !os.IsNotExist(err) {
		t.Errorf("old directory still there: %v", err)
	}
	if np.Name != "new" || np.Dir != filepath.Join(store.PrefixesDir(), "new") {
		t.Errorf("new prefix %+v", np)
	}
	if _, err := os.Stat(filepath.Join(desktop.Dir(), desktop.FileName("old", "a"))); !os.IsNotExist(err) {
		t.Errorf("old launcher still there: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(desktop.Dir(), desktop.FileName("new", "a")))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"run new/a ", "Icon=" + filepath.Join(np.Dir, "icons/a.png"), "X-Cellar-Prefix=new"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("launcher lacks %q:\n%s", want, got)
		}
	}
	if ids := desktop.Installed(np); len(ids) != 1 || ids[0] != "a" {
		t.Errorf("launchers %v, want only a", ids)
	}
	if o := prefs.Load().UI.Order; len(o) != 2 || o[1] != "new" {
		t.Errorf("order %v", o)
	}
	if ic := prefs.Load().UI.Icons; ic["new"] != "app:a" || ic["old"] != "" || ic["taken"] != "🎮" {
		t.Errorf("icons %v", ic)
	}
	runs, err := launch.Runs(np)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %v %v", runs, err)
	}
	if b, err := os.ReadFile(runs[0].Log); err != nil || string(b) != "hello\n" {
		t.Errorf("old run's log: %q %v", b, err)
	}
	if err := DeletePrefix(np); err != nil {
		t.Fatal(err)
	}
	if ic := prefs.Load().UI.Icons; len(ic) != 1 || ic["taken"] != "🎮" {
		t.Errorf("icons after delete %v", ic)
	}
}

// A name the file carries itself follows the rename.
func TestRenamePrefixName(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	p, err := store.Create("old", "system", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := config.Edit(p.Config)
	e.Set("name", config.Literal("old"))
	e.Save()
	np, err := RenamePrefix("/bin/cellar", p, "new")
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(np.Config)
	if err != nil || c.Name != "new" {
		t.Errorf("name %q %v", c.Name, err)
	}
}

// A FlatPark package's prefix is named after the package: no rename.
func TestRenamePrefixPackaged(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	p := &store.Prefix{Name: "org.flatpark.X", Dir: t.TempDir(), Packaged: true}
	if _, err := PlanRename(p, "other"); err == nil {
		t.Error("PlanRename: a package's prefix renamed")
	}
	if _, err := RenamePrefix("/bin/cellar", p, "other"); err == nil {
		t.Error("RenamePrefix: a package's prefix renamed")
	}
	if _, err := os.Stat(p.Dir); err != nil {
		t.Error("its directory moved")
	}
}
