// Package runner resolves, lists and installs Wine builds.
//
// A runner is a directory with bin/wine (the layout of Kron4ek, Bottles and
// WineHQ builds). Two kinds:
//
//   - "system": the Wine the environment provides. Inside the Flatpak that
//     is org.winehq.Wine installed with flatpak (or a packaged Wine app's
//     base under /app); on the host it is the distribution's or WineHQ's,
//     if any.
//   - downloaded builds under <cellar home>/runners/<name>.
//
// A prefix names one in cellar.toml; an absolute directory works too.
package runner

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jing2uo/cellar/internal/store"
)

type Runner struct {
	Name       string            `json:"name"`
	Dir        string            `json:"dir"`
	Wine       string            `json:"wine"`
	Wineserver string            `json:"wineserver"`
	Env        map[string]string `json:"env,omitempty"` // under the prefix's env (runnerEnv)
	// Follows is the source a follow name stands for (follow.go); Name is
	// then the release it resolved to.
	Follows string `json:"follows,omitempty"`
}

// ErrNone means no runner is available at all; the fix is to download one.
var ErrNone = errors.New("no Wine found: install your distribution's wine (in the Flatpak: flatpak install " + FlatpakWine + "), or download one with `cellar runner available` / `cellar runner install " + defaultSource() + "`")

// FlatpakWine is the org.winehq.Wine branch built on the Flatpak's runtime.
const FlatpakWine = "flathub org.winehq.Wine//stable-26.08"

// defaultSource is the source to suggest: the catalog's default where it
// has a build for this machine, else the first that has one.
func defaultSource() string {
	for _, s := range Sources {
		if s.Default {
			return s.ID
		}
	}
	if len(Sources) == 0 {
		return "<url>"
	}
	return Sources[0].ID
}

func Resolve(name string) (*Runner, error) {
	switch {
	case name == "":
		d, err := Default()
		if err != nil {
			return nil, err
		}
		return Resolve(d)
	case name == "system":
		dirs := systemDirs()
		if len(dirs) == 0 {
			if InFlatpak() {
				return nil, errors.New(`runner "system": no Wine found; flatpak install ` + FlatpakWine + `, or pick a downloaded runner`)
			}
			return nil, errors.New(`runner "system": no Wine installed on this system; pick a downloaded runner instead`)
		}
		return at("system", dirs[0])
	case filepath.IsAbs(name):
		return at(name, name)
	}
	if target, follow, err := Target(name); follow {
		if err != nil {
			return nil, err
		}
		r, err := at(target, filepath.Join(store.RunnersDir(), target))
		if r != nil {
			r.Follows = name
		}
		return r, err
	}
	return at(name, filepath.Join(store.RunnersDir(), name))
}

// wineRoot is where a runner's bin/wine is: the directory itself, or its
// files/ in Proton's layout (GE-Proton, a Steam Proton copied over).
func wineRoot(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "bin", "wine")); err != nil {
		if _, err := os.Stat(filepath.Join(dir, "files", "bin", "wine")); err == nil {
			return filepath.Join(dir, "files")
		}
	}
	return dir
}

func at(name, dir string) (*Runner, error) {
	dir = wineRoot(dir)
	r := &Runner{Name: name, Dir: dir, Wine: filepath.Join(dir, "bin", "wine"), Wineserver: wineserver(dir), Env: runnerEnv(dir)}
	if _, err := os.Stat(r.Wine); err != nil {
		return nil, fmt.Errorf("runner %q: %s missing (have: %s)", name, r.Wine, strings.Join(Names(), ", "))
	}
	return r, nil
}

// wineserver is next to wine in portable builds; Debian keeps it in
// /usr/lib/wine.
func wineserver(dir string) string {
	for _, p := range []string{"bin/wineserver", "lib/wine/wineserver", "lib/wine/wineserver64"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			return filepath.Join(dir, p)
		}
	}
	if p, err := exec.LookPath("wineserver"); err == nil {
		return p
	}
	return filepath.Join(dir, "bin", "wineserver")
}

func (r *Runner) Version() string {
	cmd := exec.Command(r.Wine, "--version")
	cmd.Env = r.Environ("", nil)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// List returns the downloaded runners' names.
func List() []string {
	ents, _ := os.ReadDir(store.RunnersDir())
	var out []string
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(wineRoot(filepath.Join(store.RunnersDir(), e.Name())), "bin", "wine")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Names is every usable runner name: "system" when present, then downloads.
func Names() []string {
	var out []string
	if len(systemDirs()) > 0 {
		out = append(out, "system")
	}
	return append(out, List()...)
}

// Default is what a new prefix gets: the system Wine when there is one,
// else the newest download.
func Default() (string, error) {
	n := Names()
	if len(n) == 0 {
		return "", ErrNone
	}
	if n[0] == "system" {
		return "system", nil
	}
	return n[len(n)-1], nil
}

type Info struct {
	Name     string   `json:"name"`
	Source   string   `json:"source"` // system | downloaded
	Dir      string   `json:"dir"`
	Version  string   `json:"version"`
	Kind     string   `json:"kind"` // wow64 | legacy
	Problems []string `json:"problems,omitempty"`
	Default  bool     `json:"default,omitempty"`
}

// Infos describes every runner. On the host, every system Wine found is
// listed (the first is "system", others by directory).
func Infos() []Info {
	def, _ := Default()
	var out []Info
	add := func(name, src, dir string) {
		r, err := at(name, dir)
		if err != nil {
			return
		}
		k := kindOf(r.Dir) // Proton's files/, where wineRoot found the Wine
		out = append(out, Info{Name: name, Source: src, Dir: dir, Version: r.Version(), Kind: k, Problems: problems(k), Default: name == def})
	}
	for i, d := range systemDirs() {
		name := d
		if i == 0 {
			name = "system"
		}
		add(name, "system", d)
	}
	for _, n := range List() {
		add(n, "downloaded", filepath.Join(store.RunnersDir(), n))
	}
	return out
}

// Command builds a wine invocation against prefix. env is layered over the
// caller's environment; WINEDEBUG defaults to quiet. Pass the prefix's env
// (config.Env, which holds its locale) even for a tool: Wine started under
// another code page puts its own Tahoma and Microsoft Sans Serif font links
// back, over cellar's, and the GUI's own locale is not the prefix's (in the
// Flatpak, LC_CTYPE=C.UTF-8). With the prefix's wineserver in another
// Flatpak instance, the command goes through an agent there (agent.go);
// for a package's prefix, the run lock decides first (lock.go), and a
// package running gets it through its agent.
func (r *Runner) Command(prefix string, env map[string]string, args ...string) *exec.Cmd {
	return r.command(r.Wine, "wine", prefix, env, args)
}

func (r *Runner) command(bin, tool, prefix string, env map[string]string, args []string) *exec.Cmd {
	cmd := exec.Command(bin, args...)
	cmd.Env = r.Environ(prefix, env)
	how, err := routeOf(prefix)
	switch {
	case err != nil:
		cmd.Err = fmt.Errorf("run lock: %w", err)
	case how == routePackage:
		// The agent runs its own wine (tool), in its own environment, the
		// prefix's [env] as it reads cellar.toml (crossCommand).
		if self, err := os.Executable(); err == nil {
			cmd.Path = self
			cmd.Args = append([]string{self, ProxyCommand, "--agent", store.AgentSocket(), tool}, args...)
		} else {
			cmd.Err = err
		}
	case serverOwner(prefix) == foreignServer:
		if self, err := os.Executable(); err == nil {
			cmd.Path, cmd.Args = self, append([]string{self, ProxyCommand, bin}, args...)
		}
	default:
		inherit(cmd, prefix) // run here: it holds the run lock as long as it lives
	}
	return cmd
}

// Server runs wineserver with args (-w waits for it to exit, -k kills it).
// For a package running, -w waits for the package to be done with wine,
// the rest goes to its agent.
func (r *Runner) Server(prefix string, args ...string) error {
	how, err := routeOf(prefix)
	if err != nil {
		return err
	}
	if how == routePackage {
		if len(args) == 1 && args[0] == "-w" {
			for PackageRunning() {
				time.Sleep(200 * time.Millisecond)
			}
			return nil
		}
		if out, err := r.command(r.Wineserver, "wineserver", prefix, nil, args).CombinedOutput(); err != nil {
			return cmdError("wineserver", err, out)
		}
		return nil
	}
	cmd := exec.Command(r.Wineserver, args...)
	cmd.Env = r.Environ(prefix, nil)
	inherit(cmd, prefix)
	return cmd.Run()
}

// Kill ends every process in the prefix and waits for its wineserver to go.
// wineboot -k asks the server itself (-s: the desktop process too), through
// an agent for a server in another flatpak instance. wineserver -k signals
// the pid holding the server's lock, which such a server keeps out of
// sight, so it is left out then; with no agent there it fails and ends
// nothing.
func (r *Runner) Kill(prefix string, env map[string]string) error {
	if !ServerUp(prefix) {
		return nil
	}
	how, err := routeOf(prefix)
	if err != nil {
		return err
	}
	if how == routePackage || serverOwner(prefix) == foreignServer {
		if out, err := r.Command(prefix, env, "wineboot", "-k", "-s").CombinedOutput(); err != nil {
			return cmdError("wineboot -k", err, out)
		}
	} else {
		r.Command(prefix, env, "wineboot", "-k", "-s").Run()
		r.Server(prefix, "-k")
	}
	r.Server(prefix, "-w")
	return nil
}

// ServerUp tells whether a wineserver serves the prefix: its socket is in
// /tmp/.wine-<uid>/server-<dev>-<inode>, as Wine names it. From outside a
// package, the package's server is not in sight: its running is.
func ServerUp(prefix string) bool {
	if serverUpHere(prefix) {
		return true
	}
	if s := sessionFor(prefix); s != nil && s.role == outside {
		return PackageRunning()
	}
	return false
}

// serverUpHere: a server whose socket is in this /tmp.
func serverUpHere(prefix string) bool {
	dir := serverDir(prefix)
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "socket"))
	return err == nil
}

// Environ is the environment for the runner's programs in prefix: the
// caller's, the runner's own, then env. An empty prefix leaves WINEPREFIX
// as it is.
func (r *Runner) Environ(prefix string, env map[string]string) []string {
	m := map[string]string{"WINEDEBUG": "-all"}
	for k, v := range r.Env {
		m[k] = v
	}
	for k, v := range env {
		m[k] = v
	}
	if prefix != "" {
		m["WINEPREFIX"] = prefix
	}
	out := make([]string, 0, len(os.Environ())+len(m))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := m[k]; !ok {
			out = append(out, kv)
		}
	}
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}

// SevenZip finds 7-Zip: 7zz is 7-Zip's own Linux build, 7z Debian's 7zip
// or p7zip.
func SevenZip() (string, error) {
	for _, n := range []string{"7zz", "7z"} {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", errors.New("7-Zip not found: install 7zip (7zz) or p7zip (7z)")
}

const winetricksURL = "https://raw.githubusercontent.com/Winetricks/winetricks/master/src/winetricks"

// Winetricks finds winetricks: the system's (a packaged Wine app's base
// ships one), else a copy cellar downloads once into its data dir.
func Winetricks() (string, error) {
	if p, err := exec.LookPath("winetricks"); err == nil {
		return p, nil
	}
	p := filepath.Join(store.Home(), "tools", "winetricks")
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	resp, err := http.Get(winetricksURL)
	if err != nil {
		return "", fmt.Errorf("download winetricks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("download winetricks: %s", resp.Status)
	}
	if err := writeFile(p, resp.Body, 0o755); err != nil {
		return "", err
	}
	return p, nil
}
