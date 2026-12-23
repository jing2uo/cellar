package packages

import (
	"os"
	"path/filepath"
	"slices"

	"github.com/jing2uo/cellar/internal/cleanup"
	"github.com/jing2uo/cellar/internal/config"
)

// CleanCommand is cellar's hidden command that Clean and CleanScan run.
const CleanCommand = "__clean"

// CleanScan lists what the prefix's clean-up would remove. Temp files and
// run records are the same for every version of cellar, so this and Clean
// run self, Cellar's own binary, pointed at the package as its own cellar
// would be: packages with a cellar from before the clean-up have it too.
// The locks are those of any command from outside.
func (p *Package) CleanScan(self string) ([]cleanup.Item, error) {
	out := []cleanup.Item{}
	return out, p.runWith(self, &out, nil, CleanCommand)
}

// Clean removes the kinds, and returns what it removed.
func (p *Package) Clean(self string, kinds []string) ([]cleanup.Item, error) {
	out := []cleanup.Item{}
	if len(kinds) == 0 {
		return out, nil
	}
	return out, p.runWith(self, &out, nil, append([]string{CleanCommand}, kinds...)...)
}

// Restore is what putting a package's settings back as installed changes.
type Restore struct {
	Changes []config.Difference `json:"changes"`
	// Fonts: the fonts shared from Cellar's library are taken back.
	Fonts bool `json:"fonts"`
	// Kept are the dependencies that leave the list but stay installed:
	// winetricks cannot remove them.
	Kept []string `json:"kept"`
}

// packageConfig is the cellar.toml the package ships.
func (p *Package) packageConfig() ([]byte, error) {
	return os.ReadFile(filepath.Join(p.Files, "share", "cellar", "cellar.toml"))
}

// PlanRestore compares the user's cellar.toml with the package's.
func (p *Package) PlanRestore() (*Restore, error) {
	// Asked first, its cellar merges a package update in: what an update
	// brought is then no change of the user's.
	deps, err := p.Deps()
	if err != nil {
		return nil, err
	}
	then, err := p.packageConfig()
	if err != nil {
		return nil, err
	}
	now, err := os.ReadFile(p.Config())
	if err != nil {
		return nil, err
	}
	r := &Restore{Kept: []string{}}
	if r.Changes, err = config.Diff(now, then); err != nil {
		return nil, err
	}
	want, err := config.DependenciesOf(then)
	if err != nil {
		return nil, err
	}
	for _, v := range deps.Want {
		if !slices.Contains(want, v) && slices.Contains(deps.Installed, v) {
			r.Kept = append(r.Kept, v)
		}
	}
	sh, err := p.SharedFonts()
	r.Fonts = sh.On
	return r, err
}

// Restore puts the package's own cellar.toml in place of the user's and
// takes back the fonts shared with it; the page applies after.
func (p *Package) Restore() error {
	b, err := p.packageConfig()
	if err != nil {
		return err
	}
	if err := p.SaveConfig(string(b)); err != nil {
		return err
	}
	return p.ShareFonts(false, nil)
}
