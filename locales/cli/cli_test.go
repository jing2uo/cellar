package cli_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/locales/cli"
)

const importPath = "github.com/jing2uo/cellar/locales/cli"

// passedByName are source strings handed to Text as a constant, not a
// literal, so the scan below does not see them.
var passedByName = []string{reconcile.ReasonDepsFailed}

// sources scans the module's Go files for the English source strings: the
// literal key of cli.T(key, …), cli.Text(lang, key, …), and of a local
// T(key, …) in a file that imports this package.
func sources(t *testing.T) map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..")
	keys := map[string]bool{}
	for _, k := range passedByName {
		keys[k] = true
	}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (strings.HasPrefix(n, ".") || n == "dist" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name := ""
		for _, im := range f.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); p == importPath {
				name = "cli"
				if im.Name != nil {
					name = im.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			arg := -1
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				if x, ok := fn.X.(*ast.Ident); ok && x.Name == name {
					switch fn.Sel.Name {
					case "T":
						arg = 0
					case "Text":
						arg = 1
					}
				}
			case *ast.Ident:
				if fn.Name == "T" {
					arg = 0
				}
			}
			if arg < 0 || arg >= len(call.Args) {
				return true
			}
			if lit, ok := call.Args[arg].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Errorf("%s: %v", fset.Position(lit.Pos()), err)
				}
				keys[s] = true
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) <= len(passedByName) {
		t.Fatal("found no source strings")
	}
	return keys
}

var placeholder = regexp.MustCompile(`\{\d+\}`)

func holders(s string) []string {
	h := placeholder.FindAllString(s, -1)
	slices.Sort(h)
	return slices.Compact(h)
}

// TestCLIStrings checks every translation file: no key that is not a
// source string, the same placeholders as the key, no empty value; zh is
// complete.
func TestCLIStrings(t *testing.T) {
	src := sources(t)
	codes := cli.Codes()
	if codes[0] != "en" || !slices.Contains(codes, "zh") {
		t.Fatalf("codes %v", codes)
	}
	for _, code := range codes[1:] {
		table, err := cli.Table(code)
		if err != nil {
			t.Errorf("%s.json: %v", code, err)
			continue
		}
		for k, v := range table {
			if !src[k] {
				t.Errorf("%s.json: %q is not a source string", code, k)
			}
			if v == "" {
				t.Errorf("%s.json: %q is empty", code, k)
			}
			if !slices.Equal(holders(k), holders(v)) {
				t.Errorf("%s.json: %q has placeholders %v, its key %v", code, v, holders(v), holders(k))
			}
		}
		missing := 0
		for k := range src {
			if _, ok := table[k]; !ok {
				missing++
				if code == "zh" {
					t.Errorf("zh.json: no entry for %q", k)
				} else if testing.Verbose() {
					t.Logf("%s.json: no entry for %q", code, k)
				}
			}
		}
		t.Logf("%s: %d/%d", code, len(src)-missing, len(src))
	}
}

func TestText(t *testing.T) {
	if got := cli.Text("zh", "Preparing {0}", "记事本"); got != "正在准备 记事本" {
		t.Errorf("zh: %q", got)
	}
	if got := cli.Text("en", "Preparing {0}", "Notepad++"); got != "Preparing Notepad++" {
		t.Errorf("en: %q", got)
	}
	if got := cli.Text("zh", "not translated {1}", "a"); got != "not translated {1}" {
		t.Errorf("fallback: %q", got)
	}
	if got := cli.Text("xx", "Cancel"); got != "Cancel" {
		t.Errorf("no file: %q", got)
	}
}

// A language is a file: adding one needs nothing else.
func TestNewLanguageIsAFile(t *testing.T) {
	old := cli.Files
	t.Cleanup(func() { cli.Files = old })
	data, err := os.ReadFile("zh.json")
	if err != nil {
		t.Fatal(err)
	}
	cli.Files = fstest.MapFS{
		"zh.json":    {Data: data},
		"pt-BR.json": {Data: []byte(`{"Cancel": "Cancelar"}`)},
	}
	if got := cli.Codes(); !slices.Equal(got, []string{"en", "pt-BR", "zh"}) {
		t.Errorf("codes %v", got)
	}
	if got := cli.Text("pt-BR", "Cancel"); got != "Cancelar" {
		t.Errorf("pt-BR: %q", got)
	}
}
