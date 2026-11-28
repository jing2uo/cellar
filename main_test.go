package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/internal/appmgr"
	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/store"
)

// The test binary is cellar itself when run with CELLAR_TEST_MAIN=1, so
// the commands run as a package's cellar does, from outside the package.
func TestMain(m *testing.M) {
	if os.Getenv("CELLAR_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeWine is a runner that records its calls; wineboot makes the prefix's
// skeleton, as far as apply looks.
const fakeWine = `#!/bin/sh
echo "$*" >>"$CELLAR_TEST_CALLS"
case "$1" in
--version) echo wine-9.0-fake ;;
wineboot)
	mkdir -p "$WINEPREFIX/dosdevices" "$WINEPREFIX/drive_c/windows/Fonts"
	ln -sfn ../drive_c "$WINEPREFIX/dosdevices/c:"
	ln -sfn / "$WINEPREFIX/dosdevices/z:"
	touch "$WINEPREFIX/system.reg" "$WINEPREFIX/user.reg" ;;
esac
exit 0
`

type pkg struct {
	t                      *testing.T
	app, data, home, calls string
}

const pkgID = "com.example.Player"

// newPkg is a package's deploy tree seen from outside (its /app, its
// extra-data) and its data directory; RUNNER in toml is the fake runner.
func newPkg(t *testing.T, toml string) *pkg {
	t.Helper()
	root := t.TempDir()
	p := &pkg{t: t, app: filepath.Join(root, "deploy/files"), home: filepath.Join(root, "home"), calls: filepath.Join(root, "calls")}
	p.data = filepath.Join(p.home, ".var/app", pkgID, "data/cellar")
	rn := filepath.Join(root, "wine")
	os.MkdirAll(filepath.Join(rn, "bin"), 0o755)
	os.WriteFile(filepath.Join(rn, "bin/wine"), []byte(fakeWine), 0o755)
	os.WriteFile(filepath.Join(rn, "bin/wineserver"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	os.MkdirAll(filepath.Join(p.app, "share/cellar"), 0o755)
	os.MkdirAll(filepath.Join(p.app, "extra"), 0o755)
	os.MkdirAll(p.data, 0o755)
	os.WriteFile(filepath.Join(p.app, "share/cellar/cellar.toml"), []byte(strings.ReplaceAll(toml, "RUNNER", rn)), 0o644)
	os.WriteFile(filepath.Join(p.app, "extra/player-setup.exe"), []byte("MZ installer"), 0o644)
	return p
}

const playerToml = `runner = "RUNNER"
locale = "en_US"
font_sets = []

[install]
source = "player-setup.exe"
method = "run"
args = ["/S"]

[[apps]]
id = "player"
name = "Player"
exe = 'C:\Program Files\Player\player.exe'
`

// cellar runs a command with only what Cellar would set.
func (p *pkg) cellar(stdin string, args ...string) (string, string, int) {
	p.t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = []string{"CELLAR_TEST_MAIN=1", "PATH=" + os.Getenv("PATH"), "HOME=" + p.home, "LANG=C.UTF-8",
		"XDG_DATA_HOME=" + filepath.Join(p.home, ".local/share"), "XDG_CONFIG_HOME=" + filepath.Join(p.home, ".config"),
		"CELLAR_PACKAGE=" + p.app, "CELLAR_PACKAGE_ID=" + pkgID, "CELLAR_HOME=" + p.data, "CELLAR_TEST_CALLS=" + p.calls}
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		p.t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func (p *pkg) wineCalls() string {
	b, _ := os.ReadFile(p.calls)
	return string(b)
}

// parseLines parses --json-lines output: every line one object.
func parseLines(t *testing.T, out string) []map[string]json.RawMessage {
	t.Helper()
	var ls []map[string]json.RawMessage
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not a JSON line: %q", l)
		}
		ls = append(ls, m)
	}
	return ls
}

func TestOutsideRun(t *testing.T) {
	p := newPkg(t, playerToml)
	for _, args := range [][]string{{"run"}, {"run", "player"}, {"run", "--exe", `C:\Program Files\Player\player.exe`}} {
		if _, errOut, code := p.cellar("", args...); code == 0 || !strings.Contains(errOut, "own launcher") {
			t.Errorf("%q: exit %d, %s", args, code, errOut)
		}
	}
	if strings.Contains(p.wineCalls(), "player") {
		t.Fatalf("the app ran: %s", p.wineCalls())
	}
	// A Wine tool runs from here (applying first, the installer left out).
	if _, errOut, code := p.cellar("", "run", "--exe", "winecfg"); code != 0 {
		t.Fatalf("run --exe winecfg: exit %d\n%s", code, errOut)
	}
	calls := p.wineCalls()
	if !strings.Contains(calls, "wineboot -i") || !strings.Contains(calls, "winecfg") || strings.Contains(calls, "player-setup") {
		t.Errorf("wine calls:\n%s", calls)
	}
}

func TestOutsideApplyJSONLines(t *testing.T) {
	p := newPkg(t, playerToml)
	out, errOut, code := p.cellar("", "apply", "--json-lines")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	ls := parseLines(t, out)
	for _, l := range ls[:len(ls)-1] {
		if _, ok := l["step"]; !ok || len(l) != 1 {
			t.Errorf("progress line %v", l)
		}
	}
	var res struct {
		Result struct {
			Changes []struct {
				Op       string `json:"op"`
				Name     string `json:"name"`
				Deferred bool   `json:"deferred"`
				Note     string `json:"note"`
			} `json:"changes"`
		} `json:"result"`
	}
	last, _ := json.Marshal(ls[len(ls)-1])
	if err := json.Unmarshal(last, &res); err != nil || len(ls[len(ls)-1]) != 1 {
		t.Fatalf("last line %s", last)
	}
	install := false
	for _, c := range res.Result.Changes {
		if c.Op == "install" {
			install = c.Deferred && c.Name == "run" && c.Note != ""
		}
	}
	if !install {
		t.Errorf("no deferred install in %s", last)
	}
	if !strings.Contains(out, `"step":"install: installs on the app's next launch"`) {
		t.Errorf("no step for the install:\n%s", out)
	}
	if strings.Contains(p.wineCalls(), "player-setup") {
		t.Errorf("installer ran:\n%s", p.wineCalls())
	}
	// Applied, the installer still pending for the package to run.
	st, err := (&store.Prefix{Dir: p.data}).State()
	if err != nil || st.Hash == "" || strings.HasPrefix(st.Hash, "partial:") || st.Install != "" {
		t.Errorf("state %+v %v", st, err)
	}
	out, _, _ = p.cellar("", "plan", "--json")
	if !strings.Contains(out, `"deferred": true`) || !strings.Contains(out, `"needs_idle": false`) {
		t.Errorf("plan after:\n%s", out)
	}
}

func TestJSONLinesError(t *testing.T) {
	p := newPkg(t, strings.Replace(playerToml, `runner = "RUNNER"`, `runner = "/no/such/wine"`, 1))
	out, _, code := p.cellar("", "apply", "--json-lines")
	ls := parseLines(t, out)
	if code != 1 || len(ls) != 1 || ls[0]["error"] == nil {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestOutsideRunnerRefused(t *testing.T) {
	p := newPkg(t, playerToml)
	conf := filepath.Join(p.data, "cellar.toml")
	if _, errOut, code := p.cellar("", "config", "runner=system", "--no-apply"); code == 0 || !strings.Contains(errOut, "runner") {
		t.Errorf("config runner=: exit %d %s", code, errOut)
	}
	before, _ := os.ReadFile(conf)
	st, _ := config.ReadSettings(conf)
	st.Runner = "system"
	b, _ := json.Marshal(st)
	if _, errOut, code := p.cellar(string(b), "config", "--settings-json", "-", "--no-apply"); code == 0 || !strings.Contains(errOut, "runner") {
		t.Errorf("--settings-json runner: exit %d %s", code, errOut)
	}
	if after, _ := os.ReadFile(conf); !bytes.Equal(before, after) {
		t.Errorf("written:\n%s", after)
	}
}

// Inside the package as well: the runner is the package's.
func TestPackagedRunnerKept(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(conf, []byte("locale = \"en_US\"\n"), 0o644)
	p := &store.Prefix{Dir: filepath.Dir(conf), Config: conf, Packaged: true}
	old, _ := config.ReadSettings(conf)
	st := old
	st.Runner = "wine-ge"
	if err := checkSettings(p, old, &st); err != appmgr.ErrPackageRunner {
		t.Errorf("settings: %v", err)
	}
	if err := appmgr.SaveConfig("/bin/cellar", p, "runner = \"wine-ge\"\nlocale = \"en_US\"\n"); err != appmgr.ErrPackageRunner {
		t.Errorf("save config: %v", err)
	}
	if err := appmgr.SaveConfig("/bin/cellar", p, "locale = \"ja_JP\"\n"); err != nil {
		t.Errorf("save config without runner change: %v", err)
	}
}

func TestSettingsJSON(t *testing.T) {
	p := newPkg(t, playerToml)
	out, _, code := p.cellar("", "config", "--json")
	var st config.Settings
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil || st.Locale != "en_US" {
		t.Fatalf("config --json: %d %s", code, out)
	}
	// What the GUI sends back: the whole of it.
	st.DPI, st.Locale, st.VirtualDesktop, st.FontSets = 144, "ja_JP", "1280x720", []string{"cjk"}
	b, _ := json.Marshal(st)
	out, errOut, code := p.cellar(string(b), "config", "--settings-json", "-", "--no-apply", "--json")
	var res struct {
		Settings config.Settings `json:"settings"`
		Plan     json.RawMessage `json:"plan"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if res.Settings.DPI != 144 || res.Settings.Locale != "ja_JP" || res.Settings.VirtualDesktop != "1280x720" || string(res.Plan) != "null" {
		t.Errorf("result %s", out)
	}
	toml, _ := os.ReadFile(filepath.Join(p.data, "cellar.toml"))
	for _, want := range []string{"dpi = 144", `locale = "ja_JP"`, `virtual_desktop = "1280x720"`, `font_sets = ["cjk"]`, "[install]", "[[apps]]"} {
		if !bytes.Contains(toml, []byte(want)) {
			t.Errorf("cellar.toml lacks %s:\n%s", want, toml)
		}
	}
	// Bad input is refused whole.
	for _, in := range []string{`{"dpi": 144, "colour": "red"}`, `{"font_sets": ["nope"]}`, `{"virtual_desktop": "big"}`, `not json`} {
		if _, _, code := p.cellar(in, "config", "--settings-json", "-", "--no-apply"); code == 0 {
			t.Errorf("took %s", in)
		}
	}
	// Saved and applied, as the GUI's dialog does, with its progress.
	st.DPI = 120
	b, _ = json.Marshal(st)
	out, errOut, code = p.cellar(string(b), "config", "--settings-json", "-", "--json-lines")
	if code != 0 {
		t.Fatalf("apply: exit %d\n%s\n%s", code, out, errOut)
	}
	ls := parseLines(t, out)
	var last struct {
		Result struct {
			Settings config.Settings `json:"settings"`
			Plan     struct {
				Prefix string `json:"prefix"`
			} `json:"plan"`
		} `json:"result"`
	}
	lb, _ := json.Marshal(ls[len(ls)-1])
	if json.Unmarshal(lb, &last) != nil || last.Result.Settings.DPI != 120 || last.Result.Plan.Prefix != pkgID || len(ls) < 2 {
		t.Errorf("lines:\n%s", out)
	}
}

func TestOutsideList(t *testing.T) {
	p := newPkg(t, playerToml)
	out, errOut, code := p.cellar("", "list", "--json")
	var rows []listRow
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	r := rows[0]
	if r.Name != pkgID || r.ID != pkgID || !r.Packaged || r.Running || r.Version == "" || r.State != "new" ||
		len(r.AppRows) != 1 || r.AppRows[0].Name != "Player" || r.Config != filepath.Join(p.data, "cellar.toml") {
		t.Errorf("row %+v", r)
	}
}
