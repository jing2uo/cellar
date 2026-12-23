package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
printf '%s\n' "$*" >>"$CELLAR_TEST_CALLS"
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
	return p.cellarEnv(map[string]string{"CELLAR_PACKAGE": p.app, "CELLAR_PACKAGE_ID": pkgID, "CELLAR_HOME": p.data}, stdin, args...)
}

// cellarEnv is cellar with these of the three variables (an empty value
// leaves one out).
func (p *pkg) cellarEnv(vars map[string]string, stdin string, args ...string) (string, string, int) {
	p.t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = []string{"CELLAR_TEST_MAIN=1", "PATH=" + os.Getenv("PATH"), "HOME=" + p.home, "LANG=C.UTF-8",
		"XDG_DATA_HOME=" + filepath.Join(p.home, ".local/share"), "XDG_CONFIG_HOME=" + filepath.Join(p.home, ".config"),
		"CELLAR_TEST_CALLS=" + p.calls}
	for k, v := range vars {
		if v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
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

// initPrefix makes the prefix as the package's first launch leaves it,
// with the fake runner's Wine recorded (wine: the version, "" for none).
func (p *pkg) initPrefix(wine string) {
	p.t.Helper()
	pfx := filepath.Join(p.data, "pfx")
	for _, d := range []string{"dosdevices", "drive_c/windows/Fonts", "drive_c/Program Files/Player"} {
		os.MkdirAll(filepath.Join(pfx, d), 0o755)
	}
	os.Symlink("../drive_c", filepath.Join(pfx, "dosdevices/c:"))
	os.WriteFile(filepath.Join(pfx, "system.reg"), nil, 0o644)
	os.WriteFile(filepath.Join(pfx, "user.reg"), nil, 0o644)
	if wine != "" {
		rn := filepath.Join(filepath.Dir(p.home), "wine")
		st := &store.State{Runner: rn, Wine: wine}
		if err := (&store.Prefix{Dir: p.data}).SaveState(st); err != nil {
			p.t.Fatal(err)
		}
	}
	// The package's cellar.toml is copied in on first sight.
	if _, _, code := p.cellar("", "config", "--json"); code != 0 {
		p.t.Fatal("config")
	}
}

func TestOutsideRun(t *testing.T) {
	p := newPkg(t, playerToml)
	p.initPrefix("")
	pfx := filepath.Join(p.data, "pfx")
	for _, args := range [][]string{{"run"}, {"run", "player"}, {"run", "--exe", `C:\Program Files\Player\player.exe`},
		{"run", "--exe", `c:/program files/player/PLAYER.EXE`}, {"run", "--exe", filepath.Join(pfx, "drive_c/Program Files/Player/player.exe")}} {
		if _, errOut, code := p.cellar("", args...); code == 0 || !strings.Contains(errOut, "own launcher") {
			t.Errorf("%q: exit %d, %s", args, code, errOut)
		}
	}
	if strings.Contains(p.wineCalls(), "player.exe") {
		t.Fatalf("the app ran: %s", p.wineCalls())
	}
	// A Wine tool and another program in C: run from here (applying first,
	// the installer left out).
	for _, exe := range []string{"winecfg", `C:\Program Files\Player\uninstall.exe`} {
		if _, errOut, code := p.cellar("", "run", "--exe", exe); code != 0 {
			t.Fatalf("run --exe %s: exit %d\n%s", exe, code, errOut)
		}
	}
	calls := p.wineCalls()
	if !strings.Contains(calls, "winecfg") || !strings.Contains(calls, `uninstall.exe`) || strings.Contains(calls, "player-setup") || strings.Contains(calls, "wineboot") {
		t.Errorf("wine calls:\n%s", calls)
	}
}

// The package never set its prefix up: from outside nothing makes it.
func TestOutsideNoPrefix(t *testing.T) {
	p := newPkg(t, playerToml)
	out, _, code := p.cellar("", "plan", "--json")
	var pl struct {
		Changes []struct {
			Op       string `json:"op"`
			Deferred bool   `json:"deferred"`
			Note     string `json:"note"`
		} `json:"changes"`
		Idle bool `json:"needs_idle"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &pl) != nil || len(pl.Changes) < 2 || pl.Changes[0].Op != "init" || pl.Idle {
		t.Fatalf("plan: %s", out)
	}
	for _, c := range pl.Changes {
		if !c.Deferred || c.Note == "" {
			t.Errorf("not deferred: %+v", c)
		}
	}
	// apply runs wine: refused, with the way out.
	out, errOut, code := p.cellar("", "apply", "--json-lines")
	ls := parseLines(t, out)
	if code != 1 || len(ls) != 1 || !strings.Contains(string(ls[0]["error"]), "start it once") {
		t.Fatalf("apply: exit %d\n%s\n%s", code, out, errOut)
	}
	// A setting is saved, for the first launch to apply.
	if _, errOut, code := p.cellar("", "config", "dpi=120"); code != 0 || !strings.Contains(errOut, "when it first starts") {
		t.Errorf("config: exit %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(p.data, "cellar.toml")); !strings.Contains(string(b), "dpi = 120") {
		t.Errorf("not saved:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(p.data, "pfx")); err == nil {
		t.Error("prefix made")
	}
	if _, err := os.Stat(filepath.Join(p.data, "state.json")); err == nil {
		t.Error("state recorded")
	}
	if calls := strings.TrimSpace(strings.ReplaceAll(p.wineCalls(), "--version", "")); calls != "" {
		t.Errorf("wine ran: %s", calls)
	}
	if _, errOut, code := p.cellar("", "run", "--exe", "winecfg"); code == 0 || !strings.Contains(errOut, "start it once") {
		t.Errorf("run --exe: exit %d %s", code, errOut)
	}
}

// A Wine other than the one the prefix was applied with: the package's
// to take up.
func TestOutsideUpdateDeferred(t *testing.T) {
	p := newPkg(t, playerToml)
	p.initPrefix("wine-8.0-old")
	out, _, _ := p.cellar("", "plan", "--json")
	if !strings.Contains(out, `"op": "update"`) || !strings.Contains(out, `"note": "the app updates its prefix`) {
		t.Fatalf("plan:\n%s", out)
	}
	if out, errOut, code := p.cellar("", "apply", "--json-lines"); code != 0 {
		t.Fatalf("apply: %d\n%s\n%s", code, out, errOut)
	}
	if strings.Contains(p.wineCalls(), "wineboot") {
		t.Errorf("wineboot ran:\n%s", p.wineCalls())
	}
	st, _ := (&store.Prefix{Dir: p.data}).State()
	if st.Wine != "wine-8.0-old" || st.Hash == "" {
		t.Errorf("state %+v", st)
	}
	if out, _, _ := p.cellar("", "plan", "--json"); !strings.Contains(out, `"op": "update"`) {
		t.Errorf("update no longer pending:\n%s", out)
	}
}

func TestOutsideApplyJSONLines(t *testing.T) {
	p := newPkg(t, playerToml)
	p.initPrefix("")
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
	p.initPrefix("")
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
	// "auto" is kept as it is: the size is worked out at every launch.
	if _, errOut, code := p.cellar(`{"runner": "`+st.Runner+`", "virtual_desktop": "auto"}`, "config", "--settings-json", "-", "--no-apply"); code != 0 {
		t.Errorf("auto: %s", errOut)
	}
	if toml, _ := os.ReadFile(filepath.Join(p.data, "cellar.toml")); !bytes.Contains(toml, []byte(`virtual_desktop = "auto"`)) {
		t.Errorf("auto not kept:\n%s", toml)
	}
	p.cellar(string(b), "config", "--settings-json", "-", "--no-apply")
	// Bad input is refused whole.
	for _, in := range []string{`{"dpi": 144, "colour": "red"}`, `{"font_sets": ["nope"]}`, `{"virtual_desktop": "big"}`, `not json`,
		// One object only: what follows is not ignored.
		`{"runner": "` + st.Runner + `"}{"locale": "ja_JP"}`, `{"runner": "` + st.Runner + `"} trailing`, `{"runner": "` + st.Runner + `"`} {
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

// What is not about the package's prefix is refused from outside.
// Only what manages the package's prefix runs from outside it.
func TestOutsideRefused(t *testing.T) {
	p := newPkg(t, playerToml)
	for _, args := range [][]string{{"new", "x"}, {"create", "x"}, {"import", "bottles", "--list"}, {"import", "cellar", "--list"},
		{"runner", "install", "kron4ek"}, {"runner", "rm", "x"}, {"runner", "available"}, {"runner"}, {"rm", "--yes", "x"}, {"desktop"},
		{"extract"}, {"gui"}} {
		_, errOut, code := p.cellar("", args...)
		if code != 1 || !strings.Contains(errOut, "not for a package's prefix") {
			t.Errorf("%q: exit %d %s", args, code, errOut)
		}
	}
	if _, errOut, code := p.cellar("", "edit"); code != 1 || !strings.Contains(errOut, "--from") {
		t.Errorf("edit: exit %d %s", code, errOut)
	}
	// The refusal as --json asks.
	out, _, _ := p.cellar("", "runner", "install", "kron4ek", "--json")
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(out), &e) != nil || !strings.Contains(e.Error, "not for a package's prefix") {
		t.Errorf("json: %s", out)
	}
	if _, err := os.Stat(filepath.Join(p.data, "prefixes")); err == nil {
		t.Error("a prefix made in the package's data")
	}
	for _, args := range [][]string{{"version"}, {"list", "--json"}, {"fonts", "list", "--json"}, {"runner", "list", "--json"}, {"runner", "update", "--json"}} {
		if _, errOut, code := p.cellar("", args...); code != 0 {
			t.Errorf("%q: %s", args, errOut)
		}
	}
}

// The variables wrong: the error as --json / --json-lines ask, though no
// command parsed its flags yet.
func TestEnvErrorJSON(t *testing.T) {
	p := newPkg(t, playerToml)
	for _, tc := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{"CELLAR_PACKAGE": p.app, "CELLAR_PACKAGE_ID": pkgID}, "missing: CELLAR_HOME"},
		{map[string]string{"CELLAR_PACKAGE": p.app, "CELLAR_PACKAGE_ID": "not an id", "CELLAR_HOME": p.data}, "bad app id"},
		{map[string]string{"CELLAR_PACKAGE": t.TempDir(), "CELLAR_PACKAGE_ID": pkgID, "CELLAR_HOME": p.data}, "not a cellar package"},
	} {
		out, _, code := p.cellarEnv(tc.vars, "", "list", "--json")
		var e struct {
			Error string `json:"error"`
		}
		if code != 1 || json.Unmarshal([]byte(out), &e) != nil || !strings.Contains(e.Error, tc.want) {
			t.Errorf("--json %v: exit %d %q", tc.vars, code, out)
		}
		out, _, code = p.cellarEnv(tc.vars, "", "apply", "--json-lines")
		if ls := parseLines(t, out); code != 1 || len(ls) != 1 || !strings.Contains(string(ls[0]["error"]), tc.want) {
			t.Errorf("--json-lines %v: exit %d %q", tc.vars, code, out)
		}
	}
}

func TestEditFrom(t *testing.T) {
	p := newPkg(t, playerToml)
	p.initPrefix("")
	conf := filepath.Join(p.data, "cellar.toml")
	old, _ := os.ReadFile(conf)
	text := "dpi = 144\n" + string(old)
	out, errOut, code := p.cellar(text, "edit", "--from", "-", "--no-apply", "--json")
	var res struct {
		Config string          `json:"config"`
		Plan   json.RawMessage `json:"plan"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || res.Config != conf || string(res.Plan) != "null" {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if b, _ := os.ReadFile(conf); string(b) != text {
		t.Errorf("saved:\n%s", b)
	}
	// Not saved: a file that does not load, a runner changed.
	for _, bad := range []string{"dpi = [\n", strings.Replace(text, "runner = ", "runner = \"system\"\n#", 1)} {
		if _, _, code := p.cellar(bad, "edit", "--from", "-", "--no-apply"); code == 0 {
			t.Errorf("saved %q", bad)
		}
		if b, _ := os.ReadFile(conf); string(b) != text {
			t.Errorf("changed:\n%s", b)
		}
	}
	// Saved and applied, with its progress.
	path := filepath.Join(t.TempDir(), "new.toml")
	os.WriteFile(path, []byte(strings.Replace(text, "dpi = 144", "dpi = 120", 1)), 0o644)
	out, errOut, code = p.cellar("", "edit", "--from", path, "--json-lines")
	ls := parseLines(t, out)
	if code != 0 || len(ls) < 2 || ls[len(ls)-1]["result"] == nil || !strings.Contains(out, "LogPixels") {
		t.Errorf("apply: exit %d\n%s\n%s", code, out, errOut)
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

// A package's launcher takes a first --dialog for run; the rest, --dialog
// or not, are files.
func TestLauncherArgs(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{nil, []string{"--"}},
		{[]string{"a.txt"}, []string{"--", "a.txt"}},
		{[]string{"--dialog"}, []string{"--dialog", "--"}},
		{[]string{"--dialog", "a.txt", "--dialog"}, []string{"--dialog", "--", "a.txt", "--dialog"}},
		{[]string{"a.txt", "--dialog"}, []string{"--", "a.txt", "--dialog"}},
		{[]string{"--json"}, []string{"--", "--json"}},
	} {
		if got := launcherArgs(c.in); strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}

// The processes under cellar: a child and its child, not the one kept.
func TestDescendants(t *testing.T) {
	sh := exec.Command("sh", "-c", "sleep 30 & wait")
	keep := exec.Command("sleep", "30")
	for _, c := range []*exec.Cmd{sh, keep} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Process.Kill()
	}
	var got []int
	for i := 0; i < 50 && len(got) < 2; i++ {
		time.Sleep(20 * time.Millisecond)
		got = descendants(os.Getpid(), keep.Process.Pid)
	}
	if len(got) != 2 || got[0] != sh.Process.Pid && got[1] != sh.Process.Pid {
		t.Errorf("descendants %v (sh %d, kept %d)", got, sh.Process.Pid, keep.Process.Pid)
	}
	for _, p := range got {
		if p == keep.Process.Pid {
			t.Errorf("kept %d listed", p)
		}
	}
	signalAll(got, syscall.SIGKILL)
	sh.Wait()
}
