package runner

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"

	"github.com/jing2uo/cellar/internal/store"
)

// InstallOptions are what Install takes besides the archive's URL.
type InstallOptions struct {
	Name string // the runners/ directory; "" takes the archive's top directory
	Sums string // URL of the checksum file ("hash  name" lines); "" for none
	// Log gets a line per step and per 10% downloaded (the CLI's stderr).
	Log io.Writer
	// Progress is called as the download goes (total -1 when unknown).
	Progress func(done, total int64)
}

func (o InstallOptions) logf(format string, a ...any) {
	if o.Log != nil {
		fmt.Fprintf(o.Log, format+"\n", a...)
	}
}

// InstallID installs "<source>[@<version>]" from the catalog, or a URL.
func InstallID(ctx context.Context, id string, o InstallOptions) (string, error) {
	if strings.Contains(id, "://") {
		return Install(ctx, id, o)
	}
	r, err := Find(id)
	if err != nil {
		return "", err
	}
	if r.Installed {
		return r.InstallName(), nil
	}
	o.Name, o.Sums = r.InstallName(), r.Sums
	name, err := Install(ctx, r.URL, o)
	if err == nil {
		// What it is and when it was released: follow names go by it.
		if merr := writeMeta(name, r); merr != nil {
			o.logf("warning: %v", merr)
		}
	}
	return name, err
}

// Install downloads a .tar.xz / .tar.gz build, checks it against its
// checksum file when there is one, and unpacks it as runners/<name>. The
// archive is kept on disk until it is checked: nothing of a build that
// does not match is unpacked. Cancelling ctx stops it and leaves nothing.
func Install(ctx context.Context, url string, o InstallOptions) (string, error) {
	if !strings.HasSuffix(url, ".tar.xz") && !strings.HasSuffix(url, ".tar.gz") {
		return "", fmt.Errorf("unsupported archive %s", path.Base(url))
	}
	if o.Name != "" {
		if _, err := os.Stat(filepath.Join(store.RunnersDir(), o.Name)); err == nil {
			return "", fmt.Errorf("runner %q already installed", o.Name)
		}
	}
	if err := os.MkdirAll(store.RunnersDir(), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(store.RunnersDir(), ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	archive := filepath.Join(tmp, path.Base(url))
	o.logf("download %s", url)
	sums, err := download(ctx, url, archive, o)
	if err != nil {
		return "", err
	}
	if o.Sums != "" {
		switch err := verify(ctx, o.Sums, path.Base(url), sums); {
		case errors.Is(err, errNoSum):
			o.logf("warning: %v; not checked", err)
		case err != nil:
			return "", err
		default:
			o.logf("checksum ok")
		}
	}

	o.logf("unpack")
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var body io.Reader = bufio.NewReaderSize(f, 1<<20)
	if strings.HasSuffix(url, ".tar.xz") {
		body, err = xz.NewReader(body)
	} else {
		body, err = gzip.NewReader(body)
	}
	if err != nil {
		return "", err
	}
	out := filepath.Join(tmp, "out")
	top, err := untar(ctx, tar.NewReader(body), out)
	if err != nil {
		return "", err
	}
	name := o.Name
	if name == "" {
		name = top
	}
	src := filepath.Join(out, top)
	if _, err := os.Stat(filepath.Join(wineRoot(src), "bin", "wine")); err != nil {
		return "", fmt.Errorf("archive has no %s/bin/wine or %s/files/bin/wine", top, top)
	}
	dst := filepath.Join(store.RunnersDir(), name)
	if _, err := os.Stat(dst); err == nil {
		return "", fmt.Errorf("runner %q already installed", name)
	}
	if err := os.Rename(src, dst); err != nil {
		return "", err
	}
	// A build made for another system may not start here (missing
	// libraries): say so now rather than at the first prefix.
	if r, err := Resolve(name); err == nil && r.Version() == "" {
		o.logf("warning: %s does not run here (wine --version failed)", name)
	}
	return name, nil
}

// digests are an archive's checksums, of both kinds sums files use.
type digests struct{ sha256, sha512 string }

// download writes url to file, hashing it as it goes.
func download(ctx context.Context, url, file string, o InstallOptions) (digests, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return digests{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return digests{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return digests{}, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	f, err := os.Create(file)
	if err != nil {
		return digests{}, err
	}
	h256, h512 := sha256.New(), sha512.New()
	c := &counter{o: o, total: resp.ContentLength}
	_, err = io.Copy(io.MultiWriter(f, h256, h512, c), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if ctx.Err() != nil {
			return digests{}, ctx.Err()
		}
		return digests{}, err
	}
	return digests{hex.EncodeToString(h256.Sum(nil)), hex.EncodeToString(h512.Sum(nil))}, nil
}

// errNoSum: the source publishes checksums, but none for this archive
// (older releases predate them).
var errNoSum = errors.New("no checksum published")

// verify checks the archive name against the checksum file at sumsURL.
func verify(ctx context.Context, sumsURL, name string, got digests) error {
	req, err := http.NewRequestWithContext(ctx, "GET", sumsURL, nil)
	if err != nil {
		return err
	}
	resp, err := metaClient.Do(req)
	if err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return fmt.Errorf("%w for %s", errNoSum, name)
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("checksum: GET %s: %s", sumsURL, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("checksum: %w", err)
	}
	return checkSums(string(b), name, got)
}

// checkSums finds name in a sums file ("hash  name", "hash *name") and
// compares; the hash's length tells SHA-256 from SHA-512.
func checkSums(sums, name string, got digests) error {
	for _, line := range strings.Split(sums, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || path.Base(strings.TrimPrefix(f[1], "*")) != name {
			continue
		}
		want := strings.ToLower(f[0])
		var have string
		switch len(want) {
		case 64:
			have = got.sha256
		case 128:
			have = got.sha512
		default:
			return fmt.Errorf("checksum for %s: unknown hash %q", name, f[0])
		}
		if have != want {
			return fmt.Errorf("checksum mismatch for %s: the download is corrupt or not the published file", name)
		}
		return nil
	}
	return fmt.Errorf("%w for %s", errNoSum, name)
}

// untar extracts into dir, rejecting paths that escape it, and returns the
// single top-level directory name.
func untar(ctx context.Context, tr *tar.Reader, dir string) (string, error) {
	top := ""
	var root *os.Root
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		clean := filepath.Clean(h.Name)
		if !filepath.IsLocal(clean) {
			return "", fmt.Errorf("unsafe path in archive: %s", h.Name)
		}
		if clean == "." {
			continue
		}
		first, dst, _ := strings.Cut(clean, "/")
		if dst == "" && h.Typeflag != tar.TypeDir {
			return "", errors.New("archive top-level entry is not a directory")
		}
		if top == "" {
			top = first
			// Only top is moved into runners/. Keep links within that tree,
			// including while extracting into the private staging directory.
			tree := filepath.Join(dir, top)
			if err := os.MkdirAll(tree, 0o755); err != nil {
				return "", err
			}
			root, err = os.OpenRoot(tree)
			if err != nil {
				return "", err
			}
			defer root.Close()
		} else if first != top {
			return "", errors.New("archive has more than one top-level directory")
		}
		if dst == "" {
			continue
		}
		if h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeSymlink {
			if err := root.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(dst, 0o755)
		case tar.TypeReg:
			var f *os.File
			f, err = root.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777)
			if err == nil {
				err = copyFile(f, tr)
			}
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, dst)
		case tar.TypeLink:
			target, ok := strings.CutPrefix(filepath.Clean(h.Linkname), top+"/")
			if !ok {
				return "", fmt.Errorf("unsafe hard link in archive: %s", h.Linkname)
			}
			err = root.Link(target, dst)
		}
		if err != nil {
			return "", err
		}
	}
	if top == "" {
		return "", errors.New("empty archive")
	}
	// Root confines extraction operations, but Symlink stores its target as
	// given. Walk the private tree without following links to check each
	// symlink at its actual location, including hard-linked aliases. Use
	// filepath.WalkDir for Linux filenames that are not UTF-8.
	err := filepath.WalkDir(root.Name(), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(root.Name(), name)
		if err != nil {
			return err
		}
		return checkArchiveSymlink(root, rel)
	})
	if err != nil {
		return "", err
	}
	return top, nil
}

func checkArchiveSymlink(root *os.Root, name string) error {
	target, err := root.Readlink(name)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) {
		return fmt.Errorf("unsafe symlink in archive: %s -> %s", name, target)
	}
	depth := strings.Count(name, "/")
	descended := false
	for part := range strings.SplitSeq(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if descended {
				// A preceding component may itself be a link. Resolve the
				// raw path under Root instead of cleaning away the "..".
				if _, err := root.Stat(filepath.Dir(name) + "/" + target); err != nil {
					return fmt.Errorf("cannot safely resolve archive symlink %s -> %s: %w", name, target, err)
				}
				return nil
			}
			if depth == 0 {
				return fmt.Errorf("unsafe symlink in archive: %s -> %s", name, target)
			}
			depth--
		default:
			descended = true
		}
	}
	return nil
}

func writeFile(dst string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	return copyFile(f, r)
}

func copyFile(f *os.File, r io.Reader) error {
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// counter reports download progress: to Progress as it goes, and a log
// line per 10%.
type counter struct {
	o           InstallOptions
	total, n    int64
	lastPercent int64
}

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.o.Progress != nil {
		c.o.Progress(c.n, c.total)
	}
	if c.total > 0 {
		if pc := c.n * 100 / c.total; pc/10 != c.lastPercent/10 {
			c.lastPercent = pc
			c.o.logf("  %d%%", pc)
		}
	}
	return len(p), nil
}
