package packages

import (
	"os"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/internal/packages/packagestest"
	"github.com/jing2uo/cellar/internal/winapp"
)

func TestMain(m *testing.M) {
	code := m.Run()
	packagestest.Cleanup()
	os.Exit(code)
}

// player is a package with this tree's cellar as its own, launched once.
func player(t *testing.T) (*Package, Roots) {
	t.Helper()
	cli := packagestest.CLI(t)
	r := roots(t)
	packagestest.Player(t, cli, r.User, r.Data)
	p, ok := Lookup(r, packagestest.PlayerID, "en")
	if !ok || p.State != OK || p.Error != "" {
		t.Fatalf("%+v", p)
	}
	return p, r
}

func TestBackendRow(t *testing.T) {
	p, _ := player(t)
	row, err := p.Row()
	if err != nil {
		t.Fatal(err)
	}
	if row.Name != p.ID || row.State != "new" || row.Locale != "en_US" || len(row.AppRows) != 1 || row.AppRows[0].Name != "Player" ||
		row.Running || row.Version == "" || p.Running != row.Running || p.Version != row.Version {
		t.Errorf("row %+v", row)
	}
	// Cellar's own CELLAR_HOME did not reach the package's cellar.
	if _, err := os.Stat(os.Getenv("CELLAR_HOME")); err == nil {
		t.Error("Cellar's home used")
	}
}

func TestBackendSettings(t *testing.T) {
	p, _ := player(t)
	st, err := p.Settings()
	if err != nil || st.Locale != "en_US" {
		t.Fatal(st, err)
	}
	st.DPI, st.Locale = 144, "ja_JP"
	if err := p.SaveSettings(st); err != nil {
		t.Fatal(err)
	}
	if st, _ = p.Settings(); st.DPI != 144 || st.Locale != "ja_JP" {
		t.Errorf("read back %+v", st)
	}
	st.Runner = "system"
	if err := p.SaveSettings(st); err == nil || !strings.Contains(err.Error(), "runner") {
		t.Errorf("runner change: %v", err)
	}
	if st, _ = p.Settings(); st.Runner == "system" {
		t.Error("runner written")
	}
	if err := p.SaveConfig("runner = \"system\"\n"); err == nil {
		t.Error("cellar.toml with another runner saved")
	}
	if err := p.SaveConfig("[broken\n"); err == nil {
		t.Error("a broken cellar.toml saved")
	}
}

func TestBackendApply(t *testing.T) {
	p, _ := player(t)
	pl, err := p.Plan()
	if err != nil || len(pl.Changes) == 0 {
		t.Fatal(pl, err)
	}
	var steps []string
	pl, err = p.Apply(func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(steps, "\n")
	if pl.Prefix != p.ID || !strings.Contains(all, "install: installs on the app's next launch") || !strings.Contains(all, "registry:") {
		t.Errorf("plan %s, steps:\n%s", pl.Prefix, all)
	}
	if row, _ := p.Row(); row.State != "applied" {
		t.Errorf("state %s", row.State)
	}
	// Failing: the error, not a result.
	os.WriteFile(p.Config(), []byte("runner = \"/no/such/wine\"\n"), 0o644)
	if _, err := p.Apply(func(string) {}); err == nil || !strings.Contains(err.Error(), "/no/such/wine") {
		t.Errorf("apply error: %v", err)
	}
}

func TestBackendLaunch(t *testing.T) {
	p, r := player(t)
	if err := p.Launch(`C:\Program Files\Player\player.exe`); err == nil || !strings.Contains(err.Error(), "own launcher") {
		t.Errorf("the app launched: %v", err)
	}
	if err := p.Launch("winecfg"); err != nil {
		t.Errorf("winecfg: %v", err)
	}
	if err := RemoveData(r, p.ID); err == nil {
		t.Error("an installed package's data deleted")
	}
	if _, err := os.Stat(p.Config()); err != nil {
		t.Error("data gone")
	}
}

func TestBackendApps(t *testing.T) {
	p, _ := player(t)
	progs, err := p.Discover()
	if err != nil {
		t.Fatal(err)
	}
	var tool *winapp.Program
	for i := range progs {
		if strings.HasSuffix(progs[i].Exe, `tool.exe`) {
			tool = &progs[i]
		}
	}
	if tool == nil {
		t.Fatalf("discovered %+v", progs)
	}
	id, err := p.AddApp(winapp.Program{Name: "Tool", Exe: tool.Exe, Workdir: `C:\Program Files\Player`})
	if err != nil || id != "tool" {
		t.Fatal(id, err)
	}
	if err := p.RenameApp("tool", "My Tool"); err != nil {
		t.Fatal(err)
	}
	row, _ := p.Row()
	if len(row.AppRows) != 2 || row.AppRows[1].Name != "My Tool" {
		t.Errorf("apps %+v", row.AppRows)
	}
	if b, _ := os.ReadFile(p.Config()); !strings.Contains(string(b), `workdir = 'C:\Program Files\Player'`) {
		t.Errorf("workdir not kept:\n%s", b)
	}
	if err := p.RemoveApp("tool"); err != nil {
		t.Fatal(err)
	}
	// Nothing runs: an empty list, no wine started for it.
	if ps, err := p.Processes(); err != nil || len(ps) != 0 {
		t.Errorf("ps %v %v", ps, err)
	}
	if err := p.SetDeps([]string{"vcrun2022"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := p.Deps(); len(d.Want) != 1 || d.Want[0] != "vcrun2022" {
		t.Errorf("deps %+v", d)
	}
	if err := p.SetDeps(nil); err != nil {
		t.Fatal(err)
	}
	if d, _ := p.Deps(); len(d.Want) != 0 {
		t.Errorf("deps %+v", d)
	}
}
