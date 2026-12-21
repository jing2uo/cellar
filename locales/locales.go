// Package locales is the GUI's translations: one <code>.js file per UI
// language (see TRANSLATING.md). The list of supported languages is
// defined here and nowhere else: en (the source language, no file) plus
// every *.js file in this directory. Adding a language is adding that
// file: Go and the page pick it up by its name.
package locales

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Source is the language the GUI is written in: t("…") and tr("…") keys
// are English and no file is needed for it.
const Source = "en"

// SourceName is the source language's own name (for the settings list).
const SourceName = "English"

//go:embed *.js
var embedded embed.FS

// Files holds the locale files. Tests may replace it (an fstest.MapFS) to
// try an extra language without adding a real translation.
var Files fs.FS = embedded

// Lang is one language the settings offer: its code (the file name) and
// its own name (meta.name).
type Lang struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

var metaName = regexp.MustCompile(`(?s)export\s+const\s+meta\s*=\s*\{.*?\bname"?\s*:\s*"((?:[^"\\]|\\.)*)"`)

// MetaName reads the meta.name of one locale file.
func MetaName(fsys fs.FS, code string) (string, error) {
	data, err := fs.ReadFile(fsys, code+".js")
	if err != nil {
		return "", err
	}
	m := metaName.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("%s.js: no meta.name", code)
	}
	name, err := strconv.Unquote(`"` + string(m[1]) + `"`)
	if err != nil {
		return "", fmt.Errorf("%s.js: meta.name: %w", code, err)
	}
	if name == "" {
		return "", fmt.Errorf("%s.js: empty meta.name", code)
	}
	return name, nil
}

// files returns the sorted codes of the locale files in fsys.
func files(fsys fs.FS) []string {
	des, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range des {
		name := de.Name()
		code, ok := strings.CutSuffix(name, ".js")
		if !ok || de.IsDir() || code == "" || code == Source {
			continue
		}
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// Codes lists the UI language codes: "en" first, then each locale file,
// sorted.
func Codes() []string { return append([]string{Source}, files(Files)...) }

// List returns en with its own name, then every locale file with its
// meta.name (the settings page's language list).
func List() []Lang {
	out := []Lang{{Code: Source, Name: SourceName}}
	for _, code := range files(Files) {
		name, err := MetaName(Files, code)
		if err != nil {
			name = code
		}
		out = append(out, Lang{Code: code, Name: name})
	}
	return out
}

// entryLine is one line of a locale's default-exported table: a
// double-quoted, JSON-style key and value, one entry per line (the format
// TRANSLATING.md asks for; Lookup reads files this way).
var entryLine = regexp.MustCompile(`^\s*"((?:[^"\\]|\\.)*)"\s*:\s*"((?:[^"\\]|\\.)*)"\s*,?\s*$`)

// parseTable reads the entries of one locale file's default-exported
// table. The meta line, blank lines and whole-line comments are skipped;
// every other entry line must be one "key": "value" pair.
func parseTable(src string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "*") {
			continue
		}
		m := entryLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		k, err := strconv.Unquote(`"` + m[1] + `"`)
		if err != nil {
			continue
		}
		v, err := strconv.Unquote(`"` + m[2] + `"`)
		if err != nil {
			continue
		}
		out[k] = v
	}
	return out
}

var (
	cacheMu sync.Mutex
	cache   = map[string]map[string]string{}
)

// Lookup returns the translation of key in one locale file, read from its
// default-exported table (the Go side's tr uses it; "en" is the source
// language and has no file). A missing language or key is ("", false).
// Each file is parsed once and kept by its code.
func Lookup(code, key string) (string, bool) {
	if code == "" || code == Source {
		return "", false
	}
	cacheMu.Lock()
	m, ok := cache[code]
	if !ok {
		if data, err := fs.ReadFile(Files, code+".js"); err == nil {
			m = parseTable(string(data))
		}
		cache[code] = m
	}
	cacheMu.Unlock()
	if m == nil {
		return "", false
	}
	v, found := m[key]
	return v, found
}

// EnvCandidates lists the languages the environment asks for, in priority
// order: CELLAR_LANG, LANGUAGE (a colon-separated list, each entry), then
// LC_ALL, LC_MESSAGES and LANG. Empty values, C and POSIX are skipped. As
// gettext does, LANGUAGE counts only when the first non-empty of
// LC_ALL/LC_MESSAGES/LANG is neither C nor POSIX.
func EnvCandidates() []string { return envCandidates(os.Getenv) }

func envCandidates(getenv func(string) string) []string {
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || v == "C" || v == "POSIX" {
			return
		}
		out = append(out, v)
	}
	add(getenv("CELLAR_LANG"))
	first := ""
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(k); v != "" {
			first = v
			break
		}
	}
	if first != "" && first != "C" && first != "POSIX" {
		for _, v := range strings.Split(getenv("LANGUAGE"), ":") {
			add(v)
		}
	}
	add(getenv("LC_ALL"))
	add(getenv("LC_MESSAGES"))
	add(getenv("LANG"))
	return out
}

// Normalize turns a locale name into a language tag: "pt_BR.UTF-8" →
// "pt-BR", "zh_Hans" → "zh-Hans", "C" → "c" (no match anywhere).
func Normalize(locale string) string {
	if i := strings.IndexAny(locale, ".@"); i >= 0 {
		locale = locale[:i]
	}
	locale = strings.ReplaceAll(locale, "_", "-")
	if locale == "" {
		return ""
	}
	parts := strings.Split(locale, "-")
	parts[0] = strings.ToLower(parts[0])
	for i := 1; i < len(parts); i++ {
		switch len(parts[i]) {
		case 2, 3:
			parts[i] = strings.ToUpper(parts[i])
		case 4:
			parts[i] = strings.ToUpper(parts[i][:1]) + strings.ToLower(parts[i][1:])
		default:
			parts[i] = strings.ToLower(parts[i])
		}
	}
	return strings.Join(parts, "-")
}

func langPart(tag string) string {
	if i := strings.IndexByte(tag, '-'); i >= 0 {
		return tag[:i]
	}
	return tag
}

// Match returns the code among codes that a locale name asks for: an
// exact match first ("pt-BR"), then one by language part ("pt" for
// "pt_PT" when only pt-BR or pt is supported). "" when none.
func Match(locale string, codes []string) string {
	n := Normalize(locale)
	if n == "" {
		return ""
	}
	for _, c := range codes {
		if Normalize(c) == n {
			return c
		}
	}
	lang := langPart(n)
	for _, c := range codes {
		if langPart(Normalize(c)) == lang {
			return c
		}
	}
	return ""
}

// MatchAny returns the code of the first candidate in priority order that
// matches, "" when none does.
func MatchAny(candidates []string, codes []string) string {
	for _, cand := range candidates {
		if c := Match(cand, codes); c != "" {
			return c
		}
	}
	return ""
}

var placeholder = regexp.MustCompile(`\{(\d+)\}`)

// Fill puts args into the {0}, {1}… of s; a placeholder with no argument
// stays as it is.
func Fill(s string, args ...any) string {
	if len(args) == 0 {
		return s
	}
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		i, _ := strconv.Atoi(m[1 : len(m)-1])
		if i < len(args) {
			return fmt.Sprint(args[i])
		}
		return m
	})
}
