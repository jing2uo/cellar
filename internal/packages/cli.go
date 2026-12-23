package packages

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/winapp"
)

// ErrNotLaunched: the package has no prefix of the user's to manage yet.
var ErrNotLaunched = errors.New("the app has not been started yet: start it once from the app menu")

// Command is the package's cellar with args, pointed at the package from
// outside it: Cellar's environment, less what would point it elsewhere
// (Cellar's own CELLAR_HOME above all), plus the three variables.
func (p *Package) Command(args ...string) *exec.Cmd { return p.command(p.CLI, args...) }

// command is Command for another cellar than the package's.
func (p *Package) command(cli string, args ...string) *exec.Cmd {
	cmd := exec.Command(cli, args...)
	cmd.Env = cliEnv(os.Environ(), p)
	return cmd
}

func cliEnv(environ []string, p *Package) []string {
	out := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == "CELLAR_HOME" || k == "CELLAR_PACKAGE" || k == "CELLAR_PACKAGE_ID" || k == "CELLAR_EXTRA"
	})
	return append(out, "CELLAR_PACKAGE="+p.Files, "CELLAR_PACKAGE_ID="+p.ID, "CELLAR_HOME="+p.Data)
}

// usable refuses what has no cellar to run, or nothing to run it on.
func (p *Package) usable() error {
	switch {
	case p.State == Orphan:
		return fmt.Errorf("%s is no longer installed", p.ID)
	case p.Error != "":
		return errors.New(p.Error)
	case p.State == NotLaunched:
		return ErrNotLaunched
	}
	return nil
}

// cliError is a failed run's message: the {"error"} it printed, else its
// stderr.
func cliError(err error, stdout, stderr []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	for _, l := range bytes.Split(bytes.TrimSpace(stdout), []byte("\n")) {
		if json.Unmarshal(l, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
	}
	if json.Unmarshal(stdout, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	if s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(stderr)), "cellar:")); s != "" {
		return errors.New(s)
	}
	return err
}

// run runs the cellar with --json and decodes what it prints into out (nil:
// output not wanted); stdin, if any, is its input.
func (p *Package) run(out any, stdin []byte, args ...string) error {
	return p.runWith(p.CLI, out, stdin, args...)
}

func (p *Package) runWith(cli string, out any, stdin []byte, args ...string) error {
	if err := p.usable(); err != nil {
		return err
	}
	cmd := p.command(cli, append(args, "--json")...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		return cliError(err, stdout.Bytes(), stderr.Bytes())
	}
	if out == nil || stdout.Len() == 0 {
		return nil
	}
	if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
		return fmt.Errorf("%s %s: %w", cli, args[0], err)
	}
	return nil
}

// lines runs the cellar with --json-lines, handing each step to log, and
// decodes its result into out. What it says on stderr (a package update
// merged, say) goes to log too.
func (p *Package) lines(log func(string), out any, stdin []byte, args ...string) error {
	if err := p.usable(); err != nil {
		return err
	}
	cmd := p.Command(append(args, "--json-lines")...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	var result json.RawMessage
	var failed error
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var l struct {
			Step   *string         `json:"step"`
			Result json.RawMessage `json:"result"`
			Error  *string         `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch {
		case l.Step != nil:
			log(*l.Step)
		case l.Error != nil:
			failed = errors.New(*l.Error)
		case l.Result != nil:
			result = l.Result
		}
	}
	if err := cmd.Wait(); err != nil {
		if failed != nil {
			return failed
		}
		return cliError(err, nil, stderr.Bytes())
	}
	for _, s := range strings.Split(stderr.String(), "\n") {
		if s = strings.TrimSpace(s); s != "" {
			log(strings.TrimSpace(strings.TrimPrefix(s, "cellar:")))
		}
	}
	if out != nil && result != nil {
		return json.Unmarshal(result, out)
	}
	return nil
}

// Row is the package's prefix as `list --json` gives it.
type Row struct {
	Name   string `json:"name"`
	Runner string `json:"runner"`
	// RunnerTarget: the release a runner following a source stands for
	// (runner = "soda"); "" otherwise, or from a cellar too old to follow.
	RunnerTarget string       `json:"runner_target"`
	Locale       string       `json:"locale"`
	Fonts        []string     `json:"font_sets"`
	CorePack     string       `json:"core_pack"`
	State        string       `json:"state"`
	AppRows      []RowApp     `json:"app_rows"`
	Config       string       `json:"config"`
	LastRun      *launch.Meta `json:"last_run"`
	Running      bool         `json:"running"`
	Version      string       `json:"version"`
	Error        string       `json:"error"`
}

type RowApp struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Exe  string   `json:"exe"`
	Args []string `json:"args,omitempty"`
	Icon string   `json:"icon"` // a file
}

// Row asks the package's cellar for its prefix, and fills in p's Running
// and Version.
func (p *Package) Row() (*Row, error) {
	var rows []Row
	if err := p.run(&rows, nil, "list"); err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("%s list: %d prefixes, want the package's one", p.CLI, len(rows))
	}
	p.Running, p.Version = rows[0].Running, rows[0].Version
	return &rows[0], nil
}

// UpdateRunner has the package's cellar bring the source its runner
// follows to the newest release (cellar runner update): the download goes
// into the package's own runners, which the app takes up when next
// started. Lines go to log, the download's share to progress; canceling
// ctx stops it, and the package's cellar cleans up after itself.
func (p *Package) UpdateRunner(ctx context.Context, log func(string), progress func(float64)) error {
	if err := p.usable(); err != nil {
		return err
	}
	cmd := p.Command("runner", "update")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			cmd.Process.Signal(syscall.SIGTERM)
		case <-stop:
		}
	}()
	var last string
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		l := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "cellar:"))
		if pc, ok := strings.CutSuffix(l, "%"); ok {
			if n, err := strconv.Atoi(pc); err == nil {
				progress(float64(n) / 100)
				continue
			}
		}
		if l != "" {
			last = l
			log(l)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if last != "" {
			return errors.New(last)
		}
		return err
	}
	return nil
}

func (p *Package) Plan() (*reconcile.Plan, error) {
	pl := &reconcile.Plan{}
	return pl, p.run(pl, nil, "plan")
}

// Apply applies, telling its steps to log.
func (p *Package) Apply(log func(string)) (*reconcile.Plan, error) {
	pl := &reconcile.Plan{}
	return pl, p.lines(log, pl, nil, "apply")
}

func (p *Package) Settings() (config.Settings, error) {
	var st config.Settings
	return st, p.run(&st, nil, "config")
}

// SaveSettings writes them, as the GUI's dialog does; the page applies
// after. A changed runner is refused by the package's cellar.
func (p *Package) SaveSettings(st config.Settings) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return p.run(nil, b, "config", "--settings-json", "-", "--no-apply")
}

// SaveConfig replaces cellar.toml if it loads (and keeps the runner); the
// page applies after.
func (p *Package) SaveConfig(text string) error {
	return p.run(nil, []byte(text), "edit", "--from", "-", "--no-apply")
}

type Deps struct {
	Want      []string `json:"want"`
	Installed []string `json:"installed"`
}

func (p *Package) Deps() (Deps, error) {
	var d Deps
	return d, p.run(&d, nil, "deps")
}

type CommonDep struct {
	Verb   string `json:"verb"`
	Note   string `json:"note"`
	NoteZh string `json:"note_zh"`
	Slow   bool   `json:"slow"`
}

func (p *Package) CommonDeps() ([]CommonDep, error) {
	var out []CommonDep
	return out, p.run(&out, nil, "deps", "common")
}

// Verbs is winetricks' list, as the package's winetricks has it.
func (p *Package) Verbs() ([]runner.Verb, error) {
	var out []runner.Verb
	return out, p.run(&out, nil, "deps", "search")
}

// SetDeps makes the package's list want: what left it is removed, what is
// new added; the page applies after.
func (p *Package) SetDeps(want []string) error {
	cur, err := p.Deps()
	if err != nil {
		return err
	}
	var add, rm []string
	for _, v := range want {
		if !slices.Contains(cur.Want, v) {
			add = append(add, v)
		}
	}
	for _, v := range cur.Want {
		if !slices.Contains(want, v) {
			rm = append(rm, v)
		}
	}
	if len(rm) > 0 {
		if err := p.run(nil, nil, append([]string{"deps", "rm"}, rm...)...); err != nil {
			return err
		}
	}
	if len(add) > 0 {
		return p.run(nil, nil, append([]string{"deps", "add", "--no-apply"}, add...)...)
	}
	return nil
}

func (p *Package) Runs() ([]launch.Meta, error) {
	out := []launch.Meta{}
	err := p.run(&out, nil, "logs", "--list")
	if out == nil {
		out = []launch.Meta{}
	}
	return out, err
}

// Log is a run's whole log, decoded by the package's cellar.
func (p *Package) Log(id string) (string, error) {
	var out struct {
		Tail []string `json:"tail"`
	}
	if err := p.run(&out, nil, "logs", "--run", id, "--tail", "0"); err != nil {
		return "", err
	}
	return strings.Join(out.Tail, "\n"), nil
}

func (p *Package) ClearRuns() error { return p.run(nil, nil, "logs", "--clear") }

func (p *Package) Discover() ([]winapp.Program, error) {
	out := []winapp.Program{}
	return out, p.run(&out, nil, "app", "discover")
}

// AddApp records a program as an app; it gives the app's id.
func (p *Package) AddApp(prog winapp.Program) (string, error) {
	args := []string{"app", "add", prog.Exe, "--name", prog.Name, "--args", prog.Args}
	if prog.Workdir != "" {
		args = append(args, "--workdir", prog.Workdir)
	}
	var a config.App
	if err := p.run(&a, nil, args...); err != nil {
		return "", err
	}
	return a.ID, nil
}

func (p *Package) RenameApp(id, name string) error {
	return p.run(nil, nil, "app", "rename", id, name)
}

// SetAppArgs sets an app's arguments from a Windows command line.
func (p *Package) SetAppArgs(id, cmdline string) error {
	return p.run(nil, nil, "app", "args", id, "--args="+cmdline)
}

func (p *Package) RemoveApp(id string) error { return p.run(nil, nil, "app", "rm", id) }

// Processes lists what runs in the prefix, through the package's agent
// while the package runs.
func (p *Package) Processes() ([]runner.Process, error) {
	out := []runner.Process{}
	err := p.run(&out, nil, "ps", "--all")
	if out == nil {
		out = []runner.Process{}
	}
	return out, err
}

func (p *Package) EndProcesses(pids []int) error {
	if len(pids) == 0 {
		return nil
	}
	args := []string{"kill"}
	for _, pid := range pids {
		args = append(args, fmt.Sprint(pid))
	}
	return p.run(nil, nil, args...)
}

func (p *Package) Kill() error { return p.run(nil, nil, "kill") }

func (p *Package) Blocked() ([]string, error) {
	out := []string{}
	return out, p.run(&out, nil, "block")
}

func (p *Package) Block(names []string, block bool) error {
	args := append([]string{"block"}, names...)
	if !block {
		args = append(args, "--rm")
	}
	return p.run(nil, nil, args...)
}

// Fonts is the package's font library, which its prefix uses.
type Fonts struct {
	Core  string             `json:"core"` // its default English core fonts
	Sets  []fonts.Status     `json:"sets"`
	Packs []fonts.PackStatus `json:"packs"`
}

// Fonts tells what the font sets would use with these core fonts ("": the
// package's default).
func (p *Package) Fonts(core string) (Fonts, error) {
	var f Fonts
	args := []string{"fonts", "list"}
	if core != "" {
		args = append(args, "--core", core)
	}
	return f, p.run(&f, nil, args...)
}

// GetFontPack downloads a pack into the package's library.
func (p *Package) GetFontPack(pack string, log func(string)) error {
	return p.lines(log, nil, nil, "fonts", "get", pack)
}

// Launch starts a program in the prefix (`run --exe`), detached, as the
// GUI's Launch does. A refusal (one of the package's apps, no prefix yet)
// comes at once; it is waited for a moment so that it can be shown.
func (p *Package) Launch(exe string) error {
	if err := p.usable(); err != nil {
		return err
	}
	cmd := p.Command("run", "--exe", exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	errs := &capped{max: 4096}
	cmd.Stderr = errs
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return cliError(err, nil, errs.Bytes())
		}
	case <-time.After(launchWait):
		go func() { <-done }()
	}
	return nil
}

// launchWait is how long Launch watches for a refusal.
var launchWait = 1500 * time.Millisecond

// capped keeps the first max bytes written to it.
type capped struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (c *capped) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.buf.Bytes())
}

var _ io.Writer = (*capped)(nil)

// RemoveData deletes what an uninstalled package left: its cellar data
// directory. Only an orphan's, checked again here.
func RemoveData(r Roots, id string) error {
	p, ok := Lookup(r, id, "")
	if !ok {
		return fmt.Errorf("no package %s", id)
	}
	if p.State != Orphan {
		return fmt.Errorf("%s is installed: its data goes with it", id)
	}
	return os.RemoveAll(p.Data)
}
