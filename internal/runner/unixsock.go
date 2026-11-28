package runner

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A unix socket's address holds at most 107 bytes of path (sun_path is 108
// with its NUL), and a package's data directory is
// ~/.var/app/<app id>/data/cellar: a long home or app id goes past it, and
// bind and connect fail with EINVAL. The kernel resolves the address as any
// path, though, so the socket's directory, held open, can stand in for the
// long part: /proc/self/fd/<fd>/agent.sock. A chdir would do too, but it
// changes the whole process's directory under its other goroutines.
const maxSunPath = 107

// withShortPath calls fn with a socket address naming path that fits.
func withShortPath(path string, fn func(addr string) error) error {
	if len(path) <= maxSunPath {
		return fn(path)
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	addr := fmt.Sprintf("/proc/self/fd/%d/%s", d.Fd(), filepath.Base(path))
	if len(addr) > maxSunPath {
		return fmt.Errorf("socket name %q too long", filepath.Base(path))
	}
	return fn(addr)
}

// listenUnix listens on a socket at path, of any length, readable only by
// its owner. Closing the listener leaves the file: its address may be a
// /proc/self/fd name gone by then, so removeSocket removes it.
func listenUnix(path string) (*net.UnixListener, error) {
	var ln *net.UnixListener
	err := withShortPath(path, func(addr string) error {
		l, err := net.Listen("unix", addr)
		if err != nil {
			return err
		}
		ln = l.(*net.UnixListener)
		ln.SetUnlinkOnClose(false)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		os.Remove(path)
		return nil, err
	}
	return ln, nil
}

// dialUnix connects to the socket at path, of any length.
func dialUnix(path string, timeout time.Duration) (net.Conn, error) {
	var c net.Conn
	err := withShortPath(path, func(addr string) (err error) {
		c, err = net.DialTimeout("unix", addr, timeout)
		return err
	})
	return c, err
}

// socketID identifies the socket file this listener made, so that one
// agent going does not remove the socket of the next.
func socketID(path string) (dev, ino uint64, ok bool) {
	var st syscall.Stat_t
	if syscall.Lstat(path, &st) != nil {
		return 0, 0, false
	}
	return uint64(st.Dev), st.Ino, true
}

// claimSocket makes way for a new listener at path: a socket nobody
// listens on any more (its agent died) is removed; a live one is kept, and
// is an error.
func claimSocket(path string) error {
	c, err := dialUnix(path, time.Second)
	if err == nil {
		c.Close()
		return fmt.Errorf("%s: another agent listens there", path)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return os.Remove(path)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}
