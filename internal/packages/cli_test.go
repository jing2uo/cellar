package packages

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jing2uo/cellar/internal/winapp"
)

// The package's cellar here is this tree's, built once (as `make cli`).
var (
	buildOnce sync.Once
	builtCLI  string
	buildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if builtCLI != "" {
		os.RemoveAll(filepath.Dir(builtCLI))
	}
	os.Exit(code)
}

func cellarCLI(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "cellar-cli-")
		if err != nil {
			buildErr = err
			return
		}
		builtCLI = filepath.Join(dir, "cellar")
		cmd := exec.Command("go", "build", "-tags", "nogui", "-o", builtCLI, "../..")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = err
			t.Log(string(out))
		}
	})
	if buildErr != nil {
		t.Skip("cannot build cellar:", buildErr)
	}
	return builtCLI
}

// fakeWine records its calls; wineboot makes the skeleton apply looks at.
const fakeWine = `#!/bin/sh
printf '%s\n' "$*" >>"$(dirname "$0")/../calls"
case "$1" in
--version) echo wine-9.0-fake ;;
wineboot)
	mkdir -p "$WINEPREFIX/dosdevices" "$WINEPREFIX/drive_c/windows/Fonts"
	ln -sfn ../drive_c "$WINEPREFIX/dosdevices/c:"
	touch "$WINEPREFIX/system.reg" "$WINEPREFIX/user.reg" ;;
esac
exit 0
`

const playerToml = `runner = "RUNNER"
locale = "en_US"
font_sets = []

[install]
source = "player-setup.exe"
method = "run"

[[apps]]
id = "player"
name = "Player"
exe = 'C:\Program Files\Player\player.exe'
`

// player is a package with the real cellar as its own, launched once: its
// prefix set up, the installer's program in place.
func player(t *testing.T) (*Package, Roots) {
	t.Helper()
	cli := cellarCLI(t)
	r := roots(t)
	// The real cellar would read the user's own data: keep it in the test.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("DISPLAY", "")
	t.Setenv("CELLAR_HOME", filepath.Join(home, "cellar-own")) // Cellar's: must not leak
	// winetricks' list comes from a stand-in, not a download.
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "winetricks"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	wine := filepath.Join(t.TempDir(), "wine")
	os.MkdirAll(filepath.Join(wine, "bin"), 0o755)
	os.WriteFile(filepath.Join(wine, "bin/wine"), []byte(fakeWine), 0o755)
	os.WriteFile(filepath.Join(wine, "bin/wineserver"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	id := "com.example.Player"
	files := fakeInstall(t, r.User, id, strings.ReplaceAll(playerToml, "RUNNER", wine))
	os.MkdirAll(filepath.Join(files, "extra"), 0o755)
	b, _ := os.ReadFile(cli)
	os.WriteFile(filepath.Join(files, "extra/cellar"), b, 0o755)
	os.WriteFile(filepath.Join(files, "extra/player-setup.exe"), []byte("MZ"), 0o644)

	data := filepath.Join(r.Data, id, "data/cellar")
	pfx := filepath.Join(data, "pfx")
	for _, d := range []string{"dosdevices", "drive_c/windows/Fonts", "drive_c/Program Files/Player"} {
		os.MkdirAll(filepath.Join(pfx, d), 0o755)
	}
	os.Symlink("../drive_c", filepath.Join(pfx, "dosdevices/c:"))
	os.WriteFile(filepath.Join(pfx, "system.reg"), nil, 0o644)
	os.WriteFile(filepath.Join(pfx, "user.reg"), nil, 0o644)
	os.WriteFile(filepath.Join(pfx, "drive_c/Program Files/Player/player.exe"), []byte("MZ"), 0o644)
	os.WriteFile(filepath.Join(pfx, "drive_c/Program Files/Player/tool.exe"), []byte("MZ"), 0o644)
	conf, _ := os.ReadFile(filepath.Join(files, "share/cellar/cellar.toml"))
	os.WriteFile(filepath.Join(data, "cellar.toml"), conf, 0o644)
	os.WriteFile(filepath.Join(data, "package.toml"), conf, 0o644)

	p, ok := Lookup(r, id, "en")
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
