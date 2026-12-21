package cleanup

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A winetricks script cut down to the forms the index reads.
const script = `
helper_win7sp1()
{
    filename=$1
    w_download_to win7sp1 http://example.com/x86.exe abc windows6.1-KB976932-X86.exe
}

helper_win2ksp4()
{
    w_download_to win2ksp4 http://example.com/W2KSP4_EN.EXE abc
}

w_metadata vcrun2022 dlls \
    title="Visual C++ 2015-2022 libraries (vcruntime140.dll)" \
    file1="vc_redist.x86.exe" \
    installed_file1="${W_SYSTEM32_DLLS_WIN}/vcruntime140.dll"

load_vcrun2022()
{
    # w_download_to elsewhere in a comment
    w_download https://example.com/vc_redist.x86.exe abc
    w_download https://example.com/vc_redist.x64.exe abc
}

w_metadata riched20 dlls \
    title="MS RichEdit Control 2.0 (riched20.dll)" \
    file1="../win2ksp4/W2KSP4_EN.EXE"

load_riched20()
{
    helper_win2ksp4 i386/riched20.dl_
    w_call msls31_nt4
}

w_metadata msls31_nt4 dlls \
    title="MS Line Services" \
    file1="InstMsiW.exe"

load_msls31_nt4()
{
    w_download https://example.com/InstMsiW.exe abc
}

w_metadata d3dcompiler_47 dlls \
    title="MS d3dcompiler_47.dll" \
    file1="../win7sp1/windows6.1-KB976932-X86.exe"

load_d3dcompiler_47()
{
    helper_win7sp1 x86_microsoft-windows-directx/d3dcompiler_47.dll
}

w_metadata xact dlls \
    title="MS XACT Engine" \
    file1="../directx9/directx_Jun2010_redist.exe"

load_xact()
{
    w_download_to "${W_TMP_EARLY}" https://example.com/LATEST
    helper_win7sp1 something
}
`

func testIndex() *wtIndex {
	return parseWinetricks(bufio.NewScanner(strings.NewReader(script)))
}

func TestParseWinetricks(t *testing.T) {
	ix := testIndex()
	cases := map[string][]string{
		"vcrun2022/vc_redist.x86.exe":         {"vcrun2022"},              // metadata
		"vcrun2022/vc_redist.x64.exe":         {"vcrun2022"},              // its own directory
		"win2ksp4/W2KSP4_EN.EXE":              {"riched20"},               // shared, by metadata
		"win7sp1/windows6.1-KB976932-X86.exe": {"d3dcompiler_47", "xact"}, // metadata and helper download
		"win7sp1/windows6.1-KB976932-X64.exe": {"d3dcompiler_47", "xact"}, // by directory
		"directx9/directx_Jun2010_redist.exe": {"xact"},                   // metadata only
		"msls31_nt4/InstMsiW.exe":             {"msls31_nt4"},             //
		"dxvk/dxvk-3.1.1.tar.gz":              nil,                        // not known
	}
	for f, want := range cases {
		if got := ix.owners(f); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", f, got, want)
		}
	}
	if ix.titles["riched20"] != "MS RichEdit Control 2.0 (riched20.dll)" {
		t.Errorf("title %q", ix.titles["riched20"])
	}
	if c := ix.closure([]string{"riched20"}); !c["msls31_nt4"] || c["vcrun2022"] {
		t.Errorf("closure %v", c)
	}
}

func TestCacheEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CELLAR_HOME", home)
	t.Setenv("PATH", t.TempDir()) // no system winetricks
	write(t, filepath.Join(home, "tools", "winetricks"), []byte(script))
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	wt := filepath.Join(cache, "winetricks")
	write(t, filepath.Join(wt, "win2ksp4", "W2KSP4_EN.EXE"), make([]byte, 300))
	write(t, filepath.Join(wt, "msls31_nt4", "InstMsiW.exe"), make([]byte, 100))
	write(t, filepath.Join(wt, "vcrun2022", "vc_redist.x64.exe"), make([]byte, 200))

	// A prefix asking for riched20 uses msls31_nt4's download too.
	dir := filepath.Join(home, "prefixes", "trade")
	write(t, filepath.Join(dir, "cellar.toml"), []byte(`dependencies = ["riched20"]`+"\n"))

	got := CacheEntries()
	var lines []string
	for _, e := range got {
		var vs []string
		for _, v := range e.Verbs {
			vs = append(vs, v.Name)
		}
		lines = append(lines, e.Path+" "+strings.Join(vs, ",")+" "+strings.Join(e.Prefixes, ","))
	}
	want := []string{
		"win2ksp4/W2KSP4_EN.EXE riched20 trade",
		"vcrun2022/vc_redist.x64.exe vcrun2022 ",
		"msls31_nt4/InstMsiW.exe msls31_nt4 trade",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}

	if err := RemoveCacheEntry("msls31_nt4/InstMsiW.exe"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, "msls31_nt4")); !os.IsNotExist(err) {
		t.Error("empty directory kept")
	}
	for _, bad := range []string{"", "..", "../x", "/etc/passwd", "a/../../x"} {
		if RemoveCacheEntry(bad) == nil {
			t.Errorf("%q removed", bad)
		}
	}
	if _, err := os.Stat(wt); err != nil {
		t.Error("cache root removed")
	}
}
