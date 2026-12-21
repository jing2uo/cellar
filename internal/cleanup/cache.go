package cleanup

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// The winetricks cache keeps each download under a directory, mostly the
// verb's own (vcrun2022/vc_redist.x64.exe); files several verbs share go
// under one of them or a helper's (directx9/, win7sp1/). Which verbs a file
// serves is read from the winetricks script itself (wtIndex):
//
//   - a verb's metadata names its files (file1="vc_redist.x86.exe"),
//     shared ones by their path from the verb's directory
//     (file1="../win7sp1/windows6.1-KB976932-X64.exe");
//   - and the verbs that download it: w_download <url> (into the verb's
//     own directory), w_download_to <dir> <url>, also through a helper
//     (helper_win7sp1), under the name the call gives or the URL's;
//   - a file neither names (a download whose name is a variable) serves
//     the verbs that download into its directory;
//   - verbs call others (w_call), so a prefix asking for riched20 uses
//     msls31_nt4's download too.

// CacheEntry is one file of the winetricks cache.
type CacheEntry struct {
	Path  string `json:"path"` // under the cache, "/"-separated
	Bytes int64  `json:"bytes"`
	// Verbs are the winetricks verbs that install from the file, with
	// their titles; empty when winetricks does not tell.
	Verbs []Verb `json:"verbs"`
	// Prefixes are the prefixes asking for one of Verbs (cellar.toml's
	// dependencies, winetricks.log), directly or through a verb calling
	// it. Removing the file costs them nothing now: it is downloaded
	// again when one of them installs the verb anew.
	Prefixes []string `json:"prefixes"`
}

// Verb is a winetricks verb as its metadata names it.
type Verb struct {
	Name  string `json:"name"`
	Title string `json:"title,omitempty"`
}

// CacheEntries lists the files in the winetricks cache, the largest first.
func CacheEntries() []CacheEntry {
	root := WinetricksCache()
	if root == "" {
		return []CacheEntry{}
	}
	ix := loadIndex()
	uses := prefixVerbs(ix)
	out := []CacheEntry{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		e := CacheEntry{Path: rel, Verbs: []Verb{}, Prefixes: []string{}}
		if fi, err := d.Info(); err == nil {
			e.Bytes = fi.Size()
		}
		for _, v := range ix.owners(rel) {
			e.Verbs = append(e.Verbs, Verb{Name: v, Title: ix.titles[v]})
			for pfx, vs := range uses {
				if vs[v] && !slices.Contains(e.Prefixes, pfx) {
					e.Prefixes = append(e.Prefixes, pfx)
				}
			}
		}
		sort.Strings(e.Prefixes)
		out = append(out, e)
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}

// RemoveCacheEntry removes one file of the winetricks cache (a Path of
// CacheEntries), and its directory once that is empty.
func RemoveCacheEntry(rel string) error {
	root := WinetricksCache()
	clean := path.Clean(rel)
	if root == "" || rel == "" || path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.New("not a file of the cache: " + rel)
	}
	p := filepath.Join(root, filepath.FromSlash(clean))
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	for dir := filepath.Dir(p); dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil { // not empty
			break
		}
	}
	return nil
}

// prefixVerbs is, for each prefix, the verbs it uses: those it asks for
// (cellar.toml) or has installed (winetricks.log), and those they call.
func prefixVerbs(ix *wtIndex) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	names, _ := store.List()
	for _, n := range names {
		p, err := store.Open(n)
		if err != nil {
			continue
		}
		var verbs []string
		if c, err := p.Load(); err == nil {
			verbs = append(verbs, c.Dependencies...)
		}
		if b, err := os.ReadFile(filepath.Join(p.Pfx, "winetricks.log")); err == nil {
			verbs = append(verbs, strings.Fields(string(b))...)
		}
		out[n] = ix.closure(verbs)
	}
	return out
}

// wtIndex is what the winetricks script tells of its downloads.
type wtIndex struct {
	verbs  map[string]bool
	titles map[string]string
	files  map[string][]string // cache path -> verbs whose metadata names it or that download it
	dirs   map[string][]string // cache directory -> verbs downloading into it
	calls  map[string][]string // verb -> verbs it calls
}

// owners are the verbs that install from a cache file: those naming it in
// their metadata or downloading it, else those downloading into its
// directory, else the verb the directory is named after.
func (ix *wtIndex) owners(rel string) []string {
	if vs := ix.files[rel]; len(vs) > 0 {
		return vs
	}
	dir, _, _ := strings.Cut(rel, "/")
	if vs := ix.dirs[dir]; len(vs) > 0 {
		return vs
	}
	if ix.verbs[dir] {
		return []string{dir}
	}
	return nil
}

// closure is the verbs and all they call.
func (ix *wtIndex) closure(verbs []string) map[string]bool {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(v string) {
		if seen[v] {
			return
		}
		seen[v] = true
		for _, c := range ix.calls[v] {
			walk(c)
		}
	}
	for _, v := range verbs {
		walk(v)
	}
	return seen
}

var (
	reMeta   = regexp.MustCompile(`^w_metadata\s+([A-Za-z0-9_.+-]+)\s`)
	reFile   = regexp.MustCompile(`\bfile\d+="([^"$]+)"`)
	reTitle  = regexp.MustCompile(`\btitle="([^"]*)"`)
	reFunc   = regexp.MustCompile(`^(load|helper)_([A-Za-z0-9_.+-]+)\(\)`)
	reCall   = regexp.MustCompile(`\bw_call\s+"?([A-Za-z0-9_.+-]+)`)
	reHelper = regexp.MustCompile(`\bhelper_([A-Za-z0-9_]+)\b`)
)

// parseWinetricks reads a winetricks script into a wtIndex.
func parseWinetricks(r *bufio.Scanner) *wtIndex {
	ix := &wtIndex{verbs: map[string]bool{}, titles: map[string]string{}, files: map[string][]string{},
		dirs: map[string][]string{}, calls: map[string][]string{}}
	fnDirs := map[string][]string{}    // "load_x" / "helper_x" -> directories it downloads into
	fnFiles := map[string][]string{}   // function -> cache paths it downloads
	fnHelpers := map[string][]string{} // function -> helpers it calls
	meta, fn := "", ""
	cont := false
	for r.Scan() {
		line := r.Text()
		if m := reMeta.FindStringSubmatch(line); m != nil {
			meta = m[1]
			ix.verbs[meta] = true
		}
		if meta != "" {
			for _, m := range reFile.FindAllStringSubmatch(line, -1) {
				f := path.Clean(meta + "/" + m[1])
				ix.files[f] = appendNew(ix.files[f], meta)
			}
			if m := reTitle.FindStringSubmatch(line); m != nil {
				ix.titles[meta] = m[1]
			}
			cont = strings.HasSuffix(strings.TrimRight(line, " \t"), `\`)
			if !cont {
				meta = ""
			}
			continue
		}
		if m := reFunc.FindStringSubmatch(line); m != nil {
			fn = m[1] + "_" + m[2]
			continue
		}
		if fn == "" {
			continue
		}
		if line == "}" {
			fn = ""
			continue
		}
		code, _, _ := strings.Cut(strings.TrimSpace(line), "#")
		if dir, file := download(fn, code); dir != "" {
			fnDirs[fn] = appendNew(fnDirs[fn], dir)
			if file != "" {
				fnFiles[fn] = appendNew(fnFiles[fn], dir+"/"+file)
			}
		}
		if v, ok := strings.CutPrefix(fn, "load_"); ok {
			for _, m := range reCall.FindAllStringSubmatch(code, -1) {
				ix.calls[v] = appendNew(ix.calls[v], m[1])
			}
		}
		for _, m := range reHelper.FindAllStringSubmatch(code, -1) {
			if h := "helper_" + m[1]; h != fn {
				fnHelpers[fn] = appendNew(fnHelpers[fn], h)
			}
		}
	}
	// A function's downloads: its own and its helpers', helpers calling
	// helpers too.
	var of func(m map[string][]string, fn string, seen map[string]bool) []string
	of = func(m map[string][]string, fn string, seen map[string]bool) []string {
		if seen[fn] {
			return nil
		}
		seen[fn] = true
		out := slices.Clone(m[fn])
		for _, h := range fnHelpers[fn] {
			for _, d := range of(m, h, seen) {
				out = appendNew(out, d)
			}
		}
		return out
	}
	for v := range ix.verbs {
		for _, d := range of(fnDirs, "load_"+v, map[string]bool{}) {
			ix.dirs[d] = appendNew(ix.dirs[d], v)
		}
		for _, f := range of(fnFiles, "load_"+v, map[string]bool{}) {
			ix.files[f] = appendNew(ix.files[f], v)
		}
	}
	for _, m := range []map[string][]string{ix.files, ix.dirs} {
		for k := range m {
			sort.Strings(m[k])
		}
	}
	return ix
}

// download reads a download in a function's line: the cache directory
// and the file's name, "" for what it does not tell (a variable).
//
//	w_download_to <dir> <url> [sha256 [name]]
//	w_download <url> [sha256 [name]]  (in load_<verb>: into <verb>)
func download(fn, code string) (dir, file string) {
	args := shellWords(code)
	var url, name string
	switch {
	case len(args) >= 3 && args[0] == "w_download_to":
		dir, url = args[1], args[2]
		if len(args) >= 5 {
			name = args[4]
		}
	case len(args) >= 2 && args[0] == "w_download" && strings.HasPrefix(fn, "load_"):
		dir, url = strings.TrimPrefix(fn, "load_"), args[1]
		if len(args) >= 4 {
			name = args[3]
		}
	default:
		return "", ""
	}
	if strings.ContainsAny(dir, "$/") {
		return "", ""
	}
	if name == "" {
		url, _, _ = strings.Cut(url, "?")
		name = path.Base(url)
	}
	if strings.Contains(name, "$") || name == "." || name == "/" {
		name = ""
	}
	return dir, name
}

// shellWords splits a line of shell into words, taking double quotes
// out; enough for winetricks' download calls.
func shellWords(s string) []string {
	var out []string
	var w strings.Builder
	in, quoted := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted, in = !quoted, true
		case (r == ' ' || r == '\t') && !quoted:
			if in {
				out = append(out, w.String())
				w.Reset()
				in = false
			}
		default:
			w.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, w.String())
	}
	return out
}

func appendNew(xs []string, x string) []string {
	if slices.Contains(xs, x) {
		return xs
	}
	return append(xs, x)
}

// winetricksScript is the script cellar runs (runner.Winetricks), without
// downloading one: "" when there is none yet.
func winetricksScript() string {
	if p, err := exec.LookPath("winetricks"); err == nil {
		return p
	}
	p := filepath.Join(store.Home(), "tools", "winetricks")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

var (
	indexMu  sync.Mutex
	indexKey string
	index    *wtIndex
)

// loadIndex parses the winetricks script, once per version of it; with
// none, the index is empty and files go by their directory's name.
func loadIndex() *wtIndex {
	indexMu.Lock()
	defer indexMu.Unlock()
	script := winetricksScript()
	key := script
	if fi, err := os.Stat(script); err == nil {
		key += "@" + fi.ModTime().Format(time.RFC3339Nano)
	}
	if index != nil && key == indexKey {
		return index
	}
	f, err := os.Open(script)
	if err != nil {
		return parseWinetricks(bufio.NewScanner(strings.NewReader("")))
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	index, indexKey = parseWinetricks(sc), key
	return index
}
