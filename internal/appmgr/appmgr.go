// Package appmgr adds and removes a prefix's apps (the [[apps]] entry, its
// icon and its menu launcher) and whole prefixes. The GUI and the CLI share
// it.
package appmgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/desktop"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/internal/winapp"
)

var nonID = regexp.MustCompile(`[^a-z0-9._-]+`)

// Discover lists programs installed in the prefix that are not apps yet.
func Discover(p *store.Prefix, c *config.Config) []winapp.Program {
	have := map[string]bool{}
	for _, a := range c.Apps {
		have[strings.ToLower(a.Exe)] = true
	}
	out := []winapp.Program{}
	for _, prog := range winapp.Discover(p.Pfx) {
		if !have[strings.ToLower(prog.Exe)] {
			out = append(out, prog)
		}
	}
	return out
}

// Add records prog as an app, extracts its icon into <prefix>/icons and,
// unless noDesktop, installs the menu launcher calling back cellarBin.
func Add(p *store.Prefix, c *config.Config, prog winapp.Program, cellarBin string, noDesktop bool) (*config.App, error) {
	if !strings.Contains(prog.Exe, `\`) {
		return nil, fmt.Errorf("exe must be a Windows path inside the prefix (C:\\...), got %q", prog.Exe)
	}
	if _, err := os.Stat(winapp.UnixPath(p.Pfx, prog.Exe)); err != nil {
		return nil, fmt.Errorf("%s: %w", prog.Exe, err)
	}
	if prog.Name == "" {
		prog.Name = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(prog.Exe, `\`, "/")), filepath.Ext(prog.Exe))
	}
	id := strings.Trim(nonID.ReplaceAllString(strings.ToLower(prog.Name), "-"), "-")
	if id == "" {
		id = strings.ToLower(strings.TrimSuffix(filepath.Base(strings.ReplaceAll(prog.Exe, `\`, "/")), ".exe"))
	}
	base := id
	for i := 2; ; i++ {
		if _, err := c.App(id); err != nil {
			break
		}
		id = fmt.Sprintf("%s-%d", base, i)
	}
	// A package's launchers are the package's (Flatpak exports them).
	a := config.App{ID: id, Name: prog.Name, Exe: prog.Exe, Workdir: prog.Workdir, Desktop: !noDesktop && !p.Packaged}
	a.Args = winapp.SplitArgs(prog.Args)
	if err := os.MkdirAll(filepath.Join(p.Dir, "icons"), 0o755); err == nil {
		rel := filepath.Join("icons", id+".png")
		if winapp.ExtractIcon(winapp.UnixPath(p.Pfx, prog.Exe), filepath.Join(p.Dir, rel)) == nil {
			a.Icon = rel
		}
	}
	e, err := config.Edit(p.Config)
	if err != nil {
		return nil, err
	}
	e.AddApp(a)
	if err := e.Save(); err != nil {
		return nil, err
	}
	if a.Desktop {
		if _, err := desktop.Install(cellarBin, p, &a); err != nil {
			return &a, err
		}
	}
	return &a, nil
}

// SaveConfig replaces cellar.toml with text only if it loads; the old file
// stays otherwise. The menu launchers follow the new apps.
func SaveConfig(cellarBin string, p *store.Prefix, text string) error {
	tmp := filepath.Join(p.Dir, ".cellar.toml.new")
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	if _, err := config.Load(tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), tmp, p.Config))
	}
	if st, err := config.ReadSettings(tmp); err == nil {
		if err := KeepRunner(p, st.Runner); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, p.Config); err != nil {
		return err
	}
	return RefreshDesktop(cellarBin, p)
}

// ErrPackageRunner refuses a runner change in a package's prefix.
var ErrPackageRunner = errors.New("a package runs with its own Wine: its runner cannot be changed")

// KeepRunner vets a package prefix's runner setting: it stays as the
// package has it. The package was made for the Wine its cellar.toml
// names (by default the one it is set up to find), inside its sandbox;
// a runner picked elsewhere may not even be there.
func KeepRunner(p *store.Prefix, runner string) error {
	if !p.Packaged {
		return nil
	}
	st, err := config.ReadSettings(p.Config)
	if err != nil {
		return err
	}
	if st.Runner != runner {
		return ErrPackageRunner
	}
	return nil
}

// RefreshDesktop rewrites the prefix's menu launchers after cellar.toml
// changed: the ones there get the apps' current name, icon and command, and
// the ones whose app is gone are removed. It adds none; that stays the
// user's choice.
func RefreshDesktop(cellarBin string, p *store.Prefix) error {
	if p.Packaged {
		return nil
	}
	c, err := p.Load()
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for i := range c.Apps {
		a := &c.Apps[i]
		have[a.ID] = true
		if _, err := os.Stat(filepath.Join(desktop.Dir(), desktop.FileName(p.Name, a.ID))); err != nil {
			continue
		}
		if _, err := desktop.Install(cellarBin, p, a); err != nil {
			return err
		}
	}
	for _, id := range desktop.Installed(p) {
		if !have[id] {
			desktop.Remove(p, id)
		}
	}
	return nil
}

// Rename changes an app's display name, in cellar.toml and its launcher.
func Rename(cellarBin string, p *store.Prefix, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("empty name")
	}
	e, err := config.Edit(p.Config)
	if err != nil {
		return err
	}
	if !e.RenameApp(id, name) {
		return fmt.Errorf("no app %q", id)
	}
	if err := e.Save(); err != nil {
		return err
	}
	return RefreshDesktop(cellarBin, p)
}

// SetArgs sets an app's arguments from a Windows command line ("" for
// none). Launchers do not carry them (they run `cellar run <prefix>/<app>`),
// so they stay as they are.
func SetArgs(p *store.Prefix, id, cmdline string) error {
	e, err := config.Edit(p.Config)
	if err != nil {
		return err
	}
	if !e.SetAppArgs(id, winapp.SplitArgs(cmdline)) {
		return fmt.Errorf("no app %q", id)
	}
	return e.Save()
}

// Remove drops the app and its launcher; program files stay.
func Remove(p *store.Prefix, id string) error {
	desktop.Remove(p, id)
	os.Remove(filepath.Join(p.Dir, "icons", id+".png"))
	e, err := config.Edit(p.Config)
	if err != nil {
		return err
	}
	if !e.RemoveApp(id) {
		return fmt.Errorf("no app %q", id)
	}
	return e.Save()
}

// DeletePrefix removes a prefix: its processes, its apps' menu launchers
// and its directory, the Windows programs installed in it included.
// RunnerUsers lists the prefixes whose cellar.toml names this runner.
func RunnerUsers(name string) []string {
	def, _ := runner.Default()
	var out []string
	for _, pc := range loaded() {
		// The runner it names, the release a follow name stands for now,
		// or the one its running wineserver started with.
		target, _, _ := runner.Target(pc.c.Runner)
		if pc.c.Runner == name || pc.c.Runner == "" && def == name || target == name || runner.Pinned(pc.p.Pfx) == name {
			out = append(out, pc.p.Name)
		}
	}
	return out
}

// Followed lists the sources prefixes follow (runner = "<source>").
func Followed() []string {
	var out []string
	for _, pc := range loaded() {
		if runner.IsFollow(pc.c.Runner) && !slices.Contains(out, pc.c.Runner) {
			out = append(out, pc.c.Runner)
		}
	}
	sort.Strings(out)
	return out
}

type prefixConfig struct {
	p *store.Prefix
	c *config.Config
}

// loaded are the prefixes whose runners are this cellar's to look after,
// with their configs: in a package (or pointed at one from outside) the
// package's own, else the prefixes directory's.
func loaded() []prefixConfig {
	names, _ := store.List()
	if store.Packaged() {
		names = []string{store.PackageID()}
	}
	var out []prefixConfig
	for _, n := range names {
		p, err := store.Open(n)
		if err != nil {
			continue
		}
		if c, err := p.Load(); err == nil {
			out = append(out, prefixConfig{p, c})
		}
	}
	return out
}

// findRelease and installRelease reach the catalog (vars for the tests).
var (
	findRelease    = runner.Find
	installRelease = runner.InstallID
)

// keepReleases is how many releases of a followed source an update keeps:
// the newest, and the one before to go back to (runner = "<it>").
const keepReleases = 2

// UpdateRunners brings every followed source to its newest release, then
// removes its older releases beyond keepReleases that no prefix names or
// runs on. It gives what it installed.
func UpdateRunners(ctx context.Context, log io.Writer, progress func(done, total int64)) ([]string, error) {
	var installed []string
	var errs []error
	for _, src := range Followed() {
		r, err := findRelease(src)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src, err))
			continue
		}
		if !r.Installed {
			fmt.Fprintf(log, "%s: %s\n", src, r.Version)
			name, err := installRelease(ctx, r.ID, runner.InstallOptions{Log: log, Progress: progress})
			if err != nil {
				if ctx.Err() != nil {
					return installed, ctx.Err()
				}
				errs = append(errs, fmt.Errorf("%s: %w", src, err))
				continue
			}
			installed = append(installed, name)
		}
		rels := runner.Releases(src)
		for _, old := range rels[min(keepReleases, len(rels)):] {
			if len(RunnerUsers(old)) > 0 {
				continue
			}
			if err := os.RemoveAll(filepath.Join(store.RunnersDir(), old)); err != nil {
				errs = append(errs, err)
				continue
			}
			fmt.Fprintf(log, "removed %s\n", old)
		}
	}
	return installed, errors.Join(errs...)
}

// RemoveRunner deletes a downloaded runner no prefix uses. The system Wine
// is not cellar's to remove.
func RemoveRunner(name string) error {
	if !slices.Contains(runner.List(), name) {
		return fmt.Errorf("runner %q: not a downloaded runner", name)
	}
	if users := RunnerUsers(name); len(users) > 0 {
		return fmt.Errorf("runner %s is used by %s; switch them to another runner first", name, strings.Join(users, ", "))
	}
	return os.RemoveAll(filepath.Join(store.RunnersDir(), name))
}

func DeletePrefix(p *store.Prefix) error {
	if p.Packaged {
		return fmt.Errorf("packaged prefixes are removed with their package")
	}
	if c, err := p.Load(); err == nil {
		if r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs); err == nil {
			if err := r.Kill(p.Pfx, c.Env); err != nil {
				return err // its programs still run: keep the prefix
			}
		}
		for _, a := range c.Apps {
			desktop.Remove(p, a.ID)
		}
	}
	if err := os.RemoveAll(p.Dir); err != nil {
		return err
	}
	// Its icon goes too: a new prefix of the name starts with the default.
	if pr := prefs.Load(); pr.UI.Icons[p.Name] != "" {
		delete(pr.UI.Icons, p.Name)
		prefs.Save(pr)
	}
	return nil
}

// ErrPrefixBusy: a prefix is renamed only with nothing running in it.
var ErrPrefixBusy = errors.New("programs still run in this prefix; end them first (cellar kill)")

// RenamePlan is what renaming a prefix does, to show before it is done.
type RenamePlan struct {
	From      string   `json:"from"`
	To        string   `json:"to"`
	FromDir   string   `json:"from_dir"`
	ToDir     string   `json:"to_dir"`
	Launchers []string `json:"launchers"` // app ids whose menu launcher is rewritten
}

// PlanRename checks a rename can be done and tells what it would do; an
// unchanged name gives a nil plan.
func PlanRename(p *store.Prefix, name string) (*RenamePlan, error) {
	if p.Packaged {
		return nil, fmt.Errorf("packaged prefixes are named after their package")
	}
	name = strings.TrimSpace(name)
	if name == p.Name {
		return nil, nil
	}
	if err := store.CheckName(name); err != nil {
		return nil, err
	}
	dir := filepath.Join(store.PrefixesDir(), name)
	if _, err := os.Lstat(dir); err == nil {
		return nil, fmt.Errorf("prefix %q already exists", name)
	}
	if runner.ServerUp(p.Pfx) {
		return nil, ErrPrefixBusy
	}
	return &RenamePlan{From: p.Name, To: name, FromDir: p.Dir, ToDir: dir, Launchers: desktop.Installed(p)}, nil
}

// RenamePrefix gives a prefix a new name: its directory moves, and with it
// its launchers (named after the prefix, and calling it by name), its
// place in the sidebar's order and its icon. Nothing inside the Wine prefix
// records where it is, so it needs no change; a move within one filesystem also keeps the
// directory's inode, the wineserver's key. What runs in the prefix has the
// old path open, so the rename waits until nothing does.
func RenamePrefix(cellarBin string, p *store.Prefix, name string) (*store.Prefix, error) {
	plan, err := PlanRename(p, name)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return p, nil
	}
	name, dir, launchers := plan.To, plan.ToDir, plan.Launchers
	if err := os.Rename(p.Dir, dir); err != nil {
		return nil, err
	}
	np, err := store.Open(name)
	if err != nil {
		return nil, err
	}
	// A name written in the file (an import may carry one) follows.
	if c, err := config.Load(np.Config); err == nil && c.Name != "" {
		if e, err := config.Edit(np.Config); err == nil {
			e.Set("name", config.Literal(name))
			e.Save()
		}
	}
	pr := prefs.Load()
	moved := false
	if i := slices.Index(pr.UI.Order, p.Name); i >= 0 {
		pr.UI.Order[i], moved = name, true
	}
	if ids, ok := pr.UI.AppOrder[p.Name]; ok {
		delete(pr.UI.AppOrder, p.Name)
		pr.UI.AppOrder[name], moved = ids, true
	}
	if ic, ok := pr.UI.Icons[p.Name]; ok {
		delete(pr.UI.Icons, p.Name)
		pr.UI.Icons[name], moved = ic, true
	}
	if moved {
		prefs.Save(pr)
	}
	// The launchers last: a failure there leaves the prefix renamed, the
	// launchers fixed by turning them off and on.
	c, err := np.Load()
	if err != nil {
		return np, err
	}
	var errs []error
	for _, id := range launchers {
		desktop.Remove(p, id)
		if i := slices.IndexFunc(c.Apps, func(a config.App) bool { return a.ID == id }); i >= 0 {
			if _, err := desktop.Install(cellarBin, np, &c.Apps[i]); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return np, errors.Join(errs...)
}
