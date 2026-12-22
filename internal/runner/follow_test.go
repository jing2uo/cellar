package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// fakeRunner puts a runner directory with a bin/wine; meta, when given,
// is its install record (published that many days ago).
func fakeRunner(t *testing.T, name, src string, daysAgo int) {
	t.Helper()
	dir := filepath.Join(store.RunnersDir(), name)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "bin", "wine"), []byte("#!/bin/sh\necho wine-test\n"), 0o755)
	if src != "" {
		r := &Release{Source: src, Version: strings.TrimPrefix(name, src+"-"), Published: time.Now().AddDate(0, 0, -daysAgo)}
		if err := writeMeta(name, r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFollow(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	old := Sources
	defer func() { Sources = old }()
	Sources = mustSources(catalogTOML, "amd64", false)

	if !IsFollow("soda") || IsFollow("soda-11.0-39") || IsFollow("system") || IsFollow("nope") {
		t.Error("IsFollow on a bare catalog")
	}
	if _, follow, err := Target("soda"); !follow || !errors.Is(err, ErrNotDownloaded) {
		t.Errorf("nothing installed: follow %v, %v", follow, err)
	}
	if err := Check("soda"); err != nil {
		t.Errorf("Check of a source with nothing installed: %v", err)
	}
	if err := Check("nope"); err == nil {
		t.Error("Check took an unknown runner")
	}

	// Release dates decide, not names: 11.0-9 came out after 11.0-10 here.
	fakeRunner(t, "soda-11.0-10", "soda", 20)
	fakeRunner(t, "soda-11.0-9", "soda", 2)
	fakeRunner(t, "soda-11.0-8", "soda", 30)
	fakeRunner(t, "kron4ek-staging-wow64-11.23", "", 0) // no record: by name
	fakeRunner(t, "kron4ek-wow64-11.22", "", 0)
	if got := strings.Join(Releases("soda"), " "); got != "soda-11.0-9 soda-11.0-10 soda-11.0-8" {
		t.Errorf("soda releases: %s", got)
	}
	if got := strings.Join(Releases("kron4ek-wow64"), " "); got != "kron4ek-wow64-11.22" {
		t.Errorf("kron4ek-wow64 releases (the staging one is not it): %s", got)
	}
	r, err := Resolve("soda")
	if err != nil || r.Name != "soda-11.0-9" || r.Follows != "soda" {
		t.Fatalf("Resolve(soda): %+v %v", r, err)
	}

	// A prefix starts on the newest; a newer one comes while it runs: it
	// stays on its release until its wineserver is gone.
	pfx := t.TempDir()
	if r, err := ForPrefix(pfx, "soda", nil); err != nil || r.Name != "soda-11.0-9" {
		t.Fatalf("ForPrefix: %+v %v", r, err)
	}
	sock := filepath.Join(serverDir(pfx), "socket")
	os.MkdirAll(filepath.Dir(sock), 0o700)
	os.WriteFile(sock, nil, 0o600)
	defer os.RemoveAll(serverDir(pfx))
	fakeRunner(t, "soda-11.0-11", "soda", 1)
	if r, _ := ForPrefix(pfx, "soda", nil); r.Name != "soda-11.0-9" {
		t.Errorf("running prefix moved to %s", r.Name)
	}
	if got := Pinned(pfx); got != "soda-11.0-9" {
		t.Errorf("Pinned: %q", got)
	}
	os.Remove(sock)
	if r, _ := ForPrefix(pfx, "soda", nil); r.Name != "soda-11.0-11" {
		t.Errorf("stopped prefix on %s, want the newest", r.Name)
	}
	if got := Pinned(pfx); got != "" {
		t.Errorf("Pinned with no server: %q", got)
	}

	// A directory of that name, put there by hand, is taken as it is.
	fakeRunner(t, "soda", "", 0)
	if IsFollow("soda") {
		t.Error("a runners/soda directory still followed")
	}
	if r, err := ForPrefix(pfx, "soda", nil); err != nil || r.Name != "soda" || r.Follows != "" {
		t.Errorf("hand-made soda: %+v %v", r, err)
	}
	// Pinned names stay as they are.
	if r, err := ForPrefix(pfx, "soda-11.0-8", nil); err != nil || r.Name != "soda-11.0-8" {
		t.Errorf("pinned release: %+v %v", r, err)
	}
}

func TestEnsureFollowedLeavesOthersAlone(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	fakeRunner(t, "soda-11.0-1", "soda", 1)
	ctx := context.Background()
	// Installed already, a release, a hand-made name: nothing to fetch, so
	// nothing goes near the network.
	for _, n := range []string{"soda", "soda-11.0-1", "system", "mine", ""} {
		if err := EnsureFollowed(ctx, n, InstallOptions{}); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
}

func TestNewestKnownAndNewer(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	if _, ok := NewestKnown("soda"); ok {
		t.Error("newest known with no cache")
	}
	src, _ := source("soda")
	now := time.Now().UTC().Truncate(time.Second)
	rels := []ghRelease{
		{Published: now, Assets: []ghAsset{{Name: "soda-11.0-40-experimental-" + src.arch + ".tar.xz", URL: "https://x/a.tar.xz"}}},
		{Published: now.AddDate(0, 0, -5), Assets: []ghAsset{{Name: "soda-11.0-39-experimental-" + src.arch + ".tar.xz", URL: "https://x/b.tar.xz"}}},
	}
	b, _ := json.Marshal(rels)
	os.MkdirAll(filepath.Dir(cacheFile(src.Repo)), 0o755)
	os.WriteFile(cacheFile(src.Repo), b, 0o644)
	// However old the cache: no network here.
	old := now.Add(-48 * time.Hour)
	os.Chtimes(cacheFile(src.Repo), old, old)
	rel, ok := NewestKnown("soda")
	if !ok || rel.Version != "11.0-40-experimental" {
		t.Fatalf("newest known: %+v %v", rel, ok)
	}

	fakeRunner(t, "soda-11.0-39-experimental", "soda", 5)
	fakeRunner(t, "soda-11.0-41-experimental", "soda", -1) // newer than the cache knows
	fakeRunner(t, "soda-11.0-38-experimental", "", 0)      // no record
	dir := func(n string) string { return filepath.Join(store.RunnersDir(), n) }
	for n, want := range map[string]bool{
		"soda-11.0-39-experimental": true,
		"soda-11.0-40-experimental": false, // it is that one
		"soda-11.0-41-experimental": false,
		"soda-11.0-38-experimental": true,
	} {
		if got := Newer(rel, dir(n)); got != want {
			t.Errorf("Newer than %s: %v, want %v", n, got, want)
		}
	}
}
