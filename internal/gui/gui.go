//go:build !nogui

// Package gui is the Wails front end. It is another client of the same
// engine the CLI drives; launching programs goes through `cellar run` in a
// child process, so a closed window never takes a running app with it.
package gui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/jing2uo/cellar/internal/about"
	"github.com/jing2uo/cellar/internal/appmgr"
	"github.com/jing2uo/cellar/internal/cleanup"
	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/desktop"
	"github.com/jing2uo/cellar/internal/display"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/importer"
	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/packages"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/internal/winapp"
	"github.com/jing2uo/cellar/locales"
)

// AppID is the Flatpak id; Wails passes it to GTK so WebKit's sandboxed
// web process gets an a11y bus name the Flatpak portal accepts.
const AppID = "org.flatpark.Cellar"

// Run opens the window; view picks the first page ("runners", or a prefix
// name), "" for the default.
func Run(version, view string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// GTK's default Vulkan renderer cannot import the dmabufs WebKit hands it
	// on some GPUs (Intel Lunar Lake's CCS modifier): it reads every frame
	// back to the CPU, and the window stalls for seconds while the page
	// animates. The GL renderer imports them directly.
	if os.Getenv("GSK_RENDERER") == "" {
		os.Setenv("GSK_RENDERER", "gl")
	}
	svc := &Service{self: self, version: version, roots: packages.DefaultRoots()}
	app := application.New(application.Options{
		Name:        "Cellar",
		Description: "Wine prefixes from cellar.toml",
		Services:    []application.Service{application.NewService(svc)},
		Assets:      application.AssetOptions{Handler: application.BundledAssetFileServer(Page())},
		Linux:       application.LinuxOptions{ApplicationID: AppID},
	})
	svc.app = app
	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:     "Cellar",
		Width:     1080,
		Height:    720,
		MinWidth:  720,
		MinHeight: 460,
		URL:       "/#" + view,
	})
	// The page's top rows are the title bar (titlebar.go).
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		plainTitlebar(win)
	})
	return app.Run()
}

type Service struct {
	self    string
	version string
	app     *application.App
	tasks   tasks

	mu        sync.Mutex
	bottleDir string // picked in the import page; replaces the default places
	cellarDir string // likewise, for prefixes of another cellar

	vmu      sync.Mutex
	verbs    []runner.Verb            // winetricks' list, once asked
	pkgVerbs map[string][]runner.Verb // each package's, by id
	exeIcons sync.Map                 // exeIcon's, by exeKey

	roots packages.Roots // where FlatPark wine packages are looked for
}

type Env struct {
	Version  string `json:"version"`
	Home     string `json:"home"`
	UserHome string `json:"user_home"` // the GUI shows paths under it as ~
	Packaged bool   `json:"packaged"`
	Flatpak  bool   `json:"flatpak"`
	// PkgStart: a package's apps can be started from here, through
	// flatpak run on the host (packages.CanStart).
	PkgStart bool          `json:"pkg_start"`
	Runners  []runner.Info `json:"runners"`
	Default  string        `json:"default_runner"`
	// Follow are the sources a prefix may follow: those with a release
	// installed, each with the one it stands for now.
	Follow   []Follow         `json:"follow"`
	Locales  []config.Locale  `json:"locales"`
	FontSets []config.FontSet `json:"font_sets"`
	// HostLocale and DefaultFontSets are what a new prefix starts with.
	HostLocale      string   `json:"host_locale"`
	DefaultFontSets []string `json:"default_font_sets"`
	// Lang is the GUI's language: en (the source), or a locale file's
	// code under locales/ (locales.Codes). Languages are the ones the
	// settings offer, each named in itself (locales.List). Theme is light,
	// dark or "" for the system's.
	Lang      string         `json:"lang"`
	Languages []locales.Lang `json:"languages"`
	Theme     string         `json:"theme"`
	// AppView is how prefix pages show their apps: "" cards, list rows.
	AppView string `json:"app_view"`
}

func (s *Service) Env() Env {
	def, _ := runner.Default()
	infos := runner.Infos()
	ui := prefs.Load().UI
	userHome, _ := os.UserHomeDir()
	if infos == nil {
		infos = []runner.Info{}
	}
	return Env{
		Version: s.version, Home: store.Home(), UserHome: userHome, Packaged: store.Packaged(), Flatpak: runner.InFlatpak(), PkgStart: packages.CanStart(),
		Runners: infos, Default: def, Follow: follows(infos),
		Locales: config.Locales, FontSets: config.FontSets,
		HostLocale: config.HostLocale(), DefaultFontSets: config.DefaultFontSets(config.HostLocale()),
		Lang: uiLang, Languages: locales.List(), Theme: ui.Theme, AppView: ui.AppView,
	}
}

type Follow struct {
	ID      string `json:"id"`     // the source: what cellar.toml names
	Name    string `json:"name"`   // as the catalog calls it
	Target  string `json:"target"` // the newest release installed
	Version string `json:"version"`
	Used    bool   `json:"used"` // some prefix follows it
}

// follows lists the sources with a release installed, for the pickers.
func follows(infos []runner.Info) []Follow {
	out := []Follow{}
	used := appmgr.Followed()
	for _, src := range runner.Sources {
		target, follow, err := runner.Target(src.ID)
		if !follow || err != nil {
			continue
		}
		f := Follow{ID: src.ID, Name: src.Name, Target: target, Used: slices.Contains(used, src.ID)}
		for _, i := range infos {
			if i.Name == target {
				f.Version = i.Version
			}
		}
		out = append(out, f)
	}
	return out
}

type Catalog struct {
	Releases []runner.Release `json:"releases"`
	Warnings []string         `json:"warnings"`
}

// Available lists what can be downloaded: per source the newest releases,
// the page showing the first and the rest on demand.
func (s *Service) Available() (Catalog, error) {
	rels, warns, err := runner.Available(8)
	if rels == nil {
		rels = []runner.Release{}
	}
	if warns == nil {
		warns = []string{}
	}
	return Catalog{Releases: rels, Warnings: warns}, err
}

// FontStatus tells what each font set would use on this machine (it runs
// fc-list, so the dialogs ask for it, not every refresh).
func (s *Service) FontStatus(core string) []fonts.Status { return fonts.Statuses(core) }

// Prefs and SavePrefs are cellar's own settings (the settings page).
func (s *Service) Prefs() prefs.Prefs { return prefs.Load() }

func (s *Service) SavePrefs(p prefs.Prefs) error {
	// The pages hold the settings from when they rendered; the orders are
	// SetPrefixOrder's and SetAppOrder's, the view SetAppView's, the icons
	// SetPrefixIcon's, and a change since must not be undone.
	cur := prefs.Load().UI
	p.UI.Order, p.UI.AppOrder, p.UI.AppView, p.UI.Icons = cur.Order, cur.AppOrder, cur.AppView, cur.Icons
	if err := prefs.Save(p); err != nil {
		return err
	}
	uiLang = effectiveLang(p)
	return nil
}

// uiLang is the language the GUI speaks: en (the source), or a code under
// locales/; tr picks its text.
var uiLang = effectiveLang(prefs.Load())

// effectiveLang is the language the GUI speaks: CELLAR_LANG when it names
// a supported language, else the user's setting, else the system locale's
// (LANGUAGE/LC_ALL/LC_MESSAGES/LANG, by locales.EnvCandidates), else en.
func effectiveLang(p prefs.Prefs) string {
	codes := locales.Codes()
	if l := os.Getenv("CELLAR_LANG"); l != "" {
		if c := locales.Match(l, codes); c != "" {
			return c
		}
	}
	if p.UI.Language != "" && slices.Contains(codes, p.UI.Language) {
		return p.UI.Language
	}
	if c := locales.MatchAny(locales.EnvCandidates(), codes); c != "" {
		return c
	}
	return locales.Source
}

// tr is a message the GUI shows, in its language: key is the English
// source text, translated through the locale file of uiLang (the key
// itself when there is none). {0}, {1}… are filled from args, as in the
// page's t().
func tr(key string, args ...any) string {
	s := key
	if v, ok := locales.Lookup(uiLang, key); ok && v != "" {
		s = v
	}
	return locales.Fill(s, args...)
}

// FontPacks lists the font library's packs.
func (s *Service) FontPacks() []fonts.PackStatus {
	fonts.Rescan()
	return fonts.Packs()
}

// fontTask names the library's download task: not a prefix name, which
// cannot start with @.
const fontTask = "@fonts"

// GetFontPack downloads a pack in the background; the page polls Task.
func (s *Service) GetFontPack(id string) (string, error) {
	if t := s.tasks.running(fontTask); t != "" {
		return t, nil
	}
	pk := config.PackByID(id)
	if pk == nil {
		return "", fmt.Errorf("no font pack %q", id)
	}
	return s.tasks.start(fontTask, tr("Download {0}", pk.Name), func(log func(string)) error {
		return fonts.GetPack(id, func(done, total int, file string) {
			log(fmt.Sprintf("%d/%d %s", done, total, file))
		})
	}), nil
}

// FontTask is the library download running now, if any.
func (s *Service) FontTask() string { return s.tasks.running(fontTask) }

// LibraryFonts tells whether the library has Microsoft YaHei and SimSun,
// which no pack brings.
func (s *Service) LibraryFonts() []fonts.WindowsFont { return fonts.WindowsFonts() }

func (s *Service) RemoveFontPack(id string) error { return fonts.RemovePack(id) }

// AddFonts asks for files of Microsoft YaHei and SimSun and copies them into the library; it gives
// how many were added, 0 when cancelled.
func (s *Service) AddFonts() (int, error) {
	home, _ := os.UserHomeDir()
	files, err := s.app.Dialog.OpenFile().
		SetTitle(tr("Choose the files of Microsoft YaHei and SimSun")).
		SetDirectory(home).
		AddFilter(tr("Fonts (*.ttf, *.ttc, *.otf, *.otc)"), "*.ttf;*.ttc;*.otf;*.otc;*.TTF;*.TTC;*.OTF;*.OTC").
		PromptForMultipleSelection()
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, f := range files {
		if err := fonts.AddExtra(f); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// OpenFontDir shows the font library in the file manager, to put fonts in
// by hand when a download cannot get through.
func (s *Service) OpenFontDir() error {
	if err := os.MkdirAll(fonts.LibraryDir(), 0o755); err != nil {
		return err
	}
	return s.app.Browser.OpenURL("file://" + fonts.LibraryDir())
}

// CopyText puts text on the clipboard.
func (s *Service) CopyText(text string) error {
	if !s.app.Clipboard.SetText(text) {
		return errors.New("clipboard unavailable")
	}
	return nil
}

// OpenRunnerDir opens runners/, where a Wine unpacked by hand is picked up.
func (s *Service) OpenRunnerDir() error {
	if err := os.MkdirAll(store.RunnersDir(), 0o755); err != nil {
		return err
	}
	return s.app.Browser.OpenURL("file://" + store.RunnersDir())
}

// OpenHome opens cellar's data directory (prefixes, runners, fonts).
func (s *Service) OpenHome() error {
	if err := os.MkdirAll(store.Home(), 0o755); err != nil {
		return err
	}
	return s.app.Browser.OpenURL("file://" + store.Home())
}

// OpenPrefixDir opens the prefix's own directory: cellar.toml, pfx/, runs/.
func (s *Service) OpenPrefixDir(name string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return s.app.Browser.OpenURL("file://" + pk.Data)
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return s.app.Browser.OpenURL("file://" + p.Dir)
}

// About is what the settings' General tab shows: cellar and the system
// it runs on, for a bug report.
func (s *Service) About() about.Info { return about.Get(s.version) }

// RemoveRunner deletes a downloaded runner that no prefix uses.
func (s *Service) RemoveRunner(name string) error { return appmgr.RemoveRunner(name) }

// runnerTask names the runner download task: one at a time (a second
// would only split the bandwidth), not a prefix name (those cannot start
// with @).
const runnerTask = "@runner"

// InstallRunner downloads "<source>[@<version>]" in the background and
// returns the task, which the page polls (Task) and may cancel
// (CancelTask). With a download already running, it returns that one.
func (s *Service) InstallRunner(id string) (string, error) {
	if t := s.tasks.running(runnerTask); t != "" {
		return t, nil
	}
	return s.tasks.startCtx(runnerTask, id, true, func(ctx context.Context, log func(string), progress func(float64)) error {
		name, err := runner.InstallID(ctx, id, runner.InstallOptions{
			Log: lineWriter(log),
			Progress: func(done, total int64) {
				if total > 0 {
					progress(float64(done) / float64(total))
				}
			},
		})
		if err == nil {
			log(tr("Installed {0}", name))
		}
		return err
	}), nil
}

// UpdateRunners downloads the newest release of every followed source in
// the background (the runner page's button): the prefixes', then each
// FlatPark app's that follows one, through its own cellar. The task as
// InstallRunner's.
func (s *Service) UpdateRunners() (string, error) {
	if t := s.tasks.running(runnerTask); t != "" {
		return t, nil
	}
	return s.tasks.startCtx(runnerTask, tr("Update followed runners"), true, func(ctx context.Context, log func(string), progress func(float64)) error {
		// The catalog, fresh: the apps' updates are told from it.
		_, warns, err := runner.Available(1)
		if err != nil {
			return err
		}
		for _, w := range warns {
			log(w)
		}
		installed, err := appmgr.UpdateRunners(ctx, lineWriter(log), func(done, total int64) {
			if total > 0 {
				progress(float64(done) / float64(total))
			}
		})
		var errs []error
		if err != nil {
			errs = append(errs, err)
		}
		for _, r := range s.packageRows() {
			if ctx.Err() != nil {
				break
			}
			if r.RunnerUpdate == "" {
				continue
			}
			log(tr("{0}: updating runner {1}", r.Label, r.Runner))
			if err := r.Package.UpdateRunner(ctx, log, progress); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", r.Label, pkgErr(err)))
				continue
			}
			installed = append(installed, r.Label+" "+r.Runner+" "+r.RunnerUpdate)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(installed) == 0 && len(errs) == 0 {
			log(tr("Up to date"))
		} else if len(installed) > 0 {
			log(tr("Updated: {0}", strings.Join(installed, ", ")))
		}
		return errors.Join(errs...)
	}), nil
}

// PkgUpdateRunner has a FlatPark app's cellar update the runner it
// follows; the app takes it up when next started. A task of the app's.
func (s *Service) PkgUpdateRunner(name string) (string, error) {
	pk, ok, err := s.pkgOf(name)
	if !ok {
		return "", fmt.Errorf("not a package: %s", name)
	}
	if err != nil {
		return "", err
	}
	if id := s.tasks.running(name); id != "" {
		return id, nil
	}
	return s.tasks.startCtx(name, tr("Update the runner"), true, func(ctx context.Context, log func(string), progress func(float64)) error {
		if err := pk.UpdateRunner(ctx, log, progress); err != nil {
			return pkgErr(err)
		}
		log(tr("Done: the app uses it when next started"))
		return nil
	}), nil
}

// AutoUpdateRunners starts UpdateRunners when the settings ask for it;
// the page calls it once, at start. "" when they do not.
func (s *Service) AutoUpdateRunners() (string, error) {
	if !prefs.Load().Runners.AutoUpdate {
		return "", nil
	}
	return s.UpdateRunners()
}

// RunnerTask is the runner download running now, if any.
func (s *Service) RunnerTask() string { return s.tasks.running(runnerTask) }

// CancelTask stops a task that can be stopped (a runner download).
func (s *Service) CancelTask(id string) error { return s.tasks.cancel(id) }

// lineWriter turns writes into log lines.
type lineWriter func(string)

func (w lineWriter) Write(p []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			w(l)
		}
	}
	return len(p), nil
}

type AppRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Exe     string `json:"exe"`
	Args    string `json:"args"`           // as one Windows command line
	Icon    string `json:"icon,omitempty"` // data: URL
	Desktop bool   `json:"desktop"`        // launcher installed
}

type PrefixRow struct {
	Name     string       `json:"name"`
	Label    string       `json:"label"`  // what the page calls it: the name, a package's own name
	Source   string       `json:"source"` // local | package
	Runner   string       `json:"runner"`
	Locale   string       `json:"locale"`
	FontSets []string     `json:"font_sets"`
	CorePack string       `json:"core_pack"` // the English core fonts it uses: mscore | liberation
	State    string       `json:"state"`     // new | applied | changed | error
	Apps     []AppRow     `json:"apps"`
	Config   string       `json:"config"`
	Error    string       `json:"error,omitempty"`
	LastRun  *launch.Meta `json:"last_run,omitempty"`
	// Package: a FlatPark wine package's prefix (packages.go).
	Package *packages.Package `json:"package,omitempty"`
	// RunnerTarget: the release a runner following a source stands for;
	// RunnerUpdate: a newer release of it, as the cached catalog knows.
	RunnerTarget string `json:"runner_target,omitempty"`
	RunnerUpdate string `json:"runner_update,omitempty"`
	// Icon is a local prefix's sidebar icon as set: an emoji, app:<id>, or
	// "" for the default (prefs.UI.Icons).
	Icon string `json:"icon,omitempty"`
	// Running: a wineserver serves a local prefix; a package's is
	// Package.Running.
	Running bool `json:"running,omitempty"`
}

// runnerUpdate is the version of the newer release of the source a runner
// follows, if the cached catalog has one; runners is where its releases
// are (the package's, for a package). Never goes to the network.
func runnerUpdate(follow, target, runners string) string {
	if target == "" {
		return ""
	}
	rel, ok := runner.NewestKnown(follow)
	if !ok || !runner.Newer(rel, filepath.Join(runners, target)) {
		return ""
	}
	return rel.Version
}

func (s *Service) Prefixes() ([]PrefixRow, error) {
	names, err := store.List()
	if err != nil {
		return nil, err
	}
	ui := prefs.Load().UI
	order := ui.Order
	rank := func(n string) int {
		if i := slices.Index(order, n); i >= 0 {
			return i
		}
		return len(order)
	}
	// store.List is sorted by name, so a stable sort keeps the rest by name.
	slices.SortStableFunc(names, func(a, b string) int { return rank(a) - rank(b) })
	rows := []PrefixRow{}
	for _, n := range names {
		r := PrefixRow{Name: n, Label: n, Icon: ui.Icons[n], Source: "local", State: "error", Apps: []AppRow{}}
		p, err := store.Open(n)
		var c *config.Config
		if err == nil {
			r.Config = p.Config
			c, err = p.Load()
		}
		if err != nil {
			r.Error = err.Error()
			rows = append(rows, r)
			continue
		}
		st, _ := p.State()
		r.Running = runner.ServerUp(p.Pfx)
		r.Runner, r.Locale, r.FontSets = c.Runner, c.Locale, c.FontSets
		r.RunnerTarget, _, _ = runner.Target(c.Runner)
		r.RunnerUpdate = runnerUpdate(c.Runner, r.RunnerTarget, store.RunnersDir())
		r.CorePack = fonts.CorePack(c.Fonts.Core)
		switch {
		case st.Hash == "":
			r.State = "new"
		case st.Hash != c.Hash(), reconcile.Drifted(p, c, st):
			r.State = "changed"
		default:
			r.State = "applied"
		}
		for _, a := range c.Apps {
			name := a.Name
			if name == "" {
				name = a.ID
			}
			row := AppRow{ID: a.ID, Name: name, Exe: a.Exe, Args: winapp.JoinArgs(a.Args), Icon: iconURL(p, a.Icon)}
			_, err := os.Stat(filepath.Join(desktop.Dir(), desktop.FileName(p.Name, a.ID)))
			row.Desktop = err == nil
			r.Apps = append(r.Apps, row)
		}
		if runs, _ := launch.Runs(p); len(runs) > 0 {
			r.LastRun = &runs[0]
		}
		rows = append(rows, r)
	}
	// The packages stay after the prefixes, in the dragged order among them.
	pkgs := s.packageRows()
	slices.SortStableFunc(pkgs, func(a, b PrefixRow) int { return rank(a.Name) - rank(b.Name) })
	rows = append(rows, pkgs...)
	for i := range rows {
		sortApps(rows[i].Apps, ui.AppOrder[rows[i].Name])
	}
	return rows, nil
}

// sortApps puts apps in the dragged order; the rest follow in their own.
func sortApps(apps []AppRow, order []string) {
	if len(order) == 0 {
		return
	}
	rank := func(id string) int {
		if i := slices.Index(order, id); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(apps, func(a, b AppRow) int { return rank(a.ID) - rank(b.ID) })
}

// SetPrefixOrder keeps the sidebar's order after a drag: the prefixes and
// the packages (pkgPrefix + app id).
func (s *Service) SetPrefixOrder(names []string) error {
	p := prefs.Load()
	p.UI.Order = names
	return prefs.Save(p)
}

// SetAppOrder keeps a prefix's apps in their order after a drag.
func (s *Service) SetAppOrder(name string, ids []string) error {
	p := prefs.Load()
	if p.UI.AppOrder == nil {
		p.UI.AppOrder = map[string][]string{}
	}
	p.UI.AppOrder[name] = ids
	return prefs.Save(p)
}

// SetPrefixIcon sets the sidebar icon of a prefix: an emoji, "app:<id>"
// for one of its apps' icons, or "" for the default.
func (s *Service) SetPrefixIcon(name, icon string) error {
	if _, ok, _ := s.pkgOf(name); ok {
		return errors.New(tr("A FlatPark app shows its own icon"))
	}
	if err := prefs.CheckIcon(icon); err != nil {
		return err
	}
	p := prefs.Load()
	if icon == "" {
		delete(p.UI.Icons, name)
	} else {
		if p.UI.Icons == nil {
			p.UI.Icons = map[string]string{}
		}
		p.UI.Icons[name] = icon
	}
	return prefs.Save(p)
}

// SetAppView picks how prefix pages show their apps: cards or a list.
func (s *Service) SetAppView(view string) error {
	p := prefs.Load()
	p.UI.AppView = view
	return prefs.Save(p)
}

func open(name string) (*store.Prefix, *config.Config, error) {
	p, err := store.Open(name)
	if err != nil {
		return nil, nil, err
	}
	c, err := p.Load()
	return p, c, err
}

func (s *Service) Plan(name string) (*reconcile.Plan, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		pl, err := pk.Plan()
		return pl, pkgErr(err)
	}
	p, c, err := open(name)
	if err != nil {
		return nil, err
	}
	return reconcile.Compute(p, c, false)
}

func (s *Service) Apply(name string) (*reconcile.Plan, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		pl, err := pk.Apply(func(string) {})
		return pl, pkgErr(err)
	}
	pl, err := s.Plan(name)
	if err != nil {
		return nil, err
	}
	return pl, pl.Apply(func(string) {})
}

func (s *Service) Runs(name string) ([]launch.Meta, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return []launch.Meta{}, err
		}
		if pk.State == packages.NotLaunched {
			return []launch.Meta{}, nil
		}
		runs, err := pk.Runs()
		return runs, pkgErr(err)
	}
	p, err := store.Open(name)
	if err != nil {
		return nil, err
	}
	runs, err := launch.Runs(p)
	if runs == nil {
		runs = []launch.Meta{}
	}
	return runs, err
}

func (s *Service) ClearRuns(name string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.ClearRuns())
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return launch.ClearRuns(p)
}

// CleanScan lists what the prefix's clean-up would remove, by kind
// (cleanup.Scan), for the clean-up dialog to offer.
func (s *Service) CleanScan(name string) ([]cleanup.Item, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		items, err := pk.CleanScan(s.self)
		return items, pkgErr(err)
	}
	p, c, err := open(name)
	if err != nil {
		return nil, err
	}
	r, _ := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs) // none: stale builtins unknown
	return cleanup.Scan(p, r), nil
}

// Clean removes the kinds picked in the clean-up dialog, and returns what
// it removed.
func (s *Service) Clean(name string, kinds []string) ([]cleanup.Item, error) {
	pk, ok, err := s.pkgOf(name)
	if err != nil {
		return nil, err
	}
	if s.tasks.running(name) != "" {
		return nil, errors.New(tr("This prefix still has a running task; wait for it to finish"))
	}
	if ok {
		done, err := pk.Clean(s.self, kinds)
		if err != nil && strings.Contains(err.Error(), cleanup.ErrBusy.Error()) {
			return nil, errCleanBusy()
		}
		return done, pkgErr(err)
	}
	p, c, err := open(name)
	if err != nil {
		return nil, err
	}
	r, _ := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	ks := make([]cleanup.Kind, len(kinds))
	for i, k := range kinds {
		ks[i] = cleanup.Kind(k)
	}
	done, err := cleanup.Clean(p, r, ks)
	if errors.Is(err, cleanup.ErrBusy) {
		return nil, errCleanBusy()
	}
	return done, err
}

func errCleanBusy() error {
	return errors.New(tr("Programs are running in the prefix: end them before emptying its temp directories"))
}

// CacheEntries lists winetricks' download cache, each file with the verbs
// that install from it and the prefixes using them.
func (s *Service) CacheEntries() []cleanup.CacheEntry { return cleanup.CacheEntries() }

// RemoveCacheEntry removes one file of winetricks' download cache.
func (s *Service) RemoveCacheEntry(path string) error { return cleanup.RemoveCacheEntry(path) }

// ClearCache empties winetricks' download cache.
func (s *Service) ClearCache() error { return cleanup.ClearCache() }

func (s *Service) Log(name, id string) (string, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return "", err
		}
		text, err := pk.Log(id)
		return text, pkgErr(err)
	}
	runs, err := s.Runs(name)
	if err != nil {
		return "", err
	}
	for _, m := range runs {
		if m.ID == id {
			b, err := os.ReadFile(m.Log)
			if err != nil {
				return "", err
			}
			lines := strings.Split(string(b), "\n")
			for i, l := range lines {
				lines[i] = launch.Readable(l)
			}
			return strings.Join(lines, "\n"), nil
		}
	}
	return "", errors.New("no such run")
}

func (s *Service) ReadConfig(name string) (string, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(pk.Config())
		return string(b), err
	}
	p, err := store.Open(name)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p.Config)
	return string(b), err
}

// SaveConfig writes cellar.toml only if it still loads; the old file is kept
// otherwise.
func (s *Service) SaveConfig(name, text string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.SaveConfig(text))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return appmgr.SaveConfig(s.self, p, text)
}

// PatchInfo is what the advanced settings' DLL tab shows: the library's
// DLLs for the Wine the prefix runs on.
type PatchInfo struct {
	Wine      string              `json:"wine"`      // 11.0; "" when it could not be told
	Supported bool                `json:"supported"` // the runner takes patched DLLs
	DLLs      []PatchDLL          `json:"dlls"`
	Wrong     []runner.WrongPatch `json:"wrong"`   // among them, but not for this Wine: not used
	Others    []string            `json:"others"`  // other Wine versions the library has DLLs for
	Shipped   bool                `json:"shipped"` // DLLs came with the package, not from the user's library
}

// PatchDLL is one DLL by name, both builds of it.
type PatchDLL struct {
	Name string `json:"name"`
	X86  bool   `json:"x86"`
	X64  bool   `json:"x64"`
}

// patchTarget is where a prefix's patched DLLs are taken from and its Wine
// version; ok is false for a runner that takes none. The first of dirs is
// its library (a package has its own), the one to add to; a package may
// ship more.
func (s *Service) patchTarget(name string) (dirs []string, wine string, ok bool, err error) {
	if pk, is, err := s.pkgOf(name); is {
		if err != nil {
			return nil, "", false, err
		}
		pl, err := pk.Plan()
		if err != nil {
			return nil, "", false, pkgErr(err)
		}
		return []string{filepath.Join(pk.Data, "patches"), runner.PackagePatches(pk.Files)}, strings.TrimPrefix(pl.Wine, "wine-"), true, nil
	}
	p, c, err := open(name)
	if err != nil {
		return nil, "", false, err
	}
	if r, err := runner.ForPrefix(p.Pfx, c.Runner, nil); err == nil {
		wine = strings.TrimPrefix(r.Version(), "wine-")
		ok = r.TakesPatches()
	}
	return runner.PatchDirs(), wine, ok, nil
}

func patchDLLs(files []string) []PatchDLL {
	out := []PatchDLL{}
	for _, f := range files {
		n := strings.ToLower(filepath.Base(f))
		i := slices.IndexFunc(out, func(d PatchDLL) bool { return d.Name == n })
		if i < 0 {
			i = len(out)
			out = append(out, PatchDLL{Name: n})
		}
		if strings.HasPrefix(f, "i386-") {
			out[i].X86 = true
		} else {
			out[i].X64 = true
		}
	}
	return out
}

func (s *Service) PatchInfo(name string) (PatchInfo, error) {
	dirs, wine, ok, err := s.patchTarget(name)
	if err != nil {
		return patchInfo(nil, "", false), err
	}
	return patchInfo(dirs, wine, ok), nil
}

// patchInfo looks in dirs as the runner does: the DLLs shown are those used.
func patchInfo(dirs []string, wine string, ok bool) PatchInfo {
	info := PatchInfo{Wine: wine, Supported: ok, DLLs: []PatchDLL{}, Wrong: []runner.WrongPatch{}, Others: []string{}}
	if set := runner.PatchesFor(wine, dirs); set != nil {
		info.DLLs = patchDLLs(set.Files)
		info.Wrong = append(info.Wrong, set.Wrong...)
		info.Shipped = filepath.Dir(set.Dir) != dirs[0]
	}
	for _, d := range dirs {
		for _, set := range runner.Patches(d) {
			if set.Wine != wine && !slices.Contains(info.Others, set.Wine) {
				info.Others = append(info.Others, set.Wine)
			}
		}
	}
	return info
}

// AddedPatches is what adding files did: the DLLs copied, by Wine version,
// or with Unknown, nothing yet: those DLLs do not say which Wine they are
// for, and AddPatchFiles is to be called with Files and the answer.
type AddedPatches struct {
	Added   []AddedPatch `json:"added"`
	Unknown []string     `json:"unknown"`
	Files   []string     `json:"files"`
}

type AddedPatch struct {
	Wine string     `json:"wine"`
	DLLs []PatchDLL `json:"dlls"`
}

// AddPatches asks for patched DLLs, or a wine-patch archive of them, and
// copies them into the prefix's library; nothing when cancelled.
func (s *Service) AddPatches(name string) (AddedPatches, error) {
	home, _ := os.UserHomeDir()
	files, err := s.app.Dialog.OpenFile().
		SetTitle(tr("Choose a wine-patch archive, or patched DLLs")).
		SetDirectory(home).
		AddFilter(tr("Patched Wine DLLs (wine-patch-*.tar.xz, *.dll)"), "wine-patch-*.tar.xz;*.dll").
		AddFilter(tr("All files"), "*").
		PromptForMultipleSelection()
	if err != nil || len(files) == 0 {
		return AddedPatches{Added: []AddedPatch{}, Unknown: []string{}, Files: []string{}}, err
	}
	return s.AddPatchFiles(name, files, "")
}

// AddPatchFiles copies the files; wine is the version of those that do not
// say theirs.
func (s *Service) AddPatchFiles(name string, files []string, wine string) (AddedPatches, error) {
	out := AddedPatches{Added: []AddedPatch{}, Unknown: []string{}, Files: files}
	dirs, _, _, err := s.patchTarget(name)
	if err != nil {
		return out, err
	}
	added, err := runner.AddPatches(dirs[0], files, strings.TrimSpace(wine))
	if unknown := (*runner.UnknownWineError)(nil); errors.As(err, &unknown) {
		out.Unknown = unknown.Names
		return out, nil
	}
	for _, a := range added {
		out.Added = append(out.Added, AddedPatch{a.Wine, patchDLLs(a.Files)})
	}
	return out, err
}

// OpenPatchDir shows the prefix's library in the file manager, at the
// directories its Wine's DLLs go in.
func (s *Service) OpenPatchDir(name string) error {
	dirs, wine, ok, err := s.patchTarget(name)
	if err != nil {
		return err
	}
	dir := dirs[0]
	if ok && wine != "" {
		dir = filepath.Join(dir, wine)
		for _, arch := range []string{"i386-windows", "x86_64-windows"} {
			if err := os.MkdirAll(filepath.Join(dir, arch), 0o755); err != nil {
				return err
			}
		}
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return s.app.Browser.OpenURL("file://" + dir)
}

// PatchedDLLs is the DLLs a cellar.toml text not saved yet names, and
// SetPatchedDLLs gives the text with others.
func (s *Service) PatchedDLLs(text string) ([]string, error) { return config.PatchedDLLs(text) }

func (s *Service) SetPatchedDLLs(text string, names []string) (string, error) {
	return config.SetPatchedDLLs(text, names)
}

// Tweaks are the advanced settings' switches.
func (s *Service) Tweaks() []config.Tweak { return config.Tweaks }

// TweakState is each switch's choice in a cellar.toml text not saved yet.
func (s *Service) TweakState(text string) (map[string]string, error) {
	return config.TweakState(text)
}

// SetTweak sets a switch in a cellar.toml text and returns the text; the
// advanced settings dialog saves it with SaveConfig.
func (s *Service) SetTweak(text, id, choice string) (string, error) {
	return config.SetTweak(text, id, choice)
}

// Launch starts `cellar run` detached and returns at once; the run shows up
// in Runs when it ends.
func (s *Service) Launch(name, app, exe string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		// A package's apps run in its sandbox: through flatpak run on the
		// host when that is allowed, else from its launcher. Other programs
		// (Wine's tools) run from here.
		if exe == "" {
			if !packages.CanStart() {
				return errPkgLaunch()
			}
			return pkgErr(pk.Start(app))
		}
		return pkgErr(pk.Launch(exe))
	}
	args := []string{"run", name}
	if app != "" {
		args[1] = name + "/" + app
	}
	if exe != "" {
		args = append(args, "--exe", exe)
	}
	cmd := exec.Command(s.self, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// Create makes the prefix and starts its first apply (wineboot, fonts),
// returning the task id.
// Create makes a prefix with the settings dialog's fields, and its icon,
// then sets it up. An empty runner is the default runner as it is now.
func (s *Service) Create(name string, st config.Settings, icon string) (string, error) {
	if st.Runner == "" {
		var err error
		if st.Runner, err = runner.Default(); err != nil {
			return "", err
		}
	}
	if err := runner.Check(st.Runner); err != nil {
		return "", err
	}
	if err := prefs.CheckIcon(icon); err != nil {
		return "", err
	}
	if st.FontSets == nil {
		st.FontSets = []string{}
	}
	p, err := store.Create(name, st.Runner, st.Locale, st.FontSets)
	if err != nil {
		return "", err
	}
	if err := config.WriteSettings(p.Config, st); err != nil {
		os.RemoveAll(p.Dir)
		return "", err
	}
	if icon != "" {
		if err := s.SetPrefixIcon(name, icon); err != nil {
			os.RemoveAll(p.Dir)
			return "", err
		}
	}
	return s.ApplyTask(name)
}

func iconURL(p *store.Prefix, rel string) string {
	if rel == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(p.Dir, rel))
	if err != nil || len(b) > 1<<20 {
		return ""
	}
	mime := "image/png"
	if strings.HasSuffix(strings.ToLower(rel), ".svg") {
		mime = "image/svg+xml"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)
}

// Desktop installs (or with remove, deletes) the host launcher of an app.
func (s *Service) Desktop(name, app string, remove bool) (string, error) {
	if _, ok, _ := s.pkgOf(name); ok {
		return "", errPkgDesktop()
	}
	p, c, err := open(name)
	if err != nil {
		return "", err
	}
	if remove {
		return desktop.Remove(p, app)
	}
	a, err := c.App(app)
	if err != nil {
		return "", err
	}
	return desktop.Install(s.self, p, a)
}

type BottleRow struct {
	importer.Bottle
	Imported bool `json:"imported"`
}

// CellarPrefixes lists the prefixes of the other cellar (the
// system-installed one's from the Flatpak, or the other way round) that could
// be imported.
func (s *Service) CellarPrefixes() []BottleRow {
	s.mu.Lock()
	dir := s.cellarDir
	s.mu.Unlock()
	found := importer.FindCellar()
	if dir != "" {
		found = importer.ScanCellar(dir)
	}
	return importRows(found)
}

// PickCellar asks for another cellar's prefixes directory, or one prefix,
// as PickBottles does for Bottles. "" means cancelled.
func (s *Service) PickCellar() (string, error) {
	start, _ := os.UserHomeDir()
	for _, d := range importer.CellarDirs() {
		if _, err := os.Stat(d); err == nil {
			start = d
			break
		}
	}
	dir, err := s.app.Dialog.OpenFile().
		SetTitle(tr("Choose another cellar's prefixes directory or one prefix")).
		SetDirectory(start).
		CanChooseDirectories(true).
		CanChooseFiles(false).
		ShowHiddenFiles(true).
		PromptForSingleSelection()
	if err != nil || dir == "" {
		return "", err
	}
	if len(importer.ScanCellar(dir)) == 0 {
		return "", errors.New(tr("No prefix found in {0}: choose a cellar prefixes directory or a prefix directory containing cellar.toml", dir))
	}
	s.mu.Lock()
	s.cellarDir = dir
	s.mu.Unlock()
	return dir, nil
}

func (s *Service) ImportCellar(dir string) (*importer.Result, error) {
	return importer.ImportCellar(dir, "")
}

// Bottles lists Bottles bottles that could be imported.
func (s *Service) Bottles() []BottleRow {
	s.mu.Lock()
	dir := s.bottleDir
	s.mu.Unlock()
	found := importer.Find()
	if dir != "" {
		found = importer.Scan(dir)
	}
	return importRows(found)
}

// importRows marks what is already imported: a prefix of that name exists.
func importRows(found []importer.Bottle) []BottleRow {
	have := map[string]bool{}
	names, _ := store.List()
	for _, n := range names {
		have[n] = true
	}
	rows := []BottleRow{}
	for _, b := range found {
		rows = append(rows, BottleRow{Bottle: b, Imported: have[b.Prefix]})
	}
	return rows
}

// PickBottles asks for Bottles' bottles directory, or one bottle, with the
// system file chooser. In the Flatpak that is the portal's, which grants
// access to what the user picks; it also finds bottles Bottles keeps
// somewhere other than its default. The page then lists only what is in
// it. "" means cancelled.
func (s *Service) PickBottles() (string, error) {
	start := importer.BottlesDirs()[0]
	if _, err := os.Stat(start); err != nil {
		start, _ = os.UserHomeDir()
	}
	dir, err := s.app.Dialog.OpenFile().
		SetTitle(tr("Choose the Bottles bottles directory or one bottle")).
		SetDirectory(start).
		CanChooseDirectories(true).
		CanChooseFiles(false).
		ShowHiddenFiles(true).
		PromptForSingleSelection()
	if err != nil || dir == "" {
		return "", err
	}
	if len(importer.Scan(dir)) == 0 {
		return "", errors.New(tr("No bottle found in {0}: choose Bottles' bottles directory or a bottle directory containing bottle.yml", dir))
	}
	s.mu.Lock()
	s.bottleDir = dir
	s.mu.Unlock()
	return dir, nil
}

func (s *Service) ImportBottle(dir string) (*importer.Result, error) {
	return importer.Import(dir, "")
}

// ApplyTask runs apply in the background. The plan is computed in the task
// too: it runs wine and fc-list, and the page should not wait on them.
func (s *Service) ApplyTask(name string) (string, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return "", err
		}
		return s.pkgApplyTask(name, pk)
	}
	if id := s.tasks.running(name); id != "" {
		return id, nil
	}
	p, err := store.Open(name)
	if err != nil {
		return "", err
	}
	title := tr("Apply configuration")
	if !p.Initialized() {
		title = tr("Initialize prefix")
	}
	return s.tasks.start(name, title, func(log func(string)) error {
		pl, err := s.Plan(name)
		if err != nil {
			return err
		}
		if len(pl.Changes) == 0 {
			log(tr("The prefix already matches its configuration"))
		}
		for _, c := range pl.Changes {
			log(c.String())
		}
		return pl.Apply(log)
	}), nil
}

// ConfigEdited reports whether cellar.toml has edits since the last apply,
// which RevertConfig can undo.
func (s *Service) ConfigEdited(name string) bool {
	if _, ok, _ := s.pkgOf(name); ok {
		return false // a package keeps no applied copy to go back to
	}
	p, err := store.Open(name)
	return err == nil && p.ConfigEdited()
}

// RevertConfig undoes the edits to cellar.toml since the last apply.
func (s *Service) RevertConfig(name string) error {
	if _, ok, _ := s.pkgOf(name); ok {
		return errPkgRevert()
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	if err := p.RevertConfig(); err != nil {
		return err
	}
	return appmgr.RefreshDesktop(s.self, p)
}

// Delete removes the prefix and everything in it.
func (s *Service) Delete(name string) error {
	if _, ok, _ := s.pkgOf(name); ok {
		return errPkgDelete()
	}
	if s.tasks.running(name) != "" {
		return errors.New(tr("This prefix still has a running task; wait for it to finish before deleting it"))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return noAgent(appmgr.DeletePrefix(p))
}

// PlanRename is what renaming the prefix would do, for the GUI to confirm.
func (s *Service) PlanRename(name, newName string) (*appmgr.RenamePlan, error) {
	if _, ok, _ := s.pkgOf(name); ok {
		return nil, errors.New(tr("A package's prefix is named after the package and cannot be renamed"))
	}
	if s.tasks.running(name) != "" {
		return nil, errors.New(tr("This prefix still has a running task; wait for it to finish before renaming it"))
	}
	p, err := store.Open(name)
	if err != nil {
		return nil, err
	}
	plan, err := appmgr.PlanRename(p, newName)
	return plan, renameErr(err)
}

func renameErr(err error) error {
	if errors.Is(err, appmgr.ErrPrefixBusy) {
		return errors.New(tr("Programs still run in this prefix; end them before renaming it"))
	}
	return err
}

// RenamePrefix gives the prefix a new name; nothing may run in it.
func (s *Service) RenamePrefix(name, newName string) error {
	if _, ok, _ := s.pkgOf(name); ok {
		return errors.New(tr("A package's prefix is named after the package and cannot be renamed"))
	}
	if s.tasks.running(name) != "" {
		return errors.New(tr("This prefix still has a running task; wait for it to finish before renaming it"))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	_, err = appmgr.RenamePrefix(s.self, p, newName)
	return renameErr(err)
}

func (s *Service) Task(id string) (Task, error) {
	t, ok := s.tasks.get(id)
	if !ok {
		return t, errors.New("no such task")
	}
	return t, nil
}

func (s *Service) Running(name string) string { return s.tasks.running(name) }

// ServersUp lists the local prefixes a wineserver serves: a cheap poll (a
// stat a prefix) for the list's running marks between full loads.
func (s *Service) ServersUp() ([]string, error) {
	names, err := store.List()
	if err != nil {
		return nil, err
	}
	up := []string{}
	for _, n := range names {
		if p, err := store.Open(n); err == nil && runner.ServerUp(p.Pfx) {
			up = append(up, n)
		}
	}
	return up, nil
}

// Settings / SaveSettings back the settings dialog.
func (s *Service) Settings(name string) (config.Settings, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return config.Settings{}, err
		}
		st, err := pk.Settings()
		return st, pkgErr(err)
	}
	p, err := store.Open(name)
	if err != nil {
		return config.Settings{}, err
	}
	return config.ReadSettings(p.Config)
}

func (s *Service) SaveSettings(name string, st config.Settings) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.SaveSettings(st))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return config.WriteSettings(p.Config, st)
}

type Dep struct {
	Verb string `json:"verb"`
	Note string `json:"note"`
	Slow bool   `json:"slow,omitempty"`
}

// DepState is what the dependency dialog shows: the verbs winetricks has,
// the prefix's list and what winetricks logged as installed in it.
type DepState struct {
	Common    []Dep         `json:"common"`
	Verbs     []runner.Verb `json:"verbs"`
	Want      []string      `json:"want"`
	Installed []string      `json:"installed"`
}

// verbList keeps winetricks' list: asking takes it a couple of seconds.
func (s *Service) verbList() ([]runner.Verb, error) {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	if s.verbs == nil {
		v, err := runner.Verbs()
		if err != nil {
			return nil, err
		}
		s.verbs = v
	}
	return s.verbs, nil
}

func (s *Service) Dependencies(name string) (DepState, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return DepState{}, err
		}
		return s.pkgDependencies(pk)
	}
	p, err := store.Open(name)
	if err != nil {
		return DepState{}, err
	}
	st := DepState{Common: []Dep{}, Installed: []string{}}
	if st.Want, err = config.ReadDependencies(p.Config); err != nil {
		return st, err
	}
	if st.Verbs, err = s.verbList(); err != nil {
		return st, err
	}
	have := map[string]bool{}
	for _, v := range st.Verbs {
		have[v.Verb] = true
	}
	for _, d := range runner.Common {
		if have[d.Verb] {
			st.Common = append(st.Common, Dep{d.Verb, d.En, d.Slow})
		}
	}
	b, _ := os.ReadFile(filepath.Join(p.Pfx, "winetricks.log"))
	for _, v := range strings.Fields(string(b)) {
		if !slices.Contains(st.Installed, v) {
			st.Installed = append(st.Installed, v)
		}
	}
	return st, nil
}

// SaveDependencies writes the prefix's list; the page applies after.
func (s *Service) SaveDependencies(name string, deps []string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.SetDeps(deps))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return config.WriteDependencies(p.Config, deps)
}

// OpenURL opens a web page in the host's browser.
func (s *Service) OpenURL(url string) error {
	if !strings.HasPrefix(url, "https://") {
		return fmt.Errorf("not a web address: %s", url)
	}
	return s.app.Browser.OpenURL(url)
}

// PickInstaller asks for an installer (.exe / .msi) with the system file
// chooser.
func (s *Service) PickInstaller() (string, error) {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, "Downloads")
	if out, err := exec.Command("xdg-user-dir", "DOWNLOAD").Output(); err == nil {
		dir = strings.TrimSpace(string(out))
	}
	return s.app.Dialog.OpenFile().
		SetTitle(tr("Choose a program to run (installer or portable)")).
		SetDirectory(dir).
		AddFilter(tr("Windows programs (*.exe, *.msi)"), "*.exe;*.msi;*.EXE;*.MSI").
		AddFilter(tr("All files"), "*").
		PromptForSingleSelection()
}

// RunInstaller starts an installer detached; launch runs a .msi through
// msiexec.
func (s *Service) RunInstaller(name, path string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgRunInstaller(pk, path)
	}
	cmd := exec.Command(s.self, "run", name, "--exe", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

type Found struct {
	winapp.Program
	Icon string `json:"icon,omitempty"`
}

// Programs lists what is installed in the prefix but not yet an app.
func (s *Service) Programs(name string) ([]Found, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		progs, err := pk.Discover()
		if err != nil {
			return nil, pkgErr(err)
		}
		return withIcons(pk.Pfx(), progs), nil
	}
	p, c, err := open(name)
	if err != nil {
		return nil, err
	}
	return withIcons(p.Pfx, appmgr.Discover(p, c)), nil
}

// withIcons gives programs of the prefix pfx their icons, read from their
// files.
func withIcons(pfx string, progs []winapp.Program) []Found {
	out := []Found{}
	tmp, _ := os.MkdirTemp("", "cellar-icon-")
	defer os.RemoveAll(tmp)
	for i, prog := range progs {
		f := Found{Program: prog}
		if i < 40 {
			png := filepath.Join(tmp, fmt.Sprintf("%d.png", i))
			if winapp.ExtractIcon(winapp.UnixPath(pfx, prog.Exe), png) == nil {
				f.Icon = iconURL(&store.Prefix{Dir: tmp}, filepath.Base(png))
			}
		}
		out = append(out, f)
	}
	return out
}

type Entry struct {
	Name string `json:"name"`
	Path string `json:"path"` // Windows path
	Dir  bool   `json:"dir"`
}

// Browse lists a folder of the prefix's drive_c for picking a program.
func (s *Service) Browse(name, win string) ([]Entry, error) {
	var pfx string
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		pfx = pk.Pfx()
	} else {
		p, err := store.Open(name)
		if err != nil {
			return nil, err
		}
		pfx = p.Pfx
	}
	if win == "" {
		win = `C:\`
	}
	ents, err := os.ReadDir(winapp.UnixPath(pfx, win))
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, e := range ents {
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !isDir && !strings.EqualFold(filepath.Ext(e.Name()), ".exe") {
			continue
		}
		out = append(out, Entry{Name: e.Name(), Path: strings.TrimRight(win, `\`) + `\` + e.Name(), Dir: isDir})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Dir && !out[j].Dir })
	return out, nil
}

// AddApp records a program as an app, extracts its icon and installs its
// menu launcher.
func (s *Service) AddApp(name string, prog winapp.Program) (string, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return "", err
		}
		id, err := pk.AddApp(prog)
		return id, pkgErr(err)
	}
	p, c, err := open(name)
	if err != nil {
		return "", err
	}
	a, err := appmgr.Add(p, c, prog, s.self, false)
	if a == nil {
		return "", err
	}
	return a.ID, err
}

func (s *Service) RenameApp(name, id, label string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.RenameApp(id, label))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return appmgr.Rename(s.self, p, id, label)
}

// SetAppArgs sets an app's arguments from a Windows command line.
func (s *Service) SetAppArgs(name, id, cmdline string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.SetAppArgs(id, cmdline))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return appmgr.SetArgs(p, id, cmdline)
}

func (s *Service) RemoveApp(name, id string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.RemoveApp(id))
	}
	p, err := store.Open(name)
	if err != nil {
		return err
	}
	return appmgr.Remove(p, id)
}

// DesktopSizes are the virtual desktop sizes to offer: Wine's own for this
// screen (internal/display); Screen is the screen's, and Auto what "auto"
// comes to on it, both "" with no display.
type DesktopSizes struct {
	Screen string   `json:"screen"`
	Auto   string   `json:"auto"`
	Sizes  []string `json:"sizes"`
}

func (s *Service) DesktopSizes() DesktopSizes {
	w, h := display.Screen()
	ds := DesktopSizes{Sizes: display.Sizes(w, h)}
	if w > 0 {
		ds.Screen, ds.Auto = display.Format(w, h), display.AutoSize(w, h)
	}
	return ds
}

// ApplyBusy tells the page, before it applies, that the plan needs what
// runs in the prefix ended first (reconcile.ErrBusy): it lists the
// processes. Empty: apply goes ahead, live if programs run.
func (s *Service) ApplyBusy(name string) ([]runner.Process, error) {
	pl, err := s.Plan(name)
	// Idle: as a package's cellar worked it out (its plan comes as JSON).
	if err != nil || !pl.Idle && !pl.NeedsIdle() {
		return []runner.Process{}, err
	}
	return s.Processes(name)
}

// Processes lists what runs in the prefix, Wine's own processes included
// (marked System).
func (s *Service) Processes(name string) ([]runner.Process, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		ps, err := pk.Processes()
		return ps, pkgErr(err)
	}
	p, c, err := open(name)
	if err != nil {
		return nil, err
	}
	r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	if err != nil {
		return nil, err
	}
	ps, err := r.Tasks(p.Pfx, c.Env)
	return ps, noAgent(err)
}

// noAgent words runner.ErrNoAgent for the page.
func noAgent(err error) error {
	if errors.Is(err, runner.ErrNoAgent) {
		return errors.New(tr("This prefix's Wine runs in another cellar instance (a menu launcher, or a window since closed) that takes no requests; end its programs there, or wait for them to exit"))
	}
	return err
}

// EndProcesses ends processes of the prefix by pid.
func (s *Service) EndProcesses(name string, pids []int) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.EndProcesses(pids))
	}
	p, c, err := open(name)
	if err != nil {
		return err
	}
	r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	if err != nil {
		return err
	}
	return noAgent(r.TaskKill(p.Pfx, c.Env, pids))
}

// Blocked lists the programs kept from running (disabled .exe overrides).
func (s *Service) Blocked(name string) ([]string, error) {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return nil, err
		}
		bl, err := pk.Blocked()
		return bl, pkgErr(err)
	}
	p, err := store.Open(name)
	if err != nil {
		return nil, err
	}
	return config.ReadBlocked(p.Config)
}

// Block keeps programs from running and ends their running copies, or
// (block false) lets them run again: appmgr.Block.
func (s *Service) Block(name string, names []string, block bool) error {
	var err error
	if pk, ok, perr := s.pkgOf(name); ok {
		if perr != nil {
			return perr
		}
		err = pk.Block(names, block)
	} else {
		p, oerr := store.Open(name)
		if oerr != nil {
			return oerr
		}
		err = appmgr.Block(p, names, block)
	}
	if errors.Is(err, reconcile.ErrBusy) || busy(err) {
		return errors.New(tr("Written to cellar.toml, but other pending changes can be applied only once the programs end"))
	} else if err != nil {
		return pkgErr(err)
	}
	return nil
}

// Kill ends every process in the prefix (wineserver -k).
func (s *Service) Kill(name string) error {
	if pk, ok, err := s.pkgOf(name); ok {
		if err != nil {
			return err
		}
		return pkgErr(pk.Kill())
	}
	p, c, err := open(name)
	if err != nil {
		return err
	}
	r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	if err != nil {
		return err
	}
	return noAgent(r.Kill(p.Pfx, c.Env))
}
