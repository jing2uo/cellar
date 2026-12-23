// Package cleanup removes what a prefix gathers and nothing needs: Wine
// builtins an earlier Wine left (reconcile.StaleBuiltins), the Windows
// temp directories, and the run records. It runs only when asked: Scan
// says what there is, Clean removes the kinds picked, as Scan found them.
//
// The download cache winetricks keeps is Cellar's, not a prefix's
// (WinetricksCache).
package cleanup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jing2uo/cellar/internal/launch"
	"github.com/jing2uo/cellar/internal/reconcile"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
)

// Kind is one sort of thing a clean-up removes.
type Kind string

const (
	Stale Kind = "stale" // builtins an earlier Wine left in system32 / syswow64
	Temp  Kind = "temp"  // the contents of the Windows temp directories
	Runs  Kind = "runs"  // the finished runs' records (logs)
)

// Kinds are all of them, in the order they are listed.
var Kinds = []Kind{Stale, Temp, Runs}

// Item is what a clean-up of one kind removes.
type Item struct {
	Kind  Kind  `json:"kind"`
	Bytes int64 `json:"bytes"`
	// Paths are what goes, as shown: Windows paths for files in the
	// prefix (a temp directory's entries, not each file in them), run ids
	// for runs.
	Paths []string `json:"paths"`
	// Busy: programs run in the prefix, and this kind waits for them to
	// end (the temp files may be theirs).
	Busy bool `json:"busy,omitempty"`

	files []string // what Paths stand for, on the disk
}

// ErrBusy: a kind that needs the prefix idle was asked for while programs
// run in it.
var ErrBusy = errors.New("programs are running in the prefix; end them first")

// Scan lists what each kind would remove; a kind with nothing to remove is
// listed empty, and one that cannot be told for a package from outside it is
// left out. Without a runner (r nil: none found for the prefix) the
// stale builtins cannot be told, and that kind is listed empty.
func Scan(p *store.Prefix, r *runner.Runner) []Item {
	busy := runner.ServerUp(p.Pfx)
	win := filepath.Join(p.Pfx, "drive_c", "windows")
	var out []Item
	for _, k := range Kinds {
		if k == Stale && p.External {
			continue // from outside a package its Wine is not known
		}
		it := Item{Kind: k, Paths: []string{}}
		switch k {
		case Stale:
			if r == nil {
				break
			}
			for _, f := range reconcile.StaleBuiltins(p.Pfx, r) {
				path := filepath.Join(win, filepath.FromSlash(f))
				it.files = append(it.files, path)
				it.Paths = append(it.Paths, `C:\windows\`+strings.ReplaceAll(f, "/", `\`))
				it.Bytes += size(path)
			}
		case Temp:
			it.Busy = busy
			for _, dir := range tempDirs(p.Pfx) {
				ents, _ := os.ReadDir(dir)
				for _, e := range ents {
					path := filepath.Join(dir, e.Name())
					it.files = append(it.files, path)
					it.Paths = append(it.Paths, winPath(p.Pfx, path))
					it.Bytes += size(path)
				}
			}
		case Runs:
			runs, _ := launch.Runs(p)
			for _, m := range runs {
				path := filepath.Join(p.RunsDir(), m.ID)
				it.files = append(it.files, path)
				it.Paths = append(it.Paths, m.ID)
				it.Bytes += size(path)
			}
		}
		out = append(out, it)
	}
	return out
}

// Clean removes the kinds asked for, as a Scan now finds them, and returns
// what it removed. A kind that waits for the prefix to be idle gives
// ErrBusy, before anything is removed.
func Clean(p *store.Prefix, r *runner.Runner, kinds []Kind) ([]Item, error) {
	release, err := runner.Maintain(p.Pfx) // not under an apply
	if err != nil {
		return nil, err
	}
	defer release()
	if p.External {
		// The app, started now, waits until this is done; one that runs
		// already shows as busy.
		if err := runner.Hold(p.Pfx); err != nil {
			return nil, err
		}
	}
	var done []Item
	for _, it := range Scan(p, r) {
		if !slices.Contains(kinds, it.Kind) {
			continue
		}
		if it.Busy && len(it.files) > 0 {
			return nil, ErrBusy
		}
		done = append(done, it)
	}
	for _, it := range done {
		for _, f := range it.files {
			if err := os.RemoveAll(f); err != nil {
				return done, err
			}
		}
	}
	return done, nil
}

// tempDirs are the prefix's Windows temp directories: each user's
// AppData\Local\Temp, and C:\windows\temp.
func tempDirs(pfx string) []string {
	dirs, _ := filepath.Glob(filepath.Join(pfx, "drive_c", "users", "*", "AppData", "Local", "Temp"))
	dirs = append(dirs, filepath.Join(pfx, "drive_c", "windows", "temp"))
	var out []string
	for _, d := range dirs {
		// A link out of the prefix (a user dir Wine links to the host's)
		// is not the prefix's to empty.
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// winPath is a path under the prefix's drive_c as Windows writes it.
func winPath(pfx, path string) string {
	rel, err := filepath.Rel(filepath.Join(pfx, "drive_c"), path)
	if err != nil {
		return path
	}
	return `C:\` + strings.ReplaceAll(filepath.ToSlash(rel), "/", `\`)
}

// size is the bytes under path, links not followed.
func size(path string) int64 {
	var n int64
	filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// WinetricksCache is where winetricks keeps what it downloads (W_CACHE's
// default): Cellar's, shared by every prefix. "" when unknown.
func WinetricksCache() string {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "winetricks")
}

// ClearCache empties the winetricks cache; a verb downloads again what it
// needs next time.
func ClearCache() error {
	d := WinetricksCache()
	if d == "" {
		return nil
	}
	ents, err := os.ReadDir(d)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(d, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
