package tmuxcompat

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Closes crux#595's tmuxcompat residue: tmuxListens' four answers, ttyName's
// device-path arms, the start-server command's acceptance closure, title's
// three fallbacks, and serverMain's serving path, which only a real server
// process with a working backend reaches.

// fakeServerBackendEnv marks a re-exec'd server child (TestMain hands it to
// Main) as one that should use the test fake backend instead of the
// libghostty one newBackend names — without it a default build's server
// child refuses every startup, which is the path TestSeparateServerProcess
// already covers.
const fakeServerBackendEnv = "CTM_TEST_FAKE_SERVER_BACKEND"

// tmuxListens must answer false only for a socket that speaks our protocol:
// no socket, a socket that dies on connect, and one that never answers all
// read as somebody else's server.
func TestTmuxListensOnlyOurProtocol(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctm")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "sock")

	if tmuxListens(path) {
		t.Fatal("a missing socket read as a foreign server")
	}

	serve := func(handle func(net.Conn)) *net.UnixListener {
		t.Helper()
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go handle(conn)
			}
		}()
		return ln
	}

	dying := serve(func(conn net.Conn) { conn.Close() })
	if !tmuxListens(path) {
		t.Fatal("a socket that dies on connect read as ours")
	}
	dying.Close()
	os.Remove(path)

	silent := serve(func(conn net.Conn) {
		buf := make([]byte, 128)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	})
	if !tmuxListens(path) {
		t.Fatal("a socket that never answers read as ours")
	}
	silent.Close()
	os.Remove(path)

	answering := serve(func(conn net.Conn) {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 128)
		if _, err := conn.Read(buf); err != nil {
			return
		}
		_, _ = conn.Write([]byte("{}\n"))
	})
	if tmuxListens(path) {
		t.Fatal("a socket answering our protocol read as a foreign server")
	}
	answering.Close()
}

// ttyName resolves a terminal's device path through /proc/self/fd, falls
// back to scanning /dev for a non-symlink system, and reports "" for
// anything that is not a terminal.
func TestTTYNamePaths(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	if name := ttyName(slave); !strings.HasPrefix(name, "/dev/") {
		t.Fatalf("ttyName of a pty slave = %q, want a /dev path", name)
	}

	regular := filepath.Join(t.TempDir(), "not-a-terminal")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(regular)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if name := ttyName(f); name != "" {
		t.Fatalf("ttyName of a regular file = %q, want \"\"", name)
	}

	closed, err := os.Open(regular)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if name := ttyName(closed); name != "" {
		t.Fatalf("ttyName of a closed file = %q, want \"\"", name)
	}
}

// start-server is the one command whose runner is the plain acceptance
// closure: against a live server it must succeed and change nothing. The
// window-option spellings ride along: their table entries are thin closures
// over setOption/showOptions that no other test spells by name.
func TestStartServerAgainstALiveServer(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "keeper", "sleep 60")
	h.must("start-server")
	if _, ok := h.tmux("has-session", "-t", "keeper"); !ok {
		t.Fatal("start-server disturbed a live session")
	}
	h.must("set-window-option", "-t", "keeper", "remain-on-exit", "on")
	h.must("show-window-options", "-t", "keeper", "remain-on-exit")
}

// title names the session's program: the running process while it lives,
// the command's base name once the pane is dead with a command, and "shell"
// for a dead pane that ran the default shell. (host.show targets hive-a,
// the session name the harness's helpers are hard-wired to.)
func TestSessionTitleNamesTheProgram(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "sleep", "60")
	if got := h.show("#{pane_current_command}"); got != "sleep" {
		t.Fatalf("a live pane's title = %q, want sleep", got)
	}

	h.must("set-option", "-t", "hive-a", "remain-on-exit", "on")
	if out, ok := h.tmux("respawn-pane", "-k", "-t", "hive-a", "--", "/no/such/binary", "x"); ok || !strings.Contains(out, "respawn pane failed") {
		t.Fatalf("respawn of a missing binary: %q (%v)", out, ok)
	}
	h.eventually("the failed respawn's pane to die", func() bool { return h.show("#{pane_dead}") == "1" })
	// The pane is dead but the SIGHUP'd process may not be reaped yet, and
	// while /proc still answers for its pid title resolves the live-process
	// fallback, so the command's base name only wins once it is gone.
	h.eventually("the dead pane's title to be the command's base name", func() bool { return h.show("#{window_name}") == "binary" })

	h.must("kill-session", "-t", "hive-a")
	h.must("new-session", "-d", "-s", "hive-a", ";", "set-option", "-t", "hive-a", "remain-on-exit", "on")
	h.must("send-keys", "-t", "hive-a", "exit", "Enter")
	h.eventually("the default shell to die", func() bool { return h.show("#{pane_dead}") == "1" })
	if got := h.show("#{window_name}"); got != "shell" {
		t.Fatalf("a dead default shell's title = %q, want shell", got)
	}
}

// serverMain's serving path: a child process on the socket descriptors
// startServer passes (listener on 3, report pipe on 4) serves clients and
// exits 0 on kill-server, unlinking its socket. The child uses the fake
// backend through TestMain, so the path runs in a default build too.
func TestServerMainServesAndExitsClean(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctm")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	f, err := ln.File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, serverArg, path)
	cmd.ExtraFiles = []*os.File{f, w}
	cmd.Env = append(os.Environ(), fakeServerBackendEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	msg, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg) > 0 {
		_ = cmd.Wait()
		t.Fatalf("server child did not start: %s", msg)
	}

	client := func(args ...string) int {
		var out bytes.Buffer
		runner := &runner{stdout: &out, stderr: &out, start: func(*net.UnixListener, string) error {
			return errors.New("the server child should already be listening")
		}}
		return runner.run(append([]string{"-S", path}, args...))
	}
	if code := client("new-session", "-d", "-s", "hive-a", "sleep 60"); code != 0 {
		_ = cmd.Wait()
		t.Fatalf("new-session against the server child: exit %d", code)
	}
	if code := client("kill-server"); code != 0 {
		_ = cmd.Wait()
		t.Fatalf("kill-server against the server child: exit %d", code)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server child exit: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("server child left its socket behind: %v", err)
	}
}
