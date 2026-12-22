package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// A prefix may name a catalog source instead of one of its releases:
// runner = "soda" follows the newest soda release installed here, where
// runner = "soda-11.0-39-experimental" stays on that one. Updates come in
// by download only (the runner page, cellar runner update, the GUI's
// automatic update when turned on); nothing is looked up when a program
// starts. A prefix whose wineserver is up keeps the release it started
// with until it is done (ForPrefix): another Wine version cannot talk to
// that server.

// ErrNotDownloaded: a prefix follows a source of which nothing is
// installed yet; apply downloads its newest release.
var ErrNotDownloaded = errors.New("nothing of it downloaded yet")

// metaFile, in a runner installed from the catalog, says what it is.
const metaFile = ".cellar-runner.json"

// Meta is what InstallID records about a catalog release it installed.
type Meta struct {
	Source    string    `json:"source"`
	Version   string    `json:"version"`
	Published time.Time `json:"published"`
	URL       string    `json:"url"`
}

func writeMeta(name string, r *Release) error {
	b, err := json.MarshalIndent(Meta{Source: r.Source, Version: r.Version, Published: r.Published, URL: r.URL}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(store.RunnersDir(), name, metaFile), b, 0o644)
}

func readMeta(name string) (Meta, bool) {
	var m Meta
	b, err := os.ReadFile(filepath.Join(store.RunnersDir(), name, metaFile))
	if err != nil || json.Unmarshal(b, &m) != nil || m.Source == "" {
		return Meta{}, false
	}
	return m, true
}

// Newer tells whether rel, a release from the catalog, is newer than the
// runner unpacked in dir: by the release dates when dir has its record,
// else by whether it is another release at all.
func Newer(rel Release, dir string) bool {
	if filepath.Base(dir) == rel.InstallName() {
		return false
	}
	var m Meta
	if b, err := os.ReadFile(filepath.Join(dir, metaFile)); err == nil && json.Unmarshal(b, &m) == nil && !m.Published.IsZero() {
		return rel.Published.After(m.Published)
	}
	return true
}

// sourceOf is the catalog source a downloaded runner came from: its
// record, or for one installed before records were kept, its name
// (<source>-<version>, the version starting with a digit).
func sourceOf(name string) string {
	if m, ok := readMeta(name); ok {
		return m.Source
	}
	best := ""
	for _, s := range Sources {
		if v, ok := strings.CutPrefix(name, s.ID+"-"); ok && v != "" && v[0] >= '0' && v[0] <= '9' && len(s.ID) > len(best) {
			best = s.ID
		}
	}
	return best
}

// IsFollow tells whether name follows a source: a source's id, and no
// runner directory of that name (one put there by hand wins).
func IsFollow(name string) bool {
	if name == "" || name == "system" || filepath.IsAbs(name) {
		return false
	}
	if _, err := os.Stat(filepath.Join(store.RunnersDir(), name)); err == nil {
		return false
	}
	_, err := source(name)
	return err == nil
}

// Releases lists the installed runners of a source, newest first: by the
// release date recorded at install, else by when it was unpacked.
func Releases(src string) []string {
	type inst struct {
		name string
		at   time.Time
	}
	var out []inst
	for _, n := range List() {
		if sourceOf(n) != src {
			continue
		}
		at := time.Time{}
		if m, ok := readMeta(n); ok && !m.Published.IsZero() {
			at = m.Published
		} else if fi, err := os.Stat(filepath.Join(store.RunnersDir(), n)); err == nil {
			at = fi.ModTime()
		}
		out = append(out, inst{n, at})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].at.Equal(out[j].at) {
			return out[i].at.After(out[j].at)
		}
		return out[i].name > out[j].name
	})
	names := make([]string, len(out))
	for i, r := range out {
		names[i] = r.name
	}
	return names
}

// Target is the runner a follow name stands for now: its source's newest
// installed release. ok is false when name does not follow a source.
func Target(name string) (target string, ok bool, err error) {
	if !IsFollow(name) {
		return "", false, nil
	}
	rels := Releases(name)
	if len(rels) == 0 {
		return "", true, fmt.Errorf("runner %q: %w (cellar runner install %s, or apply the prefix)", name, ErrNotDownloaded, name)
	}
	return rels[0], true, nil
}

// Check vets a runner name for a prefix: one that resolves, or a source
// to follow (downloaded at the prefix's first apply when need be).
func Check(name string) error {
	if IsFollow(name) {
		return nil
	}
	_, err := Resolve(name)
	return err
}

// pinFile, in a wine prefix, names the release a follow runner resolved
// to when the prefix last started.
const pinFile = ".cellar-runner"

// ForPrefix resolves the runner of the prefix at pfx. A follow name goes
// to its newest release, except while the prefix's wineserver is up: then
// to the release that started it, so long as it is still there. With
// patched, it comes with those DLLs of the library over it (patch.go).
func ForPrefix(pfx, name string, patched []string) (*Runner, error) {
	r, err := forPrefix(pfx, name)
	if err != nil || len(patched) == 0 {
		return r, err
	}
	return r.patched(patched)
}

func forPrefix(pfx, name string) (*Runner, error) {
	if name == "" {
		d, err := Default()
		if err != nil {
			return nil, err
		}
		name = d
	}
	target, follow, err := Target(name)
	if !follow {
		return Resolve(name)
	}
	pin := filepath.Join(pfx, pinFile)
	if pfx != "" && ServerUp(pfx) {
		if b, rerr := os.ReadFile(pin); rerr == nil {
			if was := strings.TrimSpace(string(b)); was != "" && sourceOf(was) == name {
				if r, rerr := Resolve(was); rerr == nil {
					r.Follows = name
					return r, nil
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	r, err := Resolve(target)
	if err != nil {
		return nil, err
	}
	r.Follows = name
	if pfx != "" {
		if b, _ := os.ReadFile(pin); strings.TrimSpace(string(b)) != target {
			if _, serr := os.Stat(pfx); serr == nil {
				os.WriteFile(pin, []byte(target+"\n"), 0o644)
			}
		}
	}
	return r, nil
}

// Pinned is the release a prefix's running wineserver started with, ""
// when it is not up or did not start through a follow name.
func Pinned(pfx string) string {
	if pfx == "" || !ServerUp(pfx) {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(pfx, pinFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// NeedsDownload tells whether name follows a source of which nothing is
// installed: the prefix's next apply downloads it first.
func NeedsDownload(name string) bool {
	_, follow, err := Target(name)
	return follow && err != nil
}

// EnsureFollowed downloads the newest release of a followed source of
// which nothing is installed; any other name is left alone.
func EnsureFollowed(ctx context.Context, name string, o InstallOptions) error {
	if !NeedsDownload(name) {
		return nil
	}
	o.logf("runner %s: downloading its newest release", name)
	_, err := InstallID(ctx, name, o)
	return err
}
