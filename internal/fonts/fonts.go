// Package fonts finds the font sets' fonts, under the font source policy
// (prefs): the host's copy, the one in cellar's font library, or one to
// download. It also manages the library's packs. reconcile, the GUI and
// `cellar fonts` share it.
package fonts

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/prefs"
	"github.com/jing2uo/cellar/internal/runner"
	"github.com/jing2uo/cellar/internal/store"
)

// Face is a resolved font. URL and Size are where Download fetches it from.
type Face struct {
	Family string `json:"family"`
	Path   string `json:"path"`
	URL    string `json:"url,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// ErrMissing means no font fills the role under the current policy.
var ErrMissing = errors.New("font not here")

// LibraryDir holds the fonts cellar downloads, shared by its prefixes.
func LibraryDir() string { return filepath.Join(store.Home(), "fonts") }

// The host's fonts by family, from one fc-list run, kept briefly: a plan
// asks for a couple of hundred.
var host struct {
	sync.Mutex
	at     time.Time
	files  map[string]string            // family -> file, the Regular style when there is one
	styles map[string]map[string]string // family -> style (Bold, Italic, Bold Italic) -> file
}

func hostFonts() map[string]string {
	host.Lock()
	defer host.Unlock()
	return scanHost()
}

// hostStyle finds the host's bold or italic (config.Face.Style) of a family.
func hostStyle(family, style string) (string, bool) {
	host.Lock()
	defer host.Unlock()
	scanHost()
	f, ok := host.styles[family][style]
	return f, ok
}

// Styles lists the files of a family's bold and italics, the host's or the
// library's as the policy goes, sorted. Under library-only a style the
// library lacks still comes from the host: Wine lists the host's anyway.
// Other weights (Light, Medium) are left out, a CJK file being 20 MB.
func Styles(family string) []string {
	files := map[string]string{} // style -> file
	for _, style := range []string{"Bold", "Italic", "Bold Italic"} {
		if f, ok := hostStyle(family, style); ok {
			files[style] = f
		}
	}
	libFirst := prefs.Load().Fonts.Source == prefs.LibraryOnly
	for _, f := range config.StyledFaces(family) {
		p := filepath.Join(LibraryDir(), f.File)
		if _, err := os.Stat(p); err == nil && (libFirst || files[f.Style] == "") {
			files[f.Style] = p
		}
	}
	// A variable font is one file for all its styles.
	regular, _ := File(family)
	var out []string
	for _, f := range files {
		if f != regular && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// styleNames turns fontconfig's style names into config.Face's.
var styleNames = map[string]string{"Bold": "Bold", "Italic": "Italic", "Oblique": "Italic",
	"Bold Italic": "Bold Italic", "Bold Oblique": "Bold Italic", "BoldItalic": "Bold Italic"}

// scanHost is hostFonts with the lock held.
func scanHost() map[string]string {
	if host.files != nil && time.Since(host.at) < 20*time.Second {
		return host.files
	}
	files := map[string]string{}
	regular := map[string]bool{}
	styles := map[string]map[string]string{}
	out, _ := exec.Command("fc-list", "-f", "%{family}\t%{style}\t%{file}\n").Output()
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.SplitN(l, "\t", 3)
		if len(f) != 3 {
			continue
		}
		reg := strings.Contains(","+f[1]+",", ",Regular,")
		style := ""
		for _, s := range strings.Split(f[1], ",") {
			if style = styleNames[s]; style != "" {
				break
			}
		}
		for _, fam := range strings.Split(f[0], ",") {
			if old := styles[fam][style]; style != "" && (old == "" || f[2] < old) {
				if styles[fam] == nil {
					styles[fam] = map[string]string{}
				}
				styles[fam][style] = f[2]
			}
			// Regular over other styles; then the first path, to be stable.
			old, ok := files[fam]
			if !ok || (reg && !regular[fam]) || (reg == regular[fam] && f[2] < old) {
				files[fam], regular[fam] = f[2], reg
			}
		}
	}
	host.files, host.styles, host.at = files, styles, time.Now()
	return files
}

// Rescan drops the kept host font list: the next lookup runs fc-list.
func Rescan() {
	host.Lock()
	host.files = nil
	host.Unlock()
}

// File finds the file of an installed family, by name (fc-match would
// follow host aliases, Debian's "Noto Sans CJK SC" -> "Noto Sans").
func File(family string) (string, error) {
	if f, ok := hostFonts()[family]; ok {
		return f, nil
	}
	return "", fmt.Errorf("font %q: %w", family, ErrMissing)
}

// Resolve finds the font for "<set>.<role>" (cjk.SC) under the policy.
// core's roles are Liberation's; CoreRef turns them into Microsoft's when
// those are chosen.
func Resolve(ref string) (Face, error) {
	id, role, _ := strings.Cut(ref, ".")
	fs := config.FontSetByID(id)
	if fs == nil {
		return Face{}, fmt.Errorf("unknown font set %q", id)
	}
	want, ok := fs.Roles[role]
	if !ok {
		return Face{}, fmt.Errorf("font set %s has no %s font", id, role)
	}
	src := prefs.Load().Fonts.Source
	if src != prefs.LibraryOnly {
		for _, fam := range want.Host {
			if want.Style != "" {
				if f, ok := hostStyle(fam, want.Style); ok {
					return Face{Family: fam, Path: f}, nil
				}
			} else if f, err := File(fam); err == nil {
				return Face{Family: fam, Path: f}, nil
			}
		}
	}
	if want.File != "" {
		f := Face{Family: want.Family, Path: filepath.Join(LibraryDir(), want.File)}
		if _, err := os.Stat(f.Path); err == nil {
			return f, nil
		}
	}
	return Face{}, fmt.Errorf("%s: %w", strings.Join(want.Host, ", "), ErrMissing)
}

// Download fetches a face's file into the library, atomically.
func Download(f Face, log func(string)) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
		return err
	}
	if f.Size > 1<<20 {
		log(fmt.Sprintf("download %s (%.1f MB)", f.URL, float64(f.Size)/1048576))
	}
	resp, err := http.Get(f.URL)
	if err != nil {
		return fmt.Errorf("download %s: %w", filepath.Base(f.Path), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download %s: %s", filepath.Base(f.Path), resp.Status)
	}
	tmp := f.Path + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, resp.Body); err != nil {
		out.Close()
		os.Remove(tmp)
		return fmt.Errorf("download %s: %w", filepath.Base(f.Path), err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, f.Path)
}

// downloadArchive fetches a .tar.gz once and puts the members it wants
// (member -> library path) into the library, each atomically.
func downloadArchive(url string, want map[string]string) error {
	resp, err := http.Get(url)
	if err != nil {
		return fmt.Errorf("download %s: %w", filepath.Base(url), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download %s: %s", filepath.Base(url), resp.Status)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("download %s: %w", filepath.Base(url), err)
	}
	tr := tar.NewReader(gz)
	left := len(want)
	for left > 0 {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("download %s: %w", filepath.Base(url), err)
		}
		dest, ok := want[hdr.Name]
		if !ok {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		tmp := dest + ".part"
		out, err := os.Create(tmp)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			out.Close()
			os.Remove(tmp)
			return fmt.Errorf("download %s: %w", filepath.Base(dest), err)
		}
		if err := out.Close(); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dest); err != nil {
			return err
		}
		left--
	}
	if left > 0 {
		return fmt.Errorf("download %s: %d file(s) not in the archive", filepath.Base(url), left)
	}
	return nil
}

// Status is what a font set uses on this machine. For scripts it is how many
// of the scripts have a font (Have of Total), the rest as for the others.
type Status struct {
	ID     string `json:"id"`
	Family string `json:"family,omitempty"`
	Source string `json:"source"`         // host | runtime | library | missing | scripts
	Pack   string `json:"pack,omitempty"` // the library pack that would fill it
	Have   int    `json:"have,omitempty"`
	Total  int    `json:"total,omitempty"`
}

// CorePack is the pack of the English core fonts a prefix uses: its own
// choice (config.Fonts.Core), else cellar's settings'.
func CorePack(choice string) string {
	if choice == "" {
		choice = prefs.Load().Fonts.Core
	}
	if choice == prefs.CoreMicrosoft {
		return "mscore"
	}
	return "liberation"
}

// CoreRef is the reference ("<set>.<role>") that fills a core role under
// the choice: Liberation's own role, or the Microsoft font standing for
// it. The one not chosen never stands in.
func CoreRef(role, choice string) string {
	if ms, ok := config.MSCoreFor[role]; ok && CorePack(choice) == "mscore" {
		return "mscore." + ms
	}
	return "core." + role
}

// Statuses resolves each choosable set's Primary; core's under the choice
// (a prefix's [fonts] core, "" for cellar's settings).
func Statuses(core string) []Status {
	var out []Status
	for _, fs := range config.FontSets {
		if fs.ID == "scripts" {
			st := Status{ID: fs.ID, Source: "scripts", Pack: "scripts"}
			for _, f := range config.PackFaces("scripts") {
				st.Total++
				if _, err := Resolve("scripts." + strings.TrimSuffix(f.File, "-Regular.ttf")); err == nil {
					st.Have++
				}
			}
			out = append(out, st)
			continue
		}
		st := Status{ID: fs.ID, Pack: fs.Roles[fs.Primary].Pack}
		ref := fs.ID + "." + fs.Primary
		if fs.ID == "core" {
			st.Pack, ref = CorePack(core), CoreRef(fs.Primary, core)
		}
		f, err := Resolve(ref)
		switch {
		case err != nil:
			st.Source = "missing"
		default:
			st.Family, st.Source = f.Family, source(f.Path)
		}
		out = append(out, st)
	}
	return out
}

// source tells the host's fonts (/run/host in a Flatpak) from the ones the
// Flatpak runtime ships and the library's.
func source(path string) string {
	switch {
	case strings.HasPrefix(path, LibraryDir()+"/"):
		return "library"
	case strings.HasPrefix(path, "/usr/share/fonts/") && runner.InFlatpak():
		return "runtime"
	}
	return "host"
}
