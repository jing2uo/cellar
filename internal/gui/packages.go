//go:build !nogui

package gui

// FlatPark wine packages in the GUI. A package's prefix is a row like a
// prefix of cellar's own, named pkgPrefix + its app id (a name no prefix
// of cellar's can have: prefix names take no ':'), and the Service methods
// hand such names to the package's own cellar (internal/packages): what
// its files mean is for its version of cellar to say. Plain file reading
// (icons, the prefix's folders, cellar.toml's text) is done here.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/packages"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/winapp"
)

const pkgPrefix = "pkg:"

// pkgOf is the package a prefix name stands for; ok is false for the name
// of one of cellar's own prefixes.
func (s *Service) pkgOf(name string) (p *packages.Package, ok bool, err error) {
	id, ok := strings.CutPrefix(name, pkgPrefix)
	if !ok {
		return nil, false, nil
	}
	p, found := packages.Lookup(s.roots, id, uiLang)
	if !found {
		return nil, true, errors.New(tr("App {0} not found", id))
	}
	return p, true, nil
}

// pkgErr words for the page what a package's cellar refuses.
func pkgErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case errors.Is(err, packages.ErrNotLaunched):
		return errors.New(tr("This app has not been started yet: start it once from the app menu"))
	case strings.Contains(msg, runner.ErrPackageNoAgent.Error()):
		return errors.New(tr("The app is running but takes no requests from Cellar: close it, or update it"))
	case strings.Contains(msg, "start the app from its own launcher"):
		return errors.New(tr("Start the app from the app menu: it runs in its own sandbox"))
	case strings.Contains(msg, "the app has not set up its prefix yet"):
		return errors.New(tr("The app has not set up its prefix yet: start it once from the app menu"))
	case strings.Contains(msg, appmgrRunnerMsg):
		return errors.New(tr("A FlatPark app runs with its own Wine: its runner cannot be changed"))
	}
	return err
}

// appmgrRunnerMsg is appmgr.ErrPackageRunner as a package's cellar says it.
const appmgrRunnerMsg = "its runner cannot be changed"

// busy tells whether a package's cellar refused for programs running.
func busy(err error) bool {
	return err != nil && strings.Contains(err.Error(), reconcile.ErrBusy.Error())
}

// errPkg refuses what a package's prefix does not do from Cellar.
var (
	errPkgDesktop = func() error {
		return errors.New(tr("A FlatPark app's menu entry comes from Flatpak"))
	}
	errPkgDelete = func() error {
		return errors.New(tr("A FlatPark app's prefix goes when the app is uninstalled"))
	}
	errPkgLaunch = func() error {
		return errors.New(tr("Start it from the app menu"))
	}
	errPkgRevert = func() error {
		return errors.New(tr("A FlatPark app's edits cannot be undone"))
	}
)

// packageRows are the packages' rows, after the prefixes. An installed
// package never started is listed from its files alone: asking its cellar
// would make its data directory.
func (s *Service) packageRows() []PrefixRow {
	pkgs := packages.Find(s.roots, uiLang)
	rows := make([]PrefixRow, len(pkgs))
	var wg sync.WaitGroup
	for i := range pkgs {
		pk := &pkgs[i]
		rows[i] = PrefixRow{Name: pkgPrefix + pk.ID, Label: pk.Name, Source: "package", State: "new", Apps: []AppRow{}, Package: pk}
		if pk.State != packages.OK || pk.Error != "" {
			if pk.State != packages.NotLaunched {
				rows[i].State = "error"
			}
			continue
		}
		wg.Add(1)
		go func(r *PrefixRow) {
			defer wg.Done()
			row, err := pk.Row()
			if err != nil {
				pk.Error, r.State = err.Error(), "error"
				return
			}
			r.Runner, r.Locale, r.FontSets, r.CorePack = row.Runner, row.Locale, row.Fonts, row.CorePack
			// A runner following a source: its releases are the app's own.
			r.RunnerTarget = row.RunnerTarget
			r.RunnerUpdate = runnerUpdate(row.Runner, row.RunnerTarget, filepath.Join(pk.Data, "runners"))
			r.State, r.Config, r.LastRun, r.Error = row.State, row.Config, row.LastRun, row.Error
			if r.FontSets == nil {
				r.FontSets = []string{}
			}
			icons := pk.AppIcons(row.AppRows)
			for _, a := range row.AppRows {
				// The app's own icon, its launcher's, its program's; with
				// none of them the package's stands in.
				ico := packages.DataURL(a.Icon)
				if ico == "" {
					ico = icons[a.ID]
				}
				if ico == "" {
					ico = s.exeIcon(winapp.UnixPath(pk.Pfx(), a.Exe))
				}
				if ico == "" {
					ico = pk.Icon
				}
				r.Apps = append(r.Apps, AppRow{ID: a.ID, Name: a.Name, Exe: a.Exe, Args: winapp.JoinArgs(a.Args), Icon: ico})
			}
		}(&rows[i])
	}
	wg.Wait()
	return rows
}

// exeIcon is the icon in a program's file as a data: URL, "" if none. The
// list is read often: what a file gave is kept until the file changes.
func (s *Service) exeIcon(exe string) string {
	fi, err := os.Stat(exe)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	key := exeKey{exe, fi.Size(), fi.ModTime().UnixNano()}
	if u, ok := s.exeIcons.Load(key); ok {
		return u.(string)
	}
	tmp, err := os.MkdirTemp("", "cellar-icon-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(tmp)
	u, png := "", filepath.Join(tmp, "icon.png")
	if winapp.ExtractIcon(exe, png) == nil {
		u = packages.DataURL(png)
	}
	s.exeIcons.Store(key, u)
	return u
}

type exeKey struct {
	path        string
	size, mtime int64
}

func (s *Service) pkgApplyTask(name string, p *packages.Package) (string, error) {
	if id := s.tasks.running(name); id != "" {
		return id, nil
	}
	return s.tasks.start(name, tr("Apply configuration"), func(log func(string)) error {
		_, err := p.Apply(log)
		return pkgErr(err)
	}), nil
}

func (s *Service) pkgDependencies(p *packages.Package) (DepState, error) {
	st := DepState{Common: []Dep{}, Installed: []string{}}
	d, err := p.Deps()
	if err != nil {
		return st, pkgErr(err)
	}
	st.Want = d.Want
	for _, v := range d.Installed {
		if !slices.Contains(st.Installed, v) {
			st.Installed = append(st.Installed, v)
		}
	}
	// winetricks' list, as the package's winetricks has it: slow to ask, kept.
	s.vmu.Lock()
	verbs, ok := s.pkgVerbs[p.ID]
	s.vmu.Unlock()
	if !ok {
		if verbs, err = p.Verbs(); err != nil {
			return st, pkgErr(err)
		}
		s.vmu.Lock()
		if s.pkgVerbs == nil {
			s.pkgVerbs = map[string][]runner.Verb{}
		}
		s.pkgVerbs[p.ID] = verbs
		s.vmu.Unlock()
	}
	st.Verbs = verbs
	common, err := p.CommonDeps()
	if err != nil {
		return st, pkgErr(err)
	}
	have := map[string]bool{}
	for _, v := range verbs {
		have[v.Verb] = true
	}
	for _, c := range common {
		if have[c.Verb] {
			st.Common = append(st.Common, Dep{c.Verb, c.Note, c.Slow})
		}
	}
	return st, nil
}

// PrefixFonts is what a prefix's settings show of fonts: the English core
// fonts it follows by default and what each font set would use with core
// ("": the default). A package has its own font library; cellar's
// prefixes share cellar's.
type PrefixFonts struct {
	Core    string         `json:"core"`
	Sets    []fonts.Status `json:"sets"`
	Package bool           `json:"package"` // the library is the package's: download from the dialog
	// Shared: whether the prefix has the Microsoft YaHei and SimSun of
	// Cellar's library; a package has them copied into its own.
	Shared *packages.SharedFonts `json:"shared,omitempty"`
}

func (s *Service) PrefixFonts(name, core string) (PrefixFonts, error) {
	p, ok, err := s.pkgOf(name)
	if !ok {
		pf := PrefixFonts{Core: prefs.Load().Fonts.Core, Sets: fonts.Statuses(core), Shared: &packages.SharedFonts{Files: []string{}}}
		if name == "" { // a new prefix
			return pf, nil
		}
		p, c, err := open(name)
		if err != nil {
			return pf, err
		}
		st, err := p.State()
		if err != nil {
			return pf, err
		}
		pf.Shared.On = reconcile.UsesWindowsFonts(p, c, st)
		return pf, nil
	}
	if err != nil {
		return PrefixFonts{}, err
	}
	f, err := p.Fonts(core)
	if f.Sets == nil {
		f.Sets = []fonts.Status{}
	}
	if err != nil {
		return PrefixFonts{Core: f.Core, Sets: f.Sets, Package: true}, pkgErr(err)
	}
	sh, err := p.SharedFonts()
	return PrefixFonts{Core: f.Core, Sets: f.Sets, Package: true, Shared: &sh}, err
}

// SharePackageFonts gives a package the Microsoft YaHei and SimSun of
// Cellar's library, or takes them back; the page applies after.
func (s *Service) SharePackageFonts(name string, on bool) error {
	p, ok, err := s.pkgOf(name)
	if !ok {
		return fmt.Errorf("not a package: %s", name)
	}
	if err != nil {
		return err
	}
	return pkgErr(p.ShareFonts(on, fonts.WindowsExtras()))
}

// PrefixGetFontPack downloads a font pack into a package's library, as a
// task of its row.
func (s *Service) PrefixGetFontPack(name, pack string) (string, error) {
	p, ok, err := s.pkgOf(name)
	if !ok {
		return s.GetFontPack(pack)
	}
	if err != nil {
		return "", err
	}
	if id := s.tasks.running(name); id != "" {
		return id, nil
	}
	pk := config.PackByID(pack)
	if pk == nil {
		return "", fmt.Errorf("no font pack %q", pack)
	}
	return s.tasks.start(name, tr("Download {0}", pk.Name), func(log func(string)) error {
		return pkgErr(p.GetFontPack(pack, log))
	}), nil
}

// PlanRestore is what RestorePackage would change, for the GUI to confirm.
func (s *Service) PlanRestore(name string) (*packages.Restore, error) {
	p, ok, err := s.pkgOf(name)
	if !ok {
		return nil, fmt.Errorf("not a package: %s", name)
	}
	if err != nil {
		return nil, err
	}
	r, err := p.PlanRestore()
	return r, pkgErr(err)
}

// RestorePackage puts a package's settings back as installed; the page
// applies after.
func (s *Service) RestorePackage(name string) error {
	p, ok, err := s.pkgOf(name)
	if !ok {
		return fmt.Errorf("not a package: %s", name)
	}
	if err != nil {
		return err
	}
	if s.tasks.running(name) != "" {
		return errors.New(tr("This prefix still has a running task; wait for it to finish"))
	}
	return pkgErr(p.Restore())
}

// DeletePackageData removes what an uninstalled package left behind.
func (s *Service) DeletePackageData(name string) error {
	id, ok := strings.CutPrefix(name, pkgPrefix)
	if !ok {
		return fmt.Errorf("not a package: %s", name)
	}
	return packages.RemoveData(s.roots, id)
}

// pkgRunInstaller runs an installer from the host only with the app
// closed: running, the command would go into the app's sandbox, which
// may not see the file.
func pkgRunInstaller(p *packages.Package, path string) error {
	if _, err := p.Row(); err != nil {
		return pkgErr(err)
	}
	if p.Running {
		return errors.New(tr("The app is running: close it first, then run the installer"))
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	return pkgErr(p.Launch(path))
}
