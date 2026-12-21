package prefs

import "testing"

func TestCheckIcon(t *testing.T) {
	for _, ok := range []string{"", "🍷", "🛠️", "👩‍💻", "🇨🇳", "app:a", "W"} {
		if err := CheckIcon(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"app:", "a b", "\n", "🍷 ", "this text is far too long to be an icon"} {
		if CheckIcon(bad) == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestSaveIcons(t *testing.T) {
	t.Setenv("CELLAR_HOME", t.TempDir())
	p := Load()
	p.UI.Icons = map[string]string{"x": "🎮", "y": "app:a"}
	if err := Save(p); err != nil {
		t.Fatal(err)
	}
	if ic := Load().UI.Icons; ic["x"] != "🎮" || ic["y"] != "app:a" {
		t.Errorf("icons %v", ic)
	}
	p.UI.Icons["z"] = "a b"
	if Save(p) == nil {
		t.Error("a bad icon saved")
	}
}
