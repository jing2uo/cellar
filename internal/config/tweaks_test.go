package config

import (
	"strings"
	"testing"
)

func mustSet(t *testing.T, text, id, choice string) string {
	t.Helper()
	out, err := SetTweak(text, id, choice)
	if err != nil {
		t.Fatalf("SetTweak %s=%s: %v\n%s", id, choice, err, text)
	}
	return out
}

func stateOf(t *testing.T, text, id string) string {
	t.Helper()
	st, err := TweakState(text)
	if err != nil {
		t.Fatal(err)
	}
	return st[id]
}

func TestTweakRoundTrip(t *testing.T) {
	base := `# notes
runner = "soda"

[env]
FOO = "1"

[[apps]]
id = "a"
exe = 'C:\a.exe'
`
	for _, tw := range Tweaks {
		if got := stateOf(t, base, tw.ID); got != tw.Choices[0].ID {
			t.Errorf("%s on a plain file: %q, want %q", tw.ID, got, tw.Choices[0].ID)
		}
	}
	s := mustSet(t, base, "soft-render", "on")
	for _, want := range []string{
		"[registry.'HKCU\\Software\\Microsoft\\Avalon.Graphics']\nDisableHWAcceleration = 1",
		`WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = "--disable-gpu"`, `FOO = "1"`, "# notes",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// New tables go before the [[apps]], so the app keeps its keys.
	if strings.Index(s, "[registry.") > strings.Index(s, "[[apps]]") {
		t.Errorf("registry table after [[apps]]:\n%s", s)
	}
	c, err := parseText(s)
	if err != nil || len(c.Apps) != 1 || c.Apps[0].Exe != `C:\a.exe` {
		t.Fatalf("reload: %v %+v", err, c)
	}
	if got := stateOf(t, s, "soft-render"); got != "on" {
		t.Errorf("state after on: %q", got)
	}

	s = mustSet(t, s, "d3d-renderer", "vulkan")
	s = mustSet(t, s, "d3d-renderer", "no3d")
	if !strings.Contains(s, `renderer = "no3d"`) || strings.Contains(s, "vulkan") {
		t.Errorf("renderer not replaced:\n%s", s)
	}

	// Back off: the file is what it was.
	s = mustSet(t, s, "soft-render", "off")
	s = mustSet(t, s, "d3d-renderer", "default")
	if s != base {
		t.Errorf("not back to the start:\n%s", s)
	}
}

func TestTweakKeepsSpelling(t *testing.T) {
	// The user's own spelling of the key and value counts as the switch.
	text := "[registry.\"HKEY_CURRENT_USER\\\\Software\\\\Wine\\\\X11 Driver\"]\nusetakefocus = \"n\"\nManaged = \"Y\"\n"
	if got := stateOf(t, text, "take-focus"); got != "on" {
		t.Fatalf("state: %q", got)
	}
	s := mustSet(t, text, "take-focus", "off")
	if strings.Contains(strings.ToLower(s), "usetakefocus") || !strings.Contains(s, `Managed = "Y"`) {
		t.Errorf("off:\n%s", s)
	}
	s = mustSet(t, s, "take-focus", "on")
	if strings.Count(s, "X11 Driver") != 1 {
		t.Errorf("table doubled:\n%s", s)
	}
}

func TestTweakPartAndHandSet(t *testing.T) {
	// One of soft-render's two values: on in part, and either way out is clean.
	text := "[env]\nWEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = \"--disable-gpu\"\n"
	if got := stateOf(t, text, "soft-render"); got != TweakPart {
		t.Errorf("half set: %q", got)
	}
	for _, to := range []string{"off", "on"} {
		out, err := SetTweak(text, "soft-render", to)
		if err != nil {
			t.Fatalf("half set to %s: %v", to, err)
		}
		if got := stateOf(t, out, "soft-render"); got != to {
			t.Errorf("half set to %s: %q", to, got)
		}
	}
	// One value as wanted, the other set to something else: by hand.
	if got := stateOf(t, text+"[registry.'HKCU\\Software\\Microsoft\\Avalon.Graphics']\nDisableHWAcceleration = 0\n", "soft-render"); got != "" {
		t.Errorf("one value differs: %q", got)
	}
	if got := stateOf(t, "[registry.'HKCU\\Software\\Wine\\Direct3D']\nrenderer = \"gdi\"\n", "d3d-renderer"); got != "" {
		t.Errorf("unknown renderer: %q", got)
	}
	if got := stateOf(t, "[registry.'HKCU\\Software\\Wine\\WineDbg']\nShowCrashDialog = false\n", "crash-dialog"); got != "on" {
		t.Errorf("false as dword 0: %q", got)
	}
	// A dotted key the editor cannot reach is refused, not doubled.
	dotted := "[registry]\n'HKCU\\Software\\Wine\\WineDbg'.ShowCrashDialog = 0\n"
	if _, err := SetTweak(dotted, "crash-dialog", "off"); err == nil {
		t.Error("dotted key: want an error")
	}
}

func TestHeaderPath(t *testing.T) {
	for h, want := range map[string]string{
		"fonts":                      "fonts",
		`registry.'HKCU\Software\A'`: `registry|HKCU\Software\A`,
		`registry . "HKCU\\X.Y"`:     `registry|HKCU\X.Y`,
		`"a b".c`:                    "a b|c",
	} {
		if got := strings.Join(headerPath(h), "|"); got != want {
			t.Errorf("headerPath(%s) = %q, want %q", h, got, want)
		}
	}
}
