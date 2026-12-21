package runner

import (
	"os"
	"path/filepath"
	"strings"
)

// Builtins lists the PE files (DLLs, programs, drivers) the runner has for
// a Windows architecture ("x86_64", "i386", "aarch64"), by lower-case file
// name: what wineboot puts in a prefix's system directory for it. It is
// nil when the runner has no such directory where cellar looks (an old
// layout with .dll.so builtins, an architecture it lacks): nil means
// unknown, not an empty set.
//
// The directories on the runner's WINEDLLPATH (a Proton build's vkd3d)
// count too.
func (r *Runner) Builtins(arch string) map[string]bool {
	var dirs []string
	for _, p := range []string{"lib/wine", "lib64/wine", "lib32/wine",
		"lib/x86_64-linux-gnu/wine", "lib/i386-linux-gnu/wine", "lib/aarch64-linux-gnu/wine"} {
		d := filepath.Join(r.Dir, p, arch+"-windows")
		// ntdll is in every Wine: a directory without it is not this one.
		if _, err := os.Stat(filepath.Join(d, "ntdll.dll")); err == nil {
			dirs = append(dirs, d)
			break
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	for _, p := range filepath.SplitList(r.Env["WINEDLLPATH"]) {
		dirs = append(dirs, filepath.Join(p, arch+"-windows"), p)
	}
	names := map[string]bool{}
	for _, d := range dirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			// A 16-bit module (krnl386.exe16) goes in as krnl386.exe.
			n := strings.ToLower(e.Name())
			names[n] = true
			if base, ok := strings.CutSuffix(n, "16"); ok && strings.Contains(base, ".") {
				names[base] = true
			}
		}
	}
	return names
}
