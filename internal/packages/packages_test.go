package packages

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/internal/packages/packagestest"
)

func fakeInstall(t *testing.T, root, id, toml string) string {
	t.Helper()
	return packagestest.Install(t, root, id, toml)
}

// stubCLI is a cellar that only records that it ran.
func stubCLI(t *testing.T, files, marker string) {
	t.Helper()
	os.MkdirAll(filepath.Join(files, "extra"), 0o755)
	os.WriteFile(filepath.Join(files, "extra/cellar"), []byte("#!/bin/sh\ntouch "+marker+"\necho '[]'\n"), 0o755)
}

func roots(t *testing.T) Roots {
	t.Helper()
	d := t.TempDir()
	r := Roots{User: filepath.Join(d, "user"), System: filepath.Join(d, "system"), Data: filepath.Join(d, ".var/app"), Self: "org.flatpark.Cellar"}
	for _, x := range []string{r.User, r.System, r.Data} {
		os.MkdirAll(x, 0o755)
	}
	return r
}

// launched gives a package the data of a first launch.
func launched(t *testing.T, r Roots, id string) {
	t.Helper()
	d := filepath.Join(r.Data, id, "data/cellar")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "cellar.toml"), nil, 0o644)
}

func byID(ps []Package) map[string]Package {
	m := map[string]Package{}
	for _, p := range ps {
		m[p.ID] = p
	}
	return m
}

func TestFind(t *testing.T) {
	r := roots(t)
	marker := filepath.Join(t.TempDir(), "ran")
	for _, x := range []struct{ root, id string }{{r.User, "com.example.User"}, {r.System, "com.example.System"},
		{r.User, "com.example.Both"}, {r.System, "com.example.Both"}} {
		stubCLI(t, fakeInstall(t, x.root, x.id, "locale = \"en_US\"\n"), marker)
		launched(t, r, x.id)
	}
	fakeInstall(t, r.User, "org.example.NotWine", "") // an ordinary app
	fakeInstall(t, r.System, "com.example.NoCLI", "\n")
	launched(t, r, "com.example.NoCLI")
	files := fakeInstall(t, r.User, "com.example.NoExec", "\n")
	os.MkdirAll(filepath.Join(files, "extra"), 0o755)
	os.WriteFile(filepath.Join(files, "extra/cellar"), nil, 0o644)

	ps := byID(Find(r, "en"))
	if len(ps) != 5 {
		t.Fatalf("found %v", ps)
	}
	if _, ok := ps["org.example.NotWine"]; ok {
		t.Error("an app without cellar.toml")
	}
	u, s, b := ps["com.example.User"], ps["com.example.System"], ps["com.example.Both"]
	if u.Install != "user" || s.Install != "system" || u.State != OK || u.Error != "" {
		t.Errorf("user %+v system %+v", u, s)
	}
	// In both: the user's, as flatpak run takes it.
	if b.Install != "user" || !strings.HasPrefix(b.Files, r.User) || strings.Contains(b.Files, "current") || strings.Contains(b.Files, "active") {
		t.Errorf("both %+v", b)
	}
	if b.CLI != filepath.Join(b.Files, "extra/cellar") || b.Data != filepath.Join(r.Data, "com.example.Both/data/cellar") {
		t.Errorf("paths %+v", b)
	}
	if e := ps["com.example.NoCLI"].Error; !strings.Contains(e, "missing") {
		t.Errorf("no cli: %q", e)
	}
	if e := ps["com.example.NoExec"].Error; !strings.Contains(e, "not executable") {
		t.Errorf("not executable: %q", e)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("finding ran a package's cellar")
	}
}

// Installed, never started: listed without asking its cellar, which would
// make its data directory.
func TestNotLaunched(t *testing.T) {
	r := roots(t)
	marker := filepath.Join(t.TempDir(), "ran")
	stubCLI(t, fakeInstall(t, r.User, "com.example.New", "\n"), marker)
	p, ok := Lookup(r, "com.example.New", "en")
	if !ok || p.State != NotLaunched {
		t.Fatalf("%+v", p)
	}
	if _, err := p.Settings(); err != ErrNotLaunched {
		t.Errorf("settings: %v", err)
	}
	if _, err := p.Row(); err != ErrNotLaunched {
		t.Errorf("row: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("its cellar ran")
	}
	if _, err := os.Stat(filepath.Join(r.Data, "com.example.New")); err == nil {
		t.Error("its data directory was made")
	}
}

func TestOrphan(t *testing.T) {
	r := roots(t)
	launched(t, r, "com.example.Gone")
	os.MkdirAll(filepath.Join(r.Data, "com.example.Merged/data/cellar"), 0o755)
	os.WriteFile(filepath.Join(r.Data, "com.example.Merged/data/cellar/package.toml"), nil, 0o644)
	// Cellar's own data, and an app's with no cellar.toml: not packages.
	os.MkdirAll(filepath.Join(r.Data, "org.flatpark.Cellar/data/cellar/prefixes"), 0o755)
	os.WriteFile(filepath.Join(r.Data, "org.flatpark.Cellar/data/cellar/cellar.toml"), nil, 0o644)
	os.MkdirAll(filepath.Join(r.Data, "org.example.Other/data"), 0o755)
	stubCLI(t, fakeInstall(t, r.User, "com.example.Here", "\n"), filepath.Join(t.TempDir(), "ran"))
	launched(t, r, "com.example.Here")

	ps := Find(r, "en")
	var ids []string
	for _, p := range ps {
		ids = append(ids, p.ID+":"+p.State)
	}
	// Installed first, then the orphans.
	if !slices.Equal(ids, []string{"com.example.Here:ok", "com.example.Gone:orphan", "com.example.Merged:orphan"}) {
		t.Fatalf("found %v", ids)
	}
	if _, err := ps[1].Settings(); err == nil {
		t.Error("an orphan's settings")
	}
	if err := RemoveData(r, "com.example.Here"); err == nil {
		t.Error("removed an installed package's data")
	}
	if err := RemoveData(r, "com.example.Gone"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Data, "com.example.Gone/data/cellar")); err == nil {
		t.Error("data left")
	}
}

func TestNameAndIcon(t *testing.T) {
	r := roots(t)
	files := fakeInstall(t, r.User, "com.example.Player", "\n")
	stubCLI(t, files, filepath.Join(t.TempDir(), "ran"))
	os.MkdirAll(filepath.Join(files, "share/applications"), 0o755)
	os.WriteFile(filepath.Join(files, "share/applications/com.example.Player.desktop"), []byte(`[Desktop Entry]
Type=Application
Name=Player
Name[de]=Spieler
Name[zh_CN]=播放器
Exec=cellar

[Desktop Action New]
Name=New window
Name[zh_CN]=新窗口
`), 0o644)
	for _, size := range []string{"64x64", "256x256", "128x128"} {
		d := filepath.Join(files, "share/icons/hicolor", size, "apps")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "com.example.Player.png"), []byte("png "+size), 0o644)
	}
	en, _ := Lookup(r, "com.example.Player", "en")
	zh, _ := Lookup(r, "com.example.Player", "zh")
	if en.Name != "Player" || zh.Name != "播放器" {
		t.Errorf("en %q zh %q", en.Name, zh.Name)
	}
	if en.Icon != DataURL(filepath.Join(files, "share/icons/hicolor/256x256/apps/com.example.Player.png")) || en.Icon == "" {
		t.Errorf("icon %q", en.Icon)
	}
	// An SVG beats any size; Name[zh] serves zh when there is no zh_CN.
	d := filepath.Join(files, "share/icons/hicolor/scalable/apps")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "com.example.Player.svg"), []byte("<svg/>"), 0o644)
	os.WriteFile(filepath.Join(files, "share/applications/com.example.Player.desktop"), []byte("[Desktop Entry]\nName=Player\nName[zh]=播放\n"), 0o644)
	zh, _ = Lookup(r, "com.example.Player", "zh")
	if !strings.HasPrefix(zh.Icon, "data:image/svg+xml;base64,") || zh.Name != "播放" {
		t.Errorf("svg %q, name %q", zh.Icon[:30], zh.Name)
	}
	// No .desktop: the id.
	os.Remove(filepath.Join(files, "share/applications/com.example.Player.desktop"))
	if p, _ := Lookup(r, "com.example.Player", "zh"); p.Name != "com.example.Player" {
		t.Errorf("name %q", p.Name)
	}
}

func TestDesktopName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "com.example.Player.desktop")
	write := func(body string) { t.Helper(); os.WriteFile(path, []byte("[Desktop Entry]\n"+body), 0o644) }
	// ll_CC: Name[<ll>_<CC>] first, then Name[<ll>], then Name.
	write("Name=Player\nName[de]=Spieler\nName[pt]=Jogador\nName[pt_BR]=Jogador (Brasil)\nName[pt_PT]=Jogador (Portugal)\nName[zh_CN]=播放器\nName[zh_TW]=播放器 (台灣)\n")
	for _, tc := range []struct{ lang, want string }{
		{"en", "Player"}, {"de", "Spieler"}, {"pt-BR", "Jogador (Brasil)"}, {"pt_BR", "Jogador (Brasil)"},
		{"pt-PT", "Jogador (Portugal)"}, {"pt", "Jogador"}, {"zh", "播放器"}, {"zh-CN", "播放器"},
		{"zh-TW", "播放器 (台灣)"}, {"fr", "Player"}, {"", "Player"},
	} {
		if got := localName(desktopEntry(path), tc.lang); got != tc.want {
			t.Errorf("localName(%q) = %q, want %q", tc.lang, got, tc.want)
		}
	}
	// zh without Name[zh_CN] falls back to Name[zh].
	write("Name=Player\nName[zh]=播放\n")
	if got := localName(desktopEntry(path), "zh"); got != "播放" {
		t.Errorf("localName(zh) = %q, want 播放", got)
	}
	// zh without Name[zh] falls back to Name; no Name[de] falls back to Name.
	write("Name=Player\nName[de]=Spieler\n")
	if got := localName(desktopEntry(path), "zh"); got != "Player" {
		t.Errorf("localName(zh) = %q, want Player", got)
	}
	if got := localName(desktopEntry(path), "fr"); got != "Player" {
		t.Errorf("localName(fr) = %q, want Player", got)
	}
}

func TestCLIEnv(t *testing.T) {
	p := &Package{ID: "com.example.App", Files: "/deploy/files", Data: "/data"}
	env := cliEnv([]string{"PATH=/bin", "CELLAR_HOME=/cellar/own", "CELLAR_EXTRA=/x", "CELLAR_PACKAGE=/old", "LANG=C"}, p)
	want := []string{"PATH=/bin", "LANG=C", "CELLAR_PACKAGE=/deploy/files", "CELLAR_PACKAGE_ID=com.example.App", "CELLAR_HOME=/data"}
	if !slices.Equal(env, want) {
		t.Errorf("env %q", env)
	}
}
