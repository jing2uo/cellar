package locales_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/locales"
)

var (
	han = regexp.MustCompile(`\p{Han}`)
	ph  = regexp.MustCompile(`\{\d+\}`)
)

// localeCodes lists the translation files on disk (locales/*.js).
func localeCodes(t *testing.T) []string {
	t.Helper()
	des, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".js") {
			continue
		}
		out = append(out, strings.TrimSuffix(de.Name(), ".js"))
	}
	sort.Strings(out)
	if len(out) == 0 {
		t.Fatal("no locales/*.js")
	}
	return out
}

var entryLine = regexp.MustCompile(`^\s*"((?:[^"\\]|\\.)*)"\s*:\s*"((?:[^"\\]|\\.)*)"\s*,?\s*$`)

// localeTable reads one locale file's default-exported table, checking the
// format TRANSLATING.md asks for: one "key": "value" entry per line.
func localeTable(t *testing.T, code string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(code + ".js")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	inTable, sawTable := false, false
	for i, line := range strings.Split(string(data), "\n") {
		tr := strings.TrimSpace(line)
		switch {
		case tr == "", strings.HasPrefix(tr, "//"), strings.HasPrefix(tr, "/*"),
			strings.HasPrefix(tr, "*"), strings.HasPrefix(tr, "*/"):
			continue
		case strings.HasPrefix(tr, "export const meta"):
			continue
		case strings.HasPrefix(tr, "const ") && strings.HasSuffix(tr, "= {"):
			inTable, sawTable = true, true
			continue
		case tr == "};" || tr == "}":
			inTable = false
			continue
		case strings.HasPrefix(tr, "export default"):
			continue
		}
		m := entryLine.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("%s.js:%d: not a one-line JSON-style \"key\": \"value\" entry: %s", code, i+1, tr)
			continue
		}
		if !inTable {
			t.Errorf("%s.js:%d: entry outside the default table: %s", code, i+1, tr)
		}
		k, err := strconv.Unquote(`"` + m[1] + `"`)
		if err != nil {
			t.Errorf("%s.js:%d: key: %v", code, i+1, err)
			continue
		}
		v, err := strconv.Unquote(`"` + m[2] + `"`)
		if err != nil {
			t.Errorf("%s.js:%d: value of %q: %v", code, i+1, k, err)
			continue
		}
		if _, dup := out[k]; dup {
			t.Errorf("%s.js:%d: repeated key %q", code, i+1, k)
		}
		out[k] = v
	}
	if !sawTable {
		t.Errorf("%s.js: no default-exported table", code)
	}
	return out
}

// pageTexts returns the first argument of every t("…") literal in the
// page.
func pageTexts(t *testing.T) []string {
	t.Helper()
	path := filepath.Join("..", "internal", "gui", "assets", "index.html")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	for n, line := range strings.Split(src, "\n") {
		if han.MatchString(line) {
			t.Errorf("index.html:%d has Chinese in the English source: %s", n+1, strings.TrimSpace(line))
		}
	}
	re := regexp.MustCompile(`\bt\(\s*"((?:[^"\\\n]|\\.)*)"`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		v, err := strconv.Unquote(`"` + m[1] + `"`)
		if err != nil {
			t.Errorf("index.html: t(%s): %v", m[1], err)
			continue
		}
		out = append(out, v)
	}
	return out
}

// goTexts returns the English key of every tr("…", …) call in
// internal/gui: the texts the Go side translates with locales.Lookup.
func goTexts(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join("..", "internal", "gui")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []string
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "tr" {
				return true
			}
			if len(call.Args) == 0 {
				t.Errorf("%s: tr() with no key", fset.Position(call.Pos()))
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Errorf("%s: tr() key is not a string literal", fset.Position(call.Pos()))
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Errorf("%s: tr(%s): %v", fset.Position(lit.Pos()), lit.Value, err)
				return true
			}
			out = append(out, v)
			return true
		})
	}
	return out
}

// backendTexts are the English texts the Go backend hands to the page for
// t(): the tweaks, the font sets and packs, the Windows font names, and
// runner's common dependency notes and source notes.
func backendTexts() []string {
	var out []string
	for _, tw := range config.Tweaks {
		out = append(out, tw.Name, tw.Note)
		for _, c := range tw.Choices {
			out = append(out, c.Name)
		}
	}
	for _, f := range config.FontSets {
		out = append(out, f.Name, f.Note)
	}
	for _, p := range config.Packs {
		out = append(out, p.Name, p.Note)
	}
	out = append(out, runner.UITexts()...)
	out = append(out, fonts.UITexts()...)
	return out
}

// requiredTexts is every English source string: the page's t("…")
// literals, the Go side's tr("…") literals and the backend's own texts.
func requiredTexts(t *testing.T) []string {
	t.Helper()
	set := map[string]bool{}
	for _, s := range pageTexts(t) {
		set[s] = true
	}
	for _, s := range goTexts(t) {
		set[s] = true
	}
	for _, s := range backendTexts() {
		if s != "" {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	if len(out) < 200 {
		t.Fatalf("only %d source texts; the test is not looking at the page or Go files", len(out))
	}
	return out
}

func placeholderKey(s string) string {
	found := ph.FindAllString(s, -1)
	sort.Strings(found)
	return strings.Join(found, " ")
}

// TestI18n: every locales/<code>.js is a real translation file: its keys
// are English source strings (the page's t() literals, Go's tr()
// literals, the backend's texts), its placeholders match the key, every
// entry is what locales.Lookup parses, and it has a meta.name. zh.js must
// be complete; other languages may be partial (the page falls back to
// English and warns).
func TestI18n(t *testing.T) {
	req := requiredTexts(t)
	reqSet := map[string]bool{}
	for _, k := range req {
		reqSet[k] = true
		if han.MatchString(k) {
			t.Errorf("source text is not English: %q", k)
		}
	}
	for _, code := range localeCodes(t) {
		table := localeTable(t, code)
		if name, err := locales.MetaName(locales.Files, code); err != nil || strings.TrimSpace(name) == "" {
			t.Errorf("%s.js: meta.name: %v", code, err)
		}
		for k, v := range table {
			if !reqSet[k] {
				t.Errorf("%s.js: key %q is not an English source string", code, k)
			}
			if placeholderKey(k) != placeholderKey(v) {
				t.Errorf("%s.js: placeholders differ: %q %v → %q %v", code, k, ph.FindAllString(k, -1), v, ph.FindAllString(v, -1))
			}
			if got, ok := locales.Lookup(code, k); !ok || got != v {
				t.Errorf("%s.js: Lookup(%q, %q) = %q, %v; the file says %q", code, code, k, got, ok, v)
			}
		}
	}

	// Completeness is required for Chinese only.
	zh := localeTable(t, "zh")
	for _, k := range req {
		if _, ok := zh[k]; !ok {
			t.Errorf("no Chinese for %q", k)
		}
	}
}

// TestI18nCoverage prints, for each language, how much of the required
// texts it covers and what is missing: go test ./locales -run
// TestI18nCoverage -v (for translators). Only zh has to be complete.
func TestI18nCoverage(t *testing.T) {
	req := requiredTexts(t)
	for _, code := range localeCodes(t) {
		table := localeTable(t, code)
		var missing []string
		for _, k := range req {
			if _, ok := table[k]; !ok {
				missing = append(missing, k)
			}
		}
		pct := 100 * float64(len(req)-len(missing)) / float64(len(req))
		t.Logf("%s: %d/%d texts (%.1f%%)", code, len(req)-len(missing), len(req), pct)
		for _, k := range missing {
			t.Logf("  missing text: %q", k)
		}
		if code == "zh" && len(missing) > 0 {
			t.Errorf("zh.js is incomplete (%d texts missing)", len(missing))
		}
	}
}

// TestLocaleList: the languages on offer come from the files: en first,
// then every locale file by its code, each named by its meta.name.
func TestLocaleList(t *testing.T) {
	codes := localeCodes(t)
	all := locales.Codes()
	want := append([]string{locales.Source}, codes...)
	if !reflect.DeepEqual(all, want) {
		t.Errorf("Codes() = %v, want %v", all, want)
	}
	list := locales.List()
	if len(list) != len(want) || list[0].Code != locales.Source || list[0].Name != locales.SourceName {
		t.Fatalf("List() = %v", list)
	}
	for i, code := range codes {
		name, err := locales.MetaName(locales.Files, code)
		if err != nil {
			t.Errorf("%s.js: %v", code, err)
			continue
		}
		if list[i+1].Code != code || list[i+1].Name != name {
			t.Errorf("List()[%d] = %v, want {%s %s}", i+1, list[i+1], code, name)
		}
		if _, err := fs.ReadFile(locales.Files, code+".js"); err != nil {
			t.Errorf("%s.js is not embedded: %v", code, err)
		}
	}
}

// TestMetaName: meta.name is required; a file without one or with an empty
// one is an error.
func TestMetaName(t *testing.T) {
	old := locales.Files
	defer func() { locales.Files = old }()
	locales.Files = fstest.MapFS{
		"ok.js":    &fstest.MapFile{Data: []byte("export const meta = { name: \"Português (Brasil)\" };\nexport default {};\n")},
		"none.js":  &fstest.MapFile{Data: []byte("export default {};\n")},
		"empty.js": &fstest.MapFile{Data: []byte("export const meta = { name: \"\" };\nexport default {};\n")},
	}
	if name, err := locales.MetaName(locales.Files, "ok"); err != nil || name != "Português (Brasil)" {
		t.Errorf("MetaName(ok) = %q, %v", name, err)
	}
	if _, err := locales.MetaName(locales.Files, "none"); err == nil {
		t.Error("MetaName(none): no error")
	}
	if _, err := locales.MetaName(locales.Files, "empty"); err == nil {
		t.Error("MetaName(empty): no error")
	}
	if _, err := locales.MetaName(locales.Files, "missing"); err == nil {
		t.Error("MetaName(missing): no error")
	}
}

// TestLookup: the Go side reads a locale file's default-exported table,
// one JSON-style entry per line, and keeps each file by its code.
func TestLookup(t *testing.T) {
	if v, ok := locales.Lookup("zh", "Settings"); !ok || v != "设置" {
		t.Errorf("Lookup(zh, Settings) = %q, %v", v, ok)
	}
	if _, ok := locales.Lookup("zh", "No such text"); ok {
		t.Error("Lookup found a missing key")
	}
	if _, ok := locales.Lookup("en", "Settings"); ok {
		t.Error("Lookup(en) has no file: want false")
	}
	if _, ok := locales.Lookup("", "Settings"); ok {
		t.Error("Lookup(\"\") = ok")
	}
	if _, ok := locales.Lookup("nope", "Settings"); ok {
		t.Error("Lookup(nope) = ok")
	}

	old := locales.Files
	defer func() { locales.Files = old }()
	const code = "zztest"
	locales.Files = fstest.MapFS{
		code + ".js": &fstest.MapFile{Data: []byte("export const meta = { name: \"Testish\" };\n\nconst t = {\n  \"A \\\"b\\\"\": \"c \\\\ d\",\n  \"Line\": \"L1\\nL2\",\n};\n\nexport default t;\n")},
	}
	if v, ok := locales.Lookup(code, `A "b"`); !ok || v != `c \ d` {
		t.Errorf("Lookup(%s, A \\\"b\\\") = %q, %v", code, v, ok)
	}
	if v, ok := locales.Lookup(code, "Line"); !ok || v != "L1\nL2" {
		t.Errorf("Lookup(%s, Line) = %q, %v", code, v, ok)
	}
	// Cached by code: replacing the file does not change what Lookup gives.
	locales.Files = fstest.MapFS{code + ".js": &fstest.MapFile{Data: []byte("const t = {\n  \"Line\": \"changed\",\n};\nexport default t;\n")}}
	if v, _ := locales.Lookup(code, "Line"); v != "L1\nL2" {
		t.Errorf("Lookup after replacing the file = %q; want the cached value", v)
	}
}

func TestEnvCandidates(t *testing.T) {
	clear := func(t *testing.T) {
		for _, k := range []string{"CELLAR_LANG", "LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"} {
			t.Setenv(k, "")
		}
	}
	cases := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"CELLAR_LANG first, then LANGUAGE, then LC_ALL, LC_MESSAGES, LANG",
			map[string]string{"CELLAR_LANG": "de", "LANGUAGE": "fr:es", "LC_ALL": "pt_BR.UTF-8", "LC_MESSAGES": "it_IT", "LANG": "ja_JP"},
			[]string{"de", "fr", "es", "pt_BR.UTF-8", "it_IT", "ja_JP"}},
		{"LANGUAGE is a colon list; empty entries are skipped",
			map[string]string{"LANGUAGE": ":fr::es:", "LANG": "ja_JP"},
			[]string{"fr", "es", "ja_JP"}},
		{"LANGUAGE applies when the first locale is not C/POSIX",
			map[string]string{"LANGUAGE": "fr:de", "LANG": "en_US.UTF-8"},
			[]string{"fr", "de", "en_US.UTF-8"}},
		{"LC_ALL=C disables LANGUAGE and is not a candidate",
			map[string]string{"LANGUAGE": "fr:de", "LC_ALL": "C", "LANG": "zh_CN.UTF-8"},
			[]string{"zh_CN.UTF-8"}},
		{"LC_ALL=POSIX disables LANGUAGE and is not a candidate",
			map[string]string{"LANGUAGE": "fr", "LC_ALL": "POSIX", "LANG": "zh_CN.UTF-8"},
			[]string{"zh_CN.UTF-8"}},
		{"LANG=C disables LANGUAGE and is not a candidate",
			map[string]string{"LANGUAGE": "fr", "LANG": "C"},
			[]string{}},
		{"no locale at all disables LANGUAGE",
			map[string]string{"LANGUAGE": "fr:de"},
			[]string{}},
		{"the first non-empty of LC_ALL/LC_MESSAGES/LANG decides for LANGUAGE",
			map[string]string{"LANGUAGE": "fr", "LC_MESSAGES": "C", "LANG": "zh_CN.UTF-8"},
			[]string{"zh_CN.UTF-8"}},
		{"empty LC_ALL falls through to LC_MESSAGES for the LANGUAGE check",
			map[string]string{"LANGUAGE": "fr", "LC_MESSAGES": "en_US.UTF-8", "LANG": "C"},
			[]string{"fr", "en_US.UTF-8"}},
		{"CELLAR_LANG=C or POSIX is skipped",
			map[string]string{"CELLAR_LANG": "POSIX", "LANG": "zh_CN.UTF-8"},
			[]string{"zh_CN.UTF-8"}},
		{"order follows LC_ALL, LC_MESSAGES, LANG",
			map[string]string{"LC_ALL": "pt_BR", "LC_MESSAGES": "it_IT", "LANG": "ja_JP"},
			[]string{"pt_BR", "it_IT", "ja_JP"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clear(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			got := locales.EnvCandidates()
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("EnvCandidates() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNormalizeAndMatch(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"pt_BR.UTF-8", "pt-BR"}, {"zh_Hans", "zh-Hans"}, {"zh_CN@euro", "zh-CN"},
		{"C", "c"}, {"", ""}, {"zh_TW.Big5", "zh-TW"}, {"de_DE", "de-DE"},
	} {
		if got := locales.Normalize(tc.in); got != tc.want {
			t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	codes := []string{"en", "zh", "pt-BR"}
	for _, tc := range []struct{ locale, want string }{
		{"zh_CN.UTF-8", "zh"}, {"zh", "zh"}, {"zh_TW", "zh"}, {"en_US.UTF-8", "en"},
		{"pt_BR.UTF-8", "pt-BR"}, {"pt_PT", "pt-BR"}, {"pt", "pt-BR"},
		{"de_DE", ""}, {"C", ""}, {"POSIX", ""}, {"", ""},
	} {
		if got := locales.Match(tc.locale, codes); got != tc.want {
			t.Errorf("Match(%q) = %q, want %q", tc.locale, got, tc.want)
		}
	}
	if got := locales.MatchAny([]string{"de_DE", "pt_BR", "zh_CN"}, []string{"en", "zh"}); got != "zh" {
		t.Errorf("MatchAny = %q, want zh", got)
	}
	if got := locales.MatchAny([]string{"de_DE", "fr"}, codes); got != "" {
		t.Errorf("MatchAny = %q, want \"\"", got)
	}
	if got := locales.MatchAny(nil, codes); got != "" {
		t.Errorf("MatchAny(nil) = %q, want \"\"", got)
	}
}
