package reconcile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/fonts/fontstest"
	"github.com/jing2uo/cellar/internal/store"
)

// fakeFcList puts an fc-list on PATH that lists the given families (family
// -> file), as `fc-list -f '%{family}\t%{style}\t%{file}\n'` does.
func fakeFcList(t *testing.T, families map[string]string) {
	t.Helper()
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("#!/bin/sh\ncat <<'E'\n")
	for fam, file := range families {
		b.WriteString(fam + "\tRegular\t" + file + "\n")
	}
	b.WriteString("E\n")
	os.WriteFile(filepath.Join(dir, "fc-list"), []byte(b.String()), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	fonts.Rescan()
}

// home is a cellar home with the font source policy set ("" leaves the
// default, host-first) and the English core fonts (none: the default,
// Liberation).
func home(t *testing.T, policy string, core ...string) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("CELLAR_HOME", h)
	settings := "[fonts]\n"
	if policy != "" {
		settings += "source = \"" + policy + "\"\n"
	}
	if len(core) > 0 {
		settings += "core = \"" + core[0] + "\"\n"
	}
	os.WriteFile(filepath.Join(h, "settings.toml"), []byte(settings), 0o644)
	return h
}

func loadSets(t *testing.T, sets string) *config.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cellar.toml")
	os.WriteFile(p, []byte("locale = \"zh_CN\"\nfont_sets = ["+sets+"]\n"), 0o644)
	c, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const substK = `HKEY_LOCAL_MACHINE\Software\Microsoft\Windows NT\CurrentVersion\FontSubstitutes`
const replK = `HKEY_CURRENT_USER\Software\Wine\Fonts\Replacements`
const linkK = `HKEY_LOCAL_MACHINE\Software\Microsoft\Windows NT\CurrentVersion\FontLink\SystemLink`

const otc = "/f/NotoSansCJK-Regular.ttc"

func TestAllFromHost(t *testing.T) {
	home(t, "")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc, "Noto Sans CJK JP": otc, "Noto Sans CJK TC": otc,
		"Noto Sans CJK KR": otc, "Noto Sans CJK HK": otc, "Noto Sans Thai": "/f/NotoSansThai-Regular.ttf"})
	d, warns, err := want(loadSets(t, `"all"`))
	if err != nil {
		t.Fatal(err)
	}
	sub := d.reg[normKey(substK)]
	// No serif here: KaiTi takes the sans.
	if sub["SimSun"] != "sz:Noto Sans CJK SC" || sub["MS Gothic"] != "sz:Noto Sans CJK JP" || sub["KaiTi"] != "sz:Noto Sans CJK SC" {
		t.Errorf("subst %v", sub)
	}
	// No SimSun here: the collection goes in as simsun.ttc, which Wine's
	// own fallback lists name.
	if d.fonts["simsun.ttc"] != otc || d.fonts["NotoSansCJK-Regular.ttc"] != "" {
		t.Errorf("fonts %v", d.fonts)
	}
	// The fallback chain is what is here: the CJK regions, Thai, nothing
	// more; on the fonts drawn with, not on Wine's own entries, which it
	// all fits without.
	sl := d.reg[normKey(linkK)]
	link := string(sl["Noto Sans CJK SC"])
	if !strings.HasPrefix(link, `multi_sz:["simsun.ttc,Noto Sans CJK SC"`) ||
		!strings.Contains(link, `"NotoSansThai-Regular.ttf"`) || strings.Contains(link, "Arabic") || sl["Segoe UI"] != value(link) {
		t.Errorf("SystemLink %v", sl)
	}
	for n := range sl {
		if wineOwned(n) {
			t.Errorf("Wine's own %s written: %v", n, sl)
		}
	}
	// all brings in core, whose Liberation is missing here: a warning
	// saying how to get it.
	if len(warns) != 1 || !strings.Contains(warns[0], "cellar fonts get liberation") {
		t.Errorf("warns %v", warns)
	}
}

func TestCJKMissing(t *testing.T) {
	// Nothing on the host or in the library: one warning saying how to get it.
	h := home(t, "")
	fakeFcList(t, map[string]string{"WenQuanYi Zen Hei": "/f/wqy-zenhei.ttc"})
	d, warns, _ := want(loadSets(t, `"cjk"`))
	if len(d.fonts) != 0 || d.reg[normKey(substK)]["SimSun"] != "" || len(warns) != 1 || !strings.Contains(warns[0], "cellar fonts get cjk") {
		t.Errorf("fonts %v subst %v warns %v", d.fonts, d.reg[normKey(substK)], warns)
	}
	// Once downloaded into the library, it is used, for all regions.
	lib := filepath.Join(h, "fonts", "NotoSansCJK-Regular.ttc")
	os.MkdirAll(filepath.Dir(lib), 0o755)
	os.WriteFile(lib, []byte("otc"), 0o644)
	d, warns, _ = want(loadSets(t, `"cjk"`))
	if d.reg[normKey(substK)]["SimSun"] != "sz:Noto Sans CJK SC" || d.fonts["simsun.ttc"] != lib || len(warns) != 0 {
		t.Errorf("subst %v fonts %v warns %v", d.reg[normKey(substK)], d.fonts, warns)
	}
}

func TestLibraryOnly(t *testing.T) {
	// The host's Noto CJK is not used; the library's is.
	h := home(t, "library-only")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc})
	if d, warns, _ := want(loadSets(t, `"cjk"`)); len(d.fonts) != 0 || len(warns) != 1 {
		t.Errorf("fonts %v warns %v", d.fonts, warns)
	}
	lib := filepath.Join(h, "fonts", "NotoSansCJK-Regular.ttc")
	os.MkdirAll(filepath.Dir(lib), 0o755)
	os.WriteFile(lib, []byte("otc"), 0o644)
	if d, warns, _ := want(loadSets(t, `"cjk"`)); d.fonts["simsun.ttc"] != lib || len(warns) != 0 {
		t.Errorf("fonts %v warns %v", d.fonts, warns)
	}
}

func TestCoreFontsWithoutLiberation(t *testing.T) {
	home(t, "", "liberation")
	fakeFcList(t, nil)
	d, warns, err := want(loadSets(t, `"core"`))
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "cellar fonts get liberation") || d.reg[normKey(substK)] != nil {
		t.Errorf("warns %v subst %v", warns, d.reg[normKey(substK)])
	}

	fakeFcList(t, map[string]string{"Liberation Sans": "/f/LiberationSans-Regular.ttf"})
	d, _, err = want(loadSets(t, `"core"`))
	if err != nil {
		t.Fatal(err)
	}
	// Arial maps to Liberation; Times and Courier, missing theirs, keep
	// their own names rather than borrowing a font with other metrics.
	if d.reg[normKey(substK)]["Arial"] != "sz:Liberation Sans" || len(d.reg[normKey(substK)]) != 1 {
		t.Errorf("subst %v", d.reg[normKey(substK)])
	}
}

func TestPackNeeds(t *testing.T) {
	// What a pack still needs: what the host lacks, or, library-only,
	// everything not downloaded.
	missing := func(id string) (int, int) {
		for _, p := range fonts.Packs() {
			if p.ID == id {
				return p.Missing, p.Files
			}
		}
		t.Fatal("no pack", id)
		return 0, 0
	}
	noStyles := func(id string) bool {
		for _, p := range fonts.Packs() {
			if p.ID == id {
				return p.NoStyles
			}
		}
		return false
	}
	home(t, "")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc, "Noto Sans Thai": "/f/NotoSansThai-Regular.ttf"})
	// The host has the regular alone: the bold is left to get, and said so.
	if m, _ := missing("cjk"); m != 1 || !noStyles("cjk") || noStyles("scripts") || noStyles("liberation") {
		t.Errorf("cjk needs %d with the host's regular, no styles %v", m, noStyles("cjk"))
	}
	if m, n := missing("scripts"); m != n-1 {
		t.Errorf("scripts needs %d of %d, the host having Thai", m, n)
	}
	h := home(t, "library-only")
	if m, _ := missing("cjk"); m != 2 || noStyles("cjk") {
		t.Errorf("library-only: cjk needs %d", m)
	}
	// Bold downloaded: complete, and it goes into the prefix.
	os.MkdirAll(filepath.Join(h, "fonts"), 0o755)
	for _, f := range config.PackFaces("cjk") {
		os.WriteFile(filepath.Join(h, "fonts", f.File), []byte("font"), 0o644)
	}
	if m, _ := missing("cjk"); m != 0 || noStyles("cjk") {
		t.Errorf("downloaded: cjk needs %d", m)
	}
	if d, _, _ := want(loadSets(t, `"cjk"`)); d.fonts["NotoSansCJK-Bold.ttc"] != filepath.Join(h, "fonts", "NotoSansCJK-Bold.ttc") {
		t.Errorf("library bold: %v", d.fonts)
	}
}

func TestLongChainFitsWine(t *testing.T) {
	// Every pack downloaded: the whole chain resolves, far more than one
	// entry holds.
	h := home(t, "")
	fakeFcList(t, nil)
	os.MkdirAll(filepath.Join(h, "fonts"), 0o755)
	for _, pack := range []string{"liberation", "cjk", "cjk-serif", "scripts"} {
		for _, f := range config.PackFaces(pack) {
			os.WriteFile(filepath.Join(h, "fonts", f.File), []byte("font"), 0o644)
		}
	}
	d, warns, _ := want(loadSets(t, `"all"`))
	sl := d.reg[normKey(linkK)]
	if len(warns) != 0 {
		t.Fatalf("warns %v", warns)
	}
	// Each font drawn with holds what one entry can, CJK first; the rest
	// goes after Wine's own list on its fallback entries.
	if !strings.HasPrefix(string(sl["Liberation Sans"]), `multi_sz:["simsun.ttc,Noto Sans CJK SC"`) ||
		!strings.HasPrefix(string(sl[config.LinkFont]), `multi_sz:["SIMSUN.TTC,SimSun"`) {
		t.Errorf("SystemLink %v", sl)
	}
	all := map[string]bool{}
	for name, v := range sl {
		if wineOwned(name) && !wineDefaulted(name) {
			t.Errorf("Wine's own %s written", name)
		}
		var entries []string
		json.Unmarshal([]byte(strings.TrimPrefix(string(v), "multi_sz:")), &entries)
		if linkSize(name, entries) > linkRoom {
			t.Errorf("%s: %d bytes", name, linkSize(name, entries))
		}
		for _, e := range entries {
			all[e] = true
		}
	}
	if !all["NotoSansZanabazarSquare-Regular.ttf"] || !all["NotoSansThai-Regular.ttf"] || !all["simsun.ttc,Noto Sans CJK KR"] {
		t.Errorf("chain lost fonts: %d", len(all))
	}
}

func TestCJKSlot(t *testing.T) {
	h := home(t, "")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc, "Noto Sans CJK JP": otc})
	load := func(locale string) *config.Config {
		p := filepath.Join(t.TempDir(), "cellar.toml")
		os.WriteFile(p, []byte("locale = \""+locale+"\"\nfont_sets = [\"cjk\"]\n"), 0o644)
		c, err := config.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// Japanese: the collection takes MS UI Gothic's file, first in Wine's list.
	if d, _, _ := want(load("ja_JP")); d.fonts["msgothic.ttc"] != otc || len(d.fonts) != 1 {
		t.Errorf("ja_JP: fonts %v", d.fonts)
	}
	// A simsun.ttc already in the prefix, not cellar's, is left alone.
	d, _, _ := wantIn(load("zh_CN"), func(f string) bool { return f == "simsun.ttc" }, false)
	if d.fonts["NotoSansCJK-Regular.ttc"] != otc || d.fonts["simsun.ttc"] != "" {
		t.Errorf("occupied: fonts %v", d.fonts)
	}
	// The real SimSun in the library: it goes in, the collection keeps its name.
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "simsun.ttc"), fontstest.Collection([]string{"SimSun", "宋体"}, []string{"NSimSun"}), 0o644)
	d, _, _ = wantIn(load("zh_CN"), nil, true)
	if d.fonts["NotoSansCJK-Regular.ttc"] != otc || d.fonts["simsun.ttc"] != filepath.Join(lib, "simsun.ttc") {
		t.Errorf("real SimSun: fonts %v", d.fonts)
	}
	if !strings.HasPrefix(string(d.reg[normKey(linkK)]["Segoe UI"]), `multi_sz:["NotoSansCJK-Regular.ttc,Noto Sans CJK SC"`) {
		t.Errorf("SystemLink %v", d.reg[normKey(linkK)])
	}
}

func TestWineDefaultsBack(t *testing.T) {
	// An older cellar put the chain on Microsoft Sans Serif: no longer
	// wanted, Wine's own list goes back rather than nothing; once, as it is
	// not recorded.
	pfx := t.TempDir()
	os.WriteFile(filepath.Join(pfx, "system.reg"), nil, 0o644)
	old := `multi_sz:["NotoSansCJK-Regular.ttc,Noto Sans CJK SC"]`
	pl := &Plan{p: &store.Prefix{Pfx: pfx}, c: loadSets(t, `"cjk"`),
		st:   &store.State{Registry: map[string]map[string]string{linkKey: {config.LinkFont: old, "Segoe UI": old}}},
		want: &desired{reg: map[string]map[string]value{}, fonts: map[string]string{}, drives: map[string]string{}}}
	pl.diff(false)
	if v := pl.sets[linkKey][config.LinkFont]; !strings.HasPrefix(string(v), `multi_sz:["SIMSUN.TTC,SimSun","MINGLIU.TTC,PMingLiu"`) {
		t.Errorf("sets %v", pl.sets)
	}
	if _, ok := pl.dels[linkKey]["Segoe UI"]; !ok || len(pl.dels[linkKey]) != 1 {
		t.Errorf("dels %v", pl.dels)
	}
}

func TestLinkDrift(t *testing.T) {
	pfx := t.TempDir()
	os.WriteFile(filepath.Join(pfx, "system.reg"), []byte(`WINE REGISTRY Version 2

[Software\\Microsoft\\Windows NT\\CurrentVersion\\FontLink\\SystemLink] 1791844608
#time=1dd5a9a2b0c88ee
"Liberation Sans"=str(7):"NotoSansCJK-Regular.ttc,Noto Sans CJK SC\0NotoSansThai-Regular.ttf\0"
"Liberation Serif"=str(7):"NotoSansThai-Regular.ttf\0"
"Tahoma"=str(7):"SIMSUN.TTC,SimSun\0MSGOTHIC.TTC,MS UI Gothic\0"

[Software\\Other] 1791844608
"Segoe UI"=str(7):"NotoSansThai-Regular.ttf\0"
`), 0o644)
	applied := map[string]string{
		"Liberation Sans":  `multi_sz:["NotoSansCJK-Regular.ttc,Noto Sans CJK SC","NotoSansThai-Regular.ttf"]`,
		"Liberation Serif": `multi_sz:["NotoSansLao-Regular.ttf"]`,  // changed behind cellar's back
		"Segoe UI":         `multi_sz:["NotoSansThai-Regular.ttf"]`, // gone from the key
		"Tahoma":           `multi_sz:["NotoSansLao-Regular.ttf"]`,  // Wine's: it puts its own back
	}
	if d := linkDrift(pfx, applied); d["Liberation Sans"] || !d["Liberation Serif"] || !d["Segoe UI"] || d["Tahoma"] {
		t.Errorf("drift %v", d)
	}
}

func TestCoreFromLibrary(t *testing.T) {
	// English from the library: Liberation is linked.
	h := home(t, "library-only", "liberation")
	fakeFcList(t, nil)
	os.MkdirAll(filepath.Join(h, "fonts"), 0o755)
	for _, f := range config.PackFaces("liberation") {
		os.WriteFile(filepath.Join(h, "fonts", f.File), []byte("ttf"), 0o644)
	}
	d, warns, _ := want(loadSets(t, `"core"`))
	if d.reg[normKey(substK)]["Arial"] != "sz:Liberation Sans" || d.fonts["LiberationMono-Regular.ttf"] == "" || len(warns) != 0 {
		t.Errorf("subst %v fonts %v warns %v", d.reg[normKey(substK)], d.fonts, warns)
	}
}

func TestDrifted(t *testing.T) {
	dir := t.TempDir()
	p := &store.Prefix{Pfx: filepath.Join(dir, "pfx")}
	fonts := filepath.Join(p.Pfx, "drive_c", "windows", "Fonts")
	os.MkdirAll(fonts, 0o755)
	os.WriteFile(filepath.Join(fonts, "a.ttf"), nil, 0o644)
	os.WriteFile(filepath.Join(p.Pfx, "system.reg"), []byte("[Software\\\\Microsoft\\\\Windows NT\\\\CurrentVersion\\\\FontLink\\\\SystemLink] 1\n"+
		`"Segoe UI"=str(7):"a.ttf,A\0"`+"\n"), 0o644)
	st := &store.State{
		Registry: map[string]map[string]string{linkKey: {"Segoe UI": `multi_sz:["a.ttf,A"]`}},
		Fonts:    map[string]string{"a.ttf": "/src/a.ttf"},
	}
	if Drifted(p, &config.Config{}, st) {
		t.Error("in step, reported drifted")
	}
	st.Registry[linkKey]["Segoe UI"] = `multi_sz:["b.ttf,B"]`
	if !Drifted(p, &config.Config{}, st) {
		t.Error("links changed behind cellar's back: not drifted")
	}
	st.Registry[linkKey]["Segoe UI"] = `multi_sz:["a.ttf,A"]`
	st.Fonts["gone.ttf"] = "/src/gone.ttf"
	if !Drifted(p, &config.Config{}, st) {
		t.Error("font gone: not drifted")
	}
}

func TestExtraFontsWin(t *testing.T) {
	// A real Microsoft YaHei in the library goes into a prefix that asks for
	// it and is no longer substituted; SimSun, not here, still is.
	h := home(t, "")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc})
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "msyh.ttc"), fontstest.Collection(
		[]string{"Microsoft YaHei", "微软雅黑"}, []string{"Microsoft YaHei UI"}), 0o644)
	os.WriteFile(filepath.Join(lib, "mine.ttf"), fontstest.Font("Mine"), 0o644)
	// Not asked for: Noto stands in. Any other font is never taken.
	d, _, err := want(loadSets(t, `"cjk"`))
	if err != nil {
		t.Fatal(err)
	}
	if d.fonts["msyh.ttc"] != "" || d.fonts["mine.ttf"] != "" || d.reg[normKey(substK)]["Microsoft YaHei"] != "sz:Noto Sans CJK SC" {
		t.Errorf("not asked: fonts %v subst %v", d.fonts, d.reg[normKey(substK)])
	}
	c := loadSets(t, `"cjk"`)
	on, off := true, false
	c.Fonts.Windows = &on
	d, _, err = want(c)
	if err != nil {
		t.Fatal(err)
	}
	sub := d.reg[normKey(substK)]
	if d.fonts["msyh.ttc"] == "" || d.fonts["mine.ttf"] != "" || sub["Microsoft YaHei"] != "" || sub["Microsoft YaHei UI"] != "" || sub["微软雅黑"] != "" ||
		sub["SimSun"] != "sz:Noto Sans CJK SC" {
		t.Errorf("fonts %v subst %v", d.fonts, sub)
	}
	// It is part of cjk: without that set, asking changes nothing.
	for _, sets := range []string{``, `"core"`, `"scripts"`} {
		c := loadSets(t, sets)
		c.Fonts.Windows = &on
		if d, _, _ := want(c); d.fonts["msyh.ttc"] != "" {
			t.Errorf("sets %q: fonts %v", sets, d.fonts)
		}
	}
	// A prefix an earlier cellar put it in keeps it until told otherwise;
	// one with Noto under that file name does not count.
	p, got := &store.Prefix{}, &store.State{Fonts: map[string]string{"msyh.ttc": filepath.Join(lib, "msyh.ttc")}}
	c.Fonts.Windows = nil
	if !UsesWindowsFonts(p, c, got) || UsesWindowsFonts(p, c, &store.State{Fonts: map[string]string{"msyh.ttc": otc}}) ||
		UsesWindowsFonts(p, c, &store.State{}) || !UsesWindowsFonts(&store.Prefix{Packaged: true}, c, &store.State{}) {
		t.Error("not chosen: wrong prefixes use the Windows fonts")
	}
	c.Fonts.Windows = &off
	if UsesWindowsFonts(p, c, got) {
		t.Error("turned off, still used")
	}
}

// The substitutes' bold and italics come along, whatever the font source;
// other weights and other families do not.
func TestSubstituteStyles(t *testing.T) {
	home(t, "")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "fc-list"), []byte("#!/bin/sh\nprintf '%s\\t%s\\t%s\\n' "+
		"'Noto Sans CJK SC' Regular "+otc+" 'Noto Sans CJK SC' Bold /f/NotoSansCJK-Bold.ttc "+
		"'Noto Sans CJK SC,Noto Sans CJK SC Medium' Medium,Regular /f/NotoSansCJK-Medium.ttc "+
		"'Liberation Sans' Regular /f/LiberationSans-Regular.ttf 'Liberation Sans' 'Bold Italic' /f/LiberationSans-BoldItalic.ttf "+
		"'DejaVu Sans' Bold /f/DejaVuSans-Bold.ttf\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	fonts.Rescan()
	d, _, err := want(loadSets(t, `"core", "cjk"`))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.fonts) != 4 || d.fonts["NotoSansCJK-Bold.ttc"] != "/f/NotoSansCJK-Bold.ttc" || d.fonts["LiberationSans-BoldItalic.ttf"] == "" {
		t.Errorf("fonts %v", d.fonts)
	}
}

// DirectWrite (WPF) reads Wine's replacements, not the substitutes: they
// say the same, and step aside for the real fonts the same way.
func TestReplacementsFollowSubstitutes(t *testing.T) {
	h := home(t, "")
	fakeFcList(t, map[string]string{"Noto Sans CJK SC": otc, "Liberation Sans": "/f/LiberationSans-Regular.ttf"})
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "msyh.ttc"), fontstest.Collection(
		[]string{"Microsoft YaHei", "微软雅黑"}, []string{"Microsoft YaHei UI"}), 0o644)
	c := loadSets(t, `"core", "cjk"`)
	repl := func() map[string]value {
		t.Helper()
		d, _, err := want(c)
		if err != nil {
			t.Fatal(err)
		}
		return d.reg[normKey(replK)]
	}
	r := repl()
	for n, fam := range map[string]string{"Microsoft YaHei": "Noto Sans CJK SC", "微软雅黑": "Noto Sans CJK SC",
		"SimSun": "Noto Sans CJK SC", "宋体": "Noto Sans CJK SC", "Arial": "Liberation Sans"} {
		if r[n] != value("sz:"+fam) {
			t.Errorf("%s: %q", n, r[n])
		}
	}
	// The real YaHei asked for: only SimSun, not in the library, is replaced.
	on := true
	c.Fonts.Windows = &on
	r = repl()
	if r["Microsoft YaHei"] != "" || r["Microsoft YaHei UI"] != "" || r["微软雅黑"] != "" || r["SimSun"] != "sz:Noto Sans CJK SC" {
		t.Errorf("with YaHei: %v", r)
	}
	// cellar.toml's own replacement wins, in any case; a charset pair is GDI's alone.
	c.Registry[`HKCU\Software\Wine\Fonts\Replacements`] = map[string]any{"simsun": "Mine"}
	c.Registry[`HKLM\Software\Microsoft\Windows NT\CurrentVersion\FontSubstitutes`]["Foo,134"] = "Bar,134"
	r = repl()
	if r["simsun"] != "sz:Mine" || r["SimSun"] != "" || r["Foo,134"] != "" {
		t.Errorf("own: %v", r)
	}
}

func TestMicrosoftCore(t *testing.T) {
	h := home(t, "", "microsoft")
	fakeFcList(t, map[string]string{"Liberation Sans": "/f/LiberationSans-Regular.ttf"})
	// Not downloaded yet: Liberation, though here, does not stand in; a
	// warning says what to get.
	d, warns, _ := want(loadSets(t, `"core"`))
	if len(d.reg[normKey(substK)]) != 0 || len(d.fonts) != 0 || len(warns) != 1 || !strings.Contains(warns[0], "cellar fonts get mscore") {
		t.Errorf("subst %v fonts %v warns %v", d.reg[normKey(substK)], d.fonts, warns)
	}
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	for _, f := range []string{"arial.ttf", "arialbd.ttf", "times.ttf", "cour.ttf", "verdana.ttf"} {
		os.WriteFile(filepath.Join(lib, f), []byte("ttf"), 0o644)
	}
	// Downloaded: Arial is Arial (no substitute), and the styles and the
	// other families come along.
	d, warns, _ = want(loadSets(t, `"core"`))
	if len(d.reg[normKey(substK)]) != 0 || len(warns) != 0 {
		t.Errorf("subst %v warns %v", d.reg[normKey(substK)], warns)
	}
	for _, f := range []string{"arial.ttf", "arialbd.ttf", "times.ttf", "cour.ttf", "verdana.ttf"} {
		if d.fonts[f] == "" {
			t.Errorf("%s not linked: %v", f, d.fonts)
		}
	}
	if d.fonts["LiberationSans-Regular.ttf"] != "" {
		t.Errorf("Liberation still linked: %v", d.fonts)
	}
}

func TestPrefixCoreChoice(t *testing.T) {
	// cellar's settings say Liberation (the default); a prefix choosing
	// Microsoft's gets those, and one saying nothing follows the settings.
	h := home(t, "")
	fakeFcList(t, map[string]string{"Liberation Sans": "/f/LiberationSans-Regular.ttf"})
	lib := filepath.Join(h, "fonts")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "arial.ttf"), []byte("ttf"), 0o644)
	load := func(core string) *config.Config {
		p := filepath.Join(t.TempDir(), "cellar.toml")
		body := "font_sets = [\"core\"]\n"
		if core != "" {
			body += "[fonts]\ncore = \"" + core + "\"\n"
		}
		os.WriteFile(p, []byte(body), 0o644)
		c, err := config.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	d, _, _ := want(load("microsoft"))
	if d.core != "mscore" || d.fonts["arial.ttf"] == "" || d.fonts["LiberationSans-Regular.ttf"] != "" || d.reg[normKey(substK)]["Arial"] != "" {
		t.Errorf("microsoft: core %q fonts %v subst %v", d.core, d.fonts, d.reg[normKey(substK)])
	}
	d, _, _ = want(load(""))
	if d.core != "liberation" || d.fonts["arial.ttf"] != "" || d.reg[normKey(substK)]["Arial"] != "sz:Liberation Sans" {
		t.Errorf("following: core %q fonts %v subst %v", d.core, d.fonts, d.reg[normKey(substK)])
	}
	// The other way round: settings say Microsoft's, the prefix Liberation.
	os.WriteFile(filepath.Join(h, "settings.toml"), []byte("[fonts]\ncore = \"microsoft\"\n"), 0o644)
	d, _, _ = want(load("liberation"))
	if d.core != "liberation" || d.fonts["arial.ttf"] != "" || d.reg[normKey(substK)]["Arial"] != "sz:Liberation Sans" {
		t.Errorf("liberation: core %q fonts %v subst %v", d.core, d.fonts, d.reg[normKey(substK)])
	}
	if _, err := config.Load(func() string {
		p := filepath.Join(t.TempDir(), "cellar.toml")
		os.WriteFile(p, []byte("[fonts]\ncore = \"comic\"\n"), 0o644)
		return p
	}()); err == nil {
		t.Error("fonts.core = comic accepted")
	}
}

func TestDriftedCoreSwitch(t *testing.T) {
	// Applied with Liberation while following cellar's settings, which now
	// say Microsoft's: drifted. A prefix choosing for itself is not.
	home(t, "", "microsoft")
	p := &store.Prefix{Pfx: filepath.Join(t.TempDir(), "pfx")}
	st := &store.State{CorePack: "liberation"}
	if !Drifted(p, &config.Config{}, st) {
		t.Error("settings switched: not drifted")
	}
	if Drifted(p, &config.Config{Fonts: config.Fonts{Core: "liberation"}}, st) {
		t.Error("own choice: drifted")
	}
	if Drifted(p, &config.Config{}, &store.State{}) {
		t.Error("no core set: drifted")
	}
}
