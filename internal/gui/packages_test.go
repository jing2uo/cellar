//go:build !nogui

package gui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/packages"
	"github.com/jing2uo/cellar/internal/packages/packagestest"
)

// These need the GUI's build (cgo, GTK, WebKit): run them in the build
// container, `go test ./internal/gui/`. They open no window.

func TestMain(m *testing.M) {
	code := m.Run()
	packagestest.Cleanup()
	os.Exit(code)
}

const player = pkgPrefix + packagestest.PlayerID

// service is a Service with one package set up (Player, with this tree's
// cellar), one installed but never started and one uninstalled.
func service(t *testing.T) (*Service, packages.Roots, string) {
	t.Helper()
	cli := packagestest.CLI(t)
	d := t.TempDir()
	r := packages.Roots{User: filepath.Join(d, "user"), System: filepath.Join(d, "system"), Data: filepath.Join(d, ".var/app"), Self: "org.flatpark.Cellar"}
	packagestest.Player(t, cli, r.User, r.Data)
	marker := filepath.Join(d, "ran")
	files := packagestest.Install(t, r.System, "com.example.New", "\n")
	os.MkdirAll(filepath.Join(files, "extra"), 0o755)
	os.WriteFile(filepath.Join(files, "extra/cellar"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	os.MkdirAll(filepath.Join(r.Data, "com.example.Gone/data/cellar"), 0o755)
	os.WriteFile(filepath.Join(r.Data, "com.example.Gone/data/cellar/cellar.toml"), nil, 0o644)
	return &Service{self: "/no/cellar", roots: r}, r, marker
}

func TestPackageRows(t *testing.T) {
	s, r, marker := service(t)
	rows, err := s.Prefixes()
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]PrefixRow{}
	for _, row := range rows {
		by[row.Name] = row
	}
	p := by[player]
	if p.Source != "package" || p.Package == nil || p.Package.State != packages.OK || p.Package.Version == "" || p.Package.Running ||
		p.State != "new" || p.Locale != "en_US" || len(p.Apps) != 1 || p.Apps[0].Name != "Player" || p.Label == "" {
		t.Errorf("player %+v %+v", p, p.Package)
	}
	if n := by[pkgPrefix+"com.example.New"]; n.Package == nil || n.Package.State != packages.NotLaunched || n.State != "new" {
		t.Errorf("new %+v", n)
	}
	if g := by[pkgPrefix+"com.example.Gone"]; g.Package == nil || g.Package.State != packages.Orphan {
		t.Errorf("gone %+v", g)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a never-started package's cellar ran")
	}
	if _, err := os.Stat(filepath.Join(r.Data, "com.example.New")); err == nil {
		t.Error("a never-started package's data directory made")
	}
	// Never started: looked at, not managed.
	if _, err := s.Settings(pkgPrefix + "com.example.New"); err == nil {
		t.Error("settings of a package never started")
	}
}

// Packages follow the dragged order, those not in it after.
func TestPackageOrder(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	s, _, _ := service(t)
	gone, fresh := pkgPrefix+"com.example.Gone", pkgPrefix+"com.example.New"
	for _, c := range []struct{ order, want []string }{
		{[]string{fresh, player, gone}, []string{fresh, player, gone}},
		{[]string{gone, fresh, player}, []string{gone, fresh, player}},
	} {
		if err := s.SetPrefixOrder(c.order); err != nil {
			t.Fatal(err)
		}
		rows, err := s.Prefixes()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows {
			if r.Package != nil {
				got = append(got, r.Name)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("order %v, want %v", got, c.want)
		}
	}
	// One not in the order comes last.
	if err := s.SetPrefixOrder([]string{player, gone}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.Prefixes(); len(rows) == 0 || rows[len(rows)-1].Name != fresh {
		t.Errorf("%s is not last", fresh)
	}
}

func TestPackageSettings(t *testing.T) {
	s, _, _ := service(t)
	st, err := s.Settings(player)
	if err != nil || st.Locale != "en_US" {
		t.Fatal(st, err)
	}
	st.DPI = 144
	if err := s.SaveSettings(player, st); err != nil {
		t.Fatal(err)
	}
	if st, _ = s.Settings(player); st.DPI != 144 {
		t.Errorf("dpi %d", st.DPI)
	}
	st.Runner = "system"
	if err := s.SaveSettings(player, st); err == nil || !strings.Contains(err.Error(), "runner") {
		t.Errorf("runner change: %v", err)
	}
	if err := s.SaveConfig(player, "runner = \"system\"\n"); err == nil {
		t.Error("cellar.toml with another runner saved")
	}
	text, err := s.ReadConfig(player)
	if err != nil || !strings.Contains(text, "dpi = 144") {
		t.Errorf("read %q %v", text, err)
	}
}

func TestPackageApplyTask(t *testing.T) {
	s, _, _ := service(t)
	id, err := s.ApplyTask(player)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.ApplyTask(player); again != id {
		t.Error("a second apply started")
	}
	var task Task
	for deadline := time.Now().Add(30 * time.Second); ; {
		if task, err = s.Task(id); err != nil || task.Done || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	all := strings.Join(task.Lines, "\n")
	if !task.Done || task.Error != "" || task.Prefix != player || !strings.Contains(all, "registry:") ||
		!strings.Contains(all, "install: installs on the app's next launch") {
		t.Errorf("task %+v", task)
	}
	pl, err := s.Plan(player)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range pl.Changes {
		if !c.Deferred {
			t.Errorf("left after apply: %+v", c)
		}
	}
	if busy, err := s.ApplyBusy(player); err != nil || len(busy) != 0 {
		t.Errorf("busy %v %v", busy, err)
	}
}

func TestPackageRefused(t *testing.T) {
	s, _, _ := service(t)
	for what, err := range map[string]error{
		"delete":       s.Delete(player),
		"launch app":   s.Launch(player, "player", ""),
		"launch exe":   s.Launch(player, "", `C:\Program Files\Player\player.exe`),
		"revert":       s.RevertConfig(player),
		"delete data":  s.DeletePackageData(player),
		"desktop":      func() error { _, err := s.Desktop(player, "player", false); return err }(),
		"run unknown":  s.Launch(pkgPrefix+"com.example.Nothing", "", "winecfg"),
		"settings new": func() error { _, err := s.Settings(pkgPrefix + "com.example.New"); return err }(),
	} {
		if err == nil {
			t.Errorf("%s: not refused", what)
		}
	}
	if s.ConfigEdited(player) {
		t.Error("edited")
	}
	if _, err := os.Stat(filepath.Join(s.roots.Data, packagestest.PlayerID, "data/cellar/cellar.toml")); err != nil {
		t.Error("the package's data went")
	}
	// What is not one of the package's apps runs from here.
	if err := s.Launch(player, "", "winecfg"); err != nil {
		t.Errorf("winecfg: %v", err)
	}
	// What an uninstalled package left can go.
	if err := s.DeletePackageData(pkgPrefix + "com.example.Gone"); err != nil {
		t.Fatal(err)
	}
}

func TestPackageClean(t *testing.T) {
	s, r, _ := service(t)
	s.self = packagestest.CLI(t)
	data := filepath.Join(r.Data, packagestest.PlayerID, "data/cellar")
	// A package's cellar from before the clean-up is no obstacle.
	os.WriteFile(filepath.Join(r.User, packagestest.PlayerID, "current/active/files/extra/cellar"), []byte("#!/bin/sh\nexit 2\n"), 0o755)
	tmp := filepath.Join(data, "pfx/drive_c/windows/temp/a.tmp")
	os.MkdirAll(filepath.Dir(tmp), 0o755)
	os.WriteFile(tmp, []byte("x"), 0o644)
	items, err := s.CleanScan(player)
	if err != nil || len(items) != 2 || items[0].Kind != "temp" || len(items[0].Paths) != 1 || items[0].Busy {
		t.Fatalf("scan %+v %v", items, err)
	}

	// The app running holds run.lock: its temp files are not touched.
	lock, err := os.OpenFile(filepath.Join(data, "run.lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	if items, err := s.CleanScan(player); err != nil || !items[0].Busy {
		t.Errorf("scan, running: %+v %v", items, err)
	}
	if _, err := s.Clean(player, []string{"temp"}); err == nil || err.Error() != errCleanBusy().Error() {
		t.Errorf("clean, running: %v", err)
	}
	lock.Close()
	if _, err := os.Stat(tmp); err != nil {
		t.Fatal("temp file of a running app removed")
	}

	if done, err := s.Clean(player, []string{"temp"}); err != nil || len(done) != 1 {
		t.Fatalf("clean %+v %v", done, err)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Error("temp file left")
	}
	if _, err := os.Stat(filepath.Dir(tmp)); err != nil {
		t.Error("the temp directory itself went")
	}
}

func TestPackageRestore(t *testing.T) {
	s, r, _ := service(t)
	if p, err := s.PlanRestore(player); err != nil || len(p.Changes) != 0 || p.Fonts {
		t.Fatalf("as installed: %+v %v", p, err)
	}
	st, err := s.Settings(player)
	if err != nil {
		t.Fatal(err)
	}
	st.DPI, st.Locale = 144, "ja_JP"
	if err := s.SaveSettings(player, st); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDependencies(player, []string{"vcrun2022"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameApp(player, "player", "Mine"); err != nil {
		t.Fatal(err)
	}
	font := filepath.Join(t.TempDir(), "msyh.ttc")
	os.WriteFile(font, []byte("x"), 0o644)
	pk, _, _ := s.pkgOf(player)
	if err := pk.ShareFonts(true, []fonts.Extra{{File: "msyh.ttc", Path: font}}); err != nil {
		t.Fatal(err)
	}
	p, err := s.PlanRestore(player)
	if err != nil || !p.Fonts {
		t.Fatalf("plan %+v %v", p, err)
	}
	var keys []string
	for _, c := range p.Changes {
		keys = append(keys, strings.Join(c.Path, "."))
	}
	if got := strings.Join(keys, " "); got != "dependencies dpi locale apps.player.name" {
		t.Errorf("changes %s", got)
	}
	if err := s.RestorePackage(player); err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(filepath.Join(r.User, packagestest.PlayerID, "current/active/files/share/cellar/cellar.toml"))
	if got, _ := s.ReadConfig(player); got != string(want) {
		t.Errorf("cellar.toml %q", got)
	}
	if p, err := s.PlanRestore(player); err != nil || len(p.Changes) != 0 || p.Fonts {
		t.Errorf("after: %+v %v", p, err)
	}
	if _, err := os.Stat(filepath.Join(r.Data, packagestest.PlayerID, "data/cellar/fonts/msyh.ttc")); err == nil {
		t.Error("shared font left")
	}
}

func TestPackageApps(t *testing.T) {
	s, _, _ := service(t)
	found, err := s.Programs(player)
	if err != nil {
		t.Fatal(err)
	}
	exe := ""
	for _, f := range found {
		if strings.HasSuffix(f.Exe, "tool.exe") {
			exe = f.Exe
		}
	}
	if exe == "" {
		t.Fatalf("programs %+v", found)
	}
	ents, err := s.Browse(player, `C:\Program Files\Player`)
	if err != nil || len(ents) != 2 {
		t.Errorf("browse %+v %v", ents, err)
	}
	id, err := s.AddApp(player, found[0].Program)
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	if err := s.RenameApp(player, id, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveApp(player, id); err != nil {
		t.Fatal(err)
	}
	if ps, err := s.Processes(player); err != nil || len(ps) != 0 {
		t.Errorf("ps %v %v", ps, err)
	}
	if err := s.SaveDependencies(player, []string{"vcrun2022"}); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Dependencies(player); err != nil || len(d.Want) != 1 {
		t.Errorf("deps %+v %v", d, err)
	}
	if pf, err := s.PrefixFonts(player, ""); err != nil || !pf.Package || pf.Shared == nil || pf.Shared.On {
		t.Errorf("fonts %+v %v", pf, err)
	}
}
