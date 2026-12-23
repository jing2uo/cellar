package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// A Tweak is one switch of the advanced settings. Each choice is a set of
// registry values and environment variables cellar.toml carries; the
// switch only edits the file, so the TOML tab shows what it wrote.
//
// Only what winecfg has no control for belongs here. What winecfg sets by
// clicking (window decorations, DLL overrides, drives) stays there: written
// into cellar.toml it would win over winecfg on every apply.
type Tweak struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Note string `json:"note"`
	// Choices: the first is the default, none of the values set. A tweak
	// of "off" and "on" shows as a checkbox.
	Choices []TweakChoice `json:"choices"`
}

type TweakChoice struct {
	ID   string       `json:"id"`
	Name string       `json:"name"`
	Set  []TweakValue `json:"set,omitempty"`
}

// TweakValue is a registry value (Key set) or an environment variable of
// [env] (Key empty). Value is an int (dword) or a string.
type TweakValue struct {
	Key   string `json:"key,omitempty"`
	Name  string `json:"name"`
	Value any    `json:"value"`
}

func onOff(vals ...TweakValue) []TweakChoice {
	return []TweakChoice{{ID: "off", Name: "Off"}, {ID: "on", Name: "On", Set: vals}}
}

const wineKey = `HKCU\Software\Wine\`

func renderer(id, name string) TweakChoice {
	return TweakChoice{ID: id, Name: name, Set: []TweakValue{{Key: wineKey + "Direct3D", Name: "renderer", Value: id}}}
}

// Tweaks are the switches, in the order the GUI lists them. Names and notes
// are English; the page translates them with t().
var Tweaks = []Tweak{
	{
		ID:   "soft-render",
		Name: "Software-rendered UI",
		Note: "Draw WPF and WebView2 interfaces on the CPU: turn on when the window is black, white or flickers. Only these two kinds of interface are affected; animation costs more CPU",
		Choices: onOff(
			TweakValue{Key: `HKCU\Software\Microsoft\Avalon.Graphics`, Name: "DisableHWAcceleration", Value: 1},
			TweakValue{Name: "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", Value: "--disable-gpu"},
		),
	},
	{
		ID:   "d3d-renderer",
		Name: "Direct3D backend",
		Note: "What Wine's own Direct3D (wined3d) draws with: try Vulkan when the picture is garbled, or turn 3D off when a program that draws only 2D has trouble. With DXVK installed, D3D 9–11 does not go through it",
		Choices: []TweakChoice{
			{ID: "default", Name: "Default (OpenGL)"},
			renderer("gl", "OpenGL"), renderer("vulkan", "Vulkan"), renderer("no3d", "3D off"),
		},
	},
	{
		ID:      "take-focus",
		Name:    "Focus fix",
		Note:    "Turn on when clicking a window does nothing or focus jumps around: Wine stops answering the window manager's WM_TAKE_FOCUS",
		Choices: onOff(TweakValue{Key: wineKey + "X11 Driver", Name: "UseTakeFocus", Value: "N"}),
	},
	{
		ID:      "crash-dialog",
		Name:    "No crash dialog",
		Note:    `Wine shows no "Program Error" dialog when a program crashes; the crash details still go into the run's log`,
		Choices: onOff(TweakValue{Key: wineKey + "WineDbg", Name: "ShowCrashDialog", Value: 0}),
	},
}

// values are all the values a tweak's choices touch.
func (tw *Tweak) values() []TweakValue {
	var out []TweakValue
	for _, ch := range tw.Choices {
		for _, v := range ch.Set {
			if !slices.ContainsFunc(out, func(x TweakValue) bool { return sameSlot(x, v) }) {
				out = append(out, v)
			}
		}
	}
	return out
}

// sameSlot: the same registry value or variable. Registry key and value
// names are case-insensitive, variables are not.
func sameSlot(a, b TweakValue) bool {
	if a.Key == "" || b.Key == "" {
		return a.Key == b.Key && a.Name == b.Name
	}
	return regKey(a.Key) == regKey(b.Key) && strings.EqualFold(a.Name, b.Name)
}

func (ch *TweakChoice) find(v TweakValue) (TweakValue, bool) {
	for _, x := range ch.Set {
		if sameSlot(x, v) {
			return x, true
		}
	}
	return TweakValue{}, false
}

var hives = map[string]string{
	"HKEY_CURRENT_USER": "HKCU", "HKEY_LOCAL_MACHINE": "HKLM", "HKEY_CLASSES_ROOT": "HKCR",
	"HKEY_USERS": "HKU", "HKEY_CURRENT_CONFIG": "HKCC",
}

// regKey is a registry key as compared: short hive, backslashes, any case.
func regKey(k string) string {
	k = strings.Trim(strings.ReplaceAll(k, "/", `\`), `\`)
	h, rest, _ := strings.Cut(k, `\`)
	h = strings.ToUpper(h)
	if short, ok := hives[h]; ok {
		h = short
	}
	return strings.ToLower(h + `\` + rest)
}

// lookup finds v in the file: the key and name as the file spells them, and
// the raw value.
func lookup(c *Config, v TweakValue) (key, name string, raw any, ok bool) {
	if v.Key == "" {
		s, ok := c.Env[v.Name]
		return "", v.Name, s, ok
	}
	for k, vals := range c.Registry {
		if regKey(k) != regKey(v.Key) {
			continue
		}
		for n, raw := range vals {
			if strings.EqualFold(n, v.Name) {
				return k, n, raw, true
			}
		}
	}
	return "", "", nil, false
}

// sameValue compares a value from the file with a tweak's, the way the
// registry sees them: 1, true and {type = "dword", value = 1} are one value.
func sameValue(raw, want any, reg bool) bool {
	switch w := want.(type) {
	case int:
		switch x := raw.(type) {
		case int64:
			return x == int64(w)
		case bool:
			return (w == 1 && x) || (w == 0 && !x)
		case map[string]any:
			return x["type"] == "dword" && sameValue(x["value"], want, reg)
		}
	case string:
		if m, ok := raw.(map[string]any); ok && m["type"] == "sz" {
			raw = m["value"]
		}
		s, ok := raw.(string)
		if reg {
			return ok && strings.EqualFold(s, w)
		}
		return ok && s == w
	}
	return false
}

func parseText(text string) (*Config, error) {
	var c Config
	if err := toml.Unmarshal([]byte(text), &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func (tw *Tweak) state(c *Config) string {
	for i := range tw.Choices {
		ch := &tw.Choices[i]
		match := true
		for _, v := range tw.values() {
			want, wantOK := ch.find(v)
			_, _, raw, has := lookup(c, v)
			if wantOK != has || (has && !sameValue(raw, want.Value, v.Key != "")) {
				match = false
				break
			}
		}
		if match {
			return ch.ID
		}
	}
	if tw.partlyOn(c) {
		return TweakPart
	}
	return ""
}

// partlyOn: an off/on tweak with some of the values of "on" in the file and
// none that differs. A package's cellar.toml may set only the one its
// program needs.
func (tw *Tweak) partlyOn(c *Config) bool {
	if len(tw.Choices) != 2 || tw.Choices[1].ID != "on" {
		return false
	}
	some := false
	for _, v := range tw.Choices[1].Set {
		if _, _, raw, has := lookup(c, v); has {
			if !sameValue(raw, v.Value, v.Key != "") {
				return false
			}
			some = true
		}
	}
	return some
}

// TweakPart is the state of an off/on tweak with only some of its values set.
const TweakPart = "part"

// TweakState is each tweak's choice in a cellar.toml text, by id; TweakPart
// when it is on in part, "" when its values match no choice (set by hand).
func TweakState(text string) (map[string]string, error) {
	c, err := parseText(text)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i := range Tweaks {
		out[Tweaks[i].ID] = Tweaks[i].state(c)
	}
	return out, nil
}

var errTweakShape = errors.New("cellar.toml writes these values in a form the switch cannot edit; change them on the TOML tab")

// SetTweak returns text with the tweak set to the choice: the choice's
// values written, the tweak's others removed. Values already in the file
// keep its spelling of their key and name.
func SetTweak(text, id, choice string) (string, error) {
	var tw *Tweak
	for i := range Tweaks {
		if Tweaks[i].ID == id {
			tw = &Tweaks[i]
		}
	}
	if tw == nil {
		return "", fmt.Errorf("no tweak %q", id)
	}
	var ch *TweakChoice
	for i := range tw.Choices {
		if tw.Choices[i].ID == choice {
			ch = &tw.Choices[i]
		}
	}
	if ch == nil {
		return "", fmt.Errorf("tweak %s has no choice %q", id, choice)
	}
	c, err := parseText(text)
	if err != nil {
		return "", err
	}
	e := EditText(text)
	for _, v := range tw.values() {
		key, name := v.Key, v.Name
		if k, n, _, ok := lookup(c, v); ok {
			key, name = k, n
		} else if v.Key != "" {
			// A new value goes into the key's table if the file has one.
			for k := range c.Registry {
				if regKey(k) == regKey(v.Key) {
					key = k
				}
			}
		}
		lit := ""
		if w, ok := ch.find(v); ok {
			lit = Literal(w.Value)
		}
		if v.Key == "" {
			e.SetIn("env", name, lit)
		} else {
			e.SetInPath([]string{"registry", key}, name, lit)
		}
	}
	out := e.Text()
	// The editor sees tables only as [headers]: a value written as a dotted
	// key or an inline table is missed, and the result says so.
	c2, err := parseText(out)
	if err != nil || tw.state(c2) != choice {
		return "", errTweakShape
	}
	return out, nil
}
