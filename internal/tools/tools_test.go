package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write puts the tools and their licences in, 7z beside 7zz, and replaces
// a tool only when it differs.
func TestWrite(t *testing.T) {
	d := filepath.Join(t.TempDir(), "bin")
	bins := map[string][]byte{SevenZip: []byte("7zz v1"), Cabextract: []byte("cab")}
	texts := map[string][]byte{"7zz-LICENSE.txt": []byte("LGPL")}
	if err := write(d, bins, texts); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{SevenZip: 0o755, Cabextract: 0o755, "7zz-LICENSE.txt": 0o644} {
		fi, err := os.Stat(filepath.Join(d, name))
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want mode %v", name, fi, err, mode)
		}
	}
	if to, err := os.Readlink(filepath.Join(d, "7z")); err != nil || to != SevenZip {
		t.Errorf("7z -> %q (%v), want %s", to, err, SevenZip)
	}

	same, _ := os.Stat(filepath.Join(d, Cabextract))
	bins[SevenZip] = []byte("7zz v2")
	if err := write(d, bins, texts); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, SevenZip)); string(b) != "7zz v2" {
		t.Errorf("7zz is %q after an update", b)
	}
	if fi, _ := os.Stat(filepath.Join(d, Cabextract)); !os.SameFile(fi, same) {
		t.Error("an unchanged tool was written again")
	}
	if ents, _ := os.ReadDir(d); len(ents) != 4 {
		t.Errorf("%d files left, want 4 (no temporaries): %v", len(ents), ents)
	}
}

// What the build embedded unpacks, runs, and is what Path finds.
func TestEmbedded(t *testing.T) {
	bins, _, err := embedded()
	if err != nil {
		t.Fatal(err)
	}
	if len(bins) == 0 {
		t.Skip("no tools embedded (make tools)")
	}
	homeDir = func() string { return filepath.Join(t.TempDir(), "bin") }
	for _, name := range []string{SevenZip, Cabextract, "7z"} {
		p, err := Path(name)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(p) != dir {
			t.Errorf("%s: %s, not the embedded one", name, p)
		}
	}
}

// A data directory that is not absolute (no HOME in apply_extra) is not
// written to: the tools go to a temporary directory.
func TestRelativeHome(t *testing.T) {
	bins, _, _ := embedded()
	if len(bins) == 0 {
		t.Skip("no tools embedded (make tools)")
	}
	t.Chdir(t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	homeDir = func() string { return filepath.Join(".local", "share", "cellar", "tools", "bin") }
	d, _, err := unpack()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	if !filepath.IsAbs(d) || !strings.HasPrefix(d, os.Getenv("XDG_RUNTIME_DIR")) {
		t.Errorf("tools in %s", d)
	}
	if _, err := os.Stat(".local"); !os.IsNotExist(err) {
		t.Errorf("wrote under the working directory: %v", err)
	}
}
