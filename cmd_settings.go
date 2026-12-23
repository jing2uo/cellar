package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jing2uo/cellar/internal/about"
	"github.com/jing2uo/cellar/internal/appmgr"
	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/display"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/locales"
)

// The commands here give the CLI what the GUI's settings, dependency,
// edit and settings-page dialogs do. In a package the prefix argument is left out:
// a package has one, defined by its user's cellar.toml.

// prefixArg opens the prefix the arguments start with (none in a package)
// and returns the arguments after it.
func prefixArg(pos []string) (*store.Prefix, []string, error) {
	name := ""
	if !store.Packaged() {
		if len(pos) == 0 {
			return nil, nil, errors.New("which prefix?")
		}
		name, pos = pos[0], pos[1:]
	}
	p, err := store.Open(name)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range p.Notes {
		fmt.Fprintln(os.Stderr, "cellar:", n)
	}
	return p, pos, nil
}

// applyNow applies the prefix, as a save in the GUI does, and gives the
// plan applied.
func applyNow(p *store.Prefix) (*reconcile.Plan, error) {
	c, err := p.Load()
	if err != nil {
		return nil, err
	}
	// From outside, a package not set up yet: what was saved waits in
	// cellar.toml for its first launch. Not an error: the save was asked.
	if p.External && !p.Initialized() {
		fmt.Fprintln(os.Stderr, "cellar: saved; the app applies it when it first starts")
		return nil, nil
	}
	release, err := runner.Maintain(p.Pfx)
	if err != nil {
		return nil, err
	}
	defer release()
	pl, err := reconcile.Compute(p, c, false)
	if err != nil {
		return nil, err
	}
	showPlan(pl)
	if len(pl.Changes) == 0 {
		return pl, nil
	}
	return pl, busyHint(pl.Apply(progress), p.Name)
}

// cmdConfig shows or changes a prefix's settings: what the GUI's settings
// dialog edits. --settings-json takes them all at once, as `config --json`
// gives them, which is what the GUI saves.
func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	noApply := fs.Bool("no-apply", false, "only write cellar.toml")
	from := fs.String("settings-json", "", "set every setting from a JSON file (- reads stdin), in the form of config --json")
	fs.BoolVar(&jsonLines, "json-lines", false, "apply's progress as JSON lines")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	p, sets, err := prefixArg(pos)
	if err != nil {
		return err
	}
	st, err := config.ReadSettings(p.Config)
	if err != nil {
		return err
	}
	old := st
	switch {
	case *from != "":
		if len(sets) > 0 {
			return errors.New("--settings-json takes no key=value")
		}
		if st, err = readSettings(*from); err != nil {
			return err
		}
	case len(sets) == 0:
		return showConfig(p, st)
	default:
		if st, err = setSettings(st, sets); err != nil {
			return err
		}
	}
	if err := checkSettings(p, old, &st); err != nil {
		return err
	}
	if err := config.WriteSettings(p.Config, st); err != nil {
		return err
	}
	var pl *reconcile.Plan
	if !*noApply {
		if pl, err = applyNow(p); err != nil {
			return err
		}
	}
	// What the file holds now, and what applying it did (null: not applied).
	if st, err = config.ReadSettings(p.Config); err != nil {
		return err
	}
	out := map[string]any{"settings": st, "plan": pl}
	if jsonLines {
		line(map[string]any{"result": out})
	} else if jsonOut {
		emit(out)
	}
	return nil
}

// readSettings reads config.Settings as JSON from a file, or stdin for -.
// Every field: one left out is unset, as in the GUI's dialog.
func readSettings(path string) (config.Settings, error) {
	var st config.Settings
	in := io.Reader(os.Stdin)
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return st, err
		}
		defer f.Close()
		in = f
	}
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return st, fmt.Errorf("--settings-json: %w", err)
	}
	// One object, nothing after it: a second (or a cut-off first) would
	// otherwise pass, with the fields it lacks taken as unset.
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return st, errors.New("--settings-json: one JSON object, and nothing after it")
	}
	if st.FontSets == nil {
		st.FontSets = []string{}
	}
	return st, nil
}

// setSettings takes key=value changes into st.
func setSettings(st config.Settings, sets []string) (config.Settings, error) {
	var err error
	for _, kv := range sets {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return st, fmt.Errorf("%q: want key=value", kv)
		}
		switch k {
		case "runner":
			st.Runner = v
		case "locale":
			st.Locale = v
		case "fonts":
			st.FontSets = []string{}
			if v != "none" && v != "" {
				st.FontSets = strings.Split(v, ",")
			}
		case "winver":
			st.WindowsVersion = v
		case "corefonts":
			if v == "default" {
				v = ""
			}
			st.CoreFonts = v
		case "desktop":
			if v != "off" && v != "" {
				if !display.Valid(strings.ToLower(v)) {
					return st, fmt.Errorf("desktop %q: WxH (1920x1080), auto, or off", v)
				}
			}
			st.VirtualDesktop = v
		case "dpi":
			if v == "auto" || v == "" {
				st.DPI = 0
			} else if st.DPI, err = strconv.Atoi(v); err != nil {
				return st, fmt.Errorf("dpi %q: a number like 120, or auto", v)
			}
		case "gecko", "mono":
			if v != "on" && v != "off" {
				return st, fmt.Errorf("%s %q: on or off", k, v)
			}
			if k == "gecko" {
				st.Gecko = v == "on"
			} else {
				st.Mono = v == "on"
			}
		case "winfonts":
			if v != "on" && v != "off" {
				return st, fmt.Errorf("winfonts %q: on or off", v)
			}
			on := v == "on"
			st.WindowsFonts = &on
		case "patched":
			names := []string{}
			if v != "off" && v != "" {
				for _, n := range strings.Split(strings.ToLower(v), ",") {
					if filepath.Ext(n) == "" {
						n += ".dll"
					}
					names = append(names, n)
				}
			}
			st.PatchedDLLs = &names
		default:
			return st, fmt.Errorf("unknown setting %q (runner locale fonts corefonts winver desktop dpi gecko mono winfonts patched)", k)
		}
	}
	return st, nil
}

// checkSettings vets settings before they are written, however they came.
// A package's runner stays the package's (appmgr.KeepRunner).
func checkSettings(p *store.Prefix, old config.Settings, st *config.Settings) error {
	if p.Packaged {
		if st.Runner != old.Runner {
			return appmgr.ErrPackageRunner
		}
		if st.WindowsFonts != nil && old.WindowsFonts == nil {
			return errors.New("winfonts: an app uses the fonts in its own library; choose them in the app's settings in Cellar")
		}
	} else if v := st.Runner; v != old.Runner && v != "" && v != "system" && !filepath.IsAbs(v) && !slices.Contains(runner.List(), v) {
		return fmt.Errorf("runner %q is not installed (cellar runner list)", v)
	}
	for _, s := range st.FontSets {
		if !config.KnownFontSet(s) {
			return fmt.Errorf("font set %q (have core, cjk, scripts, all)", s)
		}
	}
	switch st.CoreFonts {
	case "", prefs.CoreMicrosoft, prefs.CoreLiberation:
	default:
		return fmt.Errorf("corefonts %q: microsoft, liberation or default", st.CoreFonts)
	}
	st.VirtualDesktop = strings.ToLower(st.VirtualDesktop)
	if st.VirtualDesktop == "off" {
		st.VirtualDesktop = ""
	}
	if v := st.VirtualDesktop; v != "" {
		if !display.Valid(v) {
			return fmt.Errorf("desktop %q: WxH (1920x1080), auto, or off", v)
		}
	}
	if st.DPI != 0 && st.DPI < 48 {
		return fmt.Errorf("dpi %d: a number like 120, or 0 for auto", st.DPI)
	}
	return nil
}

func showConfig(p *store.Prefix, st config.Settings) error {
	if jsonOut {
		emit(st)
		return nil
	}
	show := func(k, v, note string) { fmt.Printf("%-10s %-22s %s\n", k, v, note) }
	show("runner", or(st.Runner, "(default)"), "")
	loc := or(st.Locale, "(host's)")
	for _, l := range config.Locales {
		if l.ID == st.Locale {
			loc += "  " + l.Name
		}
	}
	show("locale", loc, "")
	show("fonts", or(strings.Join(st.FontSets, ","), "none"), "core cjk scripts, or all")
	show("winver", or(st.WindowsVersion, "(win10)"), "win11 win10 win81 win7 winxp")
	show("corefonts", or(st.CoreFonts, "default ("+prefs.Load().Fonts.Core+")"), "microsoft liberation, or default (cellar fonts core)")
	desk := "WxH, auto or off"
	if w, h := display.Screen(); w > 0 {
		desk += fmt.Sprintf(" (screen %s: auto is %s; Wine lists %s; any other size works too)", display.Format(w, h), display.AutoSize(w, h), strings.Join(display.Sizes(w, h), " "))
	}
	show("desktop", or(st.VirtualDesktop, "off"), desk)
	dpi := "auto"
	if st.DPI > 0 {
		dpi = strconv.Itoa(st.DPI)
	}
	show("dpi", dpi, "96 120 144 168 192, or auto")
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	addons := "on: Wine's, found unpacked or downloaded when Wine offers"
	show("gecko", onOff(st.Gecko), addons)
	show("mono", onOff(st.Mono), addons)
	if !p.Packaged {
		on := false
		if c, err := p.Load(); err == nil {
			if state, err := p.State(); err == nil {
				on = reconcile.UsesWindowsFonts(p, c, state)
			}
		}
		show("winfonts", onOff(on), "on: the Microsoft YaHei and SimSun in the font library (cellar fonts), not Noto; needs cjk")
	}
	patched := "off"
	if st.PatchedDLLs != nil {
		patched = strings.Join(*st.PatchedDLLs, ",")
	}
	show("patched", patched, "DLLs of cellar patches to run with, or off")
	if p.Packaged {
		fmt.Println("\nrunner: the package's own; it cannot be changed")
	}
	fmt.Printf("\nchange: cellar config %s key=value ...  (applies at once; --no-apply only writes)\n", or(p.Name, "<prefix>"))
	return nil
}

// cmdPatches is the library of patched Wine DLLs (runner/patch.go) that
// prefixes name in patched_dlls.
func cmdPatches(args []string) error {
	fs := flag.NewFlagSet("patches", flag.ContinueOnError)
	wine := fs.String("wine", "", "add: the Wine version of DLLs that do not say theirs (wine-patch's do)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	lib := runner.PatchLibrary()
	switch {
	case pos[0] == "list" && len(pos) == 1:
		sets := runner.Patches(lib)
		if jsonOut {
			emit(map[string]any{"library": lib, "patches": sets})
			return nil
		}
		for _, s := range sets {
			fmt.Printf("Wine %-8s %s\n", s.Wine, strings.Join(s.Files, " "))
			for _, w := range s.Wrong {
				fmt.Printf("  not used: %s: %s\n", w.File, w.Reason)
			}
		}
		fmt.Println("library:", lib, "(<wine version>/{i386,x86_64}-windows/*.dll; a prefix takes them with patched=<dll>,...)")
	case pos[0] == "add" && len(pos) > 1:
		added, err := runner.AddPatches(lib, pos[1:], *wine)
		if err != nil {
			return err
		}
		if jsonOut {
			emit(map[string]any{"added": added})
		} else {
			for _, s := range added {
				fmt.Printf("added for Wine %s: %s\n", s.Wine, strings.Join(s.Files, " "))
			}
		}
	case pos[0] == "rm" && len(pos) == 2:
		for _, s := range runner.Patches(lib) {
			if s.Wine == pos[1] {
				return os.RemoveAll(s.Dir)
			}
		}
		return fmt.Errorf("no patched DLLs for Wine %q (cellar patches)", pos[1])
	default:
		return errors.New("usage: cellar patches [list] | add <wine-patch archive|dll>... [--wine 11.0] | rm <wine version>")
	}
	return nil
}

// cmdDeps lists, adds and removes a prefix's winetricks verbs, or searches
// winetricks' list: the GUI's dependency dialog.
func cmdDeps(args []string) error {
	fs := flag.NewFlagSet("deps", flag.ContinueOnError)
	noApply := fs.Bool("no-apply", false, "only write cellar.toml")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "search" {
		return depsSearch(pos[1:])
	}
	if len(pos) == 1 && pos[0] == "common" {
		return depsCommon()
	}
	p, rest, err := prefixArg(pos)
	if err != nil {
		return err
	}
	want, err := config.ReadDependencies(p.Config)
	if err != nil {
		return err
	}
	b, _ := os.ReadFile(filepath.Join(p.Pfx, "winetricks.log"))
	done := strings.Fields(string(b))
	if len(rest) == 0 {
		if jsonOut {
			emit(map[string]any{"want": want, "installed": done})
			return nil
		}
		for _, v := range want {
			mark := "pending"
			if slices.Contains(done, v) {
				mark = "installed"
			}
			fmt.Printf("%-20s %s\n", v, mark)
		}
		var extra []string
		for _, v := range done {
			if !slices.Contains(want, v) && !slices.Contains(extra, v) {
				extra = append(extra, v)
			}
		}
		if len(extra) > 0 {
			fmt.Println("\nalso installed (not asked for any more, or by hand):", strings.Join(extra, " "))
		}
		if len(want) == 0 && len(extra) == 0 {
			fmt.Println("none. cellar deps common lists what most programs need, cellar deps search <word> finds more;")
			fmt.Println("cellar deps", or(p.Name, "<prefix>"), "add <verb>... installs them")
		}
		return nil
	}
	op, verbs := rest[0], rest[1:]
	if len(verbs) == 0 || (op != "add" && op != "rm") {
		return errors.New("usage: cellar deps [<prefix>] [add|rm <verb>...] | cellar deps search <word>")
	}
	if op == "add" {
		known, err := runner.Verbs()
		if err == nil {
			for _, v := range verbs {
				if !slices.ContainsFunc(known, func(k runner.Verb) bool { return k.Verb == v }) {
					fmt.Fprintf(os.Stderr, "note: %s is not in winetricks' dll/font lists (cellar deps search); kept anyway\n", v)
				}
			}
		}
		for _, v := range verbs {
			if !slices.Contains(want, v) {
				want = append(want, v)
			}
		}
	} else {
		want = slices.DeleteFunc(want, func(v string) bool { return slices.Contains(verbs, v) })
		if inst := slices.DeleteFunc(slices.Clone(verbs), func(v string) bool { return !slices.Contains(done, v) }); len(inst) > 0 {
			fmt.Fprintln(os.Stderr, "note: winetricks cannot uninstall; still installed:", strings.Join(inst, " "))
		}
	}
	if err := config.WriteDependencies(p.Config, want); err != nil {
		return err
	}
	if *noApply || op == "rm" {
		return nil
	}
	_, err = applyNow(p)
	return err
}

func depsCommon() error {
	if jsonOut {
		// note is the English source text; note_zh is kept for older GUIs
		// (the GUI calls a package's own cellar, which may be another
		// version) that show it directly.
		type dep struct {
			Verb   string `json:"verb"`
			Note   string `json:"note"`
			NoteZh string `json:"note_zh"`
			Slow   bool   `json:"slow,omitempty"`
		}
		out := []dep{}
		for _, d := range runner.Common {
			noteZh, ok := locales.Lookup("zh", d.En)
			if !ok {
				noteZh = d.En
			}
			out = append(out, dep{d.Verb, d.En, noteZh, d.Slow})
		}
		emit(out)
		return nil
	}
	for _, d := range runner.Common {
		note := d.En
		if d.Slow {
			note += " (slow)"
		}
		fmt.Printf("%-16s %s\n", d.Verb, note)
	}
	return nil
}

func depsSearch(words []string) error {
	verbs, err := runner.Verbs()
	if err != nil {
		return err
	}
	hits := []runner.Verb{}
	for _, v := range verbs {
		text := strings.ToLower(v.Verb + " " + v.Title + " " + v.By)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, strings.ToLower(w)) }) {
			hits = append(hits, v)
		}
	}
	if jsonOut {
		emit(hits)
		return nil
	}
	for _, v := range hits {
		fmt.Printf("%-22s %-6s %s (%s)\n", v.Verb, v.Category, v.Title, v.By)
	}
	if len(hits) == 0 {
		fmt.Println("no verb matches; https://github.com/Winetricks/winetricks lists them all")
	}
	return nil
}

// cmdFonts is the settings page's font section: the library's packs and
// the font source policy.
func cmdFonts(args []string) error {
	fs := flag.NewFlagSet("fonts", flag.ContinueOnError)
	core := fs.String("core", "", "list: the sets as with these core fonts (microsoft, liberation; default: the settings')")
	fs.BoolVar(&jsonLines, "json-lines", false, "get: progress as JSON lines")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	switch pos[0] {
	case "list":
		pr, packs, sets := prefs.Load(), fonts.Packs(), fonts.Statuses(*core)
		if jsonOut {
			emit(map[string]any{"source": pr.Fonts.Source, "core": pr.Fonts.Core, "packs": packs, "sets": sets,
				"library": fonts.LibraryDir(), "windows": fonts.WindowsFonts()})
			return nil
		}
		fmt.Printf("source: %s   (cellar fonts policy host-first|library-only)\n", pr.Fonts.Source)
		fmt.Printf("core:   %s   (cellar fonts core liberation|microsoft)\n\n", pr.Fonts.Core)
		for _, p := range packs {
			state := "not downloaded"
			switch {
			case p.Have == p.Files:
				state = "downloaded"
			case p.Have > 0:
				state = fmt.Sprintf("downloaded %d/%d", p.Have, p.Files)
			}
			if p.Host > 0 {
				state += fmt.Sprintf(", host has %d/%d", p.Host, p.Files)
			}
			if p.Missing > 0 && p.Have < p.Files {
				state += fmt.Sprintf("; get: %d (%.1f MB)", p.Missing, float64(p.MissSize)/1048576)
				if p.NoStyles {
					state += ", bold or italics missing"
				}
			}
			fmt.Printf("%-10s %5.1f MB  %-48s %s\n", p.ID, float64(p.Size)/1048576, state, p.Note)
		}
		fmt.Println()
		for _, s := range sets {
			use := s.Family + " (" + s.Source + ")"
			switch {
			case s.Source == "missing":
				use = "missing: cellar fonts get " + s.Pack
			case s.Source == "scripts":
				use = fmt.Sprintf("%d of %d scripts have a font", s.Have, s.Total)
			}
			fmt.Printf("set %-6s -> %s\n", s.ID, use)
		}
		fmt.Println()
		for _, w := range fonts.WindowsFonts() {
			state := "in the library: " + w.File + " (cellar config <prefix> winfonts=on uses it)"
			if w.File == "" {
				state = "not found: Noto Sans CJK stands in (put the font file into the library)"
			}
			fmt.Printf("%-16s %s\n", w.Families[0], state)
		}
		fmt.Println("\nlibrary:", fonts.LibraryDir(), "(files of a failed download can be put here by hand, and Microsoft YaHei and SimSun)")
		return nil
	case "get", "rm":
		if len(pos) != 2 || config.PackByID(pos[1]) == nil {
			var ids []string
			for _, p := range config.Packs {
				ids = append(ids, p.ID)
			}
			return fmt.Errorf("usage: cellar fonts %s %s", pos[0], strings.Join(ids, "|"))
		}
		if pos[0] == "rm" {
			return fonts.RemovePack(pos[1])
		}
		err := fonts.GetPack(pos[1], func(done, total int, file string) {
			switch {
			case jsonLines:
				line(map[string]string{"step": fmt.Sprintf("%d/%d %s", done, total, file)})
			case !jsonOut:
				fmt.Fprintf(os.Stderr, "\r%d/%d %-50s", done, total, file)
			}
		})
		if err == nil && jsonLines {
			line(map[string]any{"result": map[string]string{"pack": pos[1]}})
		}
		return err
	case "policy":
		pr := prefs.Load()
		if len(pos) == 1 {
			fmt.Println(pr.Fonts.Source)
			return nil
		}
		pr.Fonts.Source = pos[1]
		return prefs.Save(pr)
	case "core":
		pr := prefs.Load()
		if len(pos) == 1 {
			fmt.Println(pr.Fonts.Core)
			return nil
		}
		pr.Fonts.Core = pos[1]
		if err := prefs.Save(pr); err != nil {
			return err
		}
		for _, st := range fonts.Statuses("") {
			if st.ID == "core" && st.Source == "missing" && !jsonOut {
				fmt.Println("not here yet: cellar fonts get " + st.Pack)
			}
		}
		return nil
	}
	return fmt.Errorf("unknown fonts command %q (list, get, rm, policy, core)", pos[0])
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// cmdEdit edits cellar.toml in $VISUAL or $EDITOR and applies it: the
// cellar.toml tab of the GUI's advanced settings. A file that does not load
// is not saved; the editor opens again on it.
func cmdEdit(args []string) error {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	noApply := fs.Bool("no-apply", false, "only write cellar.toml")
	from := fs.String("from", "", "take the new cellar.toml from a file (- reads stdin) instead of an editor")
	fs.BoolVar(&jsonLines, "json-lines", false, "apply's progress as JSON lines")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	p, _, err := prefixArg(pos)
	if err != nil {
		return err
	}
	if *from != "" {
		return editFrom(p, *from, *noApply)
	}
	editor := or(os.Getenv("VISUAL"), or(os.Getenv("EDITOR"), "vi"))
	tmp, err := os.CreateTemp("", "cellar-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	old, err := os.ReadFile(p.Config)
	if err != nil {
		return err
	}
	tmp.Write(old)
	tmp.Close()
	for {
		cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", tmp.Name())
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", editor, err)
		}
		text, err := os.ReadFile(tmp.Name())
		if err != nil {
			return err
		}
		if string(text) == string(old) {
			fmt.Fprintln(os.Stderr, "no changes")
			return nil
		}
		err = appmgr.SaveConfig(selfBin(), p, string(text))
		if err == nil {
			break
		}
		fmt.Fprintf(os.Stderr, "cellar: %v\nedit again? [Y/n] ", err)
		var answer string
		fmt.Scanln(&answer)
		if a := strings.ToLower(strings.TrimSpace(answer)); a == "n" || a == "no" {
			return errors.New("not saved")
		}
	}
	if *noApply {
		return nil
	}
	_, err = applyNow(p)
	return err
}

// editFrom is `edit --from`: the GUI's advanced settings saved, without
// an editor. As in the editor, a file that does not load (or changes a
// package's runner) is not saved; saved, it applies.
func editFrom(p *store.Prefix, path string, noApply bool) error {
	in := io.Reader(os.Stdin)
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	text, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	if err := appmgr.SaveConfig(selfBin(), p, string(text)); err != nil {
		return err
	}
	var pl *reconcile.Plan
	if !noApply {
		if pl, err = applyNow(p); err != nil {
			return err
		}
	}
	out := map[string]any{"config": p.Config, "plan": pl}
	if jsonLines {
		line(map[string]any{"result": out})
	} else if jsonOut {
		emit(out)
	}
	return nil
}

// cmdAbout prints the version and the system, as the GUI's General tab
// shows and copies them.
func cmdAbout(args []string) error {
	if _, _, err := parse(flag.NewFlagSet("about", flag.ContinueOnError), args); err != nil {
		return err
	}
	a := about.Get(version)
	if jsonOut {
		emit(a)
	} else {
		fmt.Print(a.String())
	}
	return nil
}
