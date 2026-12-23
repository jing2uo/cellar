// Package prefs is cellar's own settings, as opposed to a prefix's: one
// settings.toml per cellar home (the manager's, or each package's), what
// the GUI's settings page and `cellar fonts policy` edit.
package prefs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/pelletier/go-toml/v2"

	"github.com/jing2uo/cellar/internal/store"
	"github.com/jing2uo/cellar/locales"
)

// Font sources: where the font sets' fonts may come from.
const (
	HostFirst   = "host-first"   // the host's, else the library's
	LibraryOnly = "library-only" // only the library's: the same on every machine
)

// English core fonts, one or the other: the metric-compatible Liberation
// fonts standing in by name (the default: nothing to download, the Flatpak
// runtime has them), or Microsoft's own (Core fonts for the Web, the
// mscore pack). WPF needs a real Arial: it falls back to it by name and
// does not read substitutes. A prefix may choose for itself ([fonts] core
// in its cellar.toml); this is the choice for the ones that do not.
const (
	CoreLiberation = "liberation"
	CoreMicrosoft  = "microsoft"
)

// UI choices for the GUI; "" follows the system.
const (
	ThemeLight = "light"
	ThemeDark  = "dark"
)

type Prefs struct {
	Fonts   Fonts   `toml:"fonts" json:"fonts"`
	UI      UI      `toml:"ui" json:"ui"`
	Runners Runners `toml:"runners" json:"runners"`
}

type Runners struct {
	// AutoUpdate: when the GUI starts, download the newest release of every
	// source a prefix follows (runner = "soda"). Off, they come in by hand.
	AutoUpdate bool `toml:"auto_update,omitempty" json:"auto_update"`
}

type UI struct {
	Language string `toml:"language,omitempty" json:"language"` // "" | en | a locale file's code (locales.Codes)
	Theme    string `toml:"theme,omitempty" json:"theme"`       // "" | light | dark
	// Order is the sidebar's order, as dragged: prefixes by name, FlatPark
	// apps as "pkg:<app id>", each group sorted by it on its own; those not
	// in it follow, by name.
	Order []string `toml:"order,omitempty" json:"order"`
	// AppOrder is each prefix's apps in their dragged order, by prefix
	// name; apps not in it follow, in cellar.toml's order.
	AppOrder map[string][]string `toml:"app_order,omitempty" json:"app_order"`
	// AppView is how a prefix's page shows its apps: "" cards, list rows.
	AppView string `toml:"app_view,omitempty" json:"app_view"`
	// Icons is each prefix's sidebar icon, by prefix name: an emoji, or
	// "app:<id>" for the icon of one of its apps. A prefix not in it, or
	// whose app is gone or has no icon, shows the GUI's default emoji.
	Icons map[string]string `toml:"icons,omitempty" json:"icons"`
}

// AppIcon is the prefix of an Icons value naming one of the prefix's apps.
const AppIcon = "app:"

// App views: cards side by side (the default) or a list of rows.
const (
	ViewCards = ""
	ViewList  = "list"
)

type Fonts struct {
	Source string `toml:"source" json:"source"`
	Core   string `toml:"core,omitempty" json:"core"`
}

func path() string { return filepath.Join(store.Home(), "settings.toml") }

// Load reads the settings, filling in defaults. Nothing is ever downloaded
// on its own: the library is filled in the settings or with cellar fonts get.
func Load() Prefs {
	p := Prefs{}
	if b, err := os.ReadFile(path()); err == nil {
		toml.Unmarshal(b, &p)
	}
	switch p.Fonts.Source {
	case HostFirst, LibraryOnly:
	default:
		p.Fonts.Source = HostFirst
	}
	if p.Fonts.Core != CoreMicrosoft {
		p.Fonts.Core = CoreLiberation
	}
	if p.UI.Language != "" && !slices.Contains(locales.Codes(), p.UI.Language) {
		p.UI.Language = ""
	}
	if p.UI.Theme != ThemeLight && p.UI.Theme != ThemeDark {
		p.UI.Theme = ""
	}
	if p.UI.AppView != ViewList {
		p.UI.AppView = ViewCards
	}
	return p
}

func Save(p Prefs) error {
	switch p.Fonts.Source {
	case HostFirst, LibraryOnly:
	default:
		return fmt.Errorf("font source %q (want %s or %s)", p.Fonts.Source, HostFirst, LibraryOnly)
	}
	switch p.Fonts.Core {
	case "", CoreLiberation, CoreMicrosoft:
	default:
		return fmt.Errorf("core fonts %q (want %s or %s)", p.Fonts.Core, CoreLiberation, CoreMicrosoft)
	}
	if p.UI.Language != "" && !slices.Contains(locales.Codes(), p.UI.Language) {
		return fmt.Errorf("language %q (want one of %s, or empty for the system's)", p.UI.Language, strings.Join(locales.Codes(), ", "))
	}
	switch p.UI.Theme {
	case "", ThemeLight, ThemeDark:
	default:
		return fmt.Errorf("theme %q (want %s or %s, or empty for the system's)", p.UI.Theme, ThemeLight, ThemeDark)
	}
	switch p.UI.AppView {
	case ViewCards, ViewList:
	default:
		return fmt.Errorf("app view %q (want %s, or empty for cards)", p.UI.AppView, ViewList)
	}
	for name, ic := range p.UI.Icons {
		if err := CheckIcon(ic); err != nil {
			return fmt.Errorf("icon of %s: %w", name, err)
		}
	}
	b, err := toml.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(store.Home(), 0o755); err != nil {
		return err
	}
	tmp := path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path())
}

// CheckIcon accepts an Icons value: "app:<id>", or a short run of
// printable text, an emoji (a ZWJ sequence or a flag included); "" unsets.
func CheckIcon(ic string) error {
	if strings.HasPrefix(ic, AppIcon) {
		if ic == AppIcon {
			return fmt.Errorf("%q names no app", ic)
		}
		return nil
	}
	if len(ic) > 32 || strings.IndexFunc(ic, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("%q is not an emoji", ic)
	}
	return nil
}
