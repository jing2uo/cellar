// Package packages finds the FlatPark wine packages installed with
// flatpak and drives their prefixes through each package's own cellar
// (store.External): Cellar's GUI shows them next to its own prefixes, but
// what a package's files mean stays for the package's version of cellar
// to say. Only plain file reading (names, icons, the prefix's folders)
// happens here directly.
package packages

import (
	"bufio"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jing2uo/cellar/locales"
)

// Roots are where flatpak installs apps, the user's and the system's, and
// where their data is. Inside Cellar's Flatpak the home is the host's, so
// the same paths hold in and out of the sandbox.
type Roots struct {
	User, System string // .../flatpak/app
	Data         string // ~/.var/app
	// Self is Cellar's own app id: its data directory is not a package's.
	Self string
}

func DefaultRoots() Roots {
	home, _ := os.UserHomeDir()
	return Roots{
		User:   filepath.Join(home, ".local/share/flatpak/app"),
		System: "/var/lib/flatpak/app",
		Data:   filepath.Join(home, ".var/app"),
		Self:   "org.flatpark.Cellar",
	}
}

// States of a package.
const (
	OK          = "ok"           // installed and set up: its cellar tells the rest
	NotLaunched = "not_launched" // installed, never started: no cellar.toml of the user's yet
	Orphan      = "orphan"       // uninstalled; its data is left
)

type Package struct {
	ID      string `json:"id"`
	Name    string `json:"name"`           // the metainfo's, in the GUI's language
	Icon    string `json:"icon,omitempty"` // data: URL
	Files   string `json:"files,omitempty"`
	CLI     string `json:"cli,omitempty"`
	Data    string `json:"data"`
	Install string `json:"install,omitempty"` // user | system; "" for an orphan
	State   string `json:"state"`
	// Error: its cellar cannot be run (missing, not executable), or failed.
	Error string `json:"error,omitempty"`
	// From the package's cellar (list --json), for one that is OK.
	Running bool   `json:"running"`
	Version string `json:"version,omitempty"`
}

// Pfx is the package's wineprefix.
func (p *Package) Pfx() string { return filepath.Join(p.Data, "pfx") }

// Config is the user's cellar.toml of the package.
func (p *Package) Config() string { return filepath.Join(p.Data, "cellar.toml") }

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)+$`)

// Find lists the wine packages: installed ones (the user's installation
// first for an id in both, as flatpak run picks it), then what is left of
// uninstalled ones. lang (zh or en) picks the names. It runs no package's
// cellar, so finding one never creates its data directory. lang is the UI
// language's code (en, zh, pt-BR, …).
func Find(r Roots, lang string) []Package {
	seen := map[string]bool{}
	var out []Package
	for _, inst := range []struct{ root, kind string }{{r.User, "user"}, {r.System, "system"}} {
		if inst.root == "" {
			continue
		}
		ents, _ := os.ReadDir(inst.root)
		for _, e := range ents {
			id := e.Name()
			if seen[id] || !validID.MatchString(id) {
				continue
			}
			if p, ok := installed(r, inst.root, inst.kind, id, lang); ok {
				seen[id] = true
				out = append(out, p)
			}
		}
	}
	ents, _ := os.ReadDir(r.Data)
	for _, e := range ents {
		id := e.Name()
		if seen[id] || id == r.Self || !validID.MatchString(id) {
			continue
		}
		data := filepath.Join(r.Data, id, "data", "cellar")
		if exists(filepath.Join(data, "cellar.toml")) || exists(filepath.Join(data, "package.toml")) {
			out = append(out, Package{ID: id, Name: id, Data: data, State: Orphan})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].State == Orphan) != (out[j].State == Orphan) {
			return out[j].State == Orphan
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// Lookup is Find's entry for id.
func Lookup(r Roots, id, lang string) (*Package, bool) {
	for _, p := range Find(r, lang) {
		if p.ID == id {
			return &p, true
		}
	}
	return nil, false
}

// installed reads the package id under an installation root, if it is a
// wine package: its current deploy has share/cellar/cellar.toml.
func installed(r Roots, root, kind, id, lang string) (Package, bool) {
	files, err := filepath.EvalSymlinks(filepath.Join(root, id, "current", "active", "files"))
	if err != nil || !exists(filepath.Join(files, "share", "cellar", "cellar.toml")) {
		return Package{}, false
	}
	p := Package{ID: id, Files: files, CLI: filepath.Join(files, "extra", "cellar"),
		Data: filepath.Join(r.Data, id, "data", "cellar"), Install: kind, State: OK}
	p.Name = metainfoName(files, id, lang)
	if p.Name == "" {
		p.Name = localName(desktopEntry(filepath.Join(files, "share", "applications", id+".desktop")), lang)
	}
	if p.Name == "" {
		p.Name = id
	}
	p.Icon = icon(files, id)
	if fi, err := os.Stat(p.CLI); err != nil {
		p.Error = "its cellar is missing (" + p.CLI + "): reinstall the package"
	} else if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		p.Error = "its cellar is not executable (" + p.CLI + ")"
	}
	if !exists(p.Config()) {
		p.State = NotLaunched
	}
	return p, true
}

// desktopEntry is the keys of a .desktop file's [Desktop Entry]; nil if it
// cannot be read.
func desktopEntry(path string) map[string]string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	keys := map[string]string{}
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "[") {
			in = l == "[Desktop Entry]"
			continue
		}
		if k, v, ok := strings.Cut(l, "="); in && ok {
			keys[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return keys
}

// localName picks the UI language's of a .desktop's Name keys:
// Name[<ll>_<CC>] first, then Name[<ll>], then the plain one. zh still
// tries Name[zh_CN] before Name[zh].
func localName(names map[string]string, lang string) string {
	var keys []string
	add := func(k string) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	n := locales.Normalize(lang)
	switch {
	case n == "zh":
		add("Name[zh_CN]")
		add("Name[zh]")
	case n != "" && n != "c":
		parts := strings.SplitN(n, "-", 2)
		if len(parts) == 2 {
			add("Name[" + parts[0] + "_" + parts[1] + "]")
		}
		add("Name[" + parts[0] + "]")
	}
	add("Name")
	for _, k := range keys {
		if names[k] != "" {
			return names[k]
		}
	}
	return ""
}

// icon is the largest hicolor icon called name in a package, as a data:
// URL: scalable (an SVG) first, else the PNG of the biggest size.
func icon(files, name string) string {
	best, bestSize := "", -1
	dirs, _ := filepath.Glob(filepath.Join(files, "share", "icons", "hicolor", "*", "apps"))
	for _, d := range dirs {
		size := 0
		dir := filepath.Base(filepath.Dir(d))
		if dir == "scalable" {
			size = 1 << 30
		} else if w, _, ok := strings.Cut(dir, "x"); ok {
			size, _ = strconv.Atoi(w)
		}
		for _, ext := range []string{".svg", ".png"} {
			f := filepath.Join(d, name+ext)
			if exists(f) && size > bestSize {
				best, bestSize = f, size
			}
		}
	}
	return DataURL(best)
}

// DataURL is an image file as a data: URL, "" if none or too big to ship
// to the page.
func DataURL(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 1<<20 {
		return ""
	}
	mime := "image/png"
	if strings.HasSuffix(strings.ToLower(path), ".svg") {
		mime = "image/svg+xml"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
