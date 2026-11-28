package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRevertConfig(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	p, err := Create("p", "system", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Never applied: nothing to go back to.
	if p.ConfigEdited() || p.RevertConfig() == nil {
		t.Fatal("revert without an applied copy")
	}
	applied, _ := os.ReadFile(p.Config)
	os.WriteFile(p.AppliedConfig(), applied, 0o644)
	if p.ConfigEdited() {
		t.Fatal("edited right after apply")
	}
	os.WriteFile(p.Config, append(applied, "dpi = 144\n"...), 0o644)
	if !p.ConfigEdited() {
		t.Fatal("edit not seen")
	}
	if err := p.RevertConfig(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p.Config); string(b) != string(applied) || p.ConfigEdited() {
		t.Errorf("not reverted:\n%s", b)
	}
}

func TestPackagedOneFile(t *testing.T) {
	dir := t.TempDir()
	PackagedConfig = dir + "/package/cellar.toml"
	t.Cleanup(func() { PackagedConfig = "/app/share/cellar/cellar.toml" })
	os.MkdirAll(dir+"/package", 0o755)
	t.Setenv("CELLAR_HOME", dir+"/data")
	t.Setenv("FLATPAK_ID", "org.example.App")
	write := func(p, s string) { os.WriteFile(p, []byte(s), 0o644) }

	// First launch: the package's config becomes the user's.
	write(PackagedConfig, "font_sets = [\"cjk\"]\n\n[install]\nsource = \"app-1.exe\"\nmethod = \"run\"\n")
	p, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p.Config); string(b) != "font_sets = [\"cjk\"]\n\n[install]\nsource = \"app-1.exe\"\nmethod = \"run\"\n" {
		t.Fatalf("first copy:\n%s", b)
	}
	// The user changes the fonts; an update brings a new installer.
	write(p.Config, "font_sets = [\"core\", \"cjk\"]\n\n[install]\nsource = \"app-1.exe\"\nmethod = \"run\"\n")
	write(PackagedConfig, "font_sets = [\"cjk\"]\n\n[install]\nsource = \"app-2.exe\"\nmethod = \"run\"\n")
	if p, err = Open(""); err != nil || len(p.Notes) != 0 {
		t.Fatal(err, p.Notes)
	}
	c, err := p.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Install.Source != "app-2.exe" || len(c.FontSets) != 2 {
		t.Errorf("merged: install %+v sets %v", c.Install, c.FontSets)
	}
	// Nothing new: nothing touched.
	before, _ := os.ReadFile(p.Config)
	Open("")
	if after, _ := os.ReadFile(p.Config); string(after) != string(before) {
		t.Error("rewritten without an update")
	}
}

// pkgTree is a package as Flatpak deploys it, seen from outside: its /app
// (files/) with share/cellar/cellar.toml.
func pkgTree(t *testing.T, toml string) string {
	t.Helper()
	app := filepath.Join(t.TempDir(), "active", "files")
	os.MkdirAll(filepath.Join(app, "share/cellar"), 0o755)
	os.WriteFile(filepath.Join(app, "share/cellar/cellar.toml"), []byte(toml), 0o644)
	return app
}

func TestExternalEnv(t *testing.T) {
	app := pkgTree(t, "locale = \"en_US\"\n")
	data := t.TempDir()
	// Inside the package: FLATPAK_ID is the package's; outside it is
	// Cellar's and must not name the prefix.
	t.Setenv("FLATPAK_ID", "org.flatpark.Cellar")
	t.Setenv("CELLAR_PACKAGE", app)
	t.Setenv("CELLAR_PACKAGE_ID", "com.example.App")
	t.Setenv("CELLAR_HOME", data)

	if !External() || !Packaged() || InPackage() {
		t.Fatal("not external")
	}
	if err := CheckEnv(); err != nil {
		t.Fatal(err)
	}
	if PackageConfig() != filepath.Join(app, "share/cellar/cellar.toml") || PackageID() != "com.example.App" || PackageDir() != app {
		t.Errorf("config %s id %s dir %s", PackageConfig(), PackageID(), PackageDir())
	}
	if RunLock() != filepath.Join(data, "run.lock") || AgentSocket() != filepath.Join(data, "agent.sock") {
		t.Errorf("lock %s agent %s", RunLock(), AgentSocket())
	}
	p, err := Open("ignored")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "com.example.App" || p.Dir != data || !p.Packaged || !p.External || p.Pfx != filepath.Join(data, "pfx") {
		t.Errorf("prefix %+v", p)
	}
	// syncPackage as inside: the package's file is the user's to start with.
	if b, _ := os.ReadFile(p.Config); string(b) != "locale = \"en_US\"\n" {
		t.Errorf("copied:\n%s", b)
	}
}

func TestExternalEnvMissing(t *testing.T) {
	app := pkgTree(t, "")
	for _, tc := range []struct {
		pkg, id, home string
		want          string
	}{
		{app, "com.example.App", "", "missing: CELLAR_HOME"},
		{app, "", "/data", "missing: CELLAR_PACKAGE_ID"},
		{"", "com.example.App", "/data", "missing: CELLAR_PACKAGE"},
		{"", "com.example.App", "", "missing: CELLAR_PACKAGE, CELLAR_HOME"},
		{app, "../evil", "/data", "bad app id"},
		{t.TempDir(), "com.example.App", "/data", "not a cellar package"},
	} {
		t.Setenv("CELLAR_PACKAGE", tc.pkg)
		t.Setenv("CELLAR_PACKAGE_ID", tc.id)
		t.Setenv("CELLAR_HOME", tc.home)
		err := CheckEnv()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
		if _, err := Open(""); err == nil {
			t.Errorf("%+v: opened", tc)
		}
	}
	// None of them: cellar's own prefixes, as ever.
	t.Setenv("CELLAR_PACKAGE", "")
	t.Setenv("CELLAR_PACKAGE_ID", "")
	if External() || CheckEnv() != nil {
		t.Error("external with nothing set")
	}
}
