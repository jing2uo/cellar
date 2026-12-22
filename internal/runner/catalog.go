package runner

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/jing2uo/cellar/internal/store"
)

// A Source is a family of downloadable Wine builds published as GitHub
// release assets, declared in runners.toml (which documents each field).
// Proton builds run as a plain runner: their Wine, without umu, the Steam
// runtime or the proton script.
type Source struct {
	ID       string            `toml:"id" json:"id"`
	Name     string            `toml:"name" json:"name"`
	Group    string            `toml:"group" json:"group"`
	Repo     string            `toml:"repo" json:"repo"`
	AssetRe  string            `toml:"asset" json:"-"`
	Arch     map[string]string `toml:"arch" json:"-"`
	ArchV3   string            `toml:"arch_v3" json:"-"`
	TagRe    string            `toml:"tag" json:"-"`
	AssetFor string            `toml:"asset_for" json:"-"`
	Checksum string            `toml:"checksum" json:"-"`
	Layout   string            `toml:"layout" json:"layout"`
	Kind     string            `toml:"kind" json:"kind"`
	Note     string            `toml:"note" json:"note"`
	Upstream bool              `toml:"upstream" json:"-"`      // upstream Wine unchanged: takes patched DLLs (patch.go)
	Default  bool              `toml:"default" json:"default"` // the one to suggest when no runner is installed

	arch  string         // the asset's spelling of this machine's arch
	asset *regexp.Regexp // AssetRe with {arch} filled in
	tag   *regexp.Regexp
}

//go:embed runners.toml
var catalogTOML []byte

// Sources are the families offered on this machine: those publishing a
// build for its architecture.
var Sources = mustSources(catalogTOML, runtime.GOARCH, cpuV3())

func mustSources(data []byte, goarch string, v3 bool) []Source {
	s, err := loadSources(data, goarch, v3)
	if err != nil {
		panic("runners.toml: " + err.Error())
	}
	return s
}

// loadSources reads the catalog and keeps the sources with a build for
// goarch; v3 picks a source's x86-64-v3 build where it has one.
func loadSources(data []byte, goarch string, v3 bool) ([]Source, error) {
	var doc struct {
		Source []Source `toml:"source"`
	}
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []Source
	for _, s := range doc.Source {
		if s.ID == "" || seen[s.ID] {
			return nil, fmt.Errorf("source %q: empty or repeated id", s.ID)
		}
		seen[s.ID] = true
		switch {
		case s.Repo == "" || s.AssetRe == "":
			return nil, fmt.Errorf("source %s: repo and asset are required", s.ID)
		case !slices.Contains([]string{"wow64", "hybrid", "legacy", "win64"}, s.Kind):
			return nil, fmt.Errorf("source %s: kind %q is not wow64, hybrid, legacy or win64", s.ID, s.Kind)
		case s.Layout != "wine" && s.Layout != "proton":
			return nil, fmt.Errorf("source %s: layout %q is not wine or proton", s.ID, s.Layout)
		case s.Group != "general" && s.Group != "gaming" && s.Group != "bottles":
			return nil, fmt.Errorf("source %s: group %q is not general, gaming or bottles", s.ID, s.Group)
		case (s.TagRe == "") != (s.AssetFor == ""):
			return nil, fmt.Errorf("source %s: tag and asset_for go together", s.ID)
		}
		arch, ok := s.Arch[goarch]
		if !ok {
			continue
		}
		if goarch == "amd64" && v3 && s.ArchV3 != "" {
			arch = s.ArchV3
		}
		s.arch = arch
		re, err := regexp.Compile(strings.ReplaceAll(s.AssetRe, "{arch}", regexp.QuoteMeta(arch)))
		if err != nil {
			return nil, fmt.Errorf("source %s: asset: %w", s.ID, err)
		}
		if re.NumSubexp() < 1 {
			return nil, fmt.Errorf("source %s: asset has no version group", s.ID)
		}
		s.asset = re
		if s.TagRe != "" {
			if s.tag, err = regexp.Compile(s.TagRe); err != nil {
				return nil, fmt.Errorf("source %s: tag: %w", s.ID, err)
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// assetFor names a tag's asset, for the feed fallback.
func (s *Source) assetFor(tag string) string {
	return strings.NewReplacer("{tag}", tag, "{arch}", s.arch).Replace(s.AssetFor)
}

// sumsURL is where the checksum of the asset at url is, "" for none.
func (s *Source) sumsURL(url string) string {
	// Not path.Dir: it would fold the URL's "//".
	i := strings.LastIndex(url, "/")
	dir, name := url[:i+1], url[i+1:]
	switch {
	case s.Checksum == "":
		return ""
	case strings.HasPrefix(s.Checksum, "."):
		for _, ext := range []string{".tar.xz", ".tar.gz", ".tar.zst"} {
			name = strings.TrimSuffix(name, ext)
		}
		return dir + name + s.Checksum
	}
	return dir + s.Checksum
}

// cpuV3 tells whether the CPU runs x86-64-v3 code.
func cpuV3() bool {
	if runtime.GOARCH != "amd64" {
		return false
	}
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return false
	}
	return hasV3(string(b))
}

func hasV3(cpuinfo string) bool {
	for _, line := range strings.Split(cpuinfo, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != "flags" {
			continue
		}
		have := map[string]bool{}
		for _, f := range strings.Fields(v) {
			have[f] = true
		}
		for _, f := range []string{"avx", "avx2", "bmi1", "bmi2", "f16c", "fma", "abm", "movbe", "xsave"} {
			if !have[f] {
				return false
			}
		}
		return true
	}
	return false
}

func source(id string) (*Source, error) {
	for i := range Sources {
		if Sources[i].ID == id {
			return &Sources[i], nil
		}
	}
	ids := make([]string, len(Sources))
	for i, s := range Sources {
		ids[i] = s.ID
	}
	return nil, fmt.Errorf("unknown runner source %q (have here: %s)", id, strings.Join(ids, ", "))
}

type Release struct {
	ID        string    `json:"id"` // <source>@<version>: what `runner install` takes
	Source    string    `json:"source"`
	Name      string    `json:"name"`
	Group     string    `json:"group"`
	Layout    string    `json:"layout"`
	Version   string    `json:"version"`
	Kind      string    `json:"kind"`
	URL       string    `json:"url"`
	Sums      string    `json:"sums,omitempty"` // the checksum file's URL
	Size      int64     `json:"size"`
	Published time.Time `json:"published"`
	Installed bool      `json:"installed"`
	// Update: the newest of a source of which an older release is installed.
	Update  bool   `json:"update,omitempty"`
	Usable  bool   `json:"usable"` // kind works in this environment as-is
	Note    string `json:"note,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// InstallName is the runners/ directory a release unpacks to.
func (r Release) InstallName() string { return r.Source + "-" + r.Version }

type ghRelease struct {
	Published time.Time `json:"published_at"`
	Assets    []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

// Available lists the newest releases of every source (perSource each),
// newest first within a source. GitHub answers are cached for an hour.
func Available(perSource int) ([]Release, []string, error) {
	byRepo := map[string][]ghRelease{}
	var warns []string
	for _, s := range Sources {
		if _, ok := byRepo[s.Repo]; ok {
			continue
		}
		rels, err := releases(s.Repo)
		if err != nil {
			warns = append(warns, err.Error())
		}
		byRepo[s.Repo] = rels
	}
	out := catalog(Sources, byRepo, perSource, List(), Legacy32())
	if len(out) == 0 && len(warns) > 0 {
		return nil, warns, fmt.Errorf("no runner releases reachable: %s", strings.Join(warns, "; "))
	}
	return out, warns, nil
}

// catalog matches each of srcs against its repository's releases (newest
// first); installed are the runners/ names.
func catalog(srcs []Source, byRepo map[string][]ghRelease, perSource int, installed []string, legacyOK bool) []Release {
	have := map[string]bool{}
	for _, n := range installed {
		have[n] = true
	}
	var out []Release
	for _, s := range srcs {
		older := false // some release of s is installed
		for _, n := range installed {
			if v, ok := strings.CutPrefix(n, s.ID+"-"); ok && v != "" && v[0] >= '0' && v[0] <= '9' {
				older = true
			}
		}
		n := 0
		for _, gr := range byRepo[s.Repo] {
			for _, a := range gr.Assets {
				m := s.asset.FindStringSubmatch(a.Name)
				if m == nil {
					continue
				}
				r := Release{
					ID: s.ID + "@" + m[1], Source: s.ID, Name: s.Name, Group: s.Group, Layout: s.Layout,
					Version: m[1], Kind: s.Kind, URL: a.URL, Sums: s.sumsURL(a.URL), Size: a.Size,
					Published: gr.Published, Note: s.Note,
					Default: s.Default && n == 0, Usable: s.Kind != "legacy" || legacyOK,
				}
				r.Installed = have[r.InstallName()]
				r.Update = n == 0 && older && !r.Installed
				out = append(out, r)
				n++
			}
			if n >= perSource {
				break
			}
		}
	}
	return out
}

// Find resolves "<source>" (newest) or "<source>@<version>".
func Find(id string) (*Release, error) {
	src, ver, _ := strings.Cut(id, "@")
	if _, err := source(src); err != nil {
		return nil, err
	}
	rels, _, err := Available(1000)
	if err != nil {
		return nil, err
	}
	for _, r := range rels {
		if r.Source == src && (ver == "" || r.Version == ver) {
			return &r, nil
		}
	}
	return nil, fmt.Errorf("no release %q", id)
}

// metaClient fetches release lists and checksums; downloads go without a
// deadline (a runner is hundreds of MB) and stop by their context.
var metaClient = &http.Client{Timeout: 30 * time.Second}

// NewestKnown is a source's newest release as the cached release list has
// it, however old the cache, without going to the network: for pages that
// show whether an update is there, which must not wait on GitHub. ok is
// false when nothing is cached.
func NewestKnown(src string) (Release, bool) {
	s, err := source(src)
	if err != nil {
		return Release{}, false
	}
	b, err := os.ReadFile(cacheFile(s.Repo))
	if err != nil {
		return Release{}, false
	}
	var rels []ghRelease
	if json.Unmarshal(b, &rels) != nil {
		return Release{}, false
	}
	out := catalog([]Source{*s}, map[string][]ghRelease{s.Repo: rels}, 1, nil, true)
	if len(out) == 0 {
		return Release{}, false
	}
	return out[0], true
}

func cacheFile(repo string) string {
	return filepath.Join(store.Home(), "cache", strings.ReplaceAll(repo, "/", "_")+".json")
}

func releases(repo string) ([]ghRelease, error) {
	cache := cacheFile(repo)
	if fi, err := os.Stat(cache); err == nil && time.Since(fi.ModTime()) < time.Hour {
		if b, err := os.ReadFile(cache); err == nil {
			var rels []ghRelease
			if json.Unmarshal(b, &rels) == nil {
				return rels, nil
			}
		}
	}
	rels, err := apiReleases(repo)
	if err != nil {
		var ferr error
		if rels, ferr = feedReleases(repo); ferr != nil {
			return nil, fmt.Errorf("%v; release feed: %v", err, ferr)
		}
	}
	sort.SliceStable(rels, func(i, j int) bool { return rels[i].Published.After(rels[j].Published) })
	if b, err := json.Marshal(rels); err == nil {
		os.MkdirAll(filepath.Dir(cache), 0o755)
		os.WriteFile(cache, b, 0o644)
	}
	return rels, nil
}

func token() string {
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	if out, err := exec.Command("gh", "auth", "token").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}

func apiReleases(repo string) ([]ghRelease, error) {
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/"+repo+"/releases?per_page=100", nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := metaClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub API %s: %s", repo, resp.Status)
	}
	var rels []ghRelease
	return rels, json.NewDecoder(resp.Body).Decode(&rels)
}

var feedEntry = regexp.MustCompile(`(?s)<entry>.*?<updated>([^<]+)</updated>.*?/releases/tag/([^"]+)"`)

// feedReleases reads the releases Atom feed (the newest ten, no quota) and
// rebuilds each source's asset from the tag. Sizes are unknown here, and
// sources whose asset is not derivable from the tag get nothing.
func feedReleases(repo string) ([]ghRelease, error) {
	resp, err := metaClient.Get("https://github.com/" + repo + "/releases.atom")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s", resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	rels := parseFeed(repo, string(b))
	if len(rels) == 0 {
		return nil, fmt.Errorf("no releases in feed")
	}
	return rels, nil
}

func parseFeed(repo, feed string) []ghRelease {
	var rels []ghRelease
	for _, m := range feedEntry.FindAllStringSubmatch(feed, -1) {
		tag := html.UnescapeString(m[2])
		var gr ghRelease
		gr.Published, _ = time.Parse(time.RFC3339, m[1])
		for _, s := range Sources {
			if s.Repo != repo || s.tag == nil || !s.tag.MatchString(tag) {
				continue
			}
			name := s.assetFor(tag)
			gr.Assets = append(gr.Assets, ghAsset{Name: name, URL: "https://github.com/" + repo + "/releases/download/" + tag + "/" + name})
		}
		if len(gr.Assets) > 0 {
			rels = append(rels, gr)
		}
	}
	return rels
}
