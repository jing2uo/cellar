//go:build !nogui

package gui

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// putDLL writes the least that passes for a 64-bit DLL built by Wine.
func putDLL(t *testing.T, library, wine, name string) {
	t.Helper()
	b := make([]byte, 0x90)
	copy(b, "MZ")
	copy(b[0x40:], "Wine builtin DLL")
	binary.LittleEndian.PutUint32(b[0x3c:], 0x80)
	copy(b[0x80:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[0x84:], 0x8664)
	f := filepath.Join(library, wine, "x86_64-windows", name)
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPatchInfoShipped(t *testing.T) {
	user, shipped := t.TempDir(), t.TempDir()
	dirs := []string{user, shipped}
	putDLL(t, shipped, "11.0", "ntdll.dll")
	putDLL(t, shipped, "10.0", "ntdll.dll")
	putDLL(t, user, "10.0", "ntdll.dll")

	info := patchInfo(dirs, "11.0", true)
	if len(info.DLLs) != 1 || info.DLLs[0].Name != "ntdll.dll" || !info.Shipped {
		t.Errorf("the package's DLLs: %+v", info)
	}
	if len(info.Others) != 1 || info.Others[0] != "10.0" {
		t.Errorf("others: %v", info.Others)
	}
	// The user's own for this Wine take the place of the package's.
	putDLL(t, user, "11.0", "kernelbase.dll")
	if info = patchInfo(dirs, "11.0", true); len(info.DLLs) != 1 || info.DLLs[0].Name != "kernelbase.dll" || info.Shipped {
		t.Errorf("the user's DLLs: %+v", info)
	}
	if info = patchInfo(dirs, "9.0", true); len(info.DLLs) != 0 || info.Shipped {
		t.Errorf("none for this Wine: %+v", info)
	}
}
