// Package reconcile turns a cellar.toml into a Wine prefix: it computes the
// desired state, diffs it against what cellar applied last time (and, for
// files, against the disk), and applies the difference.
package reconcile

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fontreg"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/internal/tools"
)

type Change struct {
	Op    string `json:"op"` // init update addons prune set delete link(copy font) unlink map unmap install
	Key   string `json:"key,omitempty"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
	Old   string `json:"old,omitempty"`
	// Deferred: pending, but not for this apply to do. The package's
	// installer, seen from outside the package, waits for the app's next
	// launch (Note says so).
	Deferred bool   `json:"deferred,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Deferred changes' Notes. From outside a package, what runs Wine on the
// prefix as a whole is left to the package: its installer, and wineboot,
// which would set the prefix up (or over) with the Wine Cellar finds,
// not necessarily the package's.
const (
	noteNextLaunch = "installs on the app's next launch"
	noteInit       = "the app sets up its prefix on its next launch"
	noteUpdate     = "the app updates its prefix to its Wine on its next launch"
	noteNoPrefix   = "applies once the app has set up its prefix"
)

func (c Change) String() string {
	s := c.string()
	if c.Deferred {
		s += "  (" + c.Note + ")"
	}
	return s
}

func (c Change) string() string {
	switch c.Op {
	case "init", "update":
		return fmt.Sprintf("%-6s prefix  %s", c.Op, c.Value)
	case "addons":
		return "addons  " + c.Value + "  (wineboot -u)"
	case "prune":
		return "prune  " + c.Name + "  (left by an earlier Wine)"
	case "set":
		s := fmt.Sprintf("set    %s\\%s = %s", c.Key, c.Name, c.Value)
		if c.Old != "" {
			s += "  (was " + c.Old + ")"
		}
		return s
	case "delete":
		return fmt.Sprintf("delete %s\\%s  (was %s)", c.Key, c.Name, c.Old)
	case "link", "unlink":
		return fmt.Sprintf("%-6s font    %s <- %s", c.Op, c.Name, c.Value)
	case "map", "unmap":
		return fmt.Sprintf("%-6s drive   %s: -> %s", c.Op, c.Name, c.Value)
	case "install":
		switch c.Name {
		case "link", "extract":
			return fmt.Sprintf("install %-7s %s <- %s", c.Name, c.Key, c.Value)
		case "run":
			return "install run     " + c.Value
		}
		return fmt.Sprintf("install winetricks %s", c.Name)
	}
	return c.Op
}

type Plan struct {
	Prefix   string   `json:"prefix"`
	Hash     string   `json:"hash"`
	Runner   string   `json:"runner"`
	Wine     string   `json:"wine_version"`
	Changes  []Change `json:"changes"`
	Warnings []string `json:"warnings,omitempty"`
	// Idle is NeedsIdle: applying ends nothing, but with programs running
	// in the prefix it fails (ErrBusy) until they end.
	Idle bool `json:"needs_idle"`

	p       *store.Prefix
	c       *config.Config
	r       *runner.Runner
	st      *store.State
	want    *desired
	sets    map[string]map[string]value
	dels    map[string]map[string]value
	links   map[string]string // font file name -> host path
	unlink  []string
	drives  map[string]string // letter -> host path, "" removes
	deps    []string          // winetricks verbs to install
	prune   []string          // stale builtins, under drive_c/windows (prune.go)
	install *Change           // vendor installer step
	file    []byte            // cellar.toml as planned, kept once applied

	// RunProgram runs a Windows program in the prefix and waits; set by the
	// caller (it lives in package launch, which records the run).
	RunProgram func(exe string, args []string) error `json:"-"`

	// OnEvent, if set, follows Apply through its Stages (stage.go), for a
	// progress display; Apply's log is the same either way.
	OnEvent func(Event) `json:"-"`
	// Canceled, if set, is asked between steps: true stops Apply with
	// ErrCanceled, before the next step and without recording anything.
	// Ending what the step under way runs is the caller's.
	Canceled func() bool `json:"-"`
}

type desired struct {
	reg    map[string]map[string]value
	fonts  map[string]string // file name -> host path
	drives map[string]string
	core   string            // the English core fonts' pack, "" without the core set
	addons map[string]string // link name -> unpacked add-on dir (addons.go)
}

// errUnresolved marks a font role reference nothing installed fills: the
// value using it is left out, with one warning per font set.
var errUnresolved = errors.New("font role unresolved")

// Compute builds the plan. force re-writes every managed registry value even
// if state.json says it is already there.
func Compute(p *store.Prefix, c *config.Config, force bool) (*Plan, error) {
	// A prefix following a source of which nothing is here yet (a package's
	// cellar.toml, a hand edit): the plan needs a Wine, so it comes first.
	if err := runner.EnsureFollowed(context.Background(), c.Runner, runner.InstallOptions{Log: os.Stderr}); err != nil {
		return nil, fmt.Errorf("runner %s: %w", c.Runner, err)
	}
	r, err := runner.ForPrefix(p.Pfx, c.Runner, c.PatchedDLLs)
	if err != nil {
		return nil, err
	}
	// A package's prefix: the plan is read under the run lock, so that it
	// is not made of what the other side (Cellar, or the package) is
	// applying at the moment, then applied over it.
	if err := runner.Hold(p.Pfx); err != nil {
		return nil, err
	}
	st, err := p.State()
	if err != nil {
		return nil, err
	}
	pl := &Plan{Prefix: p.Name, Hash: c.Hash(), Runner: r.Name, Wine: r.Version(), p: p, c: c, r: r, st: st}
	pl.file, _ = os.ReadFile(p.Config)
	fontsDir := filepath.Join(p.Pfx, "drive_c", "windows", "Fonts")
	pl.want, pl.Warnings, err = wantIn(c, func(file string) bool {
		_, ours := st.Fonts[file]
		_, err := os.Lstat(filepath.Join(fontsDir, file))
		return !ours && err == nil
	}, UsesWindowsFonts(p, c, st))
	if err != nil {
		return nil, err
	}
	if len(c.PatchedDLLs) > 0 {
		// Without DLLs that fit, the prefix runs all the same: a new Wine
		// from flatpak must not keep its programs from starting.
		if base, err := runner.ForPrefix(p.Pfx, c.Runner, nil); err == nil {
			if err := base.PatchProblem(c.PatchedDLLs); err != nil {
				pl.Warnings = append(pl.Warnings, "patched DLLs not used: "+err.Error())
			}
		}
	}
	wantAddons(pl.want, c.Addons, r.Addons())
	if c.DPI == 0 {
		// Automatic: follow the host's Xft.dpi; with no display to ask (a
		// headless apply), keep whatever was applied last.
		key := normKey(`HKCU\Control Panel\Desktop`)
		if dpi := hostDPI(); dpi > 0 {
			put(pl.want.reg, key, "LogPixels", value(fmt.Sprintf("dword:%08x", dpi)))
		} else if old, ok := st.Registry[key]["LogPixels"]; ok {
			put(pl.want.reg, key, "LogPixels", value(old))
		}
	}
	// Installers run like any program, so the run is recorded in runs/.
	pl.RunProgram = func(exe string, args []string) error {
		m, err := launch.Run(p, c, r, launch.Options{Exe: exe, Args: args})
		if err != nil {
			return err
		}
		if m.ExitCode != 0 {
			return fmt.Errorf("installer exited %d (log: %s)", m.ExitCode, m.Log)
		}
		return nil
	}
	pl.diff(force)
	pl.Idle = pl.NeedsIdle()
	// A file that means what the applied one did (keys moved, a field
	// cellar renamed) has nothing to apply: take it as applied, or the
	// prefix reads as changed with no change to make.
	if len(pl.Changes) == 0 && st.Hash != "" && st.Hash != pl.Hash && !strings.HasPrefix(st.Hash, "partial:") {
		st.Hash = pl.Hash
		if p.SaveState(st) == nil && pl.file != nil && !p.Packaged {
			os.WriteFile(p.AppliedConfig(), pl.file, 0o644)
		}
	}
	return pl, nil
}

func (pl *Plan) diff(force bool) {
	pl.Changes = []Change{}
	initialized := pl.p.Initialized()
	applied := pl.st.Registry
	switch {
	case !initialized:
		pl.Changes = append(pl.Changes, Change{Op: "init", Value: pl.Wine})
		applied = nil
	case pl.st.Wine != "" && (pl.st.Wine != pl.Wine || pl.st.Runner != pl.Runner):
		from, to := pl.st.Wine, pl.Wine
		if from == to { // another build of it
			from, to = pl.st.Runner, pl.Runner
		}
		pl.Changes = append(pl.Changes, Change{Op: "update", Value: from + " -> " + to})
	default:
		if on := addonsAdded(pl.st.Addons, pl.c.Addons); len(on) > 0 {
			pl.Changes = append(pl.Changes, Change{Op: "addons", Value: strings.Join(on, " ")})
		}
	}

	pl.sets, pl.dels = map[string]map[string]value{}, map[string]map[string]value{}
	drift := linkDrift(pl.p.Pfx, applied[linkKey])
	for key, vals := range pl.want.reg {
		for n, v := range vals {
			old, had := applied[key][n]
			if had && value(old) == v && !force && !(key == linkKey && drift[n]) {
				continue
			}
			put(pl.sets, key, n, v)
			ch := Change{Op: "set", Key: key, Name: n, Value: string(v)}
			if had && value(old) != v {
				ch.Old = old
			}
			pl.Changes = append(pl.Changes, ch)
		}
	}
	for key, vals := range applied {
		for n, old := range vals {
			if _, ok := pl.want.reg[key][n]; !ok && key == linkKey && wineDefaulted(n) {
				// Wine's own entry, written by an older cellar: Wine's list
				// goes back (applied, not recorded), not nothing.
				v := linksValue(wineDefaultLinks(wineLocale(pl.c)))
				put(pl.sets, key, n, v)
				pl.Changes = append(pl.Changes, Change{Op: "set", Key: key, Name: n, Value: string(v), Old: old})
				continue
			}
			if _, ok := pl.want.reg[key][n]; !ok {
				put(pl.dels, key, n, value(old))
				pl.Changes = append(pl.Changes, Change{Op: "delete", Key: key, Name: n, Old: old})
			}
		}
	}

	fontsDir := filepath.Join(pl.p.Pfx, "drive_c", "windows", "Fonts")
	pl.links, pl.unlink = map[string]string{}, nil
	for f, src := range pl.want.fonts {
		if !sameFile(filepath.Join(fontsDir, f), src) {
			pl.links[f] = src
			pl.Changes = append(pl.Changes, Change{Op: "link", Name: f, Value: src})
		}
	}
	for f, src := range pl.st.Fonts {
		if _, ok := pl.want.fonts[f]; !ok {
			pl.unlink = append(pl.unlink, f)
			pl.Changes = append(pl.Changes, Change{Op: "unlink", Name: f, Value: src})
		}
	}

	dos := filepath.Join(pl.p.Pfx, "dosdevices")
	pl.drives = map[string]string{}
	for letter, target := range pl.want.drives {
		cur, err := os.Readlink(filepath.Join(dos, letter+":"))
		exists := err == nil
		switch {
		case target == "" && exists:
			pl.drives[letter] = ""
			pl.Changes = append(pl.Changes, Change{Op: "unmap", Name: letter, Value: cur})
		case target != "" && cur != target:
			pl.drives[letter] = target
			pl.Changes = append(pl.Changes, Change{Op: "map", Name: letter, Value: target})
		}
	}
	pl.deps = nil
	done := winetricksDone(pl.p.Pfx)
	for _, v := range pl.c.Dependencies {
		if !done[v] && !slices.Contains(pl.deps, v) {
			pl.deps = append(pl.deps, v)
			pl.Changes = append(pl.Changes, Change{Op: "install", Name: v})
		}
	}

	// A Wine update leaves the builtins the new Wine lacks (prune.go):
	// they go with it. From outside a package the update is the
	// package's, its Wine maybe not the one found here. Those found
	// without an update are for the prefix's clean-up (cleanup.go).
	pl.prune = nil
	update := slices.ContainsFunc(pl.Changes, func(c Change) bool { return c.Op == "update" })
	if update && !pl.p.External && pl.r != nil {
		for _, f := range StaleBuiltins(pl.p.Pfx, pl.r) {
			pl.prune = append(pl.prune, f)
			pl.Changes = append(pl.Changes, Change{Op: "prune", Name: f})
		}
	}

	pl.install = nil
	if ch, err := pl.installChange(); err != nil {
		pl.Warnings = appendOnce(pl.Warnings, err.Error())
	} else if ch != nil {
		pl.install = ch
		pl.Changes = append(pl.Changes, *ch)
	}

	// Before init there is no dosdevices yet; wineboot creates z:, so plan
	// its removal now and let Apply recompute after wineboot. A prefix
	// whose init was cut short (initMark) may have z: already, planned
	// above.
	if _, planned := pl.drives["z"]; !initialized && !planned && pl.want.drives["z"] == "" {
		if _, ok := pl.want.drives["z"]; ok {
			pl.Changes = append(pl.Changes, Change{Op: "unmap", Name: "z", Value: "/"})
		}
	}
	sort.SliceStable(pl.Changes, func(i, j int) bool { return opOrder(pl.Changes[i]) < opOrder(pl.Changes[j]) })
	if pl.p.External {
		pl.deferOutside(initialized)
	}
}

// deferOutside marks what a cellar outside the package leaves to it.
// Nothing goes into a prefix the package has not made yet: cellar.toml
// holds it all for the package's first launch.
func (pl *Plan) deferOutside(initialized bool) {
	for i := range pl.Changes {
		c := &pl.Changes[i]
		switch {
		case !initialized && c.Op == "init":
			c.Deferred, c.Note = true, noteInit
		case !initialized && !c.Deferred:
			c.Deferred, c.Note = true, noteNoPrefix
		case c.Op == "update":
			c.Deferred, c.Note = true, noteUpdate
		}
	}
}

func opOrder(c Change) string {
	o := map[string]string{"init": "0", "update": "0", "addons": "0", "prune": "05", "delete": "1", "set": "2", "unlink": "3", "link": "4", "unmap": "5", "map": "6", "install": "7"}[c.Op]
	if c.Op == "install" {
		return o // dependencies in config order, the app's installer last
	}
	return o + c.Key + "\x00" + c.Name
}

func put(m map[string]map[string]value, key, name string, v value) {
	if m[key] == nil {
		m[key] = map[string]value{}
	}
	m[key][name] = v
}

var fontTmpl = regexp.MustCompile(`\{(font|family):([^}]+)\}`)

func want(c *config.Config) (*desired, []string, error) {
	return wantIn(c, nil, c.Fonts.Windows != nil && *c.Fonts.Windows)
}

// UsesWindowsFonts tells whether a prefix takes the library's Microsoft
// YaHei and SimSun: when its cellar.toml says so ([fonts] windows). One
// that does not say keeps those an earlier cellar, which gave them to
// every prefix, put in it. A package's prefix takes what its library has.
func UsesWindowsFonts(p *store.Prefix, c *config.Config, st *store.State) bool {
	if p.Packaged {
		return true
	}
	if c.Fonts.Windows != nil {
		return *c.Fonts.Windows
	}
	return slices.ContainsFunc(fonts.WindowsExtras(), func(x fonts.Extra) bool { return st.Fonts[x.File] == x.Path })
}

// wantIn is want for a prefix whose C:\windows\Fonts holds, by occupied,
// files cellar did not put there (an installer's, winetricks'), which no
// cjkSlot takes over; windows is UsesWindowsFonts.
func wantIn(c *config.Config, occupied func(file string) bool, windows bool) (*desired, []string, error) {
	d := &desired{reg: map[string]map[string]value{}, fonts: map[string]string{}, drives: map[string]string{}}
	var warns []string

	// resolve finds a family's file, or what a font role reference
	// (@cjk.SC) stands for. A role with no font gives errUnresolved: what
	// uses it drops out quietly. Only a chosen set's Primary is warned about
	// (below).
	resolved := map[string]fonts.Face{}
	failed := map[string]error{}
	// The core set's roles are Liberation's; Microsoft's fonts fill them
	// when the prefix (or, for it, cellar's settings) chooses those.
	eff, _ := config.EffectiveFontSets(c.FontSets)
	if slices.Contains(eff, "core") {
		d.core = fonts.CorePack(c.Fonts.Core)
	}
	resolve := func(name string) (fonts.Face, error) {
		if role, ok := strings.CutPrefix(name, "@core."); ok {
			name = "@" + fonts.CoreRef(role, c.Fonts.Core)
		}
		if f, ok := resolved[name]; ok {
			return f, nil
		}
		if err, ok := failed[name]; ok {
			return fonts.Face{}, err
		}
		var f fonts.Face
		var err error
		if ref, ok := strings.CutPrefix(name, "@"); ok {
			f, err = fonts.Resolve(ref)
			if errors.Is(err, fonts.ErrMissing) {
				err = errUnresolved
			}
		} else {
			f.Family = name
			f.Path, err = fonts.File(name)
			if err != nil {
				warns = append(warns, err.Error())
			}
		}
		if err != nil {
			failed[name] = err
			return f, err
		}
		resolved[name] = f
		return f, nil
	}

	// The library's Microsoft YaHei and SimSun, where they are asked for,
	// are part of cjk: their families are no longer substituted.
	provided := map[string]bool{}
	if windows && slices.Contains(eff, "cjk") {
		for _, x := range fonts.WindowsExtras() {
			d.fonts[x.File] = x.Path
			for _, fam := range x.Families {
				provided[strings.ToLower(fam)] = true
			}
		}
	}
	// The locale's CJK region goes in under its Windows font's file name
	// when that font is not here (cjkSlot), so Wine's own fallback lists
	// find it.
	rename := map[string]string{} // host path -> file name in the prefix
	if slot, ok := cjkSlots[config.CJKRegion(c.Locale)]; ok && slices.Contains(eff, "cjk") && !provided[strings.ToLower(slot.family)] &&
		d.fonts[slot.file] == "" && (occupied == nil || !occupied(slot.file)) {
		if f, err := resolve(config.RoleRef("cjk", slot.role)); err == nil {
			rename[f.Path] = slot.file
		}
	}
	fileName := func(f fonts.Face) string {
		if n, ok := rename[f.Path]; ok {
			return n
		}
		return filepath.Base(f.Path)
	}

	for _, name := range c.Fonts.Link {
		f, err := resolve(name)
		if err != nil {
			continue
		}
		// Listed in the Fonts key by fontreg at the end of Apply, with the
		// fonts put there any other way.
		d.fonts[fileName(f)] = f.Path
	}
	// Microsoft's core fonts, when chosen, come in whole, styles too.
	var holders []string
	// addStyles brings a family's bold and italics too. Wine lists the
	// host's own by a path no program can open as a URI (\??\unix\...,
	// there being no Z:), and WPF crashes on the first bold text.
	addStyles := func(fam string) {
		for _, f := range fonts.Styles(fam) {
			if n := filepath.Base(f); d.fonts[n] == "" {
				d.fonts[n] = f
			}
		}
	}
	if d.core == "mscore" {
		for _, r := range config.MSCoreRoles() {
			if f, err := resolve(config.RoleRef("mscore", r)); err == nil {
				d.fonts[fileName(f)] = f.Path
				holders = append(holders, f.Family)
				if filepath.Dir(f.Path) != fonts.LibraryDir() {
					addStyles(f.Family)
				}
			}
		}
	}
	for _, id := range eff {
		fs := config.FontSetByID(id)
		if fs == nil {
			warns = append(warns, fmt.Sprintf("unknown font set %q (have core, cjk, scripts, all)", id))
			continue
		}
		if _, err := resolve(config.RoleRef(id, fs.Primary)); err == nil {
			continue
		}
		pack := fs.Roles[fs.Primary].Pack
		if id == "core" {
			pack = d.core
		}
		switch {
		case pack != "":
			warns = append(warns, fmt.Sprintf("font set %s: its fonts are not here; download them in Settings > Fonts or with `cellar fonts get %s`", fs.Name, pack))
		default:
			warns = append(warns, fmt.Sprintf("font set %s: its fonts are not here", fs.Name))
		}
	}

	expand := func(s string) (string, error) {
		var ferr error
		out := fontTmpl.ReplaceAllStringFunc(s, func(m string) string {
			sub := fontTmpl.FindStringSubmatch(m)
			// A|B: the first that resolves.
			var f fonts.Face
			var err error
			for _, alt := range strings.Split(sub[2], "|") {
				if f, err = resolve(alt); err == nil {
					break
				}
			}
			if err != nil {
				if ferr == nil {
					ferr = err
				}
				return m
			}
			if sub[1] == "family" {
				return f.Family
			}
			return fileName(f)
		})
		return out, ferr
	}

	substKey := normKey(`HKLM\Software\Microsoft\Windows NT\CurrentVersion\FontSubstitutes`)
	for key, vals := range c.Registry {
		nk := normKey(key)
		for n, raw := range vals {
			if nk == substKey && provided[strings.ToLower(n)] {
				continue // the real font is here
			}
			v, err := parseValue(raw, expand)
			if errors.Is(err, errUnresolved) {
				continue
			}
			if err != nil {
				warns = append(warns, fmt.Sprintf("skip %s\\%s: %v", key, n, err))
				continue
			}
			if nk == substKey && v == value("sz:"+n) {
				continue // Arial to Arial: Microsoft's own core fonts
			}
			put(d.reg, nk, n, v)
		}
	}
	// The chain goes on the fonts programs end up drawing with: the
	// substitutes' targets, Microsoft's core fonts, and Segoe UI.
	holders = append(holders, "Segoe UI")
	subst := d.reg[substKey]
	for _, to := range subst {
		if t, fam := to.split(); t == "sz" && subst[fam] == "" {
			holders = append(holders, fam)
			addStyles(fam)
		}
	}
	replaceFamilies(d.reg, subst)
	if n := placeLinks(d.reg, holders, wineDefaultLinks(wineLocale(c))); n > 0 {
		warns = append(warns, linkWarning(n))
	}
	for dll, mode := range c.DllOverrides {
		if mode == "disabled" {
			mode = ""
		}
		put(d.reg, normKey(`HKCU\Software\Wine\DllOverrides`), dll, value("sz:"+mode))
	}
	if dpi := c.DPI; dpi > 0 {
		put(d.reg, normKey(`HKCU\Control Panel\Desktop`), "LogPixels", value(fmt.Sprintf("dword:%08x", dpi)))
	}
	if c.WindowsVersion != "" {
		put(d.reg, normKey(`HKCU\Software\Wine`), "Version", value("sz:"+c.WindowsVersion))
	}

	for letter, target := range c.Drives {
		letter = strings.ToLower(strings.TrimSuffix(letter, ":"))
		if len(letter) != 1 || letter[0] < 'a' || letter[0] > 'y' && letter != "z" {
			return nil, nil, fmt.Errorf("bad drive letter %q", letter)
		}
		if letter == "c" {
			return nil, nil, fmt.Errorf("drive c: belongs to the prefix")
		}
		if target == "" {
			d.drives[letter] = ""
			continue
		}
		path, err := hostPath(target)
		if err != nil {
			warns = append(warns, fmt.Sprintf("drive %s: %v", letter, err))
			continue
		}
		d.drives[letter] = path
	}
	return d, warns, nil
}

// replaceKey maps whole families, for DirectWrite as well as GDI.
const replaceKey = `HKEY_CURRENT_USER\Software\Wine\Fonts\Replacements`

// replaceFamilies repeats the substitutes as Wine's font replacements.
// DirectWrite does not read FontSubstitutes: to WPF a substituted font is
// missing, and with none of the fonts a program names, nor Arial, WPF
// crashes (TypefaceMap). A replacement makes the family exist, in font
// lists too; Wine ignores it where the real font is installed. What
// cellar.toml says of a replacement itself stays.
func replaceFamilies(reg map[string]map[string]value, subst map[string]value) {
	own := map[string]bool{}
	for n := range reg[replaceKey] {
		own[strings.ToLower(n)] = true
	}
	for from, to := range subst {
		t, fam := to.split()
		// "Arial CE,238" is a font and charset, which only GDI knows.
		if t != "sz" || fam == "" || strings.Contains(from, ",") || strings.Contains(fam, ",") || own[strings.ToLower(from)] {
			continue
		}
		put(reg, replaceKey, from, to)
	}
}

// hostPath expands ~, $VARS and xdg:NAME (a user-dirs.dirs entry such as
// xdg:DOWNLOAD).
func hostPath(s string) (string, error) {
	home, _ := os.UserHomeDir()
	if name, ok := strings.CutPrefix(s, "xdg:"); ok {
		out, err := exec.Command("xdg-user-dir", strings.ToUpper(name)).Output()
		if err != nil {
			return "", fmt.Errorf("xdg-user-dir %s: %v", name, err)
		}
		s = strings.TrimSpace(string(out))
		if s == home || s == "" {
			return "", fmt.Errorf("xdg dir %s is not set", name)
		}
		return s, nil
	}
	if s == "~" {
		s = home
	} else if rest, ok := strings.CutPrefix(s, "~/"); ok {
		s = filepath.Join(home, rest)
	}
	s = os.ExpandEnv(s)
	if !filepath.IsAbs(s) {
		return "", fmt.Errorf("%q is not absolute", s)
	}
	return s, nil
}

// PartialError: steps failed that Apply went past (winetricks verbs, the
// installer skipped after them). The rest was applied and recorded, and
// the failed steps are in the next plan.
type PartialError struct{ msg string }

func (e *PartialError) Error() string { return e.msg }

// ErrBusy: the plan runs wine tools (wineboot, winetricks, the installer)
// while programs run in the prefix.
var ErrBusy = errors.New("programs are running in the prefix; end them first")

// NeedsIdle tells whether the plan runs wine tools, which Apply does only
// with no program running in the prefix.
func (pl *Plan) NeedsIdle() bool {
	gecko, mono := addonsPending(pl.sets)
	return gecko || mono || slices.ContainsFunc(pl.Changes, func(c Change) bool {
		return !c.Deferred && (c.Op == "init" || c.Op == "update" || c.Op == "addons" || c.Op == "install")
	})
}

// Apply executes the plan. Steps run in order; state.json is written only
// when all of them succeed.
//
// Programs already running keep the prefix's wineserver up. Registry, fonts
// and drives then go in live, and Apply does not wait for the server to exit
// to flush the registry (that would wait on the programs); the server writes
// it out when it does exit. Steps that run wine tools give ErrBusy instead.
func (pl *Plan) Apply(log func(string)) error {
	s := pl.stager()
	err := pl.apply(log, s)
	if err != nil && pl.stopped() {
		// The step under way failed because the caller ended what it ran:
		// a cancel, not a failure to show.
		err = ErrCanceled
	}
	s.finish(err)
	return err
}

// initMark, in the WINEPREFIX, stands while cellar has a wineboot making
// it: one cut short (canceled, killed) may well have left system.reg, but
// the prefix is not whole, and the next apply makes it again
// (store.Prefix.Initialized).
const initMark = store.InitMark

// stopped tells whether the caller canceled the apply.
func (pl *Plan) stopped() bool { return pl.Canceled != nil && pl.Canceled() }

func (pl *Plan) apply(log func(string), s *stager) error {
	// say logs a step, which is also what a progress display shows of it.
	say := func(line string) {
		log(line)
		s.detail(line)
	}
	if len(pl.Changes) > 0 && pl.Changes[0].Op == "init" && pl.Changes[0].Deferred {
		// No prefix yet (from outside a package): nothing to do, nothing
		// recorded; the package applies it all when it makes the prefix.
		log("prefix: " + pl.Changes[0].Note)
		return nil
	}
	busy := runner.ServerUp(pl.p.Pfx)
	if busy && pl.NeedsIdle() {
		return ErrBusy
	}
	// From outside, a Wine update is the package's (its Wine may not be
	// the one found here): the prefix keeps the Wine it was applied with.
	keepWine := len(pl.Changes) > 0 && pl.Changes[0].Op == "update" && pl.Changes[0].Deferred
	if keepWine {
		log("update: " + pl.Changes[0].Note)
	}
	if len(pl.Changes) > 0 && !pl.Changes[0].Deferred && (pl.Changes[0].Op == "init" || pl.Changes[0].Op == "update") {
		arg := "-i"
		if pl.Changes[0].Op == "update" {
			arg = "-u"
		}
		s.enter(StageWine)
		say(fmt.Sprintf("wineboot %s (%s)", arg, pl.Wine))
		mark := filepath.Join(pl.p.Pfx, initMark)
		if arg == "-i" {
			if err := os.MkdirAll(pl.p.Pfx, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(mark, nil, 0o644); err != nil {
				return err
			}
		}
		gecko, mono := addonsPending(pl.sets)
		if err := pl.wineboot(arg, pl.c.Addons.Gecko && !gecko, pl.c.Addons.Mono && !mono); err != nil {
			return err
		}
		if pl.stopped() {
			return ErrCanceled // the mark stays: wineboot may have been cut short
		}
		if arg == "-i" {
			if err := os.Remove(mark); err != nil {
				return err
			}
		}
		if pl.Changes[0].Op == "init" {
			pl.st.Registry = nil
		}
		pl.st.Addons = addonsOn(pl.c.Addons) // registered by that wineboot
		pl.diff(false)                       // dosdevices and Fonts exist now
	}

	s.enter(StageWine)
	if len(pl.prune) > 0 {
		say(fmt.Sprintf("remove %d files an earlier Wine left", len(pl.prune)))
		win := filepath.Join(pl.p.Pfx, "drive_c", "windows")
		for _, f := range pl.prune {
			if err := os.Remove(filepath.Join(win, filepath.FromSlash(f))); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("prune: %w", err)
			}
			log("  removed " + f)
		}
	}
	if err := linkAddons(pl.p.Pfx, pl.want.addons); err != nil {
		return fmt.Errorf("add-ons: %w", err)
	}
	added := slices.ContainsFunc(pl.Changes, func(c Change) bool { return c.Op == "addons" })
	gecko, mono := addonsPending(pl.sets)
	addonBoot := gecko || mono || added
	// The add-ons' paths go into the registry for the wineboot that takes
	// them up: with that wineboot to come, the import is part of preparing
	// Wine, and the configuration stage begins after it.
	if !addonBoot {
		s.enter(StageConfig)
	}
	if len(pl.sets)+len(pl.dels) > 0 {
		say(fmt.Sprintf("registry: %d set, %d delete", count(pl.sets), count(pl.dels)))
		if err := pl.importReg(); err != nil {
			return err
		}
	}
	if addonBoot {
		say("wineboot -u (Gecko / Mono)")
		if err := pl.wineboot("-u", pl.c.Addons.Gecko, pl.c.Addons.Mono); err != nil {
			return err
		}
	}
	if pl.stopped() {
		return ErrCanceled
	}
	s.enter(StageConfig)

	// Failures that do not stop the rest (a font or winetricks download,
	// often): the others still go in and the state is still recorded, marked
	// partial, so the failed steps stay in the next plan.
	var failed []string
	var details []string

	fontsDir := filepath.Join(pl.p.Pfx, "drive_c", "windows", "Fonts")
	for _, f := range pl.unlink {
		dst := filepath.Join(fontsDir, f)
		os.Remove(dst)
	}
	for f, src := range pl.links {
		dst := filepath.Join(fontsDir, f)
		if err := copyFile(src, dst); err != nil {
			return fmt.Errorf("font %s: %w", f, err)
		}
		say("font " + f)
	}

	dos := filepath.Join(pl.p.Pfx, "dosdevices")
	for letter, target := range pl.drives {
		link := filepath.Join(dos, letter+":")
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			return err
		}
		if target != "" {
			if err := os.Symlink(target, link); err != nil {
				return err
			}
		}
		say(fmt.Sprintf("drive %s: -> %s", letter, orNone(target)))
	}

	// winetricks.log decides which verbs are pending, so a failed one stays
	// in the next plan.
	depsFailed := false
	if len(pl.deps) > 0 {
		s.enter(StageDeps)
		s.progress(0, int64(len(pl.deps)))
	}
	for i, v := range pl.deps {
		if pl.stopped() {
			return ErrCanceled
		}
		say("winetricks " + v)
		// Its output goes to the log only: a display shows the verb.
		err := pl.winetricks(v, log)
		if pl.stopped() {
			return ErrCanceled // it was ended, not failed
		}
		if err != nil {
			depsFailed = true
			log("  ✗ " + v + " failed, skipped")
			failed = append(failed, v)
			details = append(details, err.Error())
		}
		s.progress(int64(i+1), int64(len(pl.deps)))
	}
	if depsFailed {
		s.failed("failed: "+strings.Join(failed, " "), failed)
	}
	if pl.stopped() {
		return ErrCanceled
	}

	installFP := pl.st.Install
	if pl.install != nil && pl.install.Deferred {
		// Not an error: the package runs it, and a later apply there
		// records it.
		log("install: " + pl.install.Note)
	} else if pl.install != nil && depsFailed {
		// The installer may need what failed; it runs on the next apply.
		log("install skipped: dependencies failed")
		s.skip(StageInstall, ReasonDepsFailed)
	} else if pl.install != nil {
		run := pl.RunProgram
		if run == nil {
			return errors.New("install: no program runner set")
		}
		s.enter(StageInstall)
		fp, err := pl.doInstall(pl.install, run, say)
		if err != nil {
			return fmt.Errorf("install: %w", err)
		}
		installFP = fp
	}
	if pl.stopped() {
		return ErrCanceled
	}

	// The fonts just copied, and any winetricks or the installer added.
	if ch, err := fontreg.Sync(pl.r, pl.p.Pfx, pl.c.Env); err != nil {
		return fmt.Errorf("fonts registry: %w", err)
	} else if !ch.Empty() {
		say(ch.String())
	}

	// Make wineserver flush the registry before we record success.
	if !busy {
		if err := pl.r.Server(pl.p.Pfx, "-w"); err != nil {
			return fmt.Errorf("wineserver -w: %w", err)
		}
	}

	st := &store.State{
		Hash: pl.Hash, Runner: pl.Runner, Wine: pl.Wine,
		Registry: map[string]map[string]string{}, Fonts: maps.Clone(pl.want.fonts),
		Drives: maps.Clone(pl.want.drives), Install: installFP, CorePack: pl.want.core,
		Addons: addonsOn(pl.c.Addons), AppliedAt: time.Now().UTC(),
	}
	for key, vals := range pl.want.reg {
		st.Registry[key] = map[string]string{}
		for n, v := range vals {
			st.Registry[key][n] = string(v)
		}
	}
	if keepWine {
		st.Runner, st.Wine = pl.st.Runner, pl.st.Wine
	}
	if len(failed) > 0 {
		// Not the config's hash, so the prefix still reads as changed.
		st.Hash = "partial:" + pl.Hash
	}
	if pl.stopped() {
		return ErrCanceled
	}
	if err := pl.p.SaveState(st); err != nil {
		return err
	}
	if pl.file != nil && !pl.p.Packaged {
		// What was applied, so pending edits can be undone (RevertConfig).
		os.WriteFile(pl.p.AppliedConfig(), pl.file, 0o644)
	}
	if len(failed) > 0 {
		return &PartialError{fmt.Sprintf("failed: %s (the rest was applied)\n%s",
			strings.Join(failed, " "), strings.Join(details, "\n"))}
	}
	return nil
}

// wineboot runs wineboot with mshtml / mscoree off unless gecko / mono ask
// to register them, which finds their add-on or offers to download it.
func (pl *Plan) wineboot(arg string, gecko, mono bool) error {
	if err := os.MkdirAll(pl.p.Pfx, 0o755); err != nil {
		return err
	}
	var skip []string
	if !mono {
		skip = append(skip, "mscoree")
	}
	if !gecko {
		skip = append(skip, "mshtml")
	}
	env := maps.Clone(pl.c.Env)
	if env == nil {
		env = map[string]string{}
	}
	if len(skip) > 0 {
		env["WINEDLLOVERRIDES"] = strings.Join(skip, ",") + "="
	}
	cmd := pl.r.Command(pl.p.Pfx, env, "wineboot", arg)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("wineboot %s: %v\n%s", arg, err, tail(out.String(), 20))
	}
	return pl.r.Server(pl.p.Pfx, "-w")
}

func (pl *Plan) importReg() error {
	f, err := os.CreateTemp(pl.p.Dir, ".apply-*.reg")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(regFile(pl.sets, pl.dels)); err != nil {
		return err
	}
	f.Close()
	cmd := pl.r.Command(pl.p.Pfx, pl.c.Env, "reg", "import", f.Name())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("reg import: %v\n%s", err, tail(out.String(), 20))
	}
	return nil
}

// Fonts are copied, not linked: the same family lives at /usr/share/fonts on
// the host and /run/host/fonts in a Flatpak, and a link would flip between
// the two whenever the prefix is used from the other side. A copy with the
// same size counts as the same font wherever it came from.
func sameFile(dst, src string) bool {
	d, err := os.Lstat(dst)
	if err != nil || !d.Mode().IsRegular() {
		return false
	}
	s, err := os.Stat(src)
	return err == nil && s.Size() == d.Size()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	os.Remove(dst)
	tmp := dst + ".cellar-tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func count(m map[string]map[string]value) int {
	n := 0
	for _, v := range m {
		n += len(v)
	}
	return n
}

func unionKeys(a, b map[string]map[string]value) []string {
	ks := slices.Collect(maps.Keys(a))
	for k := range b {
		if _, ok := a[k]; !ok {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	return ks
}

func sortedNames(m map[string]value) []string {
	ns := slices.Collect(maps.Keys(m))
	sort.Strings(ns)
	return ns
}

func orNone(s string) string {
	if s == "" {
		return "(removed)"
	}
	return s
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// winetricksDone reads the verbs winetricks itself logged as installed in
// the prefix, so the prefix - not cellar's state - is the truth.
func winetricksDone(pfx string) map[string]bool {
	b, _ := os.ReadFile(filepath.Join(pfx, "winetricks.log"))
	done := map[string]bool{}
	for _, l := range strings.Fields(string(b)) {
		done[l] = true
	}
	return done
}

func (pl *Plan) winetricks(verb string, log func(string)) error {
	wt, err := runner.Winetricks()
	if err != nil {
		return err
	}
	env := maps.Clone(pl.c.Env)
	if env == nil {
		env = map[string]string{}
	}
	env["WINE"], env["WINESERVER"] = pl.r.Wine, pl.r.Wineserver
	env["WINETRICKS_LATEST_VERSION_CHECK"] = "disabled"
	// The tools cellar carries (cabextract, 7z) go first on its PATH: a
	// package's runtime has neither, and a verb that needs one fails.
	if dir, err := tools.Dir(); dir != "" {
		env["PATH"] = dir + ":" + winetricksPath(pl.r.Env, env)
	} else if err != nil {
		log("  tools: " + err.Error())
	}
	// winetricks unsets WINEARCH once it has looked at the prefix, so a
	// hybrid runner in WoW64 mode (no 32-bit loader here, runner.runnerEnv)
	// would start a verb's 32-bit installer through its 32-bit unix side,
	// which fails. Its wine is then a script that sets WINEARCH again;
	// WINE_BIN is the real binary, whose architecture winetricks reads.
	arch := pl.r.Env["WINEARCH"]
	if v, ok := env["WINEARCH"]; ok {
		arch = v
	}
	if arch != "" {
		wrapper, cleanup, err := wineWrapper(pl.r.Wine, arch)
		if err != nil {
			return err
		}
		defer cleanup()
		env["WINE"], env["WINE_BIN"] = wrapper, pl.r.Wine
	}
	cmd := exec.Command(wt, "-q", verb)
	cmd.Env = pl.r.Environ(pl.p.Pfx, env)
	// winetricks starts wine itself, past Command: take the prefix, and
	// hand it the lock.
	if err := runner.Claim(pl.p.Pfx, cmd); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var tailBuf []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			l := sc.Text()
			tailBuf = append(tailBuf, l)
			if len(tailBuf) > 30 {
				tailBuf = tailBuf[1:]
			}
			log("  " + l)
		}
	}()
	err = cmd.Run()
	pw.Close()
	<-done
	if err != nil {
		return fmt.Errorf("winetricks %s: %v\n%s", verb, err, strings.Join(tailBuf, "\n"))
	}
	if !winetricksDone(pl.p.Pfx)[verb] {
		return fmt.Errorf("winetricks %s finished but did not record the verb", verb)
	}
	return nil
}

// winetricksPath is the PATH winetricks would get without the tools: the
// prefix's [env], else the runner's, else cellar's own.
func winetricksPath(runnerEnv, env map[string]string) string {
	if v, ok := env["PATH"]; ok {
		return v
	}
	if v, ok := runnerEnv["PATH"]; ok {
		return v
	}
	return os.Getenv("PATH")
}

// wineWrapper writes a script named wine that runs wine with WINEARCH set,
// in a directory of its own that cleanup removes.
func wineWrapper(wine, arch string) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "cellar-wine-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	path = filepath.Join(dir, "wine")
	script := "#!/bin/sh\nWINEARCH=" + shQuote(arch) + "\nexport WINEARCH\nexec " + shQuote(wine) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// shQuote quotes s for sh: in single quotes, each quote in it closed,
// escaped and reopened.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func appendOnce(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}
