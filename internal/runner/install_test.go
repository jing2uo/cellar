package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archiveReader(t *testing.T, headers ...tar.Header) *tar.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range headers {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(bytes.Repeat([]byte("x"), int(h.Size))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return tar.NewReader(&buf)
}

func TestUntarRejectsUnsafePaths(t *testing.T) {
	staging := t.TempDir()
	for _, tc := range []struct {
		name string
		h    tar.Header
		want string
	}{
		{"entry outside staging", tar.Header{Name: "../invalid", Typeflag: tar.TypeDir}, "unsafe path"},
		{"absolute symlink", tar.Header{Name: "runner/link", Typeflag: tar.TypeSymlink, Linkname: staging}, "unsafe symlink"},
		{"symlink outside installed tree", tar.Header{Name: "runner/link", Typeflag: tar.TypeSymlink, Linkname: ".."}, "unsafe symlink"},
		{"unresolved symlink with parent component", tar.Header{Name: "runner/link", Typeflag: tar.TypeSymlink, Linkname: "missing/../file"}, "cannot safely resolve archive symlink"},
		{"hard link outside installed tree", tar.Header{Name: "runner/link", Typeflag: tar.TypeLink, Linkname: "other/file"}, "unsafe hard link"},
		{"top-level symlink", tar.Header{Name: "runner", Typeflag: tar.TypeSymlink, Linkname: "other"}, "top-level entry is not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := untar(context.Background(), archiveReader(t, tc.h), t.TempDir())
			if tc.want == "unsafe path" && errors.Is(err, tar.ErrInsecurePath) {
				return // archive/tar can reject this first under GODEBUG=tarinsecurepath=0.
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("untar returned %v, want %q", err, tc.want)
			}
		})
	}
}

func TestUntarKeepsInternalLinksAfterMove(t *testing.T) {
	staging := t.TempDir()
	tr := archiveReader(t,
		tar.Header{Name: "runner/bin/tool", Typeflag: tar.TypeSymlink, Linkname: "../lib/tool"},
		tar.Header{Name: "runner/lib/tool", Typeflag: tar.TypeReg, Mode: 0o755, Size: 1},
		tar.Header{Name: "runner/bin/another-tool", Typeflag: tar.TypeLink, Linkname: "./runner/lib/tool"},
		tar.Header{Name: "runner/lib/tool-alias", Typeflag: tar.TypeSymlink, Linkname: "../bin/../lib/tool"},
		tar.Header{Name: "runner/lib/optional", Typeflag: tar.TypeSymlink, Linkname: "missing"},
		tar.Header{Name: "runner/lib-\xff/", Typeflag: tar.TypeDir, Format: tar.FormatGNU},
		tar.Header{Name: "runner/bin/legacy", Typeflag: tar.TypeSymlink, Linkname: "../lib-\xff", Format: tar.FormatGNU},
		tar.Header{Name: "runner/bin/legacy/data", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	)
	top, err := untar(context.Background(), tr, staging)
	if err != nil || top != "runner" {
		t.Fatalf("untar returned %q, %v", top, err)
	}
	installed := filepath.Join(t.TempDir(), "renamed")
	if err := os.Rename(filepath.Join(staging, top), installed); err != nil {
		t.Fatal(err)
	}
	tool, err := os.Stat(filepath.Join(installed, "lib/tool"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/tool", "bin/another-tool", "lib/tool-alias"} {
		fi, err := os.Stat(filepath.Join(installed, name))
		if err != nil || !os.SameFile(tool, fi) {
			t.Errorf("%s does not point to lib/tool: %v", name, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(installed, "lib-\xff/data")); err != nil || string(data) != "x" {
		t.Errorf("file written through internal directory symlink: %q, %v", data, err)
	}
}
