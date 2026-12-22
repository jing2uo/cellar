package packages

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func svg(s string) string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(s))
}

// A package of several apps: named by its metainfo, each app with its own
// launcher's icon.
func TestSuite(t *testing.T) {
	const id = "com.example.Suite"
	r := roots(t)
	files := fakeInstall(t, r.User, id, "\n")
	launcher := func(suffix, name, exec string) {
		put(t, filepath.Join(files, "share/applications", id+suffix+".desktop"),
			"[Desktop Entry]\nName="+name+"\nExec="+exec+"\nIcon="+id+suffix+"\n\n[Desktop Action Other]\nName=Other\nExec=suite calc\n")
		put(t, filepath.Join(files, "share/icons/hicolor/scalable/apps", id+suffix+".svg"), "icon"+suffix)
	}
	launcher("", "Writer", "suite writer")
	launcher(".Calc", "Spreadsheets", "suite calc %F")
	launcher(".Draw", "Draw", "suite-draw")
	put(t, filepath.Join(files, "share/applications/org.other.App.desktop"), "[Desktop Entry]\nName=Notes\nExec=suite notes\nIcon="+id+"\n")
	meta := filepath.Join(files, "share/metainfo", id+".metainfo.xml")
	put(t, meta, `<?xml version="1.0" encoding="UTF-8"?>
<component type="desktop-application">
  <developer id="com.example"><name>Example Inc.</name></developer>
  <name>Example Suite</name>
  <name xml:lang="zh-CN">示例套件</name>
</component>`)

	p, _ := Lookup(r, id, "en")
	if p.Name != "Example Suite" {
		t.Errorf("name %q", p.Name)
	}
	if zh, _ := Lookup(r, id, "zh"); zh.Name != "示例套件" {
		t.Errorf("zh name %q", zh.Name)
	}
	got := p.AppIcons([]RowApp{{ID: "notes", Name: "Notes"}, {ID: "calc", Name: "Calc"}, {ID: "draw-app", Name: "Draw"}, {ID: "writer", Name: "Writer"}})
	want := map[string]string{"calc": svg("icon.Calc"), "draw-app": svg("icon.Draw"), "writer": svg("icon")}
	if len(got) != len(want) {
		t.Errorf("icons %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q", k, got[k], v)
		}
	}

	// Broken metainfo: the .desktop's name.
	put(t, meta, "<component><name>")
	if p, _ := Lookup(r, id, "en"); p.Name != "Writer" {
		t.Errorf("name without metainfo %q", p.Name)
	}
}

// The usual package: its one launcher names no app and starts the first; a
// program the user added is not given its icon.
func TestSingleLauncherIcon(t *testing.T) {
	const id = "com.example.One"
	r := roots(t)
	files := fakeInstall(t, r.User, id, "\n")
	put(t, filepath.Join(files, "share/applications", id+".desktop"), "[Desktop Entry]\nName=One\nExec=cellar --dialog %F\nIcon="+id+"\n")
	put(t, filepath.Join(files, "share/icons/hicolor/scalable/apps", id+".svg"), "one")
	p, _ := Lookup(r, id, "en")
	got := p.AppIcons([]RowApp{{ID: "setup", Name: "One Setup"}, {ID: "added", Name: "Added"}})
	if len(got) != 1 || got["setup"] != svg("one") {
		t.Errorf("icons %v", got)
	}
}
