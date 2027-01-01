package runner

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// InFlatpak reports whether cellar runs inside a Flatpak sandbox.
func InFlatpak() bool {
	_, err := os.Stat("/.flatpak-info")
	return err == nil
}

// systemDirs lists where a distribution or vendor Wine may live, best first.
// In a Flatpak these are a Wine base under /app (packaged Wine apps keep
// org.winehq.Wine as theirs), then org.winehq.Wine as the user installed it
// with flatpak, read-only through the app's filesystem permissions. On the
// host it is whatever wine is on PATH, then WineHQ's /opt packages.
func systemDirs() []string {
	var dirs []string
	if InFlatpak() {
		dirs = append([]string{"/app"}, flatpakWines()...)
	} else {
		if w, err := exec.LookPath("wine"); err == nil {
			if real, err := filepath.EvalSymlinks(w); err == nil {
				w = real
			}
			dirs = append(dirs, filepath.Dir(filepath.Dir(w)))
		}
		dirs = append(dirs, "/opt/wine-staging", "/opt/wine-devel", "/opt/wine-stable", "/usr")
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		if seen[d] {
			continue
		}
		seen[d] = true
		if fi, err := os.Stat(filepath.Join(d, "bin", "wine")); err == nil && !fi.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// flatpakRoots are the user's and the system's flatpak installations. The
// user's is the real ~/.local/share/flatpak: inside the sandbox
// XDG_DATA_HOME points at the app's own data dir.
func flatpakRoots() []string {
	home, _ := os.UserHomeDir()
	return []string{filepath.Join(home, ".local/share/flatpak"), "/var/lib/flatpak"}
}

func flatpakArch() string {
	return map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
}

// flatpakWines lists the installed branches of org.winehq.Wine, newest
// first, the user's installation before the system's for the same branch.
// The path goes through active/, which a flatpak update repoints, so a
// prefix keeps its runner across updates.
func flatpakWines() []string {
	type wine struct {
		dir, branch string
		root        int
	}
	var ws []wine
	for i, root := range flatpakRoots() {
		m, _ := filepath.Glob(filepath.Join(root, "app/org.winehq.Wine", flatpakArch(), "*/active/files"))
		for _, d := range m {
			ws = append(ws, wine{d, filepath.Base(filepath.Dir(filepath.Dir(d))), i})
		}
	}
	sort.SliceStable(ws, func(i, j int) bool {
		if ws[i].branch != ws[j].branch {
			return ws[i].branch > ws[j].branch
		}
		return ws[i].root < ws[j].root
	})
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.dir
	}
	return out
}

// flatpakWine tells whether dir is an org.winehq.Wine installed with
// flatpak and run from outside its own sandbox.
func flatpakWine(dir string) bool {
	return strings.Contains(dir, "/flatpak/app/org.winehq.Wine/")
}

// runnerEnv is what a runner needs in its environment beyond the prefix's.
//
// org.winehq.Wine keeps libraries the runtime lacks in its own lib/ (krb5,
// unixODBC; samba's under lib/samba, for ntlm_auth), found through
// /app/lib in its own sandbox but not from here; its bin/ has ntlm_auth.
//
// A Proton build (files/ layout) keeps its own libraries (FFmpeg,
// GStreamer, ...) in lib/<triplet> and its D3D12 DLLs in lib/vkd3d, which
// the proton script puts on the paths; cellar runs its Wine without the
// script, so it does the same.
//
// A hybrid build runs 32-bit programs through a 32-bit unix side or, with
// WINEARCH=wow64, in WoW64 mode: where the 32-bit loader is missing,
// WoW64 mode is the one that works. Where it is there, nothing changes,
// so prefixes made in that mode stay in it. A prefix's [env] goes over
// this (WINEARCH=win64 forces the 32-bit unix side).
func runnerEnv(dir string) map[string]string {
	env := map[string]string{}
	if flatpakWine(dir) {
		env["LD_LIBRARY_PATH"] = prepend(os.Getenv("LD_LIBRARY_PATH"), filepath.Join(dir, "lib"), filepath.Join(dir, "lib/samba"))
		env["PATH"] = prepend(os.Getenv("PATH"), filepath.Join(dir, "bin"))
	}
	if filepath.Base(dir) == "files" {
		if libs := protonLibDirs(dir, runtime.GOARCH); len(libs) > 0 {
			// Wine restores it for host programs it starts (xdg-open).
			env["ORIG_LD_LIBRARY_PATH"] = os.Getenv("LD_LIBRARY_PATH")
			env["LD_LIBRARY_PATH"] = prepend(os.Getenv("LD_LIBRARY_PATH"), libs...)
		}
		if _, err := os.Stat(filepath.Join(dir, "lib/vkd3d")); err == nil {
			env["WINEDLLPATH"] = prepend(os.Getenv("WINEDLLPATH"), filepath.Join(dir, "lib/vkd3d"), filepath.Join(dir, "lib/wine"))
		}
	}
	if kindOf(dir) == "hybrid" && !Legacy32() {
		env["WINEARCH"] = "wow64"
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// Proton's ARM64 builds may have only the native library directory, or
// carry x86 libraries alongside it for emulation.
func protonLibDirs(dir, arch string) []string {
	x86 := filepath.Join(dir, "lib/x86_64-linux-gnu")
	libs := []string{x86, filepath.Join(dir, "lib/i386-linux-gnu")}
	if arch == "arm64" {
		arm := filepath.Join(dir, "lib/aarch64-linux-gnu")
		libs = append([]string{arm}, libs...)
		if _, err := os.Stat(arm); err == nil {
			return libs
		}
	}
	if _, err := os.Stat(x86); err == nil {
		return libs
	}
	return nil
}

func prepend(list string, dirs ...string) string {
	if list != "" {
		dirs = append(dirs, list)
	}
	return strings.Join(dirs, ":")
}

// Kinds of build, by how they run 32-bit programs:
//
//   - wow64: in WoW64 mode, all unix code 64-bit (Kron4ek's -wow64);
//   - hybrid: with a 32-bit unix side, or in WoW64 mode when WINEARCH=wow64
//     asks (Proton, soda, current Wine built the old way): see runnerEnv;
//   - legacy: only with a 32-bit unix side (i386 libraries and loader);
//   - win64: not at all, a 64-bit-only build.
func kindOf(dir string) string {
	legacy := ""
	for _, p := range []string{"lib/wine/i386-unix", "lib32/wine", "lib/i386-linux-gnu/wine", "lib/wine/i386-linux-gnu"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			legacy = p
			break
		}
	}
	if legacy == "" {
		for _, p := range []string{"lib/wine/i386-windows", "lib/x86_64-linux-gnu/wine/i386-windows", "lib/aarch64-linux-gnu/wine/i386-windows", "lib64/wine/i386-windows"} {
			if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
				return "wow64"
			}
		}
		if m, _ := filepath.Glob(filepath.Join(dir, "lib*/wine/*-unix")); len(m) > 0 {
			return "win64"
		}
		if m, _ := filepath.Glob(filepath.Join(dir, "lib/aarch64-linux-gnu/wine/*-unix")); len(m) > 0 {
			return "win64"
		}
		return "wow64" // a layout not known here: as before
	}
	if wow64Switch(dir) {
		return "hybrid"
	}
	return "legacy"
}

// wow64Marker is in the ntdll of a Wine that takes WINEARCH=wow64: its
// message for a WINEARCH it does not know.
var wow64Marker = []byte("must be win32, win64, or wow64")

var (
	switchMu    sync.Mutex
	switchCache = map[string]bool{} // by ntdll path and mtime
)

// nativeNTDLL looks for the native side first, then the other 64-bit
// layout (for runners that carry a non-native build).
func nativeNTDLL(dir string) (string, os.FileInfo) {
	arches := []string{"x86_64", "aarch64"}
	if runtime.GOARCH == "arm64" {
		arches[0], arches[1] = arches[1], arches[0]
	}
	for _, arch := range arches {
		for _, lib := range []string{"lib/wine", "lib64/wine", "lib/" + arch + "-linux-gnu/wine"} {
			p := filepath.Join(dir, lib, arch+"-unix", "ntdll.so")
			if fi, err := os.Stat(p); err == nil {
				return p, fi
			}
		}
	}
	return "", nil
}

// wow64Switch tells whether the runner's 64-bit ntdll takes WINEARCH=wow64.
// The answer is cached: the file is several MB and Infos asks often.
func wow64Switch(dir string) bool {
	ntdll, fi := nativeNTDLL(dir)
	if ntdll == "" {
		return false
	}
	key := ntdll + "@" + fi.ModTime().String()
	switchMu.Lock()
	defer switchMu.Unlock()
	if v, ok := switchCache[key]; ok {
		return v
	}
	b, err := os.ReadFile(ntdll)
	v := err == nil && bytes.Contains(b, wow64Marker)
	switchCache[key] = v
	return v
}

// problems lists what keeps a runner from working here, with the fix.
// Legacy builds load a 32-bit unix side, so they need the 32-bit loader.
// In the Flatpak /lib/ld-linux.so.2 resolves through /app/lib/i386-linux-gnu
// only when the Compat.i386 extension is installed; on the host it comes
// with i386 multiarch.
// FlatpakI386 installs the 32-bit runtime the Flatpak's extension points take.
const FlatpakI386 = "flatpak install flathub org.freedesktop.Platform.Compat.i386//26.08 org.freedesktop.Platform.GL32.default//26.08"

// Legacy32 tells whether legacy (non-WoW64) runners can run here.
func Legacy32() bool { return len(problems("legacy")) == 0 }

func problems(kind string) []string {
	if kind == "win64" {
		return []string{"64-bit only build: 32-bit programs (most installers among them) do not run"}
	}
	if kind != "legacy" {
		return nil
	}
	if _, err := os.Stat("/lib/ld-linux.so.2"); err == nil {
		return nil
	}
	if InFlatpak() {
		return []string{"legacy (non-WoW64) build needs the 32-bit runtime: " + FlatpakI386}
	}
	return []string{"legacy (non-WoW64) build needs 32-bit host libraries: " +
		"enable i386 multiarch (Debian: dpkg --add-architecture i386 && apt install libc6:i386 ...) or use a -wow64 build"}
}
