package fonts

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jing2uo/cellar/internal/config"
)

// Extra is a font put into the library by hand: a file of the real
// Microsoft YaHei or SimSun, which may not be offered for download. Those
// are the only ones the library takes; a prefix has them in place of the
// Noto standing in for them when it asks (config.Fonts.Windows).
type Extra struct {
	File     string   `json:"file"`
	Path     string   `json:"path"`
	Families []string `json:"families"`
}

// WindowsExtras are the library's files of the Windows fonts, every weight
// (msyh.ttc, msyhbd.ttc, simsun.ttc), whatever they are called. Any other
// font in the folder is not used.
func WindowsExtras() []Extra {
	ents, err := os.ReadDir(LibraryDir())
	if err != nil {
		return nil
	}
	packed := config.FileFamilies()
	var out []Extra
	for _, e := range ents {
		name := e.Name()
		switch strings.ToLower(filepath.Ext(name)) {
		case ".ttf", ".ttc", ".otf", ".otc":
		default:
			continue
		}
		if _, ok := packed[name]; ok || e.IsDir() {
			continue
		}
		x := Extra{File: name, Path: filepath.Join(LibraryDir(), name)}
		x.Families, _ = Families(x.Path)
		if isWindows(x.Families) {
			out = append(out, x)
		}
	}
	return out
}

// AddExtra copies a file of Microsoft YaHei or SimSun into the library,
// over one of its name.
func AddExtra(path string) error {
	name := filepath.Base(path)
	switch strings.ToLower(filepath.Ext(name)) {
	case ".ttf", ".ttc", ".otf", ".otc":
	default:
		return fmt.Errorf("%s: not a font file (.ttf, .ttc, .otf, .otc)", name)
	}
	families, err := Families(path)
	if err != nil {
		return fmt.Errorf("%s: not a readable font: %w", name, err)
	}
	if !isWindows(families) {
		return fmt.Errorf("%s: not Microsoft YaHei or SimSun", name)
	}
	if err := os.MkdirAll(LibraryDir(), 0o755); err != nil {
		return err
	}
	return CopyFile(path, filepath.Join(LibraryDir(), name))
}

// CopyFile copies a font, atomically.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// WindowsFont is a Windows font programs ask for by name that no free font
// can be: whether the library has it (File), else what stands in for it.
type WindowsFont struct {
	Name     string   `json:"name"`
	Families []string `json:"families"`
	File     string   `json:"file,omitempty"`
}

// windowsFonts are the Windows fonts the library checks for; their names
// are the English texts the page translates with t() (the family names in
// Families are the real ones Windows programs ask for, untranslated).
var windowsFonts = []WindowsFont{
	{Name: "Microsoft YaHei", Families: []string{"Microsoft YaHei", "Microsoft YaHei UI", "微软雅黑"}},
	{Name: "SimSun", Families: []string{"SimSun", "NSimSun", "宋体", "新宋体"}},
}

// UITexts lists the English texts fonts hands to the page for t(): the
// names of the Windows fonts the library checks for. The i18n tests require
// a translation for each of them in zh.js.
func UITexts() []string {
	var out []string
	for _, w := range windowsFonts {
		out = append(out, w.Name)
	}
	return out
}

// is tells whether a font with these families is w.
func (w WindowsFont) is(families []string) bool {
	return slices.ContainsFunc(families, func(f string) bool {
		return slices.ContainsFunc(w.Families, func(n string) bool { return strings.EqualFold(f, n) })
	})
}

// isWindows tells whether a font with these families is a Windows font.
func isWindows(families []string) bool {
	return slices.ContainsFunc(windowsFonts, func(w WindowsFont) bool { return w.is(families) })
}

// WindowsFonts checks the library for Microsoft YaHei and SimSun. Without
// them cjk maps their names to Noto Sans CJK, which looks the same to most
// programs but not to ones that check the font itself.
func WindowsFonts() []WindowsFont {
	out := append([]WindowsFont(nil), windowsFonts...)
	extras := WindowsExtras()
	for i := range out {
		for _, x := range extras {
			if out[i].is(x.Families) {
				out[i].File = x.File
				break
			}
		}
	}
	return out
}
