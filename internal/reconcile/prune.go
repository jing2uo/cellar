package reconcile

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jing2uo/cellar/internal/runner"
)

// Stale builtins. wineboot copies Wine's builtin DLLs and programs into
// the prefix's system directories, and on an update (wineboot -u) it
// refreshes the ones the Wine now running has; it never removes the ones
// it does not have. When the runner changes (another build, one with
// fewer DLLs), those an earlier Wine left stay behind, with that Wine's
// code, and a program that loads one may fail: .NET 5 and later take
// icu.dll whenever it is there, and the ICU an earlier Wine built in
// aborts the process under the current one.
//
// They are found on the disk, not from state.json: a prefix whose runner
// changed before cellar looked for them has them too. A file counts only
// when it carries Wine's builtin (or placeholder) signature and the
// runner has no file of its name, so what winetricks or an installer put
// there (native DLLs, without the signature) is never one.

// wineSigs are the signatures winebuild and wineboot write at offset 0x40
// of a builtin and of a placeholder (fake) DLL.
var wineSigs = [][]byte{[]byte("Wine builtin DLL"), []byte("Wine placeholder DLL")}

// sysDirs are the directories under system32 / syswow64 that wineboot
// fills, besides the directory itself.
var sysDirs = []string{"", "drivers", "wbem"}

// isWineBuiltin tells whether the file is one of Wine's own, by its
// signature.
func isWineBuiltin(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 0x40+32)
	n, _ := io.ReadFull(f, b)
	if n < 0x40+16 || b[0] != 'M' || b[1] != 'Z' {
		return false
	}
	for _, s := range wineSigs {
		if bytes.HasPrefix(b[0x40:n], s) {
			return true
		}
	}
	return false
}

// prefixArch is the arch line wine writes atop system.reg (win32, win64,
// arm64), "" when unreadable.
func prefixArch(pfx string) string {
	f, err := os.Open(filepath.Join(pfx, "system.reg"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 0; i < 10 && sc.Scan(); i++ {
		if a, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "#arch="); ok {
			return a
		}
	}
	return ""
}

// systemDirs maps each system directory of a prefix of this arch to the
// Windows architecture of the builtins in it.
func systemDirs(arch string) map[string]string {
	switch arch {
	case "win32":
		return map[string]string{"system32": "i386"}
	case "win64":
		return map[string]string{"system32": "x86_64", "syswow64": "i386"}
	case "arm64":
		return map[string]string{"system32": "aarch64", "syswow64": "i386"}
	}
	return nil
}

// StaleBuiltins lists Wine's files in the prefix's system directories that
// the runner lacks, as paths under drive_c/windows (staleBuiltins).
func StaleBuiltins(pfx string, r *runner.Runner) []string {
	return staleBuiltins(pfx, r.Builtins)
}

// staleBuiltins lists Wine's files in the prefix's system directories that
// the runner does not have, as paths under drive_c/windows
// ("syswow64/icu.dll"). builtins gives the runner's file names for an
// architecture, nil where it does not know them: those directories are
// left alone.
func staleBuiltins(pfx string, builtins func(arch string) map[string]bool) []string {
	win := filepath.Join(pfx, "drive_c", "windows")
	var out []string
	for dir, arch := range systemDirs(prefixArch(pfx)) {
		have := builtins(arch)
		if len(have) == 0 {
			continue
		}
		for _, sub := range sysDirs {
			rel := filepath.Join(dir, sub)
			ents, err := os.ReadDir(filepath.Join(win, rel))
			if err != nil {
				continue
			}
			for _, e := range ents {
				if !e.Type().IsRegular() || have[strings.ToLower(e.Name())] {
					continue
				}
				if isWineBuiltin(filepath.Join(win, rel, e.Name())) {
					out = append(out, filepath.ToSlash(filepath.Join(rel, e.Name())))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}
