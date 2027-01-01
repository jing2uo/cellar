package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

// Real asset names, as the releases had them (2026-12), and what the
// catalog makes of each for amd64 (v2 and v3 CPUs) and arm64: the source
// and version, or "" for an asset no source takes.
var realAssets = []struct {
	name                  string
	amd64, amd64v3, arm64 string
}{
	{"wine-11.23-amd64-wow64.tar.xz", "kron4ek-wow64@11.23", "kron4ek-wow64@11.23", ""},
	{"wine-11.0-rc2-amd64-wow64.tar.xz", "kron4ek-wow64@11.0-rc2", "kron4ek-wow64@11.0-rc2", ""},
	{"wine-11.23-amd64.tar.xz", "", "", ""},
	{"wine-11.23-x86.tar.xz", "", "", ""},
	{"wine-11.23-staging-amd64-wow64.tar.xz", "kron4ek-staging-wow64@11.23", "kron4ek-staging-wow64@11.23", ""},
	{"wine-11.23-staging-amd64.tar.xz", "", "", ""},
	{"wine-11.23-staging-tkg-amd64-wow64.tar.xz", "kron4ek-tkg-wow64@11.23", "kron4ek-tkg-wow64@11.23", ""},
	{"wine-proton-11.0-3-amd64-wow64.tar.xz", "kron4ek-proton-wow64@11.0-3", "kron4ek-proton-wow64@11.0-3", ""},
	{"wine-proton-11.0-3-amd64.tar.xz", "", "", ""},
	{"GE-Proton11-16-x86_64.tar.gz", "ge-proton@11-16", "ge-proton@11-16", ""},
	{"GE-Proton11-16-aarch64.tar.gz", "", "", "ge-proton@11-16"},
	{"GE-Proton11-16-x86_64.sha512sum", "", "", ""},
	{"proton-cachyos-11.0-20261201-base-240-gc41548ad-x86_64.tar.xz", "proton-cachyos@11.0-20261201", "", ""},
	{"proton-cachyos-11.0-20261201-base-240-gc41548ad-x86_64_v3.tar.xz", "", "proton-cachyos@11.0-20261201", ""},
	{"proton-cachyos-11.0-20261201-base-240-gc41548ad-arm64.tar.xz", "", "", "proton-cachyos@11.0-20261201"},
	{"proton-cachyos-11.0-20261201-base-240-gc41548ad-x86_64-llvm.tar.xz", "", "", ""},
	{"proton-cachyos-11.0-20261015-slr-x86_64.tar.xz", "", "", ""},
	{"soda-11.0-39-experimental-x86_64.tar.xz", "soda@11.0-39-experimental", "soda@11.0-39-experimental", ""},
	{"soda-11.0-39-experimental-aarch64.tar.xz", "", "", "soda@11.0-39-experimental"},
	{"soda-11.0-39-experimental-x86_64-symbols.tar.xz", "", "", ""},
	{"soda-9.0-1-x86_64.tar.xz", "soda@9.0-1", "soda@9.0-1", ""},
	{"caffe-9.7-x86_64.tar.xz", "", "", ""},
	{"vaniglia-10.19-x86_64.tar.gz", "", "", ""},
}

func match(srcs []Source, asset string) string {
	got := ""
	for _, s := range srcs {
		if m := s.asset.FindStringSubmatch(asset); m != nil {
			if got != "" {
				return "two sources: " + got + ", " + s.ID
			}
			got = s.ID + "@" + m[1]
		}
	}
	return got
}

func TestCatalogMatchesRealAssets(t *testing.T) {
	for _, c := range []struct {
		goarch string
		v3     bool
		want   func(i int) string
	}{
		{"amd64", false, func(i int) string { return realAssets[i].amd64 }},
		{"amd64", true, func(i int) string { return realAssets[i].amd64v3 }},
		{"arm64", false, func(i int) string { return realAssets[i].arm64 }},
	} {
		srcs, err := loadSources(catalogTOML, c.goarch, c.v3)
		if err != nil {
			t.Fatal(err)
		}
		for i, a := range realAssets {
			if got := match(srcs, a.name); got != c.want(i) {
				t.Errorf("%s v3=%v: %s -> %q, want %q", c.goarch, c.v3, a.name, got, c.want(i))
			}
		}
	}
}

func TestCatalogArch(t *testing.T) {
	ids := func(goarch string) string {
		srcs, err := loadSources(catalogTOML, goarch, false)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range srcs {
			out = append(out, s.ID)
		}
		return strings.Join(out, " ")
	}
	if got, want := ids("amd64"), "kron4ek-wow64 kron4ek-staging-wow64 kron4ek-tkg-wow64 kron4ek-proton-wow64 ge-proton proton-cachyos soda"; got != want {
		t.Errorf("amd64: %s\nwant %s", got, want)
	}
	if got, want := ids("arm64"), "ge-proton proton-cachyos soda"; got != want {
		t.Errorf("arm64: %s\nwant %s", got, want)
	}
	if got := ids("riscv64"); got != "" {
		t.Errorf("riscv64: %s", got)
	}
}

func TestCatalogRejectsBadEntries(t *testing.T) {
	base := `[[source]]
id = "x"
name = "X"
group = "general"
repo = "a/b"
asset = '^x-([0-9.]+)-{arch}\.tar\.xz$'
arch = { amd64 = "amd64" }
layout = "wine"
kind = "wow64"
`
	if _, err := loadSources([]byte(base), "amd64", false); err != nil {
		t.Fatalf("good entry: %v", err)
	}
	for _, bad := range []struct{ from, to string }{
		{`kind = "wow64"`, `kind = "wow32"`},
		{`layout = "wine"`, `layout = "steam"`},
		{`group = "general"`, `group = "misc"`},
		{`asset = '^x-([0-9.]+)-{arch}\.tar\.xz$'`, `asset = '^x-[0-9.]+-{arch}\.tar\.xz$'`},
		{`asset = '^x-([0-9.]+)-{arch}\.tar\.xz$'`, `asset = '^x-(['`},
		{`kind = "wow64"`, "kind = \"wow64\"\ntag = '^x$'"},
	} {
		doc := strings.Replace(base, bad.from, bad.to, 1)
		if _, err := loadSources([]byte(doc), "amd64", false); err == nil {
			t.Errorf("accepted %s", bad.to)
		}
	}
	if _, err := loadSources([]byte(base+"\n"+base), "amd64", false); err == nil {
		t.Error("accepted a repeated id")
	}
}

// The feed fallback rebuilds the asset names the API would have given.
func TestFeedFallback(t *testing.T) {
	entry := func(tag string) string {
		return `<entry><updated>2026-11-29T10:00:00Z</updated><link rel="alternate" href="https://github.com/x/releases/tag/` + tag + `"/></entry>`
	}
	cases := []struct {
		repo, tag string
		want      []string
	}{
		{"Kron4ek/Wine-Builds", "11.23", []string{"wine-11.23-amd64-wow64.tar.xz", "wine-11.23-staging-amd64-wow64.tar.xz", "wine-11.23-staging-tkg-amd64-wow64.tar.xz"}},
		{"Kron4ek/Wine-Builds", "proton-11.0-3", []string{"wine-proton-11.0-3-amd64-wow64.tar.xz"}},
		{"GloriousEggroll/proton-ge-custom", "GE-Proton11-16", []string{"GE-Proton11-16-x86_64.tar.gz"}},
		{"bottlesdevs/wine", "soda-11.0-39-experimental", []string{"soda-11.0-39-experimental-x86_64.tar.xz"}},
		{"bottlesdevs/wine", "caffe-9.7", nil},
		{"CachyOS/proton-cachyos", "cachyos-11.0-20261201-nightly", nil},
	}
	old := Sources
	defer func() { Sources = old }()
	Sources = mustSources(catalogTOML, "amd64", false)
	for _, c := range cases {
		rels := parseFeed(c.repo, entry(c.tag))
		var got []string
		for _, r := range rels {
			for _, a := range r.Assets {
				got = append(got, a.Name)
				if !strings.HasSuffix(a.URL, "/releases/download/"+c.tag+"/"+a.Name) {
					t.Errorf("%s: url %s", c.tag, a.URL)
				}
			}
		}
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s: %v, want %v", c.tag, got, c.want)
		}
		for _, n := range got {
			if match(Sources, n) == "" {
				t.Errorf("%s: rebuilt %s, which no source takes", c.tag, n)
			}
		}
	}
}

func TestSumsURL(t *testing.T) {
	srcs := mustSources(catalogTOML, "amd64", false)
	get := func(id string) *Source {
		for i := range srcs {
			if srcs[i].ID == id {
				return &srcs[i]
			}
		}
		t.Fatalf("no %s", id)
		return nil
	}
	const dl = "https://github.com/r/releases/download/T/"
	for _, c := range []struct{ id, asset, want string }{
		{"kron4ek-wow64", "wine-11.23-amd64-wow64.tar.xz", dl + "sha256sums.txt"},
		{"ge-proton", "GE-Proton11-16-x86_64.tar.gz", dl + "GE-Proton11-16-x86_64.sha512sum"},
		{"proton-cachyos", "proton-cachyos-11.0-20261201-base-240-gc41548ad-x86_64.tar.xz", dl + "proton-cachyos-11.0-20261201-base-240-gc41548ad-x86_64.sha512sum"},
		{"soda", "soda-11.0-39-experimental-x86_64.tar.xz", dl + "SHA256SUMS"},
	} {
		if got := get(c.id).sumsURL(dl + c.asset); got != c.want {
			t.Errorf("%s: %s, want %s", c.id, got, c.want)
		}
	}
}

func TestHasV3(t *testing.T) {
	v3 := "processor\t: 0\nflags\t\t: fpu sse sse2 avx avx2 bmi1 bmi2 f16c fma abm movbe xsave\n"
	if !hasV3(v3) {
		t.Error("v3 CPU not seen as v3")
	}
	if hasV3(strings.Replace(v3, " avx2", "", 1)) {
		t.Error("CPU without AVX2 seen as v3")
	}
	if hasV3("processor : 0\n") {
		t.Error("no flags seen as v3")
	}
}

func TestCatalogInstalledAndUpdate(t *testing.T) {
	old := Sources
	defer func() { Sources = old }()
	Sources = mustSources(catalogTOML, "amd64", false)
	now := time.Now()
	rel := func(age int, names ...string) ghRelease {
		r := ghRelease{Published: now.Add(-time.Duration(age) * time.Hour)}
		for _, n := range names {
			r.Assets = append(r.Assets, ghAsset{Name: n, URL: "https://x/" + n})
		}
		return r
	}
	byRepo := map[string][]ghRelease{
		"Kron4ek/Wine-Builds": {
			rel(1, "wine-11.23-amd64-wow64.tar.xz", "wine-11.23-staging-amd64-wow64.tar.xz"),
			rel(2, "wine-11.22-amd64-wow64.tar.xz", "wine-11.22-staging-amd64-wow64.tar.xz"),
			rel(3, "wine-11.21-amd64-wow64.tar.xz"),
		},
		"GloriousEggroll/proton-ge-custom": {rel(1, "GE-Proton11-16-x86_64.tar.gz")},
	}
	// kron4ek-wow64's 11.22 is installed; the staging one's newest is.
	installed := []string{"kron4ek-wow64-11.22", "kron4ek-staging-wow64-11.23", "my-own-wine"}
	got := map[string]Release{}
	for _, r := range catalog(Sources, byRepo, 2, installed, false) {
		got[r.ID] = r
	}
	if len(got) != 5 {
		t.Fatalf("%d releases, want 5 (two per source at most): %v", len(got), got)
	}
	if _, ok := got["kron4ek-wow64@11.21"]; ok {
		t.Error("a third release of kron4ek-wow64 listed")
	}
	for id, want := range map[string][2]bool{ // installed, update
		"kron4ek-wow64@11.23":         {false, true},
		"kron4ek-wow64@11.22":         {true, false},
		"kron4ek-staging-wow64@11.23": {true, false},
		"kron4ek-staging-wow64@11.22": {false, false},
		"ge-proton@11-16":             {false, false},
	} {
		if r := got[id]; r.Installed != want[0] || r.Update != want[1] {
			t.Errorf("%s: installed %v update %v, want %v", id, r.Installed, r.Update, want)
		}
	}
	if r := got["kron4ek-wow64@11.23"]; !r.Default || r.Sums != "https://x/sha256sums.txt" || r.Group != "general" {
		t.Errorf("kron4ek-wow64@11.23: %+v", r)
	}
	if r := got["ge-proton@11-16"]; r.Layout != "proton" || r.Kind != "hybrid" || !r.Usable {
		t.Errorf("ge-proton@11-16: %+v", r)
	}
}

func TestCheckSums(t *testing.T) {
	data := []byte("archive bytes")
	s256, s512 := sha256.Sum256(data), sha512.Sum512(data)
	got := digests{hex.EncodeToString(s256[:]), hex.EncodeToString(s512[:])}
	other := strings.Repeat("0", 64)
	for _, c := range []struct {
		sums string
		err  string // "" ok, "none" errNoSum, else a substring
	}{
		{other + "  a.tar.xz\n" + got.sha256 + "  w.tar.xz\n", ""},
		{got.sha256 + " *w.tar.xz\n", ""},
		{strings.ToUpper(got.sha512) + "  w.tar.xz", ""},
		{got.sha256 + "  ./dir/w.tar.xz\n", ""},
		{other + "  w.tar.xz\n", "mismatch"},
		{other + "  a.tar.xz\n", "none"},
		{"", "none"},
		{"abc  w.tar.xz\n", "unknown hash"},
	} {
		err := checkSums(c.sums, "w.tar.xz", got)
		switch {
		case c.err == "" && err != nil:
			t.Errorf("%q: %v", c.sums, err)
		case c.err == "none" && !errors.Is(err, errNoSum):
			t.Errorf("%q: %v, want no checksum", c.sums, err)
		case c.err != "" && c.err != "none" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%q: %v, want %s", c.sums, err, c.err)
		}
	}
}

// tarGz makes a runner archive: top/<files>, each file "path" or
// "path=content".
func tarGz(t *testing.T, files ...string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		name, content, _ := strings.Cut(f, "=")
		if strings.HasSuffix(name, "/") {
			tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755})
			continue
		}
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(content))})
		tw.Write([]byte(content))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestInstall(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	wine := "#!/bin/sh\necho wine-9.9-test\n"
	good := tarGz(t, "w-1/", "w-1/bin/wine="+wine, "w-1/bin/wineserver=")
	proton := tarGz(t, "GE/files/bin/wine="+wine, "GE/proton=")
	sum := sha256.Sum256(good)
	psum := sha512.Sum512(proton)
	slow := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/good.tar.gz", func(w http.ResponseWriter, r *http.Request) { w.Write(good) })
	mux.HandleFunc("/ge.tar.gz", func(w http.ResponseWriter, r *http.Request) { w.Write(proton) })
	mux.HandleFunc("/ge.sha512sum", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(hex.EncodeToString(psum[:]) + "  ge.tar.gz\n"))
	})
	mux.HandleFunc("/SUMS", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(hex.EncodeToString(sum[:]) + "  good.tar.gz\n"))
	})
	mux.HandleFunc("/BAD", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("1", 64) + "  good.tar.gz\n"))
	})
	mux.HandleFunc("/slow.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		w.Write(good[:10])
		w.(http.Flusher).Flush()
		select {
		case <-slow:
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(slow)
	ctx := context.Background()

	var log bytes.Buffer
	var last [2]int64
	name, err := Install(ctx, srv.URL+"/good.tar.gz", InstallOptions{Name: "w-ok", Sums: srv.URL + "/SUMS", Log: &log,
		Progress: func(d, n int64) { last = [2]int64{d, n} }})
	if err != nil || name != "w-ok" {
		t.Fatalf("install: %q %v\n%s", name, err, log.String())
	}
	if !strings.Contains(log.String(), "checksum ok") || last[0] != int64(len(good)) {
		t.Errorf("log %q, progress %v", log.String(), last)
	}
	if _, err := Install(ctx, srv.URL+"/good.tar.gz", InstallOptions{Name: "w-ok"}); err == nil {
		t.Error("installed over an installed runner")
	}

	// A checksum that does not match: nothing is left.
	if _, err := Install(ctx, srv.URL+"/good.tar.gz", InstallOptions{Name: "w-bad", Sums: srv.URL + "/BAD"}); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("bad checksum: %v", err)
	}
	// None published for it (404): installed, with a warning.
	log.Reset()
	if _, err := Install(ctx, srv.URL+"/good.tar.gz", InstallOptions{Name: "w-nosum", Sums: srv.URL + "/missing", Log: &log}); err != nil || !strings.Contains(log.String(), "no checksum published") {
		t.Errorf("missing checksum: %v %q", err, log.String())
	}
	// Proton's layout, its name from the archive, a per-asset SHA-512.
	if name, err := Install(ctx, srv.URL+"/ge.tar.gz", InstallOptions{Sums: srv.URL + "/ge.sha512sum"}); err != nil || name != "GE" {
		t.Errorf("proton layout: %q %v", name, err)
	} else if r, err := Resolve("GE"); err != nil || !strings.HasSuffix(r.Wine, "GE/files/bin/wine") {
		t.Errorf("resolve proton layout: %v %v", r, err)
	}

	// Cancelled mid-download: stops, leaves nothing.
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() {
		_, err := Install(cctx, srv.URL+"/slow.tar.gz", InstallOptions{Name: "w-slow",
			Progress: func(d, n int64) { cancel() }})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop the download")
	}

	ents, _ := os.ReadDir(store.RunnersDir())
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "GE w-nosum w-ok" {
		t.Errorf("runners/: %s", got)
	}
}

func TestKindOf(t *testing.T) {
	mk := func(files ...string) string {
		dir := t.TempDir()
		for _, f := range files {
			name, content, _ := strings.Cut(f, "=")
			p := filepath.Join(dir, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(content), 0o644)
		}
		return dir
	}
	marker := "x\x00WINEARCH set to invalid value '%s', it must be win32, win64, or wow64.\x00"
	for _, c := range []struct {
		dir  string
		want string
	}{
		{mk("lib/wine/x86_64-unix/ntdll.so", "lib/wine/x86_64-windows/ntdll.dll", "lib/wine/i386-windows/ntdll.dll"), "wow64"},
		{mk("lib/wine/x86_64-unix/ntdll.so="+marker, "lib/wine/i386-unix/ntdll.so", "lib/wine/i386-windows/ntdll.dll"), "hybrid"},
		{mk("lib/wine/x86_64-unix/ntdll.so=old", "lib/wine/i386-unix/ntdll.so", "lib/wine/i386-windows/ntdll.dll"), "legacy"},
		{mk("lib/wine/x86_64-unix/ntdll.so", "lib/wine/x86_64-windows/ntdll.dll"), "win64"},
		{mk("bin/wine"), "wow64"},
	} {
		if got := kindOf(c.dir); got != c.want {
			t.Errorf("%s: %s, want %s", c.want, got, c.want)
		}
	}
	// A hybrid build runs in WoW64 mode where 32-bit libraries are missing.
	hy := mk("lib/wine/x86_64-unix/ntdll.so="+marker, "lib/wine/i386-unix/ntdll.so")
	if got := runnerEnv(hy)["WINEARCH"]; Legacy32() && got != "" || !Legacy32() && got != "wow64" {
		t.Errorf("hybrid WINEARCH %q with Legacy32 %v", got, Legacy32())
	}
	// A Proton build gets its own libraries and D3D12 DLLs.
	pr := mk("files/bin/wine", "files/lib/x86_64-linux-gnu/libavcodec.so", "files/lib/vkd3d/x.dll")
	env := runnerEnv(filepath.Join(pr, "files"))
	if !strings.HasPrefix(env["LD_LIBRARY_PATH"], filepath.Join(pr, "files/lib", flatpakArch()+"-linux-gnu")) ||
		!strings.HasPrefix(env["WINEDLLPATH"], filepath.Join(pr, "files/lib/vkd3d")) {
		t.Errorf("proton env: %v", env)
	}
}
