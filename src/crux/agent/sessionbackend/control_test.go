package sessionbackend

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// shortDir is a private dir whose socket paths fit sockaddr_un on macOS too.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "crux-sb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func call(t *testing.T, runDir, id, request string) controlReply {
	t.Helper()
	conn, err := net.Dial("unix", ControlSocketPath(runDir, id))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintln(conn, request)
	var r controlReply
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		t.Fatalf("%s: %v", request, err)
	}
	return r
}

func eachBackend(t *testing.T, check func(*testing.T, Backend)) {
	t.Run("tmux", func(t *testing.T) { check(t, NewTmux()) })
	t.Run("libghostty", func(t *testing.T) {
		b, err := NewLibghostty()
		if err != nil {
			t.Skip(err)
		}
		check(t, b)
	})
}

func TestControlSocket(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		dir := shortDir(t)
		s, err := SpawnControlled(b, SpawnOptions{ID: "ctl", Argv: []string{"sh", "-c", "stty -echo; echo up; exec cat"}}, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Kill()
		path := ControlSocketPath(dir, "ctl")
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode = %v, %v; want 0600", info, err)
		}
		r := call(t, dir, "ctl", `{"op":"info"}`)
		if !r.OK || r.ID != "ctl" || r.Backend != b.Kind() || r.Exited || r.Piped {
			t.Fatalf("info = %+v", r)
		}
		eventually(t, "startup", func() bool { return strings.Contains(call(t, dir, "ctl", `{"op":"capture"}`).Text, "up") })
		if r := call(t, dir, "ctl", `{"op":"type","text":"typed é"}`); !r.OK {
			t.Fatalf("type = %+v", r)
		}
		if r := call(t, dir, "ctl", `{"op":"keys","keys":["Enter"]}`); !r.OK {
			t.Fatalf("keys = %+v", r)
		}
		eventually(t, "typed text", func() bool {
			return strings.Contains(call(t, dir, "ctl", `{"op":"capture","scrollback":true}`).Text, "typed é")
		})
		out := filepath.Join(dir, "piped")
		if r := call(t, dir, "ctl", fmt.Sprintf(`{"op":"pipe","command":"cat >%s"}`, out)); !r.OK || !r.Piped {
			t.Fatalf("pipe = %+v", r)
		}
		call(t, dir, "ctl", `{"op":"type","text":"more\n"}`)
		eventually(t, "piped output", func() bool { return strings.Contains(readFile(out), "more") })
		if r := call(t, dir, "ctl", `{"op":"pipe"}`); !r.OK || r.Piped {
			t.Fatalf("closing the pipe = %+v", r)
		}
		for _, bad := range []string{`{"op":"nope"}`, `not json`} {
			if r := call(t, dir, "ctl", bad); r.OK || r.Error == "" {
				t.Fatalf("%s = %+v, want an error", bad, r)
			}
		}
		if _, err := SpawnControlled(b, SpawnOptions{ID: "ctl", Argv: []string{"cat"}}, dir); err == nil {
			t.Fatal("a second session took a live session's name")
		}
		if r := call(t, dir, "ctl", `{"op":"info"}`); !r.OK || r.Exited {
			t.Fatalf("the refused duplicate disturbed the first session: %+v", r)
		}
		if err := s.Kill(); err != nil {
			t.Fatalf("Kill: %v", err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("socket left behind: %v", err)
		}
	})
}

func TestControlRefusals(t *testing.T) {
	s := &tmuxSession{backend: NewTmux(), id: "../escape"}
	if _, err := ServeControl(s, KindTmux, shortDir(t)); err == nil {
		t.Fatal("an unsafe name was served")
	}
	s.id = "ok"
	dir := shortDir(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, "sessions")); err != nil {
		t.Fatal(err)
	}
	if _, err := ServeControl(s, KindTmux, dir); err == nil {
		t.Fatal("served through a planted symlink")
	}
	if _, err := ServeControl(s, KindTmux, filepath.Join(shortDir(t), strings.Repeat("long", 40))); err == nil {
		t.Fatal("a path too long for a socket was accepted")
	}
}

func TestControlReplacesStaleSocket(t *testing.T) {
	dir := shortDir(t)
	path := ControlSocketPath(dir, "stale")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close() // what a killed host leaves
	c, err := ServeControl(&tmuxSession{backend: NewTmux(), id: "stale"}, KindTmux, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestControlAttach(t *testing.T) {
	b, err := NewLibghostty()
	if err != nil {
		dir := shortDir(t)
		s, err := SpawnControlled(NewTmux(), SpawnOptions{ID: "att", Argv: []string{"cat"}}, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Kill()
		if r := call(t, dir, "att", `{"op":"attach"}`); r.OK || !strings.Contains(r.Error, "tmux") {
			t.Fatalf("attach to tmux = %+v, want a refusal naming it", r)
		}
		return
	}
	dir := shortDir(t)
	s, err := SpawnControlled(b, SpawnOptions{ID: "att", Argv: []string{"sh", "-c",
		// Asks for the cursor position: the query must not reach the client,
		// whose terminal would answer it a second time.
		`stty -echo; printf '\033[?2004h\033[31mred\033[0m\033[6n\n'; read -r x; read -r l; echo "got:$l"; stty size; sleep 0.3`}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Kill()
	conn, err := net.Dial("unix", ControlSocketPath(dir, "att"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintln(conn, `{"op":"attach","cols":70,"rows":20}`)
	in := bufio.NewReader(conn)
	line, _ := in.ReadString('\n')
	if !strings.Contains(line, `"ok":true`) {
		t.Fatalf("attach = %q", line)
	}
	fmt.Fprintln(conn, `{"op":"resize","cols":71,"rows":21}`)
	fmt.Fprintln(conn, `{"op":"type","text":"\nhello\n"}`)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	painted, err := io.ReadAll(in) // until the session exits
	if err != nil {
		t.Fatalf("attach did not end with the session: %v\n%q", err, painted)
	}
	got := string(painted)
	for _, want := range []string{"\x1b[?2004h", "red", "got:", "hello", "21 71"} {
		if !strings.Contains(got, want) {
			t.Errorf("attached client never saw %q in %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b[6n") {
		t.Error("the application's query leaked to the client")
	}
}

func TestSpawnPluk(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		dir := shortDir(t)
		bin := filepath.Join(dir, "it's pluk")
		// Records its command line and environment, then acts as a watcher.
		script := "#!/bin/sh\necho \"args:$*\"\necho \"rundir:$PLUK_RUN_DIR max:$PLUK_LOG_MAX_BYTES secret:$CRUX_SB_SECRET\"\ncat\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PLUK_LOG_MAX_BYTES", "12345")
		t.Setenv("CRUX_SB_SECRET", "leaked")
		s, err := SpawnPluk(b, SpawnOptions{ID: "agent", Argv: []string{"sh", "-c", "echo first-line; sleep 30"}},
			PlukOptions{RunDir: dir, CLI: "codex", Bin: bin, PatternsDir: "/p q"})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Kill()
		log := PlukLogPath(dir, "agent")
		eventually(t, "the event log", func() bool { return strings.Contains(readFile(log), "first-line") })
		for _, want := range []string{
			"args:watch agent --cli=codex --include-raw --patterns-dir=/p q\n",
			"rundir:" + dir + " max:12345 secret:\n",
		} {
			if !strings.Contains(readFile(log), want) {
				t.Errorf("log lacks %q: %q", want, readFile(log))
			}
		}
		if info, err := os.Stat(log); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("log mode = %v, %v; want 0600", info, err)
		}
		if r := call(t, dir, "agent", `{"op":"info"}`); !r.OK || !r.Piped {
			t.Errorf("info = %+v; want piped", r)
		}
	})
}

// Pins plukWatchEnv: every name on the list reaches the spawned watcher
// with its value, and no other PLUK_* setting of the parent environment
// does (crux#570). A knob added to the list is checked here without a
// further edit; one missing from it fails the scrub assertion.
func TestSpawnPlukWatchEnv(t *testing.T) {
	eachBackend(t, func(t *testing.T, b Backend) {
		dir := shortDir(t)
		bin := filepath.Join(dir, "env pluk")
		// Dumps the PLUK_* settings it ran with, then acts as a watcher.
		script := "#!/bin/sh\nenv | grep '^PLUK_' | sort\ncat\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"PLUK_RUN_DIR": dir}
		for _, name := range plukWatchEnv {
			v := "v-" + strings.ToLower(name)
			t.Setenv(name, v)
			want[name] = v
		}
		// Pluk keeps these away from its own watcher; none may reach this one.
		for _, name := range []string{"PLUK_CONTROL_TIMEOUT_MS", "PLUK_STATE_FLUSH_MS", "PLUK_NOT_A_KNOB"} {
			t.Setenv(name, "must-not-forward")
		}
		s, err := SpawnPluk(b, SpawnOptions{ID: "agent", Argv: []string{"sh", "-c", "echo first-line; sleep 30"}},
			PlukOptions{RunDir: dir, Bin: bin})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Kill()
		log := PlukLogPath(dir, "agent")
		eventually(t, "the event log", func() bool { return strings.Contains(readFile(log), "first-line") })
		got := map[string]string{}
		for _, line := range strings.Split(readFile(log), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok && strings.HasPrefix(k, "PLUK_") {
				got[k] = v
			}
		}
		for name, v := range want {
			if got[name] != v {
				t.Errorf("watcher env %s = %q, want %q", name, got[name], v)
			}
		}
		for name := range got {
			if _, ok := want[name]; !ok {
				t.Errorf("watcher env carries %s, want it scrubbed", name)
			}
		}
	})
}

func TestSpawnPlukRefusals(t *testing.T) {
	b := NewTmux()
	argv := []string{"cat"}
	dir := shortDir(t)
	if _, err := SpawnPluk(b, SpawnOptions{ID: "a b", Argv: argv}, PlukOptions{RunDir: dir, Bin: "x"}); err == nil {
		t.Error("an unsafe name was accepted")
	}
	if _, err := SpawnPluk(b, SpawnOptions{ID: "a", Argv: argv, PipeCommand: "cat"}, PlukOptions{RunDir: dir, Bin: "x"}); err == nil {
		t.Error("a second pipe command was accepted")
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", PlukLogPath(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := SpawnPluk(b, SpawnOptions{ID: "a", Argv: argv}, PlukOptions{RunDir: dir, Bin: "x"}); err == nil {
		t.Error("a symlinked log was followed")
	}
	if err := syscall.Mkfifo(PlukLogPath(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SpawnPluk(b, SpawnOptions{ID: "fifo", Argv: argv}, PlukOptions{RunDir: dir, Bin: "x"}); err == nil {
		t.Error("a FIFO log was accepted")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := SpawnPluk(b, SpawnOptions{ID: "b", Argv: argv}, PlukOptions{RunDir: dir}); err == nil {
		t.Error("a missing pluk was not reported")
	}
}

// The directory must be the one pluk itself picks, or the two never meet.
func TestPlukRunDir(t *testing.T) {
	t.Setenv("PLUK_RUN_DIR", " /run/x ")
	t.Setenv("XDG_RUNTIME_DIR", "/xdg")
	t.Setenv("TMPDIR", "/tmp")
	if got := PlukRunDir(); got != "/run/x" {
		t.Errorf("with PLUK_RUN_DIR = %q", got)
	}
	t.Setenv("PLUK_RUN_DIR", "")
	if got := PlukRunDir(); got != "/xdg/pluk" {
		t.Errorf("with XDG_RUNTIME_DIR = %q", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got, want := PlukRunDir(), fmt.Sprintf("/tmp/pluk-%d", os.Getuid()); got != want {
		t.Errorf("default = %q, want %q", got, want)
	}
}

func TestParseKey(t *testing.T) {
	for in, want := range map[string]keySpec{
		"Enter": {name: "Enter"}, "enter": {name: "Enter"}, "PageUp": {name: "PPage"},
		"C-c": {char: 'c', ctrl: true}, "^C": {char: 'c', ctrl: true},
		"C-M-x": {char: 'x', ctrl: true, alt: true}, "S-F5": {name: "F5", shift: true},
		"C--": {char: '-', ctrl: true}, "a": {char: 'a'}, "é": {char: 'é'},
	} {
		if got, ok := parseKey(in); !ok || got != want {
			t.Errorf("parseKey(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "hello", "X-a", "C-", "C-hello", "-x", "F13"} {
		if got, ok := parseKey(in); ok {
			t.Errorf("parseKey(%q) = %+v, want no key", in, got)
		}
	}
}

func TestOutputPipeBacklogIsBounded(t *testing.T) {
	p, err := startPipe("sleep 30", scrubbedEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	for range 40 {
		p.write(chunk) // must not block
	}
	p.mu.Lock()
	queued := len(p.buf)
	p.mu.Unlock()
	if queued > maxPipeBacklog {
		t.Fatalf("%d bytes queued", queued)
	}
}

// endingSession ends while it handles a key, as a shell does on "exit".
type endingSession struct {
	Session
	end func()
}

func (s endingSession) SendKeys(...string) error { s.end(); return nil }
func (endingSession) ID() string                 { return "ending" }
func (endingSession) Exited() bool               { return true }
func (endingSession) Piped() bool                { return false }

func TestControlAnswersTheRequestThatEndsTheSession(t *testing.T) {
	dir := shortDir(t)
	var c *Control
	closed := make(chan error, 1)
	s := endingSession{end: func() {
		go func() { closed <- c.Close() }()
		<-c.ctx.Done()
		time.Sleep(20 * time.Millisecond) // a cut connection would be cut by now
	}}
	var err error
	if c, err = ServeControl(s, KindTmux, dir); err != nil {
		t.Fatal(err)
	}
	if r := call(t, dir, "ending", `{"op":"keys","keys":["Enter"]}`); !r.OK || !r.Exited {
		t.Errorf("reply = %+v", r)
	}
	if err := <-closed; err != nil {
		t.Error(err)
	}
}
