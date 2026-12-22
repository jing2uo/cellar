package packages

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jing2uo/cellar/internal/fonts"
)

// Cellar's fonts for a package: Microsoft YaHei and SimSun, put into
// Cellar's library by hand (fonts.WindowsExtras), are copied into the package's library on
// request, where the package's cellar takes them up like any put there. A
// list of what was copied is kept beside them, so that turning it off
// leaves the fonts the user put there alone.

const sharedList = ".from-cellar.json"

// SharedFonts tells whether the package gets those fonts from Cellar, and which
// files it got.
type SharedFonts struct {
	On    bool     `json:"on"`
	Files []string `json:"files"`
}

func (p *Package) fontDir() string { return filepath.Join(p.Data, "fonts") }

func (p *Package) SharedFonts() (SharedFonts, error) {
	b, err := os.ReadFile(filepath.Join(p.fontDir(), sharedList))
	if errors.Is(err, fs.ErrNotExist) {
		return SharedFonts{Files: []string{}}, nil
	}
	if err != nil {
		return SharedFonts{Files: []string{}}, err
	}
	out := SharedFonts{On: true, Files: []string{}}
	if err := json.Unmarshal(b, &out.Files); err != nil {
		return out, fmt.Errorf("%s: %w", sharedList, err)
	}
	for _, f := range out.Files {
		if f != filepath.Base(f) || f == "." || f == ".." {
			return SharedFonts{Files: []string{}}, fmt.Errorf("%s: bad file name %q", sharedList, f)
		}
	}
	return out, nil
}

// ShareFonts copies extras into the package's library, or takes back what
// was copied; applying after puts them in the prefix or removes them. A
// file of the user's there is never replaced. One no longer among extras
// stays until sharing is turned off.
func (p *Package) ShareFonts(on bool, extras []fonts.Extra) error {
	if err := p.usable(); err != nil {
		return err
	}
	cur, err := p.SharedFonts()
	if err != nil {
		return err
	}
	dir := p.fontDir()
	list := filepath.Join(dir, sharedList)
	if !on {
		if !cur.On {
			return nil
		}
		for _, f := range cur.Files {
			if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return os.Remove(list)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Names are compared without case, as Windows takes them.
	ours, theirs := map[string]bool{}, map[string]bool{}
	for _, f := range cur.Files {
		ours[f] = true
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !ours[e.Name()] {
			theirs[strings.ToLower(e.Name())] = true
		}
	}
	var todo []fonts.Extra
	for _, x := range extras {
		if theirs[strings.ToLower(x.File)] {
			continue
		}
		todo = append(todo, x)
		if !ours[x.File] {
			cur.Files = append(cur.Files, x.File)
		}
	}
	// The list first: a copy cut short is then still known as ours.
	b, err := json.Marshal(cur.Files)
	if err != nil {
		return err
	}
	if err := os.WriteFile(list+".part", b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(list+".part", list); err != nil {
		return err
	}
	for _, x := range todo {
		dst := filepath.Join(dir, x.File)
		if fresh(dst, x.Path) {
			continue
		}
		if err := fonts.CopyFile(x.Path, dst); err != nil {
			return fmt.Errorf("font %s: %w", x.File, err)
		}
	}
	return nil
}

// fresh: dst is a copy of src made since src last changed.
func fresh(dst, src string) bool {
	d, err := os.Stat(dst)
	if err != nil {
		return false
	}
	s, err := os.Stat(src)
	return err == nil && d.Size() == s.Size() && !s.ModTime().After(d.ModTime())
}
