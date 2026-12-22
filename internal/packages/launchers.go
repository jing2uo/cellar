package packages

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A package may bring several apps (Microsoft 365: Word, Excel, ...), each
// with a launcher and an icon of its own: <id>.desktop and
// <id>.<App>.desktop. <id>.desktop is then one of the apps', so the
// package's name is its metainfo's.

// metainfoName is the <name> of the package's metainfo for the UI
// language, "" without one.
func metainfoName(files, id, lang string) string {
	for _, ext := range []string{".metainfo.xml", ".appdata.xml"} {
		b, err := os.ReadFile(filepath.Join(files, "share", "metainfo", id+ext))
		if err != nil {
			continue
		}
		var c struct {
			Names []struct {
				Lang string `xml:"lang,attr"`
				Text string `xml:",chardata"`
			} `xml:"name"`
		}
		if xml.Unmarshal(b, &c) != nil {
			continue
		}
		names := map[string]string{}
		for _, n := range c.Names {
			k := "Name"
			if n.Lang != "" {
				k += "[" + strings.ReplaceAll(n.Lang, "-", "_") + "]"
			}
			names[k] = strings.TrimSpace(n.Text)
		}
		if n := localName(names, lang); n != "" {
			return n
		}
	}
	return ""
}

// AppIcons are the icons (data: URLs, by app id) of the package's launchers
// for its apps. A launcher is an app's if its Exec names the app's id, else
// if they have the same name. <id>.desktop, when it is neither, starts the
// package's default app: the first.
func (p *Package) AppIcons(apps []RowApp) map[string]string {
	dir := filepath.Join(p.Files, "share", "applications")
	main := filepath.Join(dir, p.ID+".desktop")
	launchers := []map[string]string{}
	add := func(path string) {
		if e := desktopEntry(path); e != nil {
			launchers = append(launchers, e)
		}
	}
	add(main)
	hasMain := len(launchers) == 1
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if n := e.Name(); n != p.ID+".desktop" && strings.HasPrefix(n, p.ID+".") && strings.HasSuffix(n, ".desktop") {
			add(filepath.Join(dir, n))
		}
	}

	of := map[string]int{} // app id -> its launcher
	used := map[int]bool{}
	match := func(is func(l map[string]string, a RowApp) bool) {
		for _, a := range apps {
			if _, ok := of[a.ID]; ok {
				continue
			}
			for i, l := range launchers {
				if !used[i] && is(l, a) {
					of[a.ID], used[i] = i, true
					break
				}
			}
		}
	}
	match(func(l map[string]string, a RowApp) bool {
		args := strings.Fields(l["Exec"])
		return len(args) > 1 && slices.ContainsFunc(args[1:], func(s string) bool { return strings.Trim(s, `"`) == a.ID })
	})
	match(func(l map[string]string, a RowApp) bool { return l["Name"] != "" && l["Name"] == a.Name })
	if hasMain && !used[0] && len(apps) > 0 {
		if _, ok := of[apps[0].ID]; !ok {
			of[apps[0].ID] = 0
		}
	}

	icons := map[string]string{}
	for id, i := range of {
		// A name in the package's icon theme, not a path.
		if n := launchers[i]["Icon"]; validID.MatchString(n) {
			if u := icon(p.Files, n); u != "" {
				icons[id] = u
			}
		}
	}
	return icons
}
