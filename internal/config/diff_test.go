package config

import (
	"reflect"
	"testing"
)

func TestDiff(t *testing.T) {
	then := `# the package's
locale = "zh_CN"
dependencies = ["riched20"]
[dll_overrides]
"up.exe" = "disabled"
[registry.'HKCU\A']
x = 1
[[apps]]
id = "a"
name = "A"
exe = 'C:\a.exe'
[[apps]]
id = "gone"
exe = 'C:\gone.exe'
`
	now := `locale = "ja_JP"
font_sets = []
dpi = 144
dependencies = ["riched20", "vcrun2022"]
[addons]
mono = false
[dll_overrides]
"other.exe" = ""
[registry.'HKCU\A']
x = 2
[[apps]]
id = "a"
name = "B"
exe = 'C:\a.exe'
[[apps]]
id = "mine"
exe = 'C:\mine.exe'
`
	got, err := Diff([]byte(now), []byte(then))
	if err != nil {
		t.Fatal(err)
	}
	want := []Difference{
		{[]string{"dependencies"}, `['riched20', 'vcrun2022']`, `['riched20']`},
		{[]string{"dll_overrides", "other.exe"}, `''`, ""},
		{[]string{"dll_overrides", "up.exe"}, "", `'disabled'`},
		{[]string{"dpi"}, "144", ""},
		{[]string{"locale"}, `'ja_JP'`, `'zh_CN'`},
		{[]string{"registry", `HKCU\A`, "x"}, "2", "1"},
		{[]string{"apps", "a", "name"}, `'B'`, `'A'`},
		{[]string{"apps", "gone"}, "", `C:\gone.exe`},
		{[]string{"apps", "mine"}, `C:\mine.exe`, ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if d, err := Diff([]byte("# mine\n"+then), []byte(then)); err != nil || len(d) != 0 {
		t.Errorf("comments: %v %v", d, err)
	}
}
