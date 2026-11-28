package runner

// A prefix's wineserver lives in the pid namespace of the Flatpak instance
// that started it, and every instance has its own: a menu launcher's, the
// GUI's after a restart. Instances share /tmp, so a wine started in another
// instance finds the server's socket and joins it, but the server knows its
// clients by the pids they give and signals them by pid, and a foreign pid
// names some other process here: `cellar ps` from a restarted GUI ended an
// app's virtual desktop, and the app with it. So a wine command whose
// server is foreign is handed to an agent in the server's instance: each
// `cellar run` serves one while its server is up (Serve), and Command runs
// such commands as `cellar wine-proxy` (Proxy), which hands them over.
//
// Across apps (Cellar managing a package's prefix, lock.go) there is no
// shared /tmp to find the agent in: the package's agent also listens in
// the data directory, and such a request names its program (wine,
// wineserver) rather than giving a path, and carries only the prefix's
// variables, since the rest describe the sandbox it came from.

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// proxyNoAgent is Proxy's exit code when no agent took the command.
const proxyNoAgent = 125

// ProxyCommand is the hidden cellar command Command runs for a foreign
// server: `cellar wine-proxy <wine> args...`, with the prefix in WINEPREFIX.
const ProxyCommand = "wine-proxy"

type owner int

const (
	noServer owner = iota
	localServer
	foreignServer
)

// serverDir is the prefix's wineserver directory, as Wine names it:
// /tmp/.wine-<uid>/server-<dev>-<inode>; "" for a prefix that is not there.
func serverDir(prefix string) string {
	var st syscall.Stat_t
	if syscall.Stat(prefix, &st) != nil {
		return ""
	}
	return filepath.Join("/tmp", fmt.Sprintf(".wine-%d", os.Getuid()), fmt.Sprintf("server-%x-%x", st.Dev, st.Ino))
}

// serverOwner tells whose namespace the prefix's wineserver is in. The
// server holds a write lock on its lock file; the kernel gives the holder's
// pid as this namespace sees it, 0 for one out of its sight.
func serverOwner(prefix string) owner {
	dir := serverDir(prefix)
	if dir == "" {
		return noServer
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR, 0)
	if err != nil {
		return noServer
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk) != nil || lk.Type == syscall.F_UNLCK {
		return noServer
	}
	if lk.Pid == 0 {
		return foreignServer
	}
	// A parent namespace (the host) sees the pid of a server in a child.
	theirs, err1 := os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", lk.Pid))
	ours, err2 := os.Readlink("/proc/self/ns/pid")
	if err1 == nil && err2 == nil && theirs != ours {
		return foreignServer
	}
	return localServer
}

// Frames on an agent connection: a kind byte, a length, the payload.
const (
	frameStdout = 'o'
	frameStderr = 'e'
	frameExit   = 'x' // int32 exit code
	frameRefuse = 'n' // the server is not this agent's (any more)
	frameSignal = 's' // client to agent: one byte, the signal number
)

type proxyRequest struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
	// Cross: from another app's sandbox (a cellar outside the package).
	// Argv[0] is then a tool, wine or wineserver, Env a few allowed
	// variables: crossCommand.
	Cross bool `json:"cross,omitempty"`
}

// Limits of the protocol. A peer sending more is not a cellar: it is cut
// off, before anything its sizes ask for is allocated.
const (
	maxRequest = 1 << 20  // the request line: argv, env (all of it, between instances of one app)
	maxFrame   = 64 << 10 // an output frame; frameWriter splits writes to fit
)

// errProtocol: the peer broke the framing or its limits.
var errProtocol = errors.New("agent protocol: bad frame")

func writeFrame(w io.Writer, kind byte, p []byte) error {
	h := make([]byte, 5, 5+len(p))
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(p)))
	_, err := w.Write(append(h, p...))
	return err
}

// readFrame reads a frame of at most max bytes.
func readFrame(r io.Reader, max int) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > uint32(max) {
		return h[0], nil, errProtocol
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return h[0], p, err
}

// readRequest reads the request line, of at most maxRequest bytes.
func readRequest(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) > maxRequest {
			return nil, errProtocol
		}
		line = append(line, chunk...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

// frameWriter sends a stream as frames. A client gone is not the command's
// problem: it swallows the error so the command never blocks on its output.
type frameWriter struct {
	mu   *sync.Mutex
	conn net.Conn
	kind byte
}

func (w frameWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for rest := p; len(rest) > 0; {
		n := min(len(rest), maxFrame)
		writeFrame(w.conn, w.kind, rest[:n])
		rest = rest[n:]
	}
	return len(p), nil
}

// Serve runs an agent for the prefix's wineserver: once the server is up
// and ours, it takes wine commands from other instances on a socket in the
// server's directory, and, the package's own cellar, from Cellar outside
// the package on one in the data directory (store.AgentSocket; /tmp is
// not shared across apps). The returned done stops it; done(true) first
// waits for the server to go, so programs the run leaves behind stay
// manageable from other instances. With the server foreign it serves
// nothing.
// prefixEnv gives the prefix's [env] as cellar.toml has it now: a command
// from outside runs with it, not with variables the outside sends.
func (r *Runner) Serve(prefix string, prefixEnv func() map[string]string) (done func(linger bool)) {
	stop := make(chan struct{})
	var (
		mu      sync.Mutex
		ls      []net.Listener
		cleanup []func()
		active  sync.WaitGroup // commands taken, not answered yet
	)
	data := ""
	if s := sessionFor(prefix); s != nil && s.role == inside {
		data = s.agentPath
	}
	go func() {
		for {
			if ownerOf(prefix) == localServer {
				var b [4]byte
				rand.Read(b[:])
				var got []net.Listener
				var undo []func()
				if dir := serverDir(prefix); dir != "" {
					if l, err := net.Listen("unix", filepath.Join(dir, "cellar-"+hex.EncodeToString(b[:])+".sock")); err == nil {
						got = append(got, l)
					}
				}
				if data != "" {
					if l, rm, err := listenData(data); err == nil {
						got, undo = append(got, l), append(undo, rm)
					} else {
						fmt.Fprintln(os.Stderr, "cellar: agent:", err)
					}
				}
				mu.Lock()
				select {
				case <-stop:
					mu.Unlock()
					for _, l := range got {
						l.Close()
					}
					for _, f := range undo {
						f()
					}
					return
				default:
					ls, cleanup = got, undo
				}
				mu.Unlock()
				for _, l := range got {
					go func() {
						for {
							c, err := l.Accept()
							if err != nil {
								return
							}
							active.Add(1)
							go func() { defer active.Done(); r.serveConn(c, prefix, prefixEnv) }()
						}
					}()
				}
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	var once sync.Once
	return func(linger bool) {
		once.Do(func() {
			mu.Lock()
			serving := len(ls) > 0
			mu.Unlock()
			for linger && serving && ownerOf(prefix) == localServer {
				time.Sleep(time.Second)
			}
			mu.Lock()
			close(stop)
			for _, l := range ls {
				l.Close() // a unix listener removes its socket file
			}
			for _, f := range cleanup {
				f()
			}
			mu.Unlock()
			// A command taken is answered before cellar goes: one that
			// ended the server (wineboot -k from outside) ends the
			// linger above while its exit code is still to be sent.
			if linger {
				active.Wait()
			}
		})
	}
}

// ownerOf is serverOwner; a variable for the tests, which have no Wine.
var ownerOf = serverOwner

// listenData listens on the data directory's agent socket. The returned
// function, for once the listener is closed, removes the socket file if it
// is still the one made here: the same file, and nobody listening on it
// (an inode can be reused by the next agent's socket).
func listenData(path string) (net.Listener, func(), error) {
	if err := claimSocket(path); err != nil {
		return nil, nil, err
	}
	l, err := listenUnix(path)
	if err != nil {
		return nil, nil, err
	}
	dev, ino, _ := socketID(path)
	return l, func() {
		if d, i, ok := socketID(path); !ok || d != dev || i != ino {
			return
		}
		claimSocket(path)
	}, nil
}

func (r *Runner) serveConn(c net.Conn, prefix string, prefixEnv func() map[string]string) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := readRequest(br)
	if err != nil {
		return
	}
	var req proxyRequest
	if json.Unmarshal(line, &req) != nil || len(req.Argv) == 0 {
		return
	}
	if ownerOf(prefix) != localServer {
		writeFrame(c, frameRefuse, nil)
		return
	}
	var mu sync.Mutex
	cmd := exec.Command(req.Argv[0], req.Argv[1:]...)
	cmd.Env, cmd.Dir = req.Env, req.Dir
	if req.Cross {
		cmd = r.crossCommand(prefix, req, prefixEnv)
	}
	// It runs in this side's group: it holds the run lock (lock.go).
	inherit(cmd, prefix)
	cmd.Stdout = frameWriter{&mu, c, frameStdout}
	cmd.Stderr = frameWriter{&mu, c, frameStderr}
	// Programs it starts inherit its output; past its own exit, stop
	// waiting for theirs.
	cmd.WaitDelay = 2 * time.Second
	code := 0
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(cmd.Stderr, "cellar agent: %v\n", err)
		code = 127
	} else {
		go func() {
			for {
				// Only signals come this way, a byte each; anything else
				// ends the conversation (the command runs on).
				kind, p, err := readFrame(br, 1)
				if err != nil || kind != frameSignal || len(p) != 1 {
					c.Close()
					return
				}
				cmd.Process.Signal(syscall.Signal(p[0]))
			}
		}()
		cmd.Wait()
		code = cmd.ProcessState.ExitCode()
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	mu.Lock()
	writeFrame(c, frameExit, b[:])
	mu.Unlock()
}

// crossCommand is a request from another app's sandbox. Its paths and its
// environment mean nothing here: the program is named by tool and is this
// side's (r), the environment this agent's own with the prefix's [env]
// (prefixEnv, from cellar.toml as this side reads it) and the few
// variables crossVar allows over it, and a directory not here falls back
// to the prefix.
//
// The agent is not a security boundary, and does not try to be one: Cellar
// is our own app, and whoever can reach this socket can write the prefix
// and the package's data directory anyway. Taking only a wine tool and an
// allow-list of variables is about running wine correctly in this sandbox
// (no paths or loader settings from the other one), not about what the
// other side may do. Not starting the package's own apps from outside is a
// matter for the CLI there (run --exe), for the user's sake.
func (r *Runner) crossCommand(prefix string, req proxyRequest, prefixEnv func() map[string]string) *exec.Cmd {
	bin := ""
	switch req.Argv[0] {
	case "wine":
		bin = r.Wine
	case "wineserver":
		bin = r.Wineserver
	}
	cmd := exec.Command(bin, req.Argv[1:]...)
	if bin == "" {
		cmd.Err = fmt.Errorf("not a wine tool: %q", req.Argv[0])
	}
	env := map[string]string{}
	if prefixEnv != nil {
		maps.Copy(env, prefixEnv())
	}
	for _, kv := range req.Env {
		if k, v, ok := strings.Cut(kv, "="); ok && crossVar(k) {
			env[k] = v
		}
	}
	cmd.Env = r.Environ(prefix, env)
	cmd.Dir = req.Dir
	if fi, err := os.Stat(req.Dir); err != nil || !fi.IsDir() {
		cmd.Dir = prefix
	}
	return cmd
}

// crossEnv is what of a cellar's environment goes with a wine command into
// another app's sandbox: crossVar's.
func crossEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); crossVar(k) {
			out = append(out, kv)
		}
	}
	return out
}

// crossVar is the allow-list of variables a command from outside brings:
// what the cellar outside chose for this one command (Wine's debug
// channels and DLL overrides, set per command, as wineboot's) and the
// locale, which cellar.toml's locale sets in both. The rest of the
// prefix's [env] the agent reads itself.
func crossVar(k string) bool {
	return k == "WINEDEBUG" || k == "WINEDLLOVERRIDES" || k == "LANG" || k == "LANGUAGE" || strings.HasPrefix(k, "LC_")
}

// ErrNoAgent is what a wine command for a server in another instance
// fails with when no agent there takes it.
var ErrNoAgent = errors.New("this prefix's Wine runs in another cellar instance (a menu launcher, or a window since closed) that takes no requests; end its programs there, or wait for them to exit")

// Proxy is `cellar wine-proxy`: it runs argv through an agent of the
// server WINEPREFIX names, relaying output, signals and the exit code.
// `cellar wine-proxy --agent <socket> <tool> args...` hands it to a
// package's agent from outside the package (Command).
func Proxy(argv []string) int {
	if len(argv) >= 3 && argv[0] == "--agent" {
		return proxyCross(argv[1], os.Environ(), argv[2:], os.Stdout, os.Stderr)
	}
	if len(argv) == 0 {
		return 2
	}
	dir, _ := os.Getwd()
	req, _ := json.Marshal(proxyRequest{Argv: argv, Env: os.Environ(), Dir: dir})
	socks, _ := filepath.Glob(filepath.Join(serverDir(os.Getenv("WINEPREFIX")), "cellar-*.sock"))
	for _, s := range socks {
		c, err := net.Dial("unix", s)
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) {
				os.Remove(s) // its agent died without cleaning up
			}
			continue
		}
		if code, ok := proxyOn(c, req, os.Stdout, os.Stderr); ok {
			return code
		}
	}
	fmt.Fprintln(os.Stderr, "cellar:", ErrNoAgent)
	return proxyNoAgent
}

// proxyCross runs a wine tool through the package's agent at sock. The
// package took the run lock a moment before its server (and so its agent)
// comes up: a missing agent is waited for a little.
func proxyCross(sock string, environ, argv []string, stdout, stderr io.Writer) int {
	dir, _ := os.Getwd()
	req, _ := json.Marshal(proxyRequest{Argv: argv, Env: crossEnv(environ), Dir: dir, Cross: true})
	deadline := time.Now().Add(agentWait)
	for {
		c, err := dialUnix(sock, time.Second)
		if err == nil {
			if code, ok := proxyOn(c, req, stdout, stderr); ok {
				return code
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Fprintln(stderr, "cellar:", ErrPackageNoAgent)
	return proxyNoAgent
}

// agentWait is how long proxyCross waits for an agent to come up.
var agentWait = 3 * time.Second

// proxyOn runs the request on one agent; false if it refused.
func proxyOn(c net.Conn, req []byte, stdout, stderr io.Writer) (int, bool) {
	defer c.Close()
	if _, err := c.Write(append(req, '\n')); err != nil {
		return 0, false
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		for s := range sigs {
			writeFrame(c, frameSignal, []byte{byte(s.(syscall.Signal))})
		}
	}()
	for {
		kind, p, err := readFrame(c, maxFrame)
		if err != nil {
			fmt.Fprintln(stderr, "cellar: the agent running this command went away")
			return 125, true
		}
		switch kind {
		case frameStdout:
			stdout.Write(p)
		case frameStderr:
			stderr.Write(p)
		case frameRefuse:
			return 0, false
		case frameExit:
			if len(p) == 4 {
				return int(int32(binary.BigEndian.Uint32(p))), true
			}
			return 125, true
		}
	}
}
