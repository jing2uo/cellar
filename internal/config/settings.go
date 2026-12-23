package config

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Settings are the knobs the GUI's settings dialog edits. They are read
// from the file alone (not merged with the defaults), so writing them back
// records only what the user set.
type Settings struct {
	Runner         string   `json:"runner"`
	Locale         string   `json:"locale"`
	FontSets       []string `json:"font_sets"`
	WindowsVersion string   `json:"windows_version"`
	VirtualDesktop string   `json:"virtual_desktop"`
	DPI            int      `json:"dpi"`
	CoreFonts      string   `json:"core_fonts"` // [fonts] core; "" follows cellar's settings
	Gecko          bool     `json:"gecko"`      // [addons]
	Mono           bool     `json:"mono"`
	// PatchedDLLs is nil when the file sets none, and written only when not
	// nil: a GUI older or newer than a package's cellar neither trips over
	// the field nor empties it.
	PatchedDLLs *[]string `json:"patched_dlls,omitempty"`
	// WindowsFonts is [fonts] windows; nil and left alone when unset, as
	// PatchedDLLs is.
	WindowsFonts *bool `json:"windows_fonts,omitempty"`
}

func ReadSettings(path string) (Settings, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, err
	}
	var c Config
	if err := toml.Unmarshal(b, &c); err != nil {
		return Settings{}, err
	}
	st := Settings{Runner: c.Runner, WindowsVersion: c.WindowsVersion,
		VirtualDesktop: c.VirtualDesktop, DPI: c.DPI, CoreFonts: c.Fonts.Core,
		Gecko: c.Addons.Gecko, Mono: c.Addons.Mono, WindowsFonts: c.Fonts.Windows}
	if len(c.PatchedDLLs) > 0 {
		st.PatchedDLLs = &c.PatchedDLLs
	}
	file, err := parse(b, path)
	if err != nil {
		return Settings{}, err
	}
	st.Locale, st.FontSets = localeOf([]map[string]any{file})
	if st.FontSets == nil {
		st.FontSets = []string{}
	}
	return st, nil
}

// ReadDependencies is the file's own dependency list.
func ReadDependencies(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := toml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.Dependencies == nil {
		return []string{}, nil
	}
	return c.Dependencies, nil
}

// WriteDependencies sets the file's dependency list; empty removes it.
func WriteDependencies(path string, deps []string) error {
	e, err := Edit(path)
	if err != nil {
		return err
	}
	if len(deps) == 0 {
		e.Set("dependencies", "")
	} else {
		e.Set("dependencies", Literal(deps))
	}
	return e.Save()
}

// WriteSettings edits the file in place; empty values remove their key.
func WriteSettings(path string, st Settings) error {
	e, err := Edit(path)
	if err != nil {
		return err
	}
	opt := func(key string, v any, empty bool) {
		if empty {
			e.Set(key, "")
		} else {
			e.Set(key, Literal(v))
		}
	}
	opt("runner", st.Runner, st.Runner == "")
	opt("locale", st.Locale, st.Locale == "")
	opt("font_sets", st.FontSets, false)
	opt("windows_version", st.WindowsVersion, st.WindowsVersion == "")
	opt("virtual_desktop", st.VirtualDesktop, st.VirtualDesktop == "")
	opt("dpi", st.DPI, st.DPI == 0)
	core := ""
	if st.CoreFonts != "" {
		core = Literal(st.CoreFonts)
	}
	e.SetIn("fonts", "core", core)
	if st.WindowsFonts != nil {
		e.SetIn("fonts", "windows", strconv.FormatBool(*st.WindowsFonts))
	}
	setAddons(e, st.Gecko, st.Mono)
	if st.PatchedDLLs != nil {
		opt("patched_dlls", *st.PatchedDLLs, len(*st.PatchedDLLs) == 0)
	}
	return e.Save()
}

// PatchedDLLs reads patched_dlls from a cellar.toml text.
func PatchedDLLs(text string) ([]string, error) {
	c, err := parseText(text)
	if err != nil {
		return nil, err
	}
	return append([]string{}, c.PatchedDLLs...), nil
}

// SetPatchedDLLs returns text with patched_dlls set; none removes it.
func SetPatchedDLLs(text string, names []string) (string, error) {
	if _, err := parseText(text); err != nil {
		return "", err
	}
	e := EditText(text)
	if len(names) == 0 {
		e.Set("patched_dlls", "")
	} else {
		e.Set("patched_dlls", Literal(names))
	}
	// The editor takes a key for one line: a list written over several is
	// not its to change.
	if got, err := PatchedDLLs(e.Text()); err != nil || !slices.Equal(got, names) {
		return "", errTweakShape
	}
	return e.Text(), nil
}

// WriteAddons sets [addons]; off removes the key.
func WriteAddons(path string, gecko, mono bool) error {
	e, err := Edit(path)
	if err != nil {
		return err
	}
	setAddons(e, gecko, mono)
	return e.Save()
}

func setAddons(e *Editor, gecko, mono bool) {
	on := func(b bool) string {
		if b {
			return "true"
		}
		return ""
	}
	e.SetIn("addons", "gecko", on(gecko))
	e.SetIn("addons", "mono", on(mono))
}

// WriteCoreFonts sets [fonts] core; empty removes it, following cellar's
// settings.
func WriteCoreFonts(path, core string) error {
	e, err := Edit(path)
	if err != nil {
		return err
	}
	v := ""
	if core != "" {
		v = Literal(core)
	}
	e.SetIn("fonts", "core", v)
	return e.Save()
}

// ReadBlocked lists the programs the file keeps from running: dll overrides
// of an .exe set to disabled, which Wine refuses to start.
func ReadBlocked(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := toml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	out := []string{}
	for name, mode := range c.DllOverrides {
		if strings.HasSuffix(strings.ToLower(name), ".exe") && (mode == "disabled" || mode == "") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// SetBlocked blocks programs by file name (written in lower case; Wine
// ignores case), or lets them run again (names as ReadBlocked gives them).
func SetBlocked(path string, names []string, block bool) error {
	e, err := Edit(path)
	if err != nil {
		return err
	}
	for _, n := range names {
		if block {
			e.SetIn("dll_overrides", strings.ToLower(n), Literal("disabled"))
		} else {
			e.SetIn("dll_overrides", n, "")
		}
	}
	return e.Save()
}
