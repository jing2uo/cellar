// Package packagestest builds what tests of FlatPark package management
// need: flatpak installations with wine packages in them, laid out as
// flatpak deploys them, and a cellar to be such a package's own.
package packagestest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Install lays out an app as flatpak deploys it under root:
// <id>/current -> x86_64/stable, stable/active -> <commit>, files/ inside.
// With toml it is a wine package. It returns files, the app's /app.
func Install(t testing.TB, root, id, toml string) string {
	t.Helper()
	branch := filepath.Join(root, id, "x86_64", "stable")
	files := filepath.Join(branch, "0123abcd", "files")
	os.MkdirAll(files, 0o755)
	os.Symlink("0123abcd", filepath.Join(branch, "active"))
	os.Symlink("x86_64/stable", filepath.Join(root, id, "current"))
	if toml != "" {
		os.MkdirAll(filepath.Join(files, "share/cellar"), 0o755)
		os.WriteFile(filepath.Join(files, "share/cellar/cellar.toml"), []byte(toml), 0o644)
	}
	return files
}

var (
	buildOnce sync.Once
	builtDir  string
	built     string
	buildErr  error
)

// CLI is cellar's CLI built from this tree (as `make cli`), once per test
// binary; Cleanup removes it. A test that cannot build it is skipped.
func CLI(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		_, here, _, _ := runtime.Caller(0)
		root := filepath.Join(filepath.Dir(here), "..", "..", "..")
		if builtDir, buildErr = os.MkdirTemp("", "cellar-cli-"); buildErr != nil {
			return
		}
		built = filepath.Join(builtDir, "cellar")
		cmd := exec.Command("go", "build", "-tags", "nogui", "-o", built, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = err
			t.Log(string(out))
		}
	})
	if buildErr != nil {
		t.Skip("cannot build cellar:", buildErr)
	}
	return built
}

// Cleanup removes what CLI built; call it from TestMain.
func Cleanup() {
	if builtDir != "" {
		os.RemoveAll(builtDir)
	}
}

// Wine is a runner that records its calls in <dir>/calls; wineboot makes
// the skeleton apply looks at.
const Wine = `#!/bin/sh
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

// PlayerID is Player's app id.
const PlayerID = "com.example.Player"

// PlayerToml is Player's cellar.toml; RUNNER is the fake runner.
const PlayerToml = `runner = "RUNNER"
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

// Player installs a wine package under userRoot with cellar (CLI) as its
// own and Wine as its runner, launched once: its data under dataRoot, its
// prefix set up, its program in place. It keeps the real cellar off the
// user's own files (HOME and friends point into the test) and away from
// the network (a winetricks stand-in on PATH). It returns its data dir.
func Player(t *testing.T, cli, userRoot, dataRoot string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local/share"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("DISPLAY", "")
	t.Setenv("CELLAR_HOME", filepath.Join(home, "cellar-own")) // Cellar's: must not reach the package's cellar
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "winetricks"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	wine := filepath.Join(t.TempDir(), "wine")
	os.MkdirAll(filepath.Join(wine, "bin"), 0o755)
	os.WriteFile(filepath.Join(wine, "bin/wine"), []byte(Wine), 0o755)
	os.WriteFile(filepath.Join(wine, "bin/wineserver"), []byte("#!/bin/sh\nexit 0\n"), 0o755)

	files := Install(t, userRoot, PlayerID, strings.ReplaceAll(PlayerToml, "RUNNER", wine))
	os.MkdirAll(filepath.Join(files, "extra"), 0o755)
	b, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(files, "extra/cellar"), b, 0o755)
	os.WriteFile(filepath.Join(files, "extra/player-setup.exe"), []byte("MZ"), 0o644)

	data := filepath.Join(dataRoot, PlayerID, "data/cellar")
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
	return data
}
