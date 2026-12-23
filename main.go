// cellar manages Wine prefixes from declarative cellar.toml files.
//
// Every command takes --json for machine (and AI) consumption. Inside a
// FlatPark wine package (packaged mode) the prefix argument is omitted:
// `cellar run [app]`.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jing2uo/cellar/internal/appmgr"
	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/desktop"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/importer"
	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/packages"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/internal/winapp"
)

var version = "dev"

const usage = `cellar - Wine prefixes from cellar.toml

  cellar new <prefix> [--runner R] [--locale zh_CN] [--fonts core,cjk,scripts|all|none] [--corefonts microsoft|liberation]
                     [--addons gecko,mono] [--no-apply]
                                     (alias: create; fonts default: core, plus cjk for a CJK region;
                                     then applies: wineboot and fonts)
  cellar list
  cellar rm <prefix> [--yes]         delete it and everything installed in it
  cellar mv <prefix> <new-name> [--yes]   rename it: its directory moves, its launchers follow;
                                     nothing may run in it
  cellar inspect <prefix>            effective config, defaults merged in
  cellar plan <prefix> [--force]     what apply would change
  cellar apply <prefix> [--force] [--kill] [--dialog]
                                     --kill: end what runs in it first, if a step needs that;
                                     --dialog: show it in a window, as run --dialog (for a
                                     launcher script that applies before its own steps)
  cellar edit <prefix> [--from F]    edit cellar.toml in $EDITOR (--from: a file, - stdin), then apply
  cellar revert <prefix>             undo cellar.toml edits made since the last apply
  cellar run <prefix>[/<app>] [--exe X] [--trace +chan] [--dialog] [-- args]
                                     --exe: a program in C:, a host path (an installer, .msi
                                     too) or a Wine tool: winecfg control regedit explorer;
                                     --dialog: show the setup before it in a window
  cellar config <prefix> [key=value ...]   show or change settings, applied at once:
                                     runner locale fonts=core,cjk,scripts|all|none corefonts=microsoft|liberation|default
                                     winver desktop=WxH|auto|off dpi=N|auto gecko=on|off mono=on|off
                                     winfonts=on|off (the font library's Microsoft YaHei and SimSun)
                                     patched=ntdll,kernelbase|off (DLLs of cellar patches to run with)
  cellar deps <prefix> [add|rm <verb>...]  winetricks verbs (dlls, fonts); add installs at once
                                     (alias: winetricks)
  cellar deps common                 the verbs most programs need
  cellar deps search <word>...       find winetricks verbs
  cellar fonts [list] | get <pack> | rm <pack> | policy [host-first|library-only] | core [liberation|microsoft]
                                     the font library (packs: ` + "PACKS" + `); Microsoft YaHei and
                                     SimSun put into it by hand go to the prefixes with winfonts=on
  cellar patches [list] | add <archive|dll>... [--wine 11.0] | rm <version>
                                     the library of patched Wine DLLs, per Wine version, for
                                     prefixes' patched=: a wine-patch release archive, or DLLs
  cellar logs <prefix> [--run ID] [--tail N] [--clear]
  cellar ps <prefix> [--all]         what runs in it (--all: Wine's own processes too)
  cellar kill <prefix> [<pid>|<name.exe>...]   end everything, or those
  cellar block <prefix> [<name.exe>...] [--rm]   keep programs from running (ending them now);
                                     --rm lets them run again; no names: list the blocked
  cellar desktop <prefix>[/<app>] [--remove]
  cellar app discover <prefix>       programs installed but not added yet
  cellar app add <prefix> <C:\path.exe> [--name N] [--args "..."] [--workdir W] [--no-desktop]
  cellar app args <prefix> <id> [--args='...']  show, or set ('' clears), an app's arguments
  cellar app rm <prefix> <id>
  cellar app rename <prefix> <id> <name>
  cellar import bottles [--list] [--dir D] [<bottle>...] [--as NAME]
                                     --dir: Bottles' bottles directory, if not the usual one
  cellar import cellar [--list] [--dir D] [<prefix>...] [--as NAME]
                                     prefixes of the other cellar (system-installed <-> Flatpak)
  cellar runner list | available [--n 3] | install <source[@ver]|url> | rm <name> | update
                                     a prefix's runner may be a source (runner = "soda"):
                                     it follows the newest release installed; update downloads
                                     the newest of each followed source, keeping one older
  cellar icon <program.exe> <out.png>   extract a program's icon (packaging)
  cellar extract                     a package's apply_extra: unpack its installer
  cellar about                       version and system, for a bug report
  cellar gui [<prefix>]

Global: --json. Data: $CELLAR_HOME (default $XDG_DATA_HOME/cellar).
In a FlatPark package, leave out <prefix>: flatpak run --command=cellar <app-id> config locale=ja_JP
`

func main() {
	// Before anything can fail: an error before the command parses its
	// flags is still to come out as --json / --json-lines ask.
	for _, a := range os.Args[1:] {
		if a == "--" {
			break
		}
		switch a {
		case "--json", "-json":
			jsonOut = true
		case "--json-lines", "-json-lines":
			jsonLines = true
		}
	}
	if err := store.CheckEnv(); err != nil {
		os.Exit(exit(err))
	}
	if len(os.Args) < 2 {
		if store.InPackage() {
			os.Exit(finish(runPackaged(nil)))
		}
		if hasGUI {
			os.Exit(exit(runGUI("")))
		}
		fmt.Print(usageText())
		os.Exit(2)
	}
	cmds := map[string]func([]string) error{
		"new": cmdNew, "create": cmdNew, "rm": cmdRm, "mv": cmdMv, "rename": cmdMv, "list": cmdList, "inspect": cmdInspect, "plan": cmdPlan,
		"apply": cmdApply, "config": cmdConfig, "deps": cmdDeps, "winetricks": cmdDeps, "fonts": cmdFonts, "patches": cmdPatches, "revert": cmdRevert, "run": cmdRun, "logs": cmdLogs, "kill": cmdKill, "ps": cmdPs, "block": cmdBlock,
		"desktop": cmdDesktop, "import": cmdImport, "app": cmdApp, "runner": cmdRunner,
		"gui": func(a []string) error {
			view := ""
			if len(a) > 0 {
				view = a[0]
			}
			return runGUI(view)
		},
		"version": func([]string) error { fmt.Println(version); return nil },
	}
	cmds["extract"], cmds["icon"], cmds["edit"], cmds["about"] = cmdExtract, cmdIcon, cmdEdit, cmdAbout
	// Not for people: how a wine command reaches a server in another
	// Flatpak instance (runner.Command).
	cmds[runner.ProxyCommand] = func(a []string) error { os.Exit(runner.Proxy(a)); return nil }
	// Nor this: the clean-up of a package's prefix, for Cellar's GUI.
	cmds[packages.CleanCommand] = cmdCleanPackage
	// Not for people either: the progress window run through with made-up
	// events, to look at it (dialog_demo.go).
	cmds["__dialog-demo"] = cmdDialogDemo
	f, ok := cmds[os.Args[1]]
	if ok && store.External() {
		if err := outsideAllowed(os.Args[1], os.Args[2:]); err != nil {
			os.Exit(exit(err))
		}
	}
	if !ok && store.InPackage() {
		// Inside a package the launcher is called as `cellar [files...]`
		// (the .desktop Exec): run the default app with them.
		os.Exit(finish(runPackaged(launcherArgs(os.Args[1:]))))
	}
	if !ok {
		if os.Args[1] == "help" || os.Args[1] == "-h" || os.Args[1] == "--help" {
			fmt.Print(usageText())
			return
		}
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usageText())
		os.Exit(2)
	}
	os.Exit(finish(exit(f(os.Args[2:]))))
}

// launcherArgs are run's arguments for a package's launcher called with
// args (`cellar [--dialog] [files...]`): all of them files, but a first
// --dialog, and only there: a file may be called anything.
func launcherArgs(args []string) []string {
	var flags []string
	if len(args) > 0 && args[0] == "--dialog" {
		flags, args = []string{"--dialog"}, args[1:]
	}
	return append(append(flags, "--"), args...)
}

// finish lets go of a package prefix's run lock, once the wineserver
// started under it is gone (runner.Finish), and passes the exit code on.
func finish(code int) int {
	runner.Finish()
	return code
}

// usageText is usage with the font library's packs filled in.
func usageText() string {
	var ids []string
	for _, p := range config.Packs {
		ids = append(ids, p.ID)
	}
	return strings.Replace(usage, "PACKS", strings.Join(ids, " "), 1)
}

// selfBin is cellar's own path, which menu launchers call.
func selfBin() string {
	self, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(self); err == nil {
		return real
	}
	return self
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func exit(err error) int {
	var ec exitCode
	if errors.As(err, &ec) {
		return int(ec)
	}
	if err != nil {
		if jsonLines {
			line(map[string]string{"error": err.Error()})
		} else if jsonOut {
			emit(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(os.Stderr, "cellar:", err)
		}
		return 1
	}
	return 0
}

var jsonOut bool

// jsonLines: progress as it goes, one JSON object a line, for the GUI to
// follow a package's apply: {"step": "..."} lines, then {"result": ...} or
// {"error": "..."}.
var jsonLines bool

func emit(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

// line writes v as one line of --json-lines.
func line(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

// progress tells a step of an apply in the output's form.
func progress(s string) {
	switch {
	case jsonLines:
		line(map[string]string{"step": s})
	case !jsonOut:
		fmt.Println("·", s)
	}
}

// parse lets flags appear anywhere before "--"; it returns positionals and
// everything after "--".
func parse(fs *flag.FlagSet, args []string) (pos, rest []string, err error) {
	fs.BoolVar(&jsonOut, "json", false, "JSON output")
	fs.SetOutput(io.Discard)
	for i, a := range args {
		if a == "--" {
			rest = args[i+1:]
			args = args[:i]
			break
		}
	}
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, rest, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// target splits "prefix/app". In packaged mode the whole argument is the app.
func target(pos []string) (prefix, app string, err error) {
	if store.Packaged() {
		if len(pos) > 0 {
			app = pos[0]
		}
		return "", app, nil
	}
	if len(pos) == 0 {
		return "", "", errors.New("which prefix?")
	}
	prefix, app, _ = strings.Cut(pos[0], "/")
	return prefix, app, nil
}

func open(pos []string) (*store.Prefix, *config.Config, string, error) {
	name, app, err := target(pos)
	if err != nil {
		return nil, nil, "", err
	}
	p, err := store.Open(name)
	if err != nil {
		return nil, nil, "", err
	}
	for _, n := range p.Notes {
		fmt.Fprintln(os.Stderr, "cellar:", n)
	}
	c, err := p.Load()
	return p, c, app, err
}

func cmdNew(args []string) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	rn := fs.String("runner", "", "runner (default: system Wine, else newest download)")
	loc := fs.String("locale", "", "Windows region (zh_CN, ja_JP...; default: the host's)")
	fonts := fs.String("fonts", "", "font sets: core, cjk, scripts, all, comma-separated, or none (default: core, and cjk for a CJK region)")
	core := fs.String("corefonts", "", "English core fonts: microsoft or liberation (default: cellar's settings)")
	addons := fs.String("addons", "", "Wine add-ons to use: gecko, mono, comma-separated (default: none)")
	noApply := fs.Bool("no-apply", false, "only write cellar.toml")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: cellar new <prefix>")
	}
	var gecko, mono bool
	for _, a := range strings.Split(*addons, ",") {
		switch a {
		case "":
		case "gecko":
			gecko = true
		case "mono":
			mono = true
		default:
			return fmt.Errorf("add-on %q (have gecko, mono)", a)
		}
	}
	if *rn == "" {
		if *rn, err = runner.Default(); err != nil {
			return err
		}
	}
	if err := runner.Check(*rn); err != nil {
		return err
	}
	// Unset, the region is the host's, and the fonts English plus CJK for
	// a CJK region.
	locale := *loc
	if locale == "" {
		locale = config.HostLocale()
	}
	sets := config.DefaultFontSets(locale)
	if *fonts == "none" {
		sets = []string{}
	} else if *fonts != "" {
		sets = strings.Split(*fonts, ",")
	}
	switch *core {
	case "", "default":
		*core = ""
	case prefs.CoreMicrosoft, prefs.CoreLiberation:
	default:
		return fmt.Errorf("corefonts %q: microsoft, liberation or default", *core)
	}
	p, err := store.Create(pos[0], *rn, locale, sets)
	if err != nil {
		return err
	}
	if *core != "" {
		if err := config.WriteCoreFonts(p.Config, *core); err != nil {
			os.RemoveAll(p.Dir)
			return err
		}
	}
	if err := config.WriteAddons(p.Config, gecko, mono); err != nil {
		os.RemoveAll(p.Dir)
		return err
	}
	if _, err := p.Load(); err != nil {
		os.RemoveAll(p.Dir)
		return err
	}
	if !jsonOut {
		fmt.Println(p.Config)
	}
	// As the GUI does: set the prefix up now rather than on the first run.
	if !*noApply {
		if _, err := applyNow(p); err != nil {
			return err
		}
	}
	if jsonOut {
		emit(p)
	}
	return nil
}

func cmdRm(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: cellar rm <prefix> [--yes]")
	}
	p, err := store.Open(pos[0])
	if err != nil {
		return err
	}
	if !*yes {
		fmt.Printf("Delete prefix %q and everything installed in it (%s)? [y/N] ", p.Name, p.Dir)
		var answer string
		fmt.Scanln(&answer)
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("aborted (--yes skips the question)")
		}
	}
	if err := appmgr.DeletePrefix(p); err != nil {
		return err
	}
	if !jsonOut {
		fmt.Println("removed", p.Dir)
	}
	return nil
}

func cmdMv(args []string) error {
	fs := flag.NewFlagSet("mv", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: cellar mv <prefix> <new-name> [--yes]")
	}
	p, err := store.Open(pos[0])
	if err != nil {
		return err
	}
	plan, err := appmgr.PlanRename(p, pos[1])
	if err != nil {
		return err
	}
	if plan == nil {
		return fmt.Errorf("prefix is already called %q", p.Name)
	}
	if !*yes && !jsonOut {
		fmt.Printf("Rename prefix %q to %q:\n", plan.From, plan.To)
		fmt.Printf("  move   %s\n      -> %s\n", plan.FromDir, plan.ToDir)
		if len(plan.Launchers) > 0 {
			fmt.Printf("  rewrite the menu launchers of %s (cellar-%s-*.desktop -> cellar-%s-*.desktop)\n",
				strings.Join(plan.Launchers, ", "), plan.From, plan.To)
		}
		fmt.Printf("  commands and scripts that call it %q need the new name\n", plan.From)
		fmt.Println("  inside the Wine prefix nothing changes; run logs come along")
		fmt.Print("Continue? [Y/n] ")
		var answer string
		fmt.Scanln(&answer)
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "" && a != "y" && a != "yes" {
			return errors.New("aborted (--yes skips the question)")
		}
	}
	np, err := appmgr.RenamePrefix(selfBin(), p, plan.To)
	if np != nil {
		if jsonOut {
			emit(map[string]any{"renamed": p.Name, "name": np.Name, "dir": np.Dir, "launchers": plan.Launchers})
		} else {
			fmt.Printf("renamed %s to %s\n", p.Name, np.Name)
		}
	}
	return err
}

// listRow is a prefix as `list` gives it; the GUI's sidebar row.
type listRow struct {
	Name   string   `json:"name"`
	Runner string   `json:"runner"`
	Locale string   `json:"locale"`
	Fonts  []string `json:"font_sets"`
	// RunnerTarget: the release a runner following a source stands for
	// now; "" for a runner named outright, or a source not downloaded yet.
	RunnerTarget string       `json:"runner_target,omitempty"`
	CorePack     string       `json:"core_pack,omitempty"` // the English core fonts it uses: mscore | liberation
	Applied      bool         `json:"applied"`
	Dirty        bool         `json:"dirty"`
	State        string       `json:"state"` // new | applied | changed | error
	Apps         []string     `json:"apps"`
	AppRows      []listApp    `json:"app_rows"`
	Config       string       `json:"config,omitempty"`
	LastRun      *launch.Meta `json:"last_run,omitempty"`
	// Running: a wineserver serves it; for a package, the package's
	// cellar runs wine in it (runner.PackageRunning).
	Running  bool   `json:"running"`
	Packaged bool   `json:"packaged"`
	ID       string `json:"id,omitempty"`      // a package's app id
	Version  string `json:"version,omitempty"` // a package's cellar's version: this one's
	Error    string `json:"error,omitempty"`
}

type listApp struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Exe  string   `json:"exe"`
	Args []string `json:"args,omitempty"`
	Icon string   `json:"icon,omitempty"` // a file
}

func cmdList(args []string) error {
	if _, _, err := parse(flag.NewFlagSet("list", flag.ContinueOnError), args); err != nil {
		return err
	}
	var names []string
	if store.Packaged() {
		// A package has the one prefix, named after it.
		names = []string{store.PackageID()}
	} else {
		var err error
		if names, err = store.List(); err != nil {
			return err
		}
	}
	rows := []listRow{}
	for _, n := range names {
		rows = append(rows, listOne(n))
	}
	if jsonOut {
		emit(rows)
		return nil
	}
	for _, r := range rows {
		state := r.State
		if r.Error != "" {
			state = "error: " + r.Error
		}
		if r.Running {
			state += ",running"
		}
		fonts := strings.Join(r.Fonts, ",")
		if fonts == "" {
			fonts = "-"
		}
		fmt.Printf("%-16s %-32s %-8s %-10s %-10s %s\n", r.Name, r.Runner, r.Locale, fonts, state, strings.Join(r.Apps, " "))
	}
	return nil
}

func listOne(n string) listRow {
	r := listRow{Name: n, State: "error", Apps: []string{}, AppRows: []listApp{}}
	p, err := store.Open(n)
	var c *config.Config
	if err == nil {
		r.Config, r.Packaged = p.Config, p.Packaged
		for _, note := range p.Notes {
			fmt.Fprintln(os.Stderr, "cellar:", note)
		}
		c, err = p.Load()
	}
	if p != nil && p.Packaged {
		r.ID, r.Version, r.Running = store.PackageID(), version, runner.PackageRunning()
	} else if p != nil {
		r.Running = runner.ServerUp(p.Pfx)
	}
	if err != nil {
		r.Error = err.Error()
		return r
	}
	st, _ := p.State()
	r.Runner, r.Locale, r.Fonts, r.Applied = c.Runner, c.Locale, c.FontSets, st.Hash != ""
	r.RunnerTarget, _, _ = runner.Target(c.Runner)
	r.CorePack = fonts.CorePack(c.Fonts.Core)
	r.Dirty = r.Applied && (st.Hash != c.Hash() || reconcile.Drifted(p, c, st))
	switch {
	case !r.Applied:
		r.State = "new"
	case r.Dirty:
		r.State = "changed"
	default:
		r.State = "applied"
	}
	for _, a := range c.Apps {
		r.Apps = append(r.Apps, a.ID)
		la := listApp{ID: a.ID, Name: or(a.Name, a.ID), Exe: a.Exe, Args: a.Args}
		if a.Icon != "" {
			la.Icon = filepath.Join(p.Dir, a.Icon)
		}
		r.AppRows = append(r.AppRows, la)
	}
	if runs, _ := launch.Runs(p); len(runs) > 0 {
		r.LastRun = &runs[0]
	}
	return r
}

func cmdInspect(args []string) error {
	pos, _, err := parse(flag.NewFlagSet("inspect", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	p, c, _, err := open(pos)
	if err != nil {
		return err
	}
	st, _ := p.State()
	// edited: cellar.toml has edits since the last apply, which revert undoes.
	out := map[string]any{"prefix": p, "config": c, "hash": c.Hash(), "applied_hash": st.Hash, "edited": p.ConfigEdited()}
	if !jsonOut {
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	emit(out)
	return nil
}

func plan(args []string, name string) (*reconcile.Plan, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	force := fs.Bool("force", false, "rewrite every managed value")
	pos, _, err := parse(fs, args)
	if err != nil {
		return nil, err
	}
	p, c, _, err := open(pos)
	if err != nil {
		return nil, err
	}
	return reconcile.Compute(p, c, *force)
}

func printPlan(pl *reconcile.Plan) {
	for _, w := range pl.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if len(pl.Changes) == 0 {
		fmt.Printf("%s: up to date (%s)\n", pl.Prefix, pl.Wine)
		return
	}
	for _, c := range pl.Changes {
		fmt.Println(c)
	}
}

func cmdPlan(args []string) error {
	pl, err := plan(args, "plan")
	if err != nil {
		return err
	}
	if jsonOut {
		emit(pl)
	} else {
		printPlan(pl)
	}
	return nil
}

func cmdRevert(args []string) error {
	pos, _, err := parse(flag.NewFlagSet("revert", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	p, rest, err := prefixArg(pos)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return errors.New("usage: cellar revert <prefix>")
	}
	if !p.ConfigEdited() {
		return fmt.Errorf("%s: no edits since the last apply", p.Name)
	}
	if err := p.RevertConfig(); err != nil {
		return err
	}
	return appmgr.RefreshDesktop(selfBin(), p)
}

func cmdApply(args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	force := fs.Bool("force", false, "rewrite every managed value")
	kill := fs.Bool("kill", false, "end the prefix's programs first if a step needs that")
	dlg := fs.Bool("dialog", false, "show the apply in a window, as run --dialog")
	fs.BoolVar(&jsonLines, "json-lines", false, "progress as JSON lines")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *dlg && (*kill || jsonLines || jsonOut) {
		return errors.New("apply: --dialog goes without --kill, --json-lines and --json")
	}
	p, c, _, err := open(pos)
	if err != nil {
		return err
	}
	if p.External && !p.Initialized() {
		return runner.ErrNoPrefixYet
	}
	if *dlg {
		// A launcher script's first step (`cellar apply --dialog`, then its
		// own, then `cellar run`): the apply as run --dialog makes it, in
		// the window, a failed step it went past not stopping the script.
		if err := applyWithDialog(p, c, appTitle(p, c, "", ""), *force); err != nil {
			return err
		}
		if p, err := store.Open(p.Name); err == nil {
			return appmgr.RefreshDesktop(selfBin(), p)
		}
		return nil
	}
	// One apply at a time on a package's prefix (runner.Maintain).
	release, err := runner.Maintain(p.Pfx)
	if err != nil {
		return err
	}
	defer release()
	pl, err := reconcile.Compute(p, c, *force)
	if err != nil {
		return err
	}
	if *kill && pl.NeedsIdle() {
		if r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs); err == nil {
			if err := r.Kill(p.Pfx, c.Env); err != nil {
				return err
			}
		}
	}
	showPlan(pl)
	if err := pl.Apply(progress); err != nil {
		return busyHint(err, pl.Prefix)
	}
	// cellar.toml may have been edited by hand: launchers follow its apps.
	if p, err := store.Open(pl.Prefix); err == nil {
		if err := appmgr.RefreshDesktop(selfBin(), p); err != nil {
			return err
		}
	}
	if jsonLines {
		line(map[string]any{"result": pl})
	} else if jsonOut {
		emit(pl)
	}
	return nil
}

// showPlan tells what an apply is about to do: the plan printed, or each
// change a step of --json-lines (as the GUI's apply task lists them).
func showPlan(pl *reconcile.Plan) {
	switch {
	case jsonLines:
		for _, w := range pl.Warnings {
			line(map[string]string{"step": "warning: " + w})
		}
		for _, c := range pl.Changes {
			line(map[string]string{"step": c.String()})
		}
	case !jsonOut:
		printPlan(pl)
	}
}

// errOutsideRun refuses a package's apps from outside the package.
var errOutsideRun = errors.New("start the app from its own launcher: it runs in its own sandbox, with its own permissions; " +
	"from here, run --exe takes other programs: a Wine tool (winecfg, regedit...), another program in C: (an uninstaller), or one on this system")

// outsideApp tells whether exe is one of the package's apps (its default
// one among them), which run from the package, in its sandbox, not from
// outside it. exe as `run --exe` takes it: a Windows path, or a host path,
// compared with the apps' files once symlinks are resolved. This is not a
// security boundary (see runner.crossCommand): it keeps the user from
// running the app with the wrong sandbox's permissions, and does not look
// into what cmd or explorer are asked to start.
func outsideApp(p *store.Prefix, c *config.Config, exe string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "/", `\`)) }
	host := ""
	if filepath.IsAbs(exe) {
		host = realPath(exe)
	}
	for _, a := range c.Apps {
		if norm(a.Exe) == norm(exe) {
			return true
		}
		if host != "" && strings.EqualFold(realPath(winapp.UnixPath(p.Pfx, a.Exe)), host) {
			return true
		}
	}
	return false
}

// realPath is path with its symlinks resolved, as far as it exists.
func realPath(path string) string {
	path = filepath.Clean(path)
	for dir, rest := path, ""; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// outsideCommands are what a cellar outside a package may run: the
// package's prefix, as the GUI manages it (and the hidden proxy its wine
// commands go through). Anything else would act on the package's data
// directory as if it were cellar's own home.
var outsideCommands = map[string]bool{
	"list": true, "inspect": true, "plan": true, "apply": true, "config": true, "deps": true, "winetricks": true, "fonts": true,
	"revert": true, "run": true, "logs": true, "kill": true, "ps": true, "block": true, "app": true, "edit": true,
	"icon": true, "version": true, "about": true, runner.ProxyCommand: true, packages.CleanCommand: true,
	"runner": true, // list and update only: Cellar updates a package's followed runner
}

// outsideAllowed vets a command from outside a package; edit takes only
// --from there (no editor in Cellar's sandbox to wait on).
func outsideAllowed(cmd string, args []string) error {
	if !outsideCommands[cmd] {
		return fmt.Errorf("cellar %s is not for a package's prefix (CELLAR_PACKAGE is set): run it in cellar itself", cmd)
	}
	if cmd == "runner" && (len(args) == 0 || args[0] != "list" && args[0] != "update") {
		return errors.New("cellar runner is not for a package's prefix but its list and update: the package names its runner")
	}
	if cmd == "edit" && !slices.ContainsFunc(args, func(a string) bool { return a == "--from" || strings.HasPrefix(a, "--from=") }) {
		return errors.New("cellar edit for a package's prefix takes --from <file|->")
	}
	return nil
}

// applyBeforeRun applies what is due before a launch, holding the apply
// mutex for that only, not for the program's run.
func applyBeforeRun(p *store.Prefix, c *config.Config) error {
	release, err := runner.Maintain(p.Pfx)
	if err != nil {
		return err
	}
	defer release()
	pl, err := reconcile.Compute(p, c, false)
	if err != nil {
		return err
	}
	if len(pl.Changes) == 0 {
		return nil
	}
	err = pl.Apply(func(s string) { fmt.Fprintln(os.Stderr, "cellar: apply:", s) })
	if errors.Is(err, reconcile.ErrBusy) {
		// Another program of the prefix is open: launch anyway, the
		// changes go in on a later launch.
		fmt.Fprintln(os.Stderr, "cellar: apply put off: other programs are running in the prefix")
		return nil
	}
	if partial := (*reconcile.PartialError)(nil); errors.As(err, &partial) {
		// What failed (a winetricks verb, say) is retried on the next
		// launch; it does not keep the app from starting.
		fmt.Fprintln(os.Stderr, "cellar: apply before run:", err)
		fmt.Fprintln(os.Stderr, "cellar: starting the app anyway; the failed steps are retried on its next launch")
		return nil
	}
	if err != nil {
		return fmt.Errorf("apply before run: %w", err)
	}
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	exe := fs.String("exe", "", "run this program instead of an app")
	trace := fs.String("trace", "", "WINEDEBUG channels")
	dlg := fs.Bool("dialog", false, "show the apply before the launch in a window")
	pos, rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if store.External() && *exe == "" {
		return errOutsideRun
	}
	p, c, app, err := open(pos)
	if err != nil {
		return err
	}
	if p.External && outsideApp(p, c, *exe) {
		return errOutsideRun
	}
	if p.External && !p.Initialized() {
		return runner.ErrNoPrefixYet
	}
	// Plan on every launch, not only when cellar.toml changed: a new cellar
	// (or a package update) can change what the same file means, and links,
	// fonts or drives can drift. The plan is cheap; apply runs only if due.
	if *dlg {
		err = applyWithDialog(p, c, appTitle(p, c, app, *exe), false)
	} else {
		err = applyBeforeRun(p, c)
	}
	if err != nil {
		return err
	}
	r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	if err != nil {
		return err
	}
	o := launch.Options{App: app, Exe: *exe, Args: rest, Trace: *trace}
	if fi, _ := os.Stderr.Stat(); !jsonOut && fi != nil && fi.Mode()&os.ModeCharDevice != 0 {
		o.Echo = os.Stderr
	}
	m, err := launch.Run(p, c, r, o)
	if err != nil {
		return err
	}
	if jsonOut {
		emit(m)
	}
	if m.ExitCode != 0 {
		return exitCode(m.ExitCode)
	}
	return nil
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	id := fs.String("run", "", "run id (default: latest)")
	n := fs.Int("tail", 50, "log lines (0: all)")
	list := fs.Bool("list", false, "list runs only")
	clear := fs.Bool("clear", false, "delete the finished runs' records")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	p, _, _, err := open(pos)
	if err != nil {
		return err
	}
	if *clear {
		return launch.ClearRuns(p)
	}
	runs, err := launch.Runs(p)
	if err != nil {
		return err
	}
	if *list {
		if jsonOut {
			emit(runs)
			return nil
		}
		for i := range runs {
			fmt.Println(launch.FormatMeta(&runs[i]))
		}
		return nil
	}
	var m *launch.Meta
	for i := range runs {
		if *id == "" || runs[i].ID == *id {
			m = &runs[i]
			break
		}
	}
	if m == nil {
		return errors.New("no such run")
	}
	b, _ := os.ReadFile(m.Log)
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	for i, l := range lines {
		lines[i] = launch.Readable(l)
	}
	if *n > 0 && len(lines) > *n {
		lines = lines[len(lines)-*n:]
	}
	if jsonOut {
		emit(map[string]any{"run": m, "tail": lines})
		return nil
	}
	fmt.Println(launch.FormatMeta(m))
	fmt.Println(strings.Join(lines, "\n"))
	return nil
}

func cmdDesktop(args []string) error {
	fs := flag.NewFlagSet("desktop", flag.ContinueOnError)
	remove := fs.Bool("remove", false, "remove the launchers")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if store.Packaged() {
		return errors.New("packaged apps get their launcher from Flatpak")
	}
	p, c, app, err := open(pos)
	if err != nil {
		return err
	}
	self := selfBin()
	var done []string
	for i := range c.Apps {
		a := &c.Apps[i]
		if app != "" && a.ID != app || app == "" && !a.Desktop && !*remove {
			continue
		}
		var path string
		if *remove {
			path, err = desktop.Remove(p, a.ID)
			if os.IsNotExist(err) {
				continue
			}
		} else {
			path, err = desktop.Install(self, p, a)
		}
		if err != nil {
			return err
		}
		done = append(done, path)
	}
	if jsonOut {
		emit(done)
	} else {
		for _, d := range done {
			fmt.Println(d)
		}
	}
	return nil
}

func cmdRunner(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	n := fs.Int("n", 3, "releases per source")
	pos, _, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		infos := runner.Infos()
		if jsonOut {
			emit(map[string]any{"flatpak": runner.InFlatpak(), "runners": infos})
			return nil
		}
		if len(infos) == 0 {
			fmt.Fprintln(os.Stderr, "runners:", store.RunnersDir())
			return runner.ErrNone
		}
		for _, r := range infos {
			def := " "
			if r.Default {
				def = "*"
			}
			fmt.Printf("%s %-36s %-11s %-7s %-22s %s\n", def, r.Name, r.Source, r.Kind, r.Version, r.Dir)
			for _, p := range r.Problems {
				fmt.Println("    ! " + p)
			}
		}
		for _, src := range appmgr.Followed() {
			target, _, err := runner.Target(src)
			if err != nil {
				target = "(" + err.Error() + ")"
			}
			fmt.Printf("  %-36s follows   -> %s\n", src, target)
		}
		fmt.Println("\n* default.  A Wine unpacked into", store.RunnersDir(), "shows up here too.")
	case "available":
		rels, warns, err := runner.Available(*n)
		if err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]any{"releases": rels, "warnings": warns})
			return nil
		}
		for _, w := range warns {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		group := ""
		for _, r := range rels {
			if r.Group != group {
				group = r.Group
				fmt.Printf("\n[%s]\n", group)
			}
			mark := " "
			switch {
			case r.Installed:
				mark = "✓"
			case r.Update:
				mark = "↑"
			case r.Default:
				mark = "*"
			case !r.Usable:
				mark = "!"
			}
			size := "    ?"
			if r.Size > 0 {
				size = fmt.Sprintf("%4dM", r.Size>>20)
			}
			fmt.Printf("%s %-36s %-7s %s  %s\n", mark, r.ID, r.Kind, size, r.Note)
		}
		fmt.Println("\n* recommended  ✓ installed  ↑ newer than the one installed  ! needs 32-bit libraries here.  cellar runner install <id>")
	case "install":
		if len(pos) != 1 {
			return errors.New("usage: cellar runner install <source[@version]|url>")
		}
		var prog io.Writer
		if !jsonOut {
			prog = os.Stderr
		}
		// Ctrl-C stops the download and leaves nothing half unpacked.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		name, err := runner.InstallID(ctx, pos[0], runner.InstallOptions{Log: prog})
		if err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]string{"installed": name})
		} else {
			fmt.Println(name)
		}
	case "rm":
		if len(pos) != 1 {
			return errors.New("usage: cellar runner rm <name>")
		}
		return appmgr.RemoveRunner(pos[0])
	case "update":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var log io.Writer = os.Stderr
		if jsonOut {
			log = io.Discard
		}
		installed, err := appmgr.UpdateRunners(ctx, log, nil)
		if jsonOut {
			if installed == nil {
				installed = []string{}
			}
			emit(map[string]any{"installed": installed})
		} else if len(installed) == 0 && err == nil {
			fmt.Fprintln(os.Stderr, "runners followed are up to date")
		}
		return err
	default:
		return fmt.Errorf("unknown runner command %q (list, available, install, rm, update)", args[0])
	}
	return nil
}

func cmdImport(args []string) error {
	usage := errors.New("usage: cellar import bottles|cellar [--list] [--dir D] [--as N] [<name>...]")
	if len(args) == 0 {
		return usage
	}
	kind := args[0]
	find, scan, dirs, imp := importer.Find, importer.Scan, importer.BottlesDirs, importer.Import
	switch kind {
	case "bottles":
	case "cellar":
		find, scan, dirs, imp = importer.FindCellar, importer.ScanCellar, importer.CellarDirs, importer.ImportCellar
	default:
		return usage
	}
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	list := fs.Bool("list", false, "list bottles found")
	as := fs.String("as", "", "prefix name (one only)")
	from := fs.String("dir", "", "where they are (default: Bottles' or the other cellar's usual places)")
	pos, _, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	found, where := find(), dirs()
	if *from != "" {
		found, where = scan(*from), []string{*from}
	}
	if *list || len(pos) == 0 {
		have, _ := store.List()
		type row struct {
			importer.Bottle
			Imported bool `json:"imported"`
		}
		rows := []row{}
		for _, b := range found {
			rows = append(rows, row{b, slices.Contains(have, b.Prefix)})
		}
		if jsonOut {
			emit(rows)
			return nil
		}
		if len(found) == 0 {
			fmt.Println("nothing to import in", strings.Join(where, ", "))
		}
		for _, r := range rows {
			mark := " "
			if r.Imported {
				mark = "✓"
			}
			if r.Error != "" {
				r.Error = "  ! " + r.Error
			}
			fmt.Printf("%s %-16s %-16s %-30s %s%s\n", mark, r.Name, r.Runner, strings.Join(r.Apps, ","), r.Dir, r.Error)
		}
		if len(found) > 0 {
			fmt.Printf("\n✓ imported.  cellar import %s <name>...\n", kind)
		}
		return nil
	}
	if *as != "" && len(pos) > 1 {
		return errors.New("--as takes one name")
	}
	var results []*importer.Result
	for _, want := range pos {
		dir := want
		if !filepath.IsAbs(want) {
			dir = ""
			for _, b := range found {
				if b.Name == want {
					dir = b.Dir
				}
			}
			if dir == "" {
				return fmt.Errorf("no %q to import", want)
			}
		}
		r, err := imp(dir, *as)
		if err != nil {
			return fmt.Errorf("%s: %w", want, err)
		}
		results = append(results, r)
		if !jsonOut {
			fmt.Printf("%s -> %s (apps: %s)\n", want, r.Config, strings.Join(r.Apps, ", "))
			for _, n := range r.Notes {
				fmt.Println("  note:", n)
			}
		}
	}
	if jsonOut {
		emit(results)
	}
	return nil
}

func cmdApp(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cellar app discover|add|args|rename|rm <prefix> ...")
	}
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	name := fs.String("name", "", "app name")
	appArgs := fs.String("args", "", "arguments")
	noDesk := fs.Bool("no-desktop", false, "no menu launcher")
	workdir := fs.String("workdir", "", "working directory (a Windows path; default: the exe's)")
	pos, _, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	p, c, _, err := open(pos)
	if err != nil {
		return err
	}
	rest := pos
	if !store.Packaged() && len(rest) > 0 {
		rest = rest[1:]
	}
	switch args[0] {
	case "discover":
		progs := appmgr.Discover(p, c)
		if jsonOut {
			emit(progs)
			return nil
		}
		for _, pr := range progs {
			fmt.Printf("%-10s %-32s %s %s\n", pr.From, pr.Name, pr.Exe, pr.Args)
		}
	case "add":
		if len(rest) != 1 {
			return errors.New(`usage: cellar app add <prefix> 'C:\path\to.exe'`)
		}
		a, err := appmgr.Add(p, c, winapp.Program{Name: *name, Exe: rest[0], Args: *appArgs, Workdir: *workdir}, selfBin(), *noDesk)
		if a == nil {
			return err
		}
		if jsonOut {
			emit(a)
		} else {
			fmt.Printf("added %s (icon: %s)\n", a.ID, a.Icon)
		}
		return err
	case "rm":
		if len(rest) != 1 {
			return errors.New("usage: cellar app rm <prefix> <id>")
		}
		if err := appmgr.Remove(p, rest[0]); err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]string{"removed": rest[0]})
		}
	case "args":
		// The arguments as one Windows command line: --args=... takes one
		// that starts with "-" too.
		if len(rest) != 1 {
			return errors.New(`usage: cellar app args <prefix> <id> [--args='command line']`)
		}
		set := false
		fs.Visit(func(f *flag.Flag) { set = set || f.Name == "args" })
		if !set {
			a, err := c.App(rest[0])
			if err != nil {
				return err
			}
			if jsonOut {
				emit(map[string]any{"id": a.ID, "args": a.Args})
			} else {
				fmt.Println(winapp.JoinArgs(a.Args))
			}
			return nil
		}
		if err := appmgr.SetArgs(p, rest[0], *appArgs); err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]any{"id": rest[0], "args": winapp.SplitArgs(*appArgs)})
		}
	case "rename":
		if len(rest) != 2 {
			return errors.New("usage: cellar app rename <prefix> <id> <name>")
		}
		if err := appmgr.Rename(selfBin(), p, rest[0], rest[1]); err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]string{"renamed": rest[0], "name": strings.TrimSpace(rest[1])})
		}
	default:
		return fmt.Errorf("unknown app command %q", args[0])
	}
	return nil
}

// cmdExtract is a FlatPark package's apply_extra: it unpacks an
// extract-method installer into /app/extra once, at install time, offline.
func cmdExtract(args []string) error {
	if _, _, err := parse(flag.NewFlagSet("extract", flag.ContinueOnError), args); err != nil {
		return err
	}
	if store.External() || !store.Packaged() && os.Getenv("CELLAR_EXTRA") == "" {
		return errors.New("extract runs inside a package (apply_extra)")
	}
	// At install time: the package's own config (there is no user yet).
	c, err := config.Load(store.PackageConfig())
	if err != nil {
		return err
	}
	if c.Install == nil || c.Install.Method != "extract" {
		return nil // run-method installers stay as they are for first launch
	}
	src := filepath.Join(reconcile.ExtraDir(), c.Install.Source)
	fp, err := reconcile.Fingerprint(src)
	if err != nil {
		return err
	}
	if err := reconcile.Unpack(src, reconcile.Unpacked(), c.Install.Subdir); err != nil {
		return err
	}
	// Per-user writable copies compare against this to notice updates.
	if err := os.WriteFile(reconcile.UnpackedSource(), []byte(fp+"\n"), 0o644); err != nil {
		return err
	}
	// The vendor file has served its purpose; don't keep two copies.
	return os.Remove(src)
}

// cmdIcon extracts a program's icon as PNG, for packagers.
func cmdIcon(args []string) error {
	pos, _, err := parse(flag.NewFlagSet("icon", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: cellar icon <program.exe> <out.png>")
	}
	return winapp.ExtractIcon(pos[0], pos[1])
}
