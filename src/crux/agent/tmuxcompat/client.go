package tmuxcompat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
	"github.com/hivecommons/hive/crux/telemetry"
)

// version is what -V and #{version} report.
const version = "crux (tmux-compatible)"

// serverArg makes the program run a server; the socket path follows. The
// listening socket is descriptor 3 and the client's report pipe 4.
const serverArg = "__crux-tmux-server"

// newBackend makes the server's backend. It always fails in builds without
// -tags libghostty; linters see that through a direct call.
var newBackend = sessionbackend.NewLibghostty

// Main is the crux-tmux program.
func Main(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == serverArg {
		return serverMain(args[1], stderr)
	}
	return (&runner{stdin: stdin, stdout: stdout, stderr: stderr, start: startServer}).run(args)
}

// serverMain is the server process.
func serverMain(path string, stderr io.Writer) int {
	// Not inherited by sessions, or a client would wait for them.
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	report := os.NewFile(4, "report")
	logger := serverLogger(stderr)
	backend, err := newBackend()
	var ln net.Listener
	if err == nil {
		file := os.NewFile(3, path)
		ln, err = net.FileListener(file)
		file.Close()
	}
	if err != nil {
		fmt.Fprint(report, err)
		report.Close()
		// The client reads the cause from the report pipe; this record is
		// the server's own trace, leveled like every other operational
		// record instead of a bare line (crux#469).
		logger.Error("session server: startup failed", "err", err)
		return 1
	}
	report.Close()
	// A listener made from a descriptor does not remember its path.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	_ = os.Chdir("/")
	_ = Serve(ctx, &unlinkingListener{Listener: ln, path: path}, path, backend, WithLogger(logger))
	return 0
}

// serverLogger builds the server process's operational logger the way those
// two build theirs: a leveled slog text handler on stderr, filtered by
// CRUX_LOG_LEVEL (warn by default), bridged onto the OTel logs pipeline by
// telemetry.SlogHandler when one is registered. The server registers no
// pipeline itself, so the bridge is a passthrough, and startServer leaves
// the spawned server's stderr at /dev/null, so its records are discarded.
// An unusable level must not take the server down: it is reported and the
// default kept.
func serverLogger(w io.Writer) *slog.Logger {
	level := slog.LevelWarn
	if s := os.Getenv(telemetry.LogLevelEnvVar); s != "" {
		if l, err := telemetry.ParseLogLevel(s); err != nil {
			fmt.Fprintln(w, "crux-tmux:", err)
		} else {
			level = l
		}
	}
	return slog.New(telemetry.SlogHandler("crux-tmux",
		slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})))
}

// unlinkingListener removes its socket file when it is closed.
type unlinkingListener struct {
	net.Listener
	path string
}

func (l *unlinkingListener) Close() error {
	_ = os.Remove(l.path)
	return l.Listener.Close()
}

// startServer runs a server process on ln. The process keeps the calling
// client's environment, like a tmux server: it is the sessions' global one.
func startServer(ln *net.UnixListener, path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	file, err := ln.File()
	if err != nil {
		return err
	}
	defer file.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(exe, serverArg, path) // #nosec G204 -- self re-exec: exe is os.Executable() and path is the server's own socket path, both fixed before any client command is parsed
	cmd.ExtraFiles = []*os.File{file, w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	if msg, err := io.ReadAll(r); err != nil || len(msg) > 0 {
		_ = cmd.Wait()
		return fmt.Errorf("server did not start: %s", msg)
	}
	return cmd.Process.Release()
}

// runner is one client invocation.
type runner struct {
	stdin          *os.File
	stdout, stderr io.Writer
	start          func(ln *net.UnixListener, path string) error
}

func (r *runner) fail(err error) int {
	fmt.Fprintln(r.stderr, err)
	return 1
}

func (r *runner) run(args []string) int {
	f, err := parseFlags("crux-tmux", "2CDc:f:L:lNqS:T:uUvV", args)
	if err != nil {
		return r.fail(err)
	}
	if f.has('V') {
		fmt.Fprintln(r.stdout, "tmux", version)
		return 0
	}
	if f.has('c') || f.has('C') {
		return r.fail(errors.New("-c and -C are not supported by crux-tmux"))
	}
	path, err := socketPath(f.set['S'], f.set['L'])
	if err != nil {
		return r.fail(err)
	}
	req := request{Argv: f.args, TTY: r.terminal()}
	req.Cwd, _ = os.Getwd()
	if readsStdin(f.args) {
		if req.Stdin, err = io.ReadAll(io.LimitReader(r.stdin, maxMessage/2)); err != nil {
			return r.fail(err)
		}
	}
	starts := serverStart(f.args)
	// A server that is just exiting closes the connection without a reply
	// and without having run anything.
	for try := 0; ; try++ {
		conn, err := connect(path)
		if err != nil && starts {
			conn, err = r.connectOrStart(path)
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return r.fail(fmt.Errorf("no server running on %s", path))
		}
		if err != nil {
			var errno syscall.Errno
			if !errors.As(err, &errno) {
				return r.fail(err)
			}
			msg := errno.Error()
			if errno == syscall.ENOENT {
				msg = "No such file or directory" // as C spells it
			}
			return r.fail(fmt.Errorf("error connecting to %s (%s)", path, msg))
		}
		code, answered := r.converse(conn, req)
		conn.Close()
		if answered {
			return code
		}
		if !starts || try == 5 {
			if tmuxListens(path) {
				return r.fail(fmt.Errorf("%s belongs to a tmux server; end its sessions before switching to crux-tmux", path))
			}
			return r.fail(fmt.Errorf("no server running on %s", path))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// tmuxListens reports whether something other than us still serves path.
func tmuxListens(path string) bool {
	time.Sleep(100 * time.Millisecond) // for our own server to finish exiting
	conn, err := connect(path)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if writeJSON(conn, request{Argv: []string{"list-commands", "has-session"}}) != nil {
		return true
	}
	var rep reply
	return json.NewDecoder(conn).Decode(&rep) != nil
}

func connect(path string) (net.Conn, error) {
	return net.DialTimeout("unix", path, 5*time.Second)
}

// connectOrStart starts a server unless another client just did.
func (r *runner) connectOrStart(path string) (net.Conn, error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600) // #nosec G304 -- the lock file sits beside the server socket in the session's own runtime dir; O_NOFOLLOW|O_CLOEXEC open for flock
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	conn, err := connect(path)
	if err == nil {
		return conn, nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		_ = os.Remove(path) // left by a server that was killed
	} else if !errors.Is(err, syscall.ENOENT) {
		return nil, err
	}
	old := syscall.Umask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	if err := r.start(ln, path); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return connect(path)
}

// terminal describes stdin if it is a terminal.
func (r *runner) terminal() *terminal {
	if r.stdin == nil {
		return nil
	}
	size, err := pty.GetsizeFull(r.stdin)
	if err != nil {
		return nil
	}
	return &terminal{
		Path: ttyName(r.stdin), Cols: int(size.Cols), Rows: int(size.Rows),
		PID: os.Getpid(), Term: os.Getenv("TERM"),
	}
}

// ttyName finds the terminal's device path, which names the client.
func ttyName(f *os.File) string {
	for _, link := range []string{fmt.Sprintf("/proc/self/fd/%d", f.Fd()), fmt.Sprintf("/dev/fd/%d", f.Fd())} {
		if name, err := os.Readlink(link); err == nil && len(name) > 5 && name[:5] == "/dev/" {
			return name
		}
	}
	// macOS has no such links: look for the device itself.
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	names, _ := filepath.Glob("/dev/tty*")
	for _, name := range names {
		if dev, err := os.Stat(name); err == nil && os.SameFile(st, dev) {
			return name
		}
	}
	return ""
}

// converse sends the request and handles the replies. answered is false if
// the server closed the connection instead.
func (r *runner) converse(conn net.Conn, req request) (code int, answered bool) {
	if writeJSON(conn, req) != nil {
		return 0, false
	}
	lines := bufio.NewScanner(conn)
	lines.Buffer(make([]byte, 0, 64<<10), maxMessage)
	var rep reply
	if !lines.Scan() || json.Unmarshal(lines.Bytes(), &rep) != nil {
		return 0, false
	}
	_, _ = io.WriteString(r.stdout, rep.Stdout)
	_, _ = io.WriteString(r.stderr, rep.Stderr)
	if rep.Attach {
		return r.attached(conn, lines), true
	}
	return rep.Code, true
}

const (
	enterTerminal = "\x1b[?1049h\x1b[H\x1b[2J"
	leaveTerminal = "\x1b[?1l\x1b[?66l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1006l\x1b[?2004l\x1b[?2026l\x1b[0m\x1b[?25h\x1b[?1049l"
)

// attached relays between the terminal and the server until either ends.
func (r *runner) attached(conn net.Conn, lines *bufio.Scanner) int {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	restore, err := makeRaw(r.stdin)
	if err != nil {
		return r.fail(fmt.Errorf("open terminal failed: %w", err))
	}
	_, _ = io.WriteString(r.stdout, enterTerminal)
	typed := make(chan []byte)
	quit := make(chan struct{})
	defer close(quit)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := r.stdin.Read(buf)
			if n > 0 {
				select {
				case typed <- append([]byte(nil), buf[:n]...):
				case <-quit:
					return
				}
			}
			if err != nil {
				conn.Close() // the terminal is gone
				return
			}
		}
	}()
	go func() {
		for {
			var in input
			select {
			case <-quit:
				return
			case in.In = <-typed:
			case sig := <-signals:
				if sig != syscall.SIGWINCH {
					conn.Close()
					return
				}
				size, err := pty.GetsizeFull(r.stdin)
				if err != nil {
					continue
				}
				in.Cols, in.Rows = int(size.Cols), int(size.Rows)
			}
			if writeJSON(conn, in) != nil {
				return
			}
		}
	}()
	end := ""
	for lines.Scan() {
		var rep reply
		if json.Unmarshal(lines.Bytes(), &rep) != nil {
			break
		}
		if len(rep.Out) > 0 {
			if _, err := r.stdout.Write(rep.Out); err != nil {
				break
			}
		}
		if rep.End != "" {
			end = rep.End
			break
		}
	}
	_, _ = io.WriteString(r.stdout, leaveTerminal)
	restore()
	if end == "" {
		end = "[lost server]"
	}
	fmt.Fprintln(r.stdout, end)
	return 0
}
