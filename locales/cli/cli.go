// Package cli is the wording of what cellar shows outside the GUI: the
// window that sets up a packaged app on its first run, and the notices a
// packaged app gives when Wine is missing or Cellar is busy with it.
//
// The source strings are English, in the Go code: T("…"). Every other
// language is one file here, <code>.json, a flat object
// { "English": "translation", … }; adding a language is adding that file
// (see TRANSLATING.md). Entries a file leaves out stay English.
//
// The language follows the environment (locales.EnvCandidates: CELLAR_LANG,
// LANGUAGE, LC_ALL, LC_MESSAGES, LANG), matched like the GUI's: exactly,
// then by language, else English. It does not follow the GUI's own
// language setting: these windows are for whoever runs the app, who may
// never have opened Cellar.
package cli

import (
	"embed"
	"encoding/json"
	"io/fs"
	"sort"
	"strings"
	"sync"

	"github.com/jing2uo/cellar/locales"
)

//go:embed *.json
var embedded embed.FS

// Files holds the translation files. Tests may replace it.
var Files fs.FS = embedded

// Codes lists the languages: "en" (the source, no file) and each file's
// code, sorted.
func Codes() []string {
	out := []string{locales.Source}
	des, _ := fs.ReadDir(Files, ".")
	for _, de := range des {
		if code, ok := strings.CutSuffix(de.Name(), ".json"); ok && !de.IsDir() && code != "" && code != locales.Source {
			out = append(out, code)
		}
	}
	sort.Strings(out[1:])
	return out
}

// Table reads one language's file; en, or a code with no file, has none.
func Table(code string) (map[string]string, error) {
	data, err := fs.ReadFile(Files, code+".json")
	if err != nil {
		return nil, err
	}
	var t map[string]string
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, err
	}
	return t, nil
}

var (
	langOnce sync.Once
	lang     string
	tables   sync.Map // code → map[string]string (nil when none)
)

// Lang is the language the environment asks for, among Codes.
func Lang() string {
	langOnce.Do(func() {
		lang = locales.MatchAny(locales.EnvCandidates(), Codes())
		if lang == "" {
			lang = locales.Source
		}
	})
	return lang
}

// T is key in the environment's language, its {0}, {1}… filled from args.
func T(key string, args ...any) string { return Text(Lang(), key, args...) }

// Text is key in language code, its {0}, {1}… filled from args.
func Text(code, key string, args ...any) string {
	out := key
	if code != locales.Source {
		t, ok := tables.Load(code)
		if !ok {
			m, _ := Table(code)
			t, _ = tables.LoadOrStore(code, m)
		}
		if s, ok := t.(map[string]string)[key]; ok && s != "" {
			out = s
		}
	}
	return locales.Fill(out, args...)
}
