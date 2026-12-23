package fonts

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jing2uo/cellar/internal/fonts/fontstest"
)

func TestFamilies(t *testing.T) {
	dir := t.TempDir()
	one := filepath.Join(dir, "a.ttf")
	os.WriteFile(one, fontstest.Font("Arial"), 0o644)
	if got, err := Families(one); err != nil || !slices.Equal(got, []string{"Arial"}) {
		t.Errorf("ttf: %v %v", got, err)
	}
	ttc := filepath.Join(dir, "msyh.ttc")
	os.WriteFile(ttc, fontstest.Collection([]string{"Microsoft YaHei", "微软雅黑"}, []string{"Microsoft YaHei UI", "微软雅黑"}), 0o644)
	want := []string{"Microsoft YaHei", "微软雅黑", "Microsoft YaHei UI"}
	if got, err := Families(ttc); err != nil || !slices.Equal(got, want) {
		t.Errorf("ttc: %v %v, want %v", got, err, want)
	}
	junk := filepath.Join(dir, "x.ttf")
	os.WriteFile(junk, []byte("not a font"), 0o644)
	if _, err := Families(junk); err == nil {
		t.Error("junk read as a font")
	}
}

func TestExtrasAndWindowsFonts(t *testing.T) {
	h := t.TempDir()
	t.Setenv("CELLAR_HOME", h)
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "NotoSansCJK-Regular.ttc"), []byte("pack file"), 0o644)
	os.WriteFile(filepath.Join(lib, "Yahei.TTC"), fontstest.Collection([]string{"Microsoft YaHei"}), 0o644)
	os.WriteFile(filepath.Join(lib, "notes.txt"), nil, 0o644)
	x := WindowsExtras()
	if len(x) != 1 || x[0].File != "Yahei.TTC" || !slices.Equal(x[0].Families, []string{"Microsoft YaHei"}) {
		t.Errorf("extras %+v", x)
	}
	os.WriteFile(filepath.Join(lib, "msyhbd.ttc"), fontstest.Collection([]string{"Microsoft YaHei"}), 0o644)
	os.WriteFile(filepath.Join(lib, "simkai.ttf"), fontstest.Font("KaiTi"), 0o644)
	if x := WindowsExtras(); len(x) != 2 || x[0].File != "Yahei.TTC" || x[1].File != "msyhbd.ttc" {
		t.Errorf("windows extras %+v", x)
	}
	w := WindowsFonts()
	if w[0].File != "Yahei.TTC" || w[1].File != "" {
		t.Errorf("windows fonts %+v", w)
	}
}

func TestAddExtra(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	src := filepath.Join(t.TempDir(), "msyh.ttc")
	os.WriteFile(src, fontstest.Collection([]string{"Microsoft YaHei"}), 0o644)
	if err := AddExtra(src); err != nil {
		t.Fatal(err)
	}
	// Picked from the library itself, it stays whole.
	if err := AddExtra(filepath.Join(LibraryDir(), "msyh.ttc")); err != nil {
		t.Fatal(err)
	}
	if w := WindowsFonts(); w[0].File != "msyh.ttc" {
		t.Errorf("windows fonts %+v", w)
	}
	junk := filepath.Join(t.TempDir(), "x.ttf")
	os.WriteFile(junk, []byte("not a font"), 0o644)
	if AddExtra(junk) == nil || AddExtra("/etc/hostname") == nil {
		t.Error("not a font, added")
	}
	// A readable font, but another one.
	kai := filepath.Join(t.TempDir(), "simkai.ttf")
	os.WriteFile(kai, fontstest.Font("KaiTi"), 0o644)
	if AddExtra(kai) == nil {
		t.Error("KaiTi added")
	}
	if x := WindowsExtras(); len(x) != 1 {
		t.Errorf("extras %+v", x)
	}
}
