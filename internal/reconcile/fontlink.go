package reconcile

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/jing2uo/cellar/internal/config"
	"github.com/jing2uo/cellar/internal/fonts"
	"github.com/jing2uo/cellar/internal/regfile"
	"github.com/jing2uo/cellar/internal/store"
)

const linkKey = `HKEY_LOCAL_MACHINE\Software\Microsoft\Windows NT\CurrentVersion\FontLink\SystemLink`

// Wine reads each SystemLink entry into a 4 KB buffer, name and all, and
// one that doesn't fit ends the read of the whole key: no font links at
// all. linkRoom is what an entry may take, with room to spare.
const linkRoom = 4096 - 64

func linkSize(name string, entries []string) int {
	n := 20 + 2*len(utf16.Encode([]rune(name)))
	n = (n+7)&^7 + 2
	for _, e := range entries {
		n += 2 * (len(utf16.Encode([]rune(e))) + 1)
	}
	return n
}

// wineLinks are the SystemLink entries Wine keeps itself (win32u's
// default_system_link). Upstream Wine writes them back when the code page
// changes; Valve's Wine, and the runners built on it (soda, GE, wine-tkg's
// valve presets), whenever a process starts. What cellar puts there does
// not last, so the chain goes on entries of its own (placeLinks), and
// Wine's own lists find the CJK fonts through cjkSlots.
var wineLinks = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range []string{"Tahoma", "Microsoft Sans Serif", "Lucida Sans Unicode",
		"MS Gothic", "MS PGothic", "MS UI Gothic",
		"Microsoft JhengHei", "Microsoft JhengHei Bold", "Microsoft JhengHei UI", "Microsoft JhengHei UI Bold", "Microsoft JhengHei UI Light",
		"MingLiU", "PMingLiU", "MingLiU_HKSCS", "MingLiU-ExtB", "PMingLiU-ExtB", "MingLiU_HKSCS-ExtB",
		"Yu Gothic UI", "Yu Gothic UI Bold", "Yu Gothic UI Light", "Yu Gothic UI Semibold", "Yu Gothic UI Semilight",
		"Meiryo", "Meiryo Bold", "Meiryo UI", "Meiryo UI Bold", "MS Mincho", "MS PMincho"} {
		m[strings.ToLower(n)] = true
	}
	return m
}()

func wineOwned(name string) bool { return wineLinks[strings.ToLower(name)] }

// fallbackLinks are the entries every font falls back to after its own:
// Microsoft Sans Serif's, then Tahoma's. Wine fills them (and Lucida Sans
// Unicode's) from one list by the code page, wineDefaultLinks.
var fallbackLinks = []string{config.LinkFont, "Tahoma"}

func wineDefaulted(name string) bool {
	return slices.ContainsFunc(append(fallbackLinks, "Lucida Sans Unicode"), func(n string) bool { return strings.EqualFold(n, name) })
}

// wineDefaultLinks is the list Wine gives Tahoma, Microsoft Sans Serif and
// Lucida Sans Unicode for the code page locale reads (win32u's
// system_link_tahoma_*, the same upstream and in Valve's Wine).
func wineDefaultLinks(locale string) []string {
	const (
		simsun   = "SIMSUN.TTC,SimSun"
		mingliu  = "MINGLIU.TTC,PMingLiU"
		msgothic = "MSGOTHIC.TTC,MS UI Gothic"
		gulim    = "GULIM.TTC,Gulim"
		batang   = "BATANG.TTC,Batang"
		yugoth   = "YUGOTHM.TTC,Yu Gothic UI"
		msjh     = "MSJH.TTC,Microsoft JhengHei UI"
		msyh     = "MSYH.TTC,Microsoft YaHei UI"
		malgun   = "MALGUN.TTF,Malgun Gothic"
		segsym   = "SEGUISYM.TTF,Segoe UI Symbol"
	)
	lang, country, _ := strings.Cut(strings.SplitN(locale, ".", 2)[0], "_")
	switch {
	case lang == "zh" && (country == "TW" || country == "HK" || country == "MO"):
		return []string{"MINGLIU.TTC,PMingLiu", simsun, msgothic, batang, msjh, msyh, yugoth, malgun, segsym}
	case lang == "zh":
		return []string{simsun, "MINGLIU.TTC,PMingLiu", msgothic, batang, msyh, msjh, yugoth, malgun, segsym}
	case lang == "ko":
		return []string{gulim, msgothic, mingliu, simsun, malgun, yugoth, msjh, msyh, segsym}
	}
	return []string{msgothic, mingliu, simsun, gulim, yugoth, msjh, msyh, malgun, segsym}
}

// wineLocale is the locale Wine runs the prefix in: its [env], else the
// host's, which it inherits.
func wineLocale(c *config.Config) string {
	for _, k := range []string{"LC_ALL", "LANG"} {
		if v := c.Env[k]; v != "" {
			return v
		}
	}
	return config.HostLocale()
}

func linksValue(entries []string) value {
	b, _ := json.Marshal(entries)
	return value("multi_sz:" + string(b))
}

// A cjkSlot is the Windows font file a region's Noto collection is copied
// in as when that Windows font is not here. Every list of Wine's defaults
// names SimSun, PMingLiU, MS UI Gothic and Gulim by file (SIMSUN.TTC,SimSun):
// Wine finds the family through FontSubstitutes (SimSun -> Noto Sans CJK
// SC) but takes it only from a file of that name. With one, Tahoma's and
// Microsoft Sans Serif's links reach Noto on every Wine, whatever it puts
// back. One copy only: Wine keeps one of two files with the same face.
type cjkSlot struct{ file, family, role string }

var cjkSlots = map[string]cjkSlot{
	"SC": {"simsun.ttc", "SimSun", "SC"},
	"TC": {"mingliu.ttc", "PMingLiU", "TC"},
	"HK": {"mingliu.ttc", "PMingLiU", "TC"},
	"JP": {"msgothic.ttc", "MS UI Gothic", "JP"},
	"KR": {"gulim.ttc", "Gulim", "KR"},
}

// placeLinks puts the fallback chain (config.LinkFont's entry in the
// config) on the families fonts are drawn in, holders: the substitutes'
// targets and the like, each entry first in the fonts it serves and left
// alone by Wine. What one entry cannot hold (the all-scripts chain) goes on
// Microsoft Sans Serif and Tahoma after Wine's own list, defaults: that
// lasts with upstream Wine, not with Valve's. It returns how many fonts did
// not fit anywhere.
func placeLinks(reg map[string]map[string]value, holders, defaults []string) int {
	sl := reg[linkKey]
	v, ok := sl[config.LinkFont]
	if !ok {
		return 0
	}
	t, d := v.split()
	var chain []string
	if t != "multi_sz" || json.Unmarshal([]byte(d), &chain) != nil {
		return 0
	}
	delete(sl, config.LinkFont)
	take := func(name string, part, rest []string) ([]string, []string) {
		part = slices.Clone(part)
		for len(rest) > 0 && linkSize(name, append(part, rest[0])) <= linkRoom {
			part, rest = append(part, rest[0]), rest[1:]
		}
		return part, rest
	}
	holders = slices.Clone(holders)
	slices.Sort(holders)
	holders = slices.Compact(holders)
	placed := len(chain)
	for _, h := range holders {
		if _, user := sl[h]; user || wineOwned(h) {
			continue
		}
		part, _ := take(h, nil, chain)
		sl[h] = linksValue(part)
		placed = min(placed, len(part))
	}
	rest := chain[placed:]
	for _, name := range fallbackLinks {
		if len(rest) == 0 {
			break
		}
		if _, user := sl[name]; user {
			continue
		}
		var part []string
		part, rest = take(name, defaults, rest)
		sl[name] = linksValue(part)
	}
	if len(sl) == 0 {
		delete(reg, linkKey)
	}
	return len(rest)
}

func linkWarning(n int) string {
	return fmt.Sprintf("font fallback: %d script fonts left out, more than Wine reads of the SystemLink entries", n)
}

// Drifted tells, from files alone (no wine, cheap enough for a list), that
// the prefix moved away from what was applied behind cellar's back: font
// links Wine put back, applied fonts gone from C:\windows\Fonts, or the
// English core fonts switched in cellar's settings for a prefix following
// them. Compute finds these and the rest.
func Drifted(p *store.Prefix, c *config.Config, st *store.State) bool {
	if st.CorePack != "" && st.CorePack != fonts.CorePack(c.Fonts.Core) {
		return true
	}
	if len(linkDrift(p.Pfx, st.Registry[linkKey])) > 0 {
		return true
	}
	dir := filepath.Join(p.Pfx, "drive_c", "windows", "Fonts")
	for f := range st.Fonts {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return true
		}
	}
	return false
}

// linkDrift names the applied SystemLink entries system.reg no longer
// holds, behind state.json's back. Wine's own entries (wineLinks) are not
// asked about: Wine puts its lists back there, with Valve's Wine at every
// start, and applying again would not keep them.
func linkDrift(pfx string, applied map[string]string) map[string]bool {
	if len(applied) == 0 {
		return nil
	}
	f, err := os.Open(filepath.Join(pfx, "system.reg"))
	if err != nil {
		return nil
	}
	defer f.Close()
	have := map[string][]string{}
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "[") {
			in = strings.HasPrefix(line, `[Software\\Microsoft\\Windows NT\\CurrentVersion\\FontLink\\SystemLink]`)
			continue
		}
		if !in || !strings.HasPrefix(line, `"`) {
			continue
		}
		name, rest, ok := strings.Cut(line[1:], `"=str(7):"`)
		if !ok || !strings.HasSuffix(rest, `"`) {
			continue
		}
		var entries []string
		for _, e := range strings.Split(regfile.Unescape(strings.TrimSuffix(rest, `"`)), "\x00") {
			if e != "" {
				entries = append(entries, e)
			}
		}
		have[regfile.Unescape(name)] = entries
	}
	drift := map[string]bool{}
	for n, v := range applied {
		if wineOwned(n) {
			continue
		}
		var want []string
		if t, d := value(v).split(); t != "multi_sz" || json.Unmarshal([]byte(d), &want) != nil {
			continue
		}
		if !slices.Equal(have[n], want) {
			drift[n] = true
		}
	}
	return drift
}
