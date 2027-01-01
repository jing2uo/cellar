package runner

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ulikunitz/xz"

	"github.com/jing2uo/cellar/internal/store"
)

// A prefix with patched_dlls runs its runner with those DLLs over it: fixes upstream Wine lacks, built from the source of the same Wine release
// (jing2uo/wine-patch builds them for the one Flathub ships). They come
// from a library, as fonts do, put there by hand or by AddPatches:
//
//	<cellar home>/patches/<wine version>/{i386,x86_64}-windows/*.dll
//
// A runner takes those of its own version, so prefixes on different Wines
// each get theirs.
//
// A package may ship its own, in share/cellar/patches; the user's library
// goes first.
//
// They cannot go into the prefix. Wine takes the DLLs it brings (ntdll and
// kernelbase among them) from the directory its own ntdll.so is in; the
// copies in system32 only stand in for them. So patching makes an overlay
// runner: links to the runner's files, the patched DLLs in place of its
// own, and real copies of the few files Wine locates itself by. The runner
// is not changed, prefixes without patched_dlls go on using it as it is,
// and an overlay costs a few MB.
//
// Patched DLLs fit one Wine version, and upstream's Wine only (Upstream):
// other builds number their system calls differently, which ntdll.dll and
// ntdll.so have to agree on. One the library does not have
// for the runner's version is left out and the plan warns.

const unixDir = "lib/wine/x86_64-unix"

// patchArches are the library's directories, by PE machine type.
var patchArches = map[uint16]string{0x014c: "i386-windows", 0x8664: "x86_64-windows"}

// PatchLibrary is where patched DLLs are put, a directory per Wine version.
func PatchLibrary() string { return filepath.Join(store.Home(), "patches") }

func overlaysDir() string { return filepath.Join(store.Home(), "patched") }

// PackagePatches is where a package whose files are in dir (its /app) ships
// patched DLLs.
func PackagePatches(dir string) string { return filepath.Join(dir, "share/cellar/patches") }

// PatchDirs are where patched DLLs are taken from: the first that has any
// for a Wine version gives all of them.
func PatchDirs() []string {
	dirs := []string{PatchLibrary()}
	if store.Packaged() {
		dirs = append(dirs, PackagePatches(store.PackageDir()))
	}
	return dirs
}

// PatchSet is the library's DLLs for one Wine version.
type PatchSet struct {
	Wine  string   `json:"wine"`
	Dir   string   `json:"dir"`
	Files []string `json:"files"` // i386-windows/ntdll.dll, ...
	// Wrong are files that lie there but are not for there: not used.
	Wrong []WrongPatch `json:"wrong,omitempty"`
}

// WrongPatch is a file in the wrong place of the library. Wine is the
// version it says it is for, when that is what is wrong.
type WrongPatch struct {
	File   string `json:"file"`
	Wine   string `json:"wine,omitempty"`
	Reason string `json:"reason"`
}

var wineVersionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)+(-rc[0-9]+)?$`)

// Patches lists what a library directory holds, by Wine version.
func Patches(library string) []PatchSet {
	out := []PatchSet{}
	ents, _ := os.ReadDir(library)
	for _, e := range ents {
		if !wineVersionRe.MatchString(e.Name()) {
			continue
		}
		s := PatchSet{Wine: e.Name(), Dir: filepath.Join(library, e.Name())}
		for _, arch := range patchArches {
			m, _ := filepath.Glob(filepath.Join(s.Dir, arch, "*"))
			for _, f := range m {
				if fi, err := os.Stat(f); err != nil || !fi.Mode().IsRegular() || filepath.Base(f)[0] == '.' {
					continue
				}
				file := filepath.Join(arch, filepath.Base(f))
				switch is, wine, err := readPatch(f); {
				case err != nil:
					s.Wrong = append(s.Wrong, WrongPatch{File: file, Reason: err.Error()})
				case is != arch:
					s.Wrong = append(s.Wrong, WrongPatch{File: file, Reason: "belongs in " + is})
				case wine != "" && wine != s.Wine:
					s.Wrong = append(s.Wrong, WrongPatch{File: file, Wine: wine, Reason: "built for Wine " + wine})
				default:
					s.Files = append(s.Files, file)
				}
			}
		}
		if len(s.Files)+len(s.Wrong) > 0 {
			slices.Sort(s.Files)
			slices.SortFunc(s.Wrong, func(a, b WrongPatch) int { return strings.Compare(a.File, b.File) })
			out = append(out, s)
		}
	}
	return out
}

// PatchesFor is the first of dirs' sets for a Wine version, nil for none.
func PatchesFor(wine string, dirs []string) *PatchSet {
	for _, d := range dirs {
		for _, s := range Patches(d) {
			if s.Wine == wine {
				return &s
			}
		}
	}
	return nil
}

// UnknownWineError: DLLs that do not say which Wine they were built for.
type UnknownWineError struct{ Names []string }

func (e *UnknownWineError) Error() string {
	return fmt.Sprintf("%s: the Wine version built for is not in the file and has to be given (like 11.0)", strings.Join(e.Names, ", "))
}

// AddPatches copies patched DLLs into a library directory, each under the
// Wine version it says it is for (readPatch); wine is the version of those
// that do not say, and without it they are an UnknownWineError. A
// wine-patch release archive stands for the DLLs in it; no other archive is
// taken. A DLL of the same name there is replaced. It gives what it added,
// by Wine version; nothing is added unless every file is good.
func AddPatches(library string, files []string, wine string) ([]PatchSet, error) {
	if wine != "" && !wineVersionRe.MatchString(wine) {
		return nil, fmt.Errorf("Wine version %q: want one like 11.0", wine)
	}
	if err := os.MkdirAll(library, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(library, ".add-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	var dlls []string
	for i, f := range files {
		if !strings.HasSuffix(f, ".tar.xz") {
			dlls = append(dlls, f)
			continue
		}
		in, err := unpackPatches(f, filepath.Join(tmp, fmt.Sprint(i)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		dlls = append(dlls, in...)
	}
	from := map[string]string{} // <version>/<arch>/<name> -> file
	unknown := &UnknownWineError{}
	for _, f := range dlls {
		arch, v, err := readPatch(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		name := strings.ToLower(filepath.Base(f))
		if v == "" {
			v = wine
		}
		if v == "" {
			if !slices.Contains(unknown.Names, name) {
				unknown.Names = append(unknown.Names, name)
			}
			continue
		}
		from[filepath.Join(v, arch, name)] = f
	}
	if len(unknown.Names) > 0 {
		return nil, unknown
	}
	added := []PatchSet{}
	for to, f := range from {
		in, err := os.Open(f)
		if err != nil {
			return nil, err
		}
		part := filepath.Join(tmp, "part")
		err = writeFile(part, in, 0o644)
		in.Close()
		if err != nil {
			return nil, err
		}
		dst := filepath.Join(library, to)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(part, dst); err != nil {
			return nil, err
		}
		v, file, _ := strings.Cut(to, "/")
		i := slices.IndexFunc(added, func(s PatchSet) bool { return s.Wine == v })
		if i < 0 {
			i = len(added)
			added = append(added, PatchSet{Wine: v, Dir: filepath.Join(library, v)})
		}
		added[i].Files = append(added[i].Files, file)
	}
	for _, s := range added {
		slices.Sort(s.Files)
	}
	slices.SortFunc(added, func(a, b PatchSet) int { return strings.Compare(a.Wine, b.Wine) })
	return added, nil
}

// readPatch vets a DLL for the library: the directory it goes in, and the
// Wine version it was built for, "" when it does not say. Wine marks the
// modules it builds after the DOS header, and loads one without the mark
// (Windows' own) as native, not in place of its own; wine-patch adds the
// version after the mark, which has none.
func readPatch(file string) (arch, wine string, err error) {
	f, err := os.Open(file)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	var dos [0x80]byte
	if _, err := io.ReadFull(f, dos[:]); err != nil || string(dos[:2]) != "MZ" {
		return "", "", errors.New("not a Windows DLL")
	}
	if !bytes.HasPrefix(dos[0x40:], []byte("Wine builtin DLL")) {
		return "", "", errors.New("not a DLL built by Wine")
	}
	at := int64(binary.LittleEndian.Uint32(dos[0x3c:]))
	var pe [6]byte
	if _, err := f.ReadAt(pe[:], at); err != nil || string(pe[:4]) != "PE\x00\x00" {
		return "", "", errors.New("not a Windows DLL")
	}
	arch, ok := patchArches[binary.LittleEndian.Uint16(pe[4:])]
	if !ok {
		return "", "", errors.New("for neither i386 nor x86_64")
	}
	if at >= int64(len(dos)) {
		stamp, _, _ := bytes.Cut(dos[0x60:], []byte{0})
		if v, ok := strings.CutPrefix(string(stamp), "For Wine "); ok && wineVersionRe.MatchString(v) {
			wine = v
		}
	}
	return arch, wine, nil
}

// unpackPatches unpacks a wine-patch release archive into dir and lists its
// DLLs, which are in <top>/{i386,x86_64}-windows/ and nowhere else.
func unpackPatches(archive, dir string) ([]string, error) {
	if !strings.HasPrefix(filepath.Base(archive), "wine-patch-") {
		return nil, errors.New("not a wine-patch release archive; unpack others and add their DLLs")
	}
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body, err := xz.NewReader(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	top, err := untar(context.Background(), tar.NewReader(body), dir)
	if err != nil {
		return nil, err
	}
	var dlls []string
	for _, arch := range patchArches {
		m, _ := filepath.Glob(filepath.Join(dir, top, arch, "*"))
		dlls = append(dlls, m...)
	}
	if len(dlls) == 0 {
		return nil, errors.New("not a wine-patch release archive")
	}
	return dlls, nil
}

// patchable gives the Wine version patched DLLs have to be for, or why the
// runner takes none.
func (r *Runner) patchable() (string, error) {
	if ntdll, _ := nativeNTDLL(r.Dir); filepath.Base(filepath.Dir(ntdll)) == "aarch64-unix" {
		return "", errors.New("patched DLLs are not supported for native aarch64 Wine")
	}
	upstream := flatpakWine(r.Dir) || r.Dir == "/app"
	if s, err := source(sourceOf(r.Name)); err == nil && s.Upstream {
		upstream = true
	}
	if _, err := os.Stat(filepath.Join(r.Dir, unixDir, "ntdll.so")); err != nil || !upstream {
		return "", errors.New("the runner is not upstream Wine (org.winehq.Wine from Flathub, or kron4ek-wow64)")
	}
	out := r.Version()
	v, ok := strings.CutPrefix(out, "wine-")
	if !ok || !wineVersionRe.MatchString(v) {
		return "", fmt.Errorf("the runner is not upstream Wine (%q)", out)
	}
	return v, nil
}

// wanted narrows a set to the DLLs named; missing are the names it lacks.
func (s *PatchSet) wanted(names []string) (set *PatchSet, missing []string) {
	set = &PatchSet{}
	if s != nil {
		set.Wine, set.Dir = s.Wine, s.Dir
	}
	for _, n := range names {
		found := false
		if s != nil {
			for _, f := range s.Files {
				if strings.EqualFold(filepath.Base(f), n) && !slices.Contains(set.Files, f) {
					set.Files, found = append(set.Files, f), true
				}
			}
		}
		if !found && !slices.Contains(missing, n) {
			missing = append(missing, n)
		}
	}
	slices.Sort(set.Files)
	return set, missing
}

// PatchProblem is why r runs without some of the DLLs named, nil when it
// has them all.
func (r *Runner) PatchProblem(names []string) error {
	wine, err := r.patchable()
	if err != nil {
		return err
	}
	set := PatchesFor(wine, PatchDirs())
	if _, missing := set.wanted(names); len(missing) > 0 {
		if set != nil {
			for _, w := range set.Wrong {
				if slices.ContainsFunc(missing, func(n string) bool { return strings.EqualFold(n, filepath.Base(w.File)) }) {
					return fmt.Errorf("%s: %s", filepath.Join(set.Dir, w.File), w.Reason)
				}
			}
		}
		return fmt.Errorf("%s: not in %s", strings.Join(missing, ", "), filepath.Join(PatchLibrary(), wine))
	}
	return nil
}

// TakesPatches tells whether patched DLLs can go over r at all.
func (r *Runner) TakesPatches() bool { _, err := r.patchable(); return err == nil }

// patched is r with the DLLs named over it, or r itself where the library
// has none of them for its Wine.
func (r *Runner) patched(names []string) (*Runner, error) {
	wine, err := r.patchable()
	if err != nil {
		return r, nil
	}
	set, _ := PatchesFor(wine, PatchDirs()).wanted(names)
	if len(set.Files) == 0 {
		return r, nil
	}
	dir, id, err := overlay(r.Dir, set)
	if err != nil {
		return nil, fmt.Errorf("patched runner: %w", err)
	}
	p := *r
	p.Name = r.Name + "+patched-" + id // other DLLs: another runner, so the prefix is updated
	p.Dir, p.Wine, p.Wineserver = dir, filepath.Join(dir, "bin", "wine"), wineserver(dir)
	return &p, nil
}

// overlayCopies are what Wine finds its other files by, links resolved.
var overlayCopies = []string{"bin/wine", unixDir + "/ntdll.so", unixDir + "/wine", unixDir + "/wine-preloader"}

// overlay makes, once, the runner directory that is base with set's DLLs;
// id stands for the DLLs' contents. Its name covers those, where base
// really is and the files copied from it: a base updated in place (flatpak
// update) or a changed DLL gets a new one, and one in use never changes.
func overlay(base string, set *PatchSet) (dir, id string, err error) {
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return "", "", err
	}
	copies := map[string][]byte{}
	h := sha256.New()
	take := func(f string, b []byte) {
		copies[f] = b
		fmt.Fprintf(h, "%s %d\n", f, len(b))
		h.Write(b)
	}
	for _, f := range set.Files {
		b, err := os.ReadFile(filepath.Join(set.Dir, f))
		if err != nil {
			return "", "", err
		}
		take(filepath.Join("lib/wine", f), b)
	}
	id = hex.EncodeToString(h.Sum(nil))[:8]
	fmt.Fprintf(h, "%s\n", base)
	for _, f := range overlayCopies {
		b, err := os.ReadFile(filepath.Join(base, f))
		if errors.Is(err, os.ErrNotExist) {
			continue // no preloader in some builds
		}
		if err != nil {
			return "", "", err
		}
		take(f, b)
	}
	dir = filepath.Join(overlaysDir(), set.Wine+"-"+hex.EncodeToString(h.Sum(nil))[:16])
	if _, err := os.Stat(dir); err == nil {
		return dir, id, nil
	}
	if err := os.MkdirAll(overlaysDir(), 0o755); err != nil {
		return "", "", err
	}
	pruneOverlays()
	tmp, err := os.MkdirTemp(overlaysDir(), ".new-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tmp)

	if err := linkAll(base, tmp, "bin", "lib"); err != nil {
		return "", "", err
	}
	if err := linkAll(filepath.Join(base, "bin"), filepath.Join(tmp, "bin")); err != nil {
		return "", "", err
	}
	if err := linkAll(filepath.Join(base, "lib"), filepath.Join(tmp, "lib"), "wine"); err != nil {
		return "", "", err
	}
	arches, err := os.ReadDir(filepath.Join(base, "lib/wine"))
	if err != nil {
		return "", "", err
	}
	for _, a := range arches {
		sub := filepath.Join("lib/wine", a.Name())
		if err := linkAll(filepath.Join(base, sub), filepath.Join(tmp, sub)); err != nil {
			return "", "", err
		}
	}
	for f, b := range copies {
		dst := filepath.Join(tmp, f)
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		if err := os.WriteFile(dst, b, 0o755); err != nil {
			return "", "", err
		}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another cellar was first.
		if _, serr := os.Stat(dir); serr != nil {
			return "", "", err
		}
	}
	return dir, id, nil
}

// linkAll makes dst a directory of links to what src holds, except skip. A
// relative link (bin/wineboot -> wine) is made again as it is: Wine's
// tools start the wine beside them.
func linkAll(src, dst string, skip ...string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
next:
	for _, e := range ents {
		for _, s := range skip {
			if e.Name() == s {
				continue next
			}
		}
		target := filepath.Join(src, e.Name())
		if l, err := os.Readlink(target); err == nil && !strings.Contains(l, "/") {
			target = l
		}
		if err := os.Symlink(target, filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// pruneOverlays removes the overlays whose runner is gone (updated or
// deleted). In a package it leaves them alone: one made from outside the
// package links to paths that only exist there, and the other way round.
func pruneOverlays() {
	if store.Packaged() {
		return
	}
	ents, _ := os.ReadDir(overlaysDir())
	for _, e := range ents {
		dir := filepath.Join(overlaysDir(), e.Name())
		if strings.HasPrefix(e.Name(), ".") {
			continue // one being made
		}
		if _, err := os.Stat(filepath.Join(dir, "share")); errors.Is(err, os.ErrNotExist) {
			os.RemoveAll(dir)
		}
	}
}
