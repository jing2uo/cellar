package reconcile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/store"
)

// From outside a package, the install step is shown but left to the
// package; a read-only install's link points where the package sees its
// files, not where Cellar does.
func TestOutsideInstall(t *testing.T) {
	app := t.TempDir()
	t.Setenv("CELLAR_PACKAGE", app)
	t.Setenv("CELLAR_PACKAGE_ID", "com.example.App")
	t.Setenv("CELLAR_EXTRA", "")
	if ExtraDir() != filepath.Join(app, "extra") {
		t.Fatalf("extra %s", ExtraDir())
	}
	pfx := t.TempDir()
	p := &store.Prefix{Dir: t.TempDir(), Pfx: pfx, Packaged: true, External: true}
	pl := &Plan{p: p, st: &store.State{}, c: &config.Config{Install: &config.Install{Method: "extract", Source: "a.exe", Target: `C:\Program Files\A`}}}
	ch, err := pl.installChange()
	if err != nil || ch == nil {
		t.Fatal(ch, err)
	}
	if ch.Name != "link" || ch.Value != "/app/extra/cellar-install" || !ch.Deferred || ch.Note == "" {
		t.Errorf("change %+v", ch)
	}
	if pl.Changes = []Change{*ch}; pl.NeedsIdle() {
		t.Error("a deferred install needs the prefix idle")
	}
	// Linked by the package already: nothing to do.
	dst := winToUnix(pfx, `C:\Program Files\A`)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	os.Symlink("/app/extra/cellar-install", dst)
	if ch, err := pl.installChange(); ch != nil || err != nil {
		t.Errorf("linked: %+v %v", ch, err)
	}

	// A run installer: its file read where Cellar sees the package.
	os.MkdirAll(filepath.Join(app, "extra"), 0o755)
	os.WriteFile(filepath.Join(app, "extra", "setup.exe"), []byte("MZ"), 0o644)
	pl.c.Install = &config.Install{Method: "run", Source: "setup.exe"}
	if ch, err := pl.installChange(); err != nil || ch == nil || ch.Name != "run" || !ch.Deferred {
		t.Errorf("run: %+v %v", ch, err)
	}
	// Inside the package it is done, not deferred.
	p.External = false
	if ch, _ := pl.installChange(); ch == nil || ch.Deferred {
		t.Errorf("inside: %+v", ch)
	}
}
