// Package store locates prefixes, their config layers and their state on
// disk, in either local mode or packaged (inside a Flatpak) mode.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jing2uo/cellar/internal/config"
)

// PackagedConfig is where a Flatpak wine app ships its cellar.toml. Its
// presence switches cellar into packaged mode.
var PackagedConfig = "/app/share/cellar/cellar.toml" // a var for the tests

// A package's prefix can also be driven from outside the package: Cellar's
// own Flatpak runs the package's cellar (so the package's version reads and
// writes its files) in Cellar's sandbox, pointed at the package by these:
//
//	CELLAR_PACKAGE     the package's /app as seen from here (…/active/files)
//	CELLAR_PACKAGE_ID  its app id, the prefix's name (FLATPAK_ID is Cellar's)
//	CELLAR_HOME        its data directory (~/.var/app/<id>/data/cellar)
//
// That is packaged mode too, External: what needs the package's own sandbox
// (its installer, its apps) is left to the package.
const (
	envPackage   = "CELLAR_PACKAGE"
	envPackageID = "CELLAR_PACKAGE_ID"
)

// External tells whether a package's prefix is driven from outside the
// package. Either variable switches it on, so a half-given pair is an
// error (CheckEnv) rather than cellar's own prefixes quietly.
func External() bool { return os.Getenv(envPackage) != "" || os.Getenv(envPackageID) != "" }

// InPackage tells whether cellar runs inside a FlatPark wine package, as
// its launcher.
func InPackage() bool {
	if External() {
		return false
	}
	_, err := os.Stat(insideConfig())
	return err == nil
}

// insideConfig is PackagedConfig, or CELLAR_INSIDE_CONFIG. That is for
// scripts/e2e-sandboxes.sh only: it plays a package in org.winehq.Wine's
// sandbox, whose /app has no cellar.toml. Nothing else sets it.
func insideConfig() string {
	if v := os.Getenv("CELLAR_INSIDE_CONFIG"); v != "" {
		return v
	}
	return PackagedConfig
}

// Packaged is either: a package's one prefix, no prefix argument.
func Packaged() bool { return External() || InPackage() }

// PackageConfig is the package's own cellar.toml.
func PackageConfig() string {
	if External() {
		return filepath.Join(os.Getenv(envPackage), "share/cellar/cellar.toml")
	}
	return insideConfig()
}

// PackageDir is the package's /app, from where cellar runs.
func PackageDir() string {
	if External() {
		return os.Getenv(envPackage)
	}
	return "/app"
}

// PackageID is the package's app id, which names its prefix.
func PackageID() string {
	if External() {
		return os.Getenv(envPackageID)
	}
	return os.Getenv("FLATPAK_ID")
}

// CheckEnv vets the external mode's variables: all three, or none. Without
// CELLAR_HOME the package's data would be looked for in Cellar's own.
func CheckEnv() error {
	if !External() {
		return nil
	}
	var missing []string
	for _, k := range []string{envPackage, envPackageID, "CELLAR_HOME"} {
		if os.Getenv(k) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("managing a package from outside needs CELLAR_PACKAGE (its /app), CELLAR_PACKAGE_ID (its app id) and CELLAR_HOME (its data directory); missing: %s", strings.Join(missing, ", "))
	}
	if !validName.MatchString(PackageID()) {
		return fmt.Errorf("CELLAR_PACKAGE_ID: bad app id %q", PackageID())
	}
	if _, err := os.Stat(PackageConfig()); err != nil {
		return fmt.Errorf("CELLAR_PACKAGE: %s is not a cellar package (no share/cellar/cellar.toml)", PackageDir())
	}
	return nil
}

// The package prefix's locks (runner/lock.go), in the data directory,
// which both sides see; /tmp is not shared between Flatpak apps. RunLock
// is held by the package's side while it runs wine, OutsideLock by
// Cellar's; GateLock is taken to join either; ApplyLock is the apply
// mutex.
func RunLock() string     { return filepath.Join(Home(), "run.lock") }
func OutsideLock() string { return filepath.Join(Home(), "outside.lock") }
func GateLock() string    { return filepath.Join(Home(), "gate.lock") }
func ApplyLock() string   { return filepath.Join(Home(), "apply.lock") }

// AgentSocket is where the package's running cellar takes wine commands
// from outside (runner.Serve).
func AgentSocket() string { return filepath.Join(Home(), "agent.sock") }

func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

// Home is cellar's data root.
func Home() string {
	if v := os.Getenv("CELLAR_HOME"); v != "" {
		return v
	}
	return filepath.Join(xdg("XDG_DATA_HOME", ".local/share"), "cellar")
}

func RunnersDir() string  { return filepath.Join(Home(), "runners") }
func PrefixesDir() string { return filepath.Join(Home(), "prefixes") }

type Prefix struct {
	Name     string `json:"name"`
	Dir      string `json:"dir"`
	Config   string `json:"config"`
	Pfx      string `json:"wineprefix"`
	Packaged bool   `json:"packaged"`
	// External: a package's prefix opened from outside the package.
	External bool `json:"external,omitempty"`
	// Notes are what opening it did worth telling: a package update merged
	// into the user's cellar.toml, keys the user's changes kept.
	Notes []string `json:"notes,omitempty"`
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// CheckName vets a prefix name: it becomes a directory under the prefixes.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("bad prefix name %q", name)
	}
	return nil
}

// Open finds a prefix by name. In packaged mode there is exactly one prefix
// and name is ignored.
func Open(name string) (*Prefix, error) {
	if Packaged() {
		if err := CheckEnv(); err != nil {
			return nil, err
		}
		dir := Home()
		p := &Prefix{Name: PackageID(), Dir: dir, Config: filepath.Join(dir, "cellar.toml"),
			Pfx: filepath.Join(dir, "pfx"), Packaged: true, External: External()}
		return p, p.syncPackage()
	}
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("bad prefix name %q", name)
	}
	dir := filepath.Join(PrefixesDir(), name)
	p := &Prefix{Name: name, Dir: dir, Config: filepath.Join(dir, "cellar.toml"), Pfx: filepath.Join(dir, "pfx")}
	if _, err := os.Stat(p.Config); err != nil {
		return nil, fmt.Errorf("no prefix %q (%s)", name, p.Config)
	}
	return p, nil
}

func Create(name, runner, locale string, fontSets []string) (*Prefix, error) {
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("bad prefix name %q", name)
	}
	dir := filepath.Join(PrefixesDir(), name)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("prefix %q already exists", name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "cellar.toml"), []byte(config.Template(name, runner, locale, fontSets)), 0o644); err != nil {
		return nil, err
	}
	return Open(name)
}

func List() ([]string, error) {
	ents, err := os.ReadDir(PrefixesDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(PrefixesDir(), e.Name(), "cellar.toml")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func (p *Prefix) Load() (*config.Config, error) {
	c, err := config.Load(p.Config)
	if err != nil {
		return nil, err
	}
	if c.Name == "" {
		c.Name = p.Name
	}
	return c, nil
}

// packageBase is the package's cellar.toml the user's copy last took in.
func (p *Prefix) packageBase() string { return filepath.Join(p.Dir, "package.toml") }

// syncPackage keeps a package's prefix defined by one cellar.toml, the
// user's: the first launch copies the package's in; a package update is
// merged into it key by key (config.MergeUpstream), the user's changes
// winning.
func (p *Prefix) syncPackage() error {
	next, err := os.ReadFile(PackageConfig())
	if err != nil {
		return err
	}
	if _, err := os.Stat(p.Config); err != nil {
		if err := os.MkdirAll(p.Dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p.Config, next, 0o644); err != nil {
			return err
		}
		return os.WriteFile(p.packageBase(), next, 0o644)
	}
	base, err := os.ReadFile(p.packageBase())
	if err != nil {
		base, _ = os.ReadFile(p.Config)
	}
	if bytes.Equal(base, next) {
		return nil
	}
	conflicts, err := config.MergeUpstream(p.Config, base, next)
	if err != nil {
		p.Notes = append(p.Notes, "package update not merged into "+p.Config+": "+err.Error())
		return nil
	}
	for _, k := range conflicts {
		p.Notes = append(p.Notes, fmt.Sprintf("package update changed %s; your own setting of it stays", k))
	}
	return os.WriteFile(p.packageBase(), next, 0o644)
}

func (p *Prefix) RunsDir() string { return filepath.Join(p.Dir, "runs") }

// AppliedConfig is cellar.toml as of the last apply.
func (p *Prefix) AppliedConfig() string { return filepath.Join(p.Dir, "applied.toml") }

// ConfigEdited reports whether cellar.toml differs from the applied copy:
// whether there are edits RevertConfig can undo.
func (p *Prefix) ConfigEdited() bool {
	a, err := os.ReadFile(p.AppliedConfig())
	if err != nil {
		return false
	}
	b, err := os.ReadFile(p.Config)
	return err == nil && !bytes.Equal(a, b)
}

// RevertConfig puts cellar.toml back as it was at the last apply.
func (p *Prefix) RevertConfig() error {
	b, err := os.ReadFile(p.AppliedConfig())
	if err != nil {
		return fmt.Errorf("no applied copy of %s to go back to", p.Config)
	}
	tmp := p.Config + ".revert"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.Config)
}

// State is what the last successful apply did. Registry holds only values
// cellar itself wrote, so a later apply knows what it may delete.
type State struct {
	Hash     string                       `json:"hash"`
	Runner   string                       `json:"runner"`
	Wine     string                       `json:"wine_version"`
	Registry map[string]map[string]string `json:"registry"`
	Fonts    map[string]string            `json:"fonts"`
	Drives   map[string]string            `json:"drives"`
	Install  string                       `json:"install,omitempty"` // fingerprint of the installer last run/unpacked
	// CorePack is the English core fonts' pack applied (mscore or
	// liberation), "" without the core set: what the prefix followed when
	// cellar's settings, not its cellar.toml, chose it.
	CorePack string `json:"core_pack,omitempty"`
	// Addons are the add-ons on when it was applied (gecko, mono): one
	// turned on since needs a wineboot to take it up.
	Addons    []string  `json:"addons,omitempty"`
	AppliedAt time.Time `json:"applied_at"`
}

func (p *Prefix) statePath() string { return filepath.Join(p.Dir, "state.json") }

// State returns the zero State when the prefix was never applied.
func (p *Prefix) State() (*State, error) {
	s := &State{}
	b, err := os.ReadFile(p.statePath())
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(b, s)
}

func (p *Prefix) SaveState(s *State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.statePath())
}

// InitMark, in the WINEPREFIX, stands while cellar's wineboot makes the
// prefix (reconcile.Apply).
const InitMark = ".cellar-init"

// Initialized reports whether wineboot has created the prefix. A wineboot
// cut short (an apply canceled, or killed) may have left system.reg in a
// prefix that is not whole; its InitMark has it made again.
func (p *Prefix) Initialized() bool {
	if _, err := os.Stat(filepath.Join(p.Pfx, InitMark)); err == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(p.Pfx, "system.reg"))
	return err == nil
}
