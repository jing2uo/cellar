package runner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func layoutFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestProtonLibDirs(t *testing.T) {
	for _, c := range []struct {
		name, arch string
		dirs, want []string
	}{
		{"amd64", "amd64", []string{"x86_64"}, []string{"x86_64", "i386"}},
		{"arm64 native only", "arm64", []string{"aarch64"}, []string{"aarch64", "x86_64", "i386"}},
		{"arm64 mixed", "arm64", []string{"aarch64", "x86_64"}, []string{"aarch64", "x86_64", "i386"}},
		{"arm64 x86 fallback", "arm64", []string{"x86_64"}, []string{"aarch64", "x86_64", "i386"}},
		{"missing", "arm64", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, arch := range c.dirs {
				if err := os.MkdirAll(filepath.Join(dir, "lib", arch+"-linux-gnu"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			var want []string
			for _, arch := range c.want {
				want = append(want, filepath.Join(dir, "lib", arch+"-linux-gnu"))
			}
			if got := protonLibDirs(dir, c.arch); !slices.Equal(got, want) {
				t.Errorf("library paths: %v, want %v", got, want)
			}
		})
	}
}

func TestRunnerEnvNativeProton(t *testing.T) {
	if flatpakArch() == "" {
		t.Skip("unsupported host architecture")
	}
	triplet := flatpakArch() + "-linux-gnu"
	root := layoutFiles(t, map[string]string{
		filepath.Join("files/lib", triplet, "libavcodec.so"): "",
		"files/lib/vkd3d/x.dll": "",
	})
	dir := filepath.Join(root, "files")
	t.Setenv("LD_LIBRARY_PATH", "/existing")
	env := runnerEnv(dir)
	if !strings.HasPrefix(env["LD_LIBRARY_PATH"], filepath.Join(dir, "lib", triplet)+":") ||
		env["ORIG_LD_LIBRARY_PATH"] != "/existing" || !strings.HasSuffix(env["LD_LIBRARY_PATH"], ":/existing") ||
		!strings.HasPrefix(env["WINEDLLPATH"], filepath.Join(dir, "lib/vkd3d")+":") {
		t.Errorf("proton env: %v", env)
	}
}

func TestARM64RunnerLayout(t *testing.T) {
	for _, lib := range []string{"lib/wine", "lib64/wine", "lib/aarch64-linux-gnu/wine"} {
		t.Run(lib, func(t *testing.T) {
			ntdll := filepath.Join(lib, "aarch64-unix/ntdll.so")
			hybrid := layoutFiles(t, map[string]string{ntdll: string(wow64Marker), "lib/wine/i386-unix/ntdll.so": ""})
			if got := kindOf(hybrid); got != "hybrid" {
				t.Errorf("hybrid: %s", got)
			}
			legacy := layoutFiles(t, map[string]string{ntdll: "old", "lib/wine/i386-unix/ntdll.so": ""})
			if got := kindOf(legacy); got != "legacy" {
				t.Errorf("legacy: %s", got)
			}
			wow64 := layoutFiles(t, map[string]string{ntdll: "", filepath.Join(lib, "i386-windows/ntdll.dll"): ""})
			if got := kindOf(wow64); got != "wow64" {
				t.Errorf("wow64: %s", got)
			}
			win64 := layoutFiles(t, map[string]string{ntdll: ""})
			if got := kindOf(win64); got != "win64" {
				t.Errorf("win64: %s", got)
			}
		})
	}
}

func TestNativeARM64PatchUnsupported(t *testing.T) {
	dir := layoutFiles(t, map[string]string{"lib/wine/aarch64-unix/ntdll.so": ""})
	r := &Runner{Dir: dir}
	if r.TakesPatches() {
		t.Fatal("native aarch64 Wine must not take x86 DLL patches")
	}
	if err := r.PatchProblem([]string{"ntdll.dll"}); err == nil || !strings.Contains(err.Error(), "native aarch64") {
		t.Errorf("patch problem: %v", err)
	}
	if p, err := r.patched([]string{"ntdll.dll"}); err != nil || p != r {
		t.Errorf("unsupported patches must leave the runner alone: %+v %v", p, err)
	}
}
