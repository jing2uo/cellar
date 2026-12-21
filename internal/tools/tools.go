// Package tools carries the command-line tools cellar needs and cannot count
// on a system, or a FlatPark package's runtime, to have: 7-Zip (installers,
// Microsoft's font cabinets, winetricks' 7z) and cabextract (winetricks
// verbs, font cabinets). `make tools` puts static builds of them into
// bin/<arch>, gzipped (scripts/tools.sh), and cellar unpacks them on first
// use into its data directory. A build without them, or for another
// architecture, uses the system's.
package tools

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jing2uo/cellar/internal/store"
)

// The tools, by the name each is unpacked as.
const (
	SevenZip   = "7zz"
	Cabextract = "cabextract"
)

// system lists the commands a system may have each tool as.
var system = map[string][]string{
	SevenZip:   {"7zz", "7z"}, // 7-Zip's own build; Debian's 7zip or p7zip
	Cabextract: {"cabextract"},
}

// alias is another name a tool is unpacked under: winetricks runs 7-Zip as
// 7z.
var alias = map[string]string{"7z": SevenZip}

var (
	once    sync.Once
	dir     string
	have    map[string]bool
	dirErr  error
	homeDir = func() string { return filepath.Join(store.Home(), "tools", "bin") } // a var for the tests
)

// Dir unpacks the embedded tools, once per process, and returns their
// directory, to put first on a PATH; "" when none are embedded. It is
// cellar's data directory, or, where that cannot be written (a package's
// apply_extra), a temporary one.
func Dir() (string, error) {
	once.Do(func() { dir, have, dirErr = unpack() })
	return dir, dirErr
}

// Path finds a tool: the embedded one, else the system's.
func Path(name string) (string, error) {
	d, err := Dir()
	if d != "" && have[name] {
		return filepath.Join(d, name), nil
	}
	for _, n := range system[name] {
		if p, lerr := exec.LookPath(n); lerr == nil {
			return p, nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	switch name {
	case SevenZip:
		return "", errors.New("7-Zip not found: install 7zip (7zz) or p7zip (7z)")
	case Cabextract:
		return "", errors.New("cabextract not found: install cabextract")
	}
	return "", fmt.Errorf("no tool %q", name)
}

// embedded lists what bin/<arch> holds: the tools (gzipped, by the name
// they are unpacked as) and their licence texts.
func embedded() (bins map[string][]byte, texts map[string][]byte, err error) {
	if binDir == "" {
		return nil, nil, nil
	}
	ents, err := binFS.ReadDir(binDir)
	if err != nil {
		return nil, nil, err
	}
	bins, texts = map[string][]byte{}, map[string][]byte{}
	for _, e := range ents {
		name := e.Name()
		b, err := binFS.ReadFile(path.Join(binDir, name))
		if err != nil {
			return nil, nil, err
		}
		switch {
		case strings.HasSuffix(name, ".gz"):
			zr, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			if b, err = io.ReadAll(zr); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			bins[strings.TrimSuffix(name, ".gz")] = b
		case strings.HasSuffix(name, "-LICENSE.txt"):
			texts[name] = b
		}
	}
	return bins, texts, nil
}

func unpack() (string, map[string]bool, error) {
	bins, texts, err := embedded()
	if err != nil || len(bins) == 0 {
		return "", nil, err
	}
	// With no home to resolve it against (apply_extra may run without
	// HOME), the data directory is relative, here /app/extra: never write
	// there, it would ship with the package.
	d := homeDir()
	if !filepath.IsAbs(d) || write(d, bins, texts) != nil {
		tmp := os.Getenv("XDG_RUNTIME_DIR")
		if tmp == "" {
			tmp = os.TempDir()
		}
		if d, err = os.MkdirTemp(tmp, "cellar-tools-"); err != nil {
			return "", nil, err
		}
		if err := write(d, bins, texts); err != nil {
			os.RemoveAll(d)
			return "", nil, err
		}
	}
	have := map[string]bool{}
	for name := range bins {
		have[name] = true
	}
	for a, to := range alias {
		if have[to] {
			have[a] = true
		}
	}
	return d, have, nil
}

// write puts the tools into d, each replaced atomically when it differs
// from the embedded one (a newer cellar), so a running copy is left alone.
func write(d string, bins, texts map[string][]byte) error {
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	for name, b := range bins {
		if err := put(filepath.Join(d, name), b, 0o755); err != nil {
			return err
		}
	}
	for name, b := range texts {
		if err := put(filepath.Join(d, name), b, 0o644); err != nil {
			return err
		}
	}
	for a, to := range alias {
		if _, ok := bins[to]; !ok {
			continue
		}
		link := filepath.Join(d, a)
		if t, err := os.Readlink(link); err == nil && t == to {
			continue
		}
		tmp := link + ".tmp"
		os.Remove(tmp)
		if err := os.Symlink(to, tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, link); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}

func put(dst string, b []byte, mode os.FileMode) error {
	if cur, err := os.ReadFile(dst); err == nil && sha256.Sum256(cur) == sha256.Sum256(b) {
		if fi, err := os.Stat(dst); err == nil && fi.Mode().Perm() == mode {
			return nil
		}
	}
	f, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
