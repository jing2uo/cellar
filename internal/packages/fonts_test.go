package packages

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jing2uo/cellar/internal/fonts"
)

func TestShareFonts(t *testing.T) {
	r := roots(t)
	const id = "com.example.App"
	stubCLI(t, fakeInstall(t, r.User, id, "\n"), filepath.Join(t.TempDir(), "ran"))
	launched(t, r, id)
	p, _ := Lookup(r, id, "en")
	lib := t.TempDir()
	extra := func(name, text string) fonts.Extra {
		f := filepath.Join(lib, name)
		if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return fonts.Extra{File: name, Path: f}
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(p.Data, "fonts", name))
		return string(b)
	}
	if s, err := p.SharedFonts(); err != nil || s.On || len(s.Files) != 0 {
		t.Fatalf("at first: %+v %v", s, err)
	}
	// The user's own SimSun, in another case, is left alone.
	os.MkdirAll(filepath.Join(p.Data, "fonts"), 0o755)
	os.WriteFile(filepath.Join(p.Data, "fonts/SIMSUN.TTC"), []byte("mine"), 0o644)
	xs := []fonts.Extra{extra("msyh.ttc", "yahei"), extra("simsun.ttc", "simsun")}
	if err := p.ShareFonts(true, xs); err != nil {
		t.Fatal(err)
	}
	if s, err := p.SharedFonts(); err != nil || !s.On || !slices.Equal(s.Files, []string{"msyh.ttc"}) {
		t.Errorf("on: %+v %v", s, err)
	}
	if read("msyh.ttc") != "yahei" || read("simsun.ttc") != "" || read("SIMSUN.TTC") != "mine" {
		t.Error("copied wrong")
	}
	// Again, with a changed font; one gone from Cellar's library stays.
	if err := p.ShareFonts(true, []fonts.Extra{extra("msyh.ttc", "yahei 2")}); err != nil || read("msyh.ttc") != "yahei 2" {
		t.Errorf("update: %q %v", read("msyh.ttc"), err)
	}
	if err := p.ShareFonts(true, nil); err != nil || read("msyh.ttc") != "yahei 2" {
		t.Errorf("empty library: %q %v", read("msyh.ttc"), err)
	}
	if err := p.ShareFonts(false, nil); err != nil || read("msyh.ttc") != "" || read("SIMSUN.TTC") != "mine" {
		t.Errorf("off: %v", err)
	}
	if s, _ := p.SharedFonts(); s.On {
		t.Error("still on")
	}
	// A list that names a path outside is refused, not followed.
	os.WriteFile(filepath.Join(p.Data, "fonts", sharedList), []byte(`["../cellar.toml"]`), 0o644)
	if err := p.ShareFonts(false, nil); err == nil || !exists(p.Config()) {
		t.Errorf("path in the list: %v", err)
	}
}
