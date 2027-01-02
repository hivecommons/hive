package tmuxcompat

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/hivecommons/hive/crux/agent/sessionbackend"
)

// host is a private socket whose servers run in this process.
type host struct {
	t       *testing.T
	path    string
	backend sessionbackend.Backend
	servers chan struct{} // receives when a server ends
}

func newHost(t *testing.T) *host {
	t.Helper()
	dir, err := os.MkdirTemp("", "ctm") // short: socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLUK_RUN_DIR", filepath.Join(dir, "pluk"))
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ENV", "")
	t.Setenv("PS1", "$ ")
	h := &host{t: t, path: filepath.Join(dir, "sock"), servers: make(chan struct{}, 16), backend: fakeBackend{}}
	if b, err := sessionbackend.NewLibghostty(); err == nil {
		h.backend = b
	}
	t.Cleanup(func() {
		h.tmux("kill-server")
		os.RemoveAll(dir)
	})
	return h
}

func (h *host) start(ln *net.UnixListener, path string) error {
	f, err := ln.File()
	if err != nil {
		return err
	}
	defer f.Close()
	own, err := net.FileListener(f)
	if err != nil {
		return err
	}
	own.(*net.UnixListener).SetUnlinkOnClose(false)
	go func() {
		_ = Serve(context.Background(), &unlinkingListener{Listener: own, path: path}, path, h.backend)
		h.servers <- struct{}{}
	}()
	return nil
}

func (h *host) runWith(stdin *os.File, stdout *bytes.Buffer, args ...string) (string, int) {
	var stderr bytes.Buffer
	r := &runner{stdin: stdin, stdout: stdout, stderr: &stderr, start: h.start}
	code := r.run(append([]string{"-S", h.path}, args...))
	return stderr.String(), code
}

// tmux runs one client and returns stdout, or stderr if it failed.
func (h *host) tmux(args ...string) (string, bool) {
	var stdout bytes.Buffer
	stderr, code := h.runWith(nil, &stdout, args...)
	if code != 0 {
		return strings.TrimSpace(stderr), false
	}
	return strings.TrimSuffix(stdout.String(), "\n"), true
}

func (h *host) must(args ...string) string {
	h.t.Helper()
	out, ok := h.tmux(args...)
	if !ok {
		h.t.Fatalf("%q failed: %s", args, out)
	}
	return out
}

func (h *host) show(format string) string {
	h.t.Helper()
	return h.must("display-message", "-p", "-t", "hive-a", format)
}

func (h *host) eventually(what string, ok func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			out, _ := h.tmux("capture-pane", "-p", "-t", "hive-a", "-S", "-")
			h.t.Fatalf("timed out waiting for %s; pane:\n%s", what, out)
		}
	}
}

func (h *host) waitPane(text string) {
	h.t.Helper()
	h.eventually(text, func() bool {
		out, _ := h.tmux("capture-pane", "-p", "-t", "hive-a", "-S", "-")
		return strings.Contains(out, text)
	})
}

func TestErrorsReadLikeTmux(t *testing.T) {
	h := newHost(t)
	if out, ok := h.tmux("has-session", "-t", "x"); ok || !strings.Contains(out, "error connecting to "+h.path+" (No such file or directory)") {
		t.Errorf("without a server: %q", out)
	}
	h.must("new-session", "-d", "-s", "hive-ab", "sleep 60")
	for _, tc := range []struct{ cmd, want string }{
		{"has-session -t hive-a", "can't find session: hive-a"}, // no prefix matches
		{"kill-session -t zz", "can't find session: zz"},
		{"attach-session -t zz", "can't find session: zz"},
		{"attach-session", "open terminal failed: not a terminal"},
		{"new-session -s x", "open terminal failed: not a terminal"},
		{"new-session -d -s x -t hive-ab", "session groups are not supported by crux-tmux"},
		{"new-session -d -s x -x 0", "size 0 is out of range"},
		{"new-session -d -s x -y many", "size many is out of range"},
		{"new-session -d -s x -e nope", "invalid environment: nope"},
		{"new-session -d -s hive-ab", "duplicate session: hive-ab"},
		{"list-clients -t zz", "can't find session: zz"},
		{"list-panes -t zz", "can't find window: zz"},
		{"resize-window -t zz -x 9", "can't find window: zz"},
		{"resize-window -t hive-ab -x 0", "size 0 is out of range"},
		{"resize-window -t hive-ab -y 0", "size 0 is out of range"},
		{"display-message -p -t zz x", "can't find session: zz"},
		{"send-keys -t zz Enter", "can't find pane: zz"},
		{"send-keys -z", "command send-keys: unknown flag -z"},
		{"send-keys -t", "command send-keys: -t expects an argument"},
		{"send-keys -N x Enter", "repeat count invalid: x"},
		{"send-keys -H zz", "invalid hexadecimal: zz"},
		{"send-keys -X cancel", "not in a mode"},
		{"send-keys -X copy-pipe", "copy mode command copy-pipe is not supported by crux-tmux"},
		{"capture-pane -t zz", "can't find pane: zz"},
		{"capture-pane -a", "no alternate screen"},
		{"copy-mode -t zz", "can't find pane: zz"},
		{"clear-history -t zz", "can't find pane: zz"},
		{"pipe-pane -t zz", "can't find pane: zz"},
		{"pipe-pane -I cat", "pipe-pane -I is not supported by crux-tmux"},
		{"respawn-pane -t zz", "can't find pane: zz"},
		{"respawn-pane -t hive-ab", "respawn pane failed: pane hive-ab:0.0 still active"},
		{"respawn-pane -k -e bad -t hive-ab", "invalid environment: bad"},
		{"paste-buffer -t zz", "can't find pane: zz"},
		{"paste-buffer", "no buffers"},
		{"paste-buffer -b n", "no buffer n"},
		{"delete-buffer -b n", "no buffer n"},
		{"show-buffer", "no buffers"},
		{"load-buffer", "command load-buffer: needs a path"},
		{"load-buffer /no/such", "open /no/such: no such file or directory"},
		{"set-buffer", "no data specified"},
		{"set-environment -t zz A b", "no such session: zz"},
		{"set-environment A", "no value specified"},
		{"set-environment A=b c", "variable name contains ="},
		{"set-environment", "command set-environment: needs a name and at most one value"},
		{"show-environment -t zz", "no such session: zz"},
		{"show-environment -t hive-ab NOPE", "unknown variable: NOPE"},
		{"set-option", "command set-option: needs an option and at most one value"},
		{"set-option -g nosuch 1", "invalid option: nosuch"},
		{"set-option -t zz mouse on", "no such session: zz"},
		{"set-option -g mouse maybe", "bad value: maybe"},
		{"set-option -g status-left", "empty value"},
		{"set-window-option -t zz alternate-screen off", "no such window: zz"},
		{"show-options -t zz", "no such session: zz"},
		{"show-options -g nosuch", "invalid option: nosuch"},
		{"detach-client", "no current client"},
		{"detach-client -t /dev/pts/x", "can't find client: /dev/pts/x"},
		{"detach-client -s zz", "can't find session: zz"},
		{"if-shell true ls", "if-shell needs -F with crux-tmux"},
		{"if-shell -F 1", "command if-shell: needs a condition and a command"},
		{"if-shell -F 1 'x", "unterminated quote"},
		{"bind-key -n", "command bind-key: needs a key"},
		{"split-window", "unknown command: split-window"},
		{"list", "ambiguous command: list"},
		{"list-commands nope", "unknown command: nope"},
	} {
		if out, ok := h.tmux(strings.Split(tc.cmd, " ")...); ok || out != tc.want {
			t.Errorf("%s: %q (ok=%v), want %q", tc.cmd, out, ok, tc.want)
		}
	}
	if out := h.must("list-sessions", "-F", "#S"); out != "hive-ab" {
		t.Errorf("refused commands left sessions %q", out)
	}
	if out, ok := h.tmux("-L", "a/b", "ls"); !ok {
		t.Errorf("-S wins over -L: %q", out)
	}
	for _, tc := range []struct{ flag, want string }{{"-z", "command crux-tmux: unknown flag -z"}, {"-C", "-c and -C are not supported by crux-tmux"}} {
		if out, ok := h.tmux(tc.flag); ok || out != tc.want {
			t.Errorf("%s: %q", tc.flag, out)
		}
	}
	if out := h.must("-V"); !strings.HasPrefix(out, "tmux crux") {
		t.Errorf("-V prints %q", out)
	}
}

// TestManagerSequence runs the commands the agent Manager starts a session
// with, in its order.
func TestManagerSequence(t *testing.T) {
	h := newHost(t)
	t.Setenv("LEAKED", "secret")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.must("set-option", "-g", "history-limit", "500", ";",
		"set-option", "-g", "status-right", "#{?pane_in_mode,x,y}", ";",
		"set-window-option", "-g", "alternate-screen", "off", ";",
		"new-session", "-d", "-s", "hive-a", "-c", dir, "-x", "100", "-y", "30", ";",
		"bind-key", "-n", "WheelUpPane", "if-shell", "-F", "#{mouse_any_flag}", "send-keys -M", "copy-mode -eH")
	if got := h.show("#{pane_width}x#{pane_height} #{history_limit} #{pane_dead} #{session_attached}"); got != "100x30 500 0 0" {
		t.Errorf("new session is %q", got)
	}
	if got := h.must("list-keys", "-T", "root"); got != "bind-key -T root WheelUpPane if-shell -F '#{mouse_any_flag}' 'send-keys -M' 'copy-mode -eH'" {
		t.Errorf("list-keys: %q", got)
	}
	h.must("set-environment", "-t", "hive-a", "-r", "LEAKED")
	h.must("set-environment", "-t", "hive-a", "TOKEN", "a b;c")
	for name, want := range map[string]string{"LEAKED": "-LEAKED", "TOKEN": "TOKEN=a b;c"} {
		if got := h.must("show-environment", "-t", "hive-a", name); got != want {
			t.Errorf("show-environment %s = %q, want %q", name, got, want)
		}
	}
	before := h.show("#{pane_pid}")
	h.must("respawn-pane", "-k", "-t", "hive-a")
	if after := h.show("#{pane_pid}"); after == before || after != h.must("list-panes", "-s", "-t", "hive-a", "-F", "#{pane_pid}") {
		t.Errorf("pane pid was %s, is %s", before, after)
	}
	h.must("send-keys", "-t", "hive-a", "-l", "--", `echo "<$TOKEN><$LEAKED><$PWD><$SHELL><$TMUX>"`)
	h.must("send-keys", "-t", "hive-a", "Enter")
	// Wrapped at 100 columns if the temporary directory's name is long.
	h.eventually("the environment", func() bool {
		return strings.Contains(h.must("capture-pane", "-p", "-J", "-t", "hive-a", "-S", "-200", "-E", "-"),
			"<a b;c><><"+dir+"></bin/sh><>")
	})

	log := filepath.Join(dir, "log")
	h.must("pipe-pane", "-t", "hive-a", "-o", "cat >> '"+log+"'")
	h.must("send-keys", "-t", "hive-a", "echo pi''ped", "Enter")
	h.eventually("piped output", func() bool {
		b, _ := os.ReadFile(log)
		return strings.Contains(string(b), "piped")
	})
	if h.show("#{pane_pipe}") != "1" {
		t.Error("pane_pipe is not set")
	}
	h.must("pipe-pane", "-t", "hive-a", "-o", "cat") // toggles
	if h.show("#{pane_pipe}") != "0" {
		t.Error("pipe-pane -o did not close the open pipe")
	}
	if _, err := os.Stat(sessionbackend.ControlSocketPath(os.Getenv("PLUK_RUN_DIR"), "hive-a")); err != nil {
		t.Errorf("pluk cannot find the session: %v", err)
	}
	h.must("clear-history", "-t", "hive-a")
	h.must("kill-session", "-t", "hive-a")
	select {
	case <-h.servers:
	case <-time.After(10 * time.Second):
		t.Fatal("the server outlived its last session")
	}
	if out, ok := h.tmux("has-session", "-t", "hive-a"); ok || !strings.Contains(out, "No such file or directory") {
		t.Errorf("after the last session: %q", out)
	}
}

func TestExitedPane(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "keep", "sleep 60")
	h.must("new-session", "-d", "-s", "hive-a", "-c", "/no/such/dir", "exit 3")
	h.eventually("the session to end", func() bool { _, ok := h.tmux("has-session", "-t", "hive-a"); return !ok })

	h.must("new-session", "-d", "-s", "hive-a", ";", "set-option", "-w", "-t", "hive-a", "remain-on-exit", "on")
	h.must("respawn-pane", "-k", "-t", "hive-a", "-c", "/", "-e", "X=1", "--", "sh", "-c", "echo bye $X; exit 3")
	h.eventually("the pane to die", func() bool { return h.show("#{pane_dead} #{pane_dead_status}") == "1 3" })
	h.waitPane("bye 1")
	h.must("send-keys", "-t", "hive-a", "ignored", "Enter")
	for _, cmd := range [][]string{{"pipe-pane", "-t", "hive-a", "cat"}, {"paste-buffer", "-t", "hive-a"}} {
		if out, ok := h.tmux(cmd...); ok || out != "target pane has exited" {
			t.Errorf("%s on a dead pane: %q", cmd[0], out)
		}
	}
	h.must("respawn-pane", "-t", "hive-a") // without -k, and with the same command
	h.waitPane("bye 1")
}

// A respawn whose command cannot start is a pane that died, not a session
// that ended: with remain-on-exit the dead pane is kept for a later respawn,
// without it the session goes, exactly as in tmux.
func TestRespawnFailure(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "keeper", "sleep 60")
	h.must("new-session", "-d", "-s", "hive-a", ";", "set-option", "-t", "hive-a", "remain-on-exit", "on")
	size := h.show("#{pane_width}x#{pane_height}")
	// Two words, so the command is exec'd directly and the spawn itself fails.
	if out, ok := h.tmux("respawn-pane", "-k", "-t", "hive-a", "--", "/no/such/binary", "x"); ok || !strings.Contains(out, "respawn pane failed") {
		t.Fatalf("respawn of a missing binary: %q (%v)", out, ok)
	}
	if out, ok := h.tmux("has-session", "-t", "hive-a"); !ok {
		t.Fatalf("a failed respawn ended the remain-on-exit session: %s", out)
	}
	if got := h.show("#{pane_dead}"); got != "1" {
		t.Fatalf("pane_dead after the failed respawn = %s, want 1", got)
	}
	// The session can still be revived, at the size it had.
	h.must("respawn-pane", "-k", "-t", "hive-a", "exec sleep 60")
	if got := h.show("#{pane_dead} #{pane_width}x#{pane_height}"); got != "0 "+size {
		t.Fatalf("after the revive: %s, want 0 %s", got, size)
	}
	h.must("send-keys", "-t", "hive-a", "echo back", "Enter")
	h.waitPane("back")

	// Without remain-on-exit the session ends, as in tmux.
	h.must("new-session", "-d", "-s", "hive-b", "sleep 60")
	if out, ok := h.tmux("respawn-pane", "-k", "-t", "hive-b", "--", "/no/such/binary", "x"); ok || !strings.Contains(out, "respawn pane failed") {
		t.Fatalf("respawn of a missing binary: %q (%v)", out, ok)
	}
	h.eventually("the session to end", func() bool { _, ok := h.tmux("has-session", "-t", "hive-b"); return !ok })
}

func TestBuffers(t *testing.T) {
	h := newHost(t)
	out := filepath.Join(t.TempDir(), "in")
	h.must("new-session", "-d", "-s", "hive-a", "stty raw -echo; printf '\\033[?2004hready'; exec cat > "+out)
	h.waitPane("ready")
	in, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString("one\ntwo\x1b[201~")
	w.Close()
	var stdout bytes.Buffer
	if msg, code := h.runWith(in, &stdout, "load-buffer", "-b", "b", "-"); code != 0 {
		t.Fatal(msg)
	}
	in.Close()
	h.must("paste-buffer", "-p", "-r", "-d", "-b", "b", "-t", "hive-a")
	h.must("set-buffer", "x\ny")
	h.must("paste-buffer", "-t", "hive-a")
	h.must("paste-buffer", "-s", "+", "-t", "hive-a")
	h.must("send-keys", "-H", "-t", "hive-a", "41", "a")
	h.must("send-keys", "-N", "2", "-l", "-t", "hive-a", "z")
	const want = "\x1b[200~one\ntwo\x1b[201~x\ryx+yA\nzz"
	h.eventually("pasted input", func() bool { b, _ := os.ReadFile(out); return len(b) >= len(want) })
	if b, _ := os.ReadFile(out); string(b) != want {
		t.Errorf("the command read %q, want %q", b, want)
	}
	if _, ok := h.tmux("show-buffer", "-b", "b"); ok {
		t.Error("paste-buffer -d kept the buffer")
	}

	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("from file"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.must("load-buffer", "-b", "f", file)
	h.must("set-buffer", "-a", "-b", "f", "!")
	if got := h.must("show-buffer", "-b", "f"); got != "from file!" {
		t.Errorf("buffer is %q", got)
	}
	h.must("delete-buffer", "-b", "f")
	h.must("capture-pane", "-t", "hive-a", "-b", "c", "-E", "0")
	if got := h.must("show-buffer", "-b", "c"); got != "ready" {
		t.Errorf("captured %q", got)
	}
	for range 60 {
		h.must("set-buffer", "n")
	}
	if _, ok := h.tmux("show-buffer", "-b", "c"); ok {
		t.Error("old buffers are never dropped")
	}
}

func TestOptions(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")
	h.must("set", "-g", "mouse")
	h.must("set", "-t", "hive-a", "mouse", "0")
	h.must("set", "-t", "hive-a", "@n", "2", ";", "set", "-t", "hive-a", "-F", "@n", "#{e|+:#{@n},1}")
	h.must("set", "-t", "hive-a", "-a", "@n", "0")
	h.must("set", "-g", "status-right", "it's \"#{x}\" $HOME")
	if got := h.show("#{mouse}/#{@n}/#{@none}/#{status-right}"); got != "0/30//it's \"#{x}\" $HOME" {
		t.Errorf("options read back as %q", got)
	}
	for _, tc := range []struct{ cmd, want string }{
		{"show -gv mouse", "on"},
		{"show -t hive-a", "@n 30\nmouse off"},
		{"show -t hive-a -A -v history-limit", "2000"},
		{"show -t hive-a history-limit", ""},
		{"show -gq nosuch", ""},
		{"set -gq nosuch 1", ""},
		{"set -goq mouse off", ""},
		{"show -g status-right", `status-right "it's \"#{x}\" \$HOME"`},
		{"set -gu mouse", ""},
		{"show -g mouse", "mouse off"},
		{"set -g remain-on-exit failed", ""},
		{"show -gv remain-on-exit", "on"},
	} {
		if got := h.must(strings.Split(tc.cmd, " ")...); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.cmd, got, tc.want)
		}
	}
	if out, ok := h.tmux("set", "-go", "remain-on-exit", "off"); ok || out != "already set: remain-on-exit" {
		t.Errorf("set -o: %q", out)
	}
	if all := h.must("show-options", "-g"); !strings.Contains(all, "\nhistory-limit 2000\n") || !strings.Contains(all, "prefix2 None") {
		t.Errorf("show-options -g: %q", all)
	}
	h.must("set-environment", "-g", "G", "1")
	h.must("set-environment", "-F", "-t", "hive-a", "N", "#S")
	h.must("set-environment", "-t", "hive-a", "-u", "gone")
	if got := h.must("show-environment", "-g", "G") + h.must("show-environment", "-t", "hive-a"); got != "G=1N=hive-a" {
		t.Errorf("environment: %q", got)
	}
	h.must("set-environment", "-g", "-u", "G")
	if _, ok := h.tmux("show-environment", "-g", "G"); ok {
		t.Error("set-environment -gu kept the variable")
	}
	h.must("unbind-key", "-n", "x", ";", "bind-key", "x", "ls", ";", "bind-key", "-T", "root", "y", "ls")
	if got := h.must("list-keys", "-T", "prefix"); got != "bind-key -T prefix x ls" {
		t.Errorf("list-keys: %q", got)
	}
	h.must("unbind-key", "-a")
	if got := h.must("list-keys"); got != "" {
		t.Errorf("after unbind-key -a: %q", got)
	}
}

func TestIfShellAndTargets(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60", ";", "new-session", "-d", "-s", "other", "sleep 60")
	h.must("if-shell", "-F", "-t", "hive-a", "#{==:#S,hive-a}", `set-option @who "me \"too\"" ; set-option -F @copy '#S'\;x`, "set-option @who no")
	h.must("if-shell", "-F", "-t", "hive-a", "0", "set-option @no 1")
	h.must("if-shell", "-F", "-t", "hive-a", "", "bogus", "set-option @else 1")
	if got := h.show("#{@who}|#{@copy}|#{@no}|#{@else}"); got != `me "too"|hive-a;x||1` {
		t.Errorf("if-shell set %q", got)
	}
	if out, ok := h.tmux("if-shell", "-F", "1", `set @x "a`); ok || out != "unterminated quote" {
		t.Errorf("unterminated: %q", out)
	}
	id := h.show("#{pane_id}")
	for _, target := range []string{"hive-a", "=hive-a", "hive-a:", "hive-a:0.0", "=hive-a:0", "hive-a.0", id, h.show("#{session_id}")} {
		if got := h.must("display-message", "-p", "-t", target, "#S"); got != "hive-a" {
			t.Errorf("target %s is %q", target, got)
		}
	}
	if got := h.must("ls", "-F", "#S"); got != "hive-a\nother" {
		t.Errorf("ls: %q", got)
	}
	for _, tc := range []struct{ cmd, want string }{
		{"ls", "hive-a: 1 windows (created "},
		{"lsp -a", "hive-a:0: [80x24] [history 0/2000] " + id + " (active)"},
		{"lsw -t hive-a", "0: s"},
		{"list-commands copy-mode", "copy-mode [-eHqu]"},
		{"list-commands", "has-session (has) [-t target-session]"},
		{"display-message -p -t hive-a", "[hive-a] 0:"},
	} {
		if got := h.must(strings.Split(tc.cmd, " ")...); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q lacks %q", tc.cmd, got, tc.want)
		}
	}
	h.must("display-message", "-t", "hive-a", "shown to nobody")
	h.must("resize-window", "-t", "hive-a", "-x", "50", "-y", "9")
	if got := h.show("#{window_width}x#{window_height}"); got != "50x9" {
		t.Errorf("resized to %s", got)
	}
	h.must("kill-session", "-a", "-t", "hive-a")
	if got := h.must("ls", "-F", "#S"); got != "hive-a" {
		t.Errorf("after kill-session -a: %q", got)
	}
	if name := h.must("new-session", "-d", "-P", "-F", "#S", "sleep 9"); name == "" || h.must("has-session", "-t", name) != "" {
		t.Errorf("unnamed session is %q", name)
	}
	if h.must("new-session", "-d", "-s", "a.b:c", "sleep 9"); h.must("has-session", "-t", "a_b_c") != "" {
		t.Error("session name was not made safe")
	}
}

func TestVariables(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "-c", "/", "-x", "40", "-y", "8", "printf 'x\\033[?1049hab'; exec sleep 60")
	h.waitPane("ab")
	h.eventually("exec", func() bool { return h.show("#{window_name}") == "sleep" || h.show("#{window_name}") == "sh" })
	host, _ := os.Hostname()
	short, _, _ := strings.Cut(host, ".")
	want := "hive-a 1 1 0 0 * / / 0 0 0  " + "0 " + h.path + " " + host + " " + short + " " + version
	if got := h.show("#{session_name} #{session_windows} #{window_panes} #{window_index} #{pane_index} #F #{session_path} #{pane_current_path} " +
		"#{history_size} #{mouse_any_flag} #{pane_in_mode} #{scroll_position} #{pane_dead}#{pane_dead_status}#{pane_mode} #{socket_path} #H #h #{version}"); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, v := range []string{"session_created", "session_activity", "window_activity", "window_id", "pane_title", "pane_pid", "cursor_y", "pane_height"} {
		if h.show("#{"+v+"}") == "" {
			t.Errorf("%s is empty", v)
		}
	}
	h.must("copy-mode", "-t", "hive-a")
	if got := h.show("#{pane_mode} #{scroll_position}"); got != "copy-mode 0" {
		t.Errorf("in copy mode: %q", got)
	}
	h.must("set-window-option", "-t", "hive-a", "alternate-screen", "off")
	h.must("respawn-pane", "-k", "-t", "hive-a", "printf 'one\\033[?1049htwo'; exec sleep 60")
	h.waitPane("onetwo")
	if got := h.show("#{alternate_on}"); got != "0" {
		t.Error("alternate-screen off was not applied")
	}
}

func TestServerStopsWithItsContext(t *testing.T) {
	h := newHost(t)
	ln, err := net.Listen("unix", h.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- Serve(ctx, ln, h.path, h.backend) }()
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")
	tm := h.attach(40, 10, "attach")
	tm.wait("[hive-a]")
	cancel()
	tm.wait("[server exited]")
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server kept running")
	}
}

func TestRefusesATmuxServer(t *testing.T) {
	h := newHost(t)
	ln, err := net.Listen("unix", h.path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() { // hangs up on what it does not understand
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	out, ok := h.tmux("new-session", "-d", "-s", "hive-a")
	if ok || !strings.Contains(out, "belongs to a tmux server") {
		t.Errorf("got %q", out)
	}
}

func TestTurnsAwayOtherProtocols(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")
	for _, line := range []string{"\x00\x01\n", "{not json\n"} {
		conn, err := net.Dial("unix", h.path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write([]byte(line))
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := conn.Read(make([]byte, 1)); n != 0 || os.IsTimeout(err) {
			t.Errorf("%q: read %d, %v", line, n, err)
		}
		conn.Close()
	}
}

func TestStaleSocketAndServerErrors(t *testing.T) {
	h := newHost(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: h.path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	if out, ok := h.tmux("ls"); ok || out != "no server running on "+h.path {
		t.Errorf("stale socket: %q", out)
	}
	h.must("new-session", "-d", "-s", "hive-a", "sleep 60")

	var stderr bytes.Buffer
	r := &runner{stderr: &stderr, start: func(*net.UnixListener, string) error { return errClosedForTest }}
	if code := r.run([]string{"-S", h.path + "2", "new-session", "-d"}); code != 1 || !strings.Contains(stderr.String(), "no backend") {
		t.Errorf("failed start: %d %q", code, stderr.String())
	}
	if _, err := os.Stat(h.path + "2"); err == nil {
		t.Error("a failed start left its socket")
	}
}

// TestSeparateServerProcess goes through Main and a real server process.
func TestSeparateServerProcess(t *testing.T) {
	h := newHost(t)
	run := func(args ...string) (string, int) {
		var out bytes.Buffer
		code := Main(append([]string{"-S", h.path}, args...), nil, &out, &out)
		return strings.TrimSpace(out.String()), code
	}
	out, code := run("new-session", "-d", "-s", "hive-a", "echo up; exec sleep 60")
	if _, err := sessionbackend.NewLibghostty(); err != nil {
		if code != 1 || !strings.Contains(out, "rebuild with -tags libghostty") {
			t.Errorf("without the backend: %d %q", code, out)
		}
		return
	}
	if code != 0 {
		t.Fatalf("new-session: %s", out)
	}
	h.waitPane("up")
	info, err := os.Stat(h.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket: %v, %v", info, err)
	}
	if out, _ := run("display-message", "-p", "#{pid}"); out == strconv.Itoa(os.Getpid()) || out == "" {
		t.Errorf("the server is process %q", out)
	}
	if out, code := run("kill-server"); code != 0 {
		t.Errorf("kill-server: %s", out)
	}
	h.eventually("the socket to go", func() bool { _, err := os.Stat(h.path); return err != nil })
}

func TestSocketPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMUX_TMPDIR", dir)
	path, err := socketPath("", "")
	if err != nil || filepath.Base(path) != "default" || filepath.Dir(filepath.Dir(path)) != dir {
		t.Fatalf("%q, %v", path, err)
	}
	if path, _ = socketPath("", "x"); filepath.Base(path) != "x" {
		t.Errorf("-L x is %q", path)
	}
	if _, err := socketPath("", "a/b"); err == nil {
		t.Error("a label with a slash was accepted")
	}
	if err := os.Chmod(filepath.Dir(path), 0o710); err != nil { // as hive sets it
		t.Fatal(err)
	}
	if _, err := socketPath("", "x"); err != nil {
		t.Errorf("group access refused: %v", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o707); err != nil {
		t.Fatal(err)
	}
	if _, err := socketPath("", "x"); err == nil || !strings.Contains(err.Error(), "unsafe permissions") {
		t.Errorf("world access: %v", err)
	}
	t.Setenv("TMUX_TMPDIR", filepath.Join(dir, "no", "such"))
	if _, err := socketPath("", ""); err == nil {
		t.Error("missing TMUX_TMPDIR accepted")
	}
}

// term is a terminal with an attached client.
type term struct {
	h      *host
	pty    *os.File
	tty    *os.File
	screen *syncBuffer
	code   chan int
}

func (h *host) attach(cols, rows int, args ...string) *term {
	h.t.Helper()
	p, tty, err := pty.Open()
	if err != nil {
		h.t.Fatal(err)
	}
	_ = pty.Setsize(p, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	tm := &term{h: h, pty: p, tty: tty, screen: &syncBuffer{}, code: make(chan int, 1)}
	h.t.Cleanup(func() { p.Close(); tty.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := p.Read(buf)
			tm.screen.write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	r := &runner{stdin: tty, stdout: tty, stderr: tty, start: h.start}
	go func() { tm.code <- r.run(append([]string{"-S", h.path}, args...)) }()
	return tm
}

func (tm *term) wait(text string) {
	tm.h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(tm.screen.String(), text); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			tm.h.t.Fatalf("terminal never showed %q: %q", text, tm.screen.String())
		}
	}
}

func (tm *term) press(s string) { _, _ = tm.pty.WriteString(s) }

func (tm *term) done() {
	tm.h.t.Helper()
	select {
	case <-tm.code:
	case <-time.After(10 * time.Second):
		tm.h.t.Fatal("the client did not exit")
	}
}

const thirtyLines = `i=1; while [ $i -le 30 ]; do echo "line $i"; i=$((i+1)); done; exec cat`

func TestAttach(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", "-x", "80", "-y", "24", thirtyLines)
	h.waitPane("line 30")
	h.must("set", "-g", "status-right", "#{?pane_in_mode,BACK #{scroll_position} of #{history_size},LIVE}#[fg=red]", ";", "set", "-g", "status-interval", "1")
	tm := h.attach(60, 11, "attach-session", "-t", "hive-a")
	tm.wait("line 30")
	tm.wait("LIVE")
	h.eventually("the pane to take the client's size", func() bool { return h.show("#{pane_width}x#{pane_height} #{session_attached}") == "60x10 1" })
	clients := h.must("list-clients", "-t", "hive-a", "-F", "#{client_tty} #{client_readonly} #{client_width}x#{client_height} #{client_session}")
	if clients != tm.tty.Name()+" 0 60x11 hive-a" {
		t.Errorf("list-clients: %q", clients)
	}
	tm.press("typed\r")
	h.eventually("the echo and cat's copy", func() bool {
		return strings.Count(h.must("capture-pane", "-p", "-t", "hive-a"), "typed") == 2
	})

	tm.press("\x02[") // scroll mode by key
	tm.wait("BACK 0 of")
	tm.press("\x1b[5~")
	tm.wait("BACK 9 of")
	tm.press("kj\x1b[A")
	tm.wait("BACK 10 of")
	tm.press("g")
	tm.wait("line 1\x1b")
	tm.press("lost") // not for the command while scrolled back
	tm.screen.Reset()
	tm.press("q")
	tm.wait("LIVE")
	tm.press("\x02\x02\x02?") // a literal C-b, then a key without a binding
	tm.screen.Reset()
	tm.press("\x02\x1b[5~")
	tm.wait("BACK 5 of")
	tm.screen.Reset()
	tm.press("G\x1b")
	tm.wait("LIVE")

	h.must("copy-mode", "-t", "hive-a", ";", "send-keys", "-X", "-N", "3", "-t", "hive-a", "scroll-up")
	tm.wait("BACK 3 of")
	tm.wait("[3/")
	for _, cmd := range []string{"page-up", "page-down", "halfpage-up", "halfpage-down", "scroll-down", "history-bottom"} {
		h.must("send-keys", "-X", "-t", "hive-a", cmd)
	}
	h.must("send-keys", "-X", "-t", "hive-a", "history-top", ";", "send-keys", "-X", "-t", "hive-a", "cancel")
	h.must("copy-mode", "-u", "-t", "hive-a", ";", "copy-mode", "-q", "-t", "hive-a", ";", "refresh-client")

	_ = pty.Setsize(tm.pty, &pty.Winsize{Cols: 70, Rows: 21})
	// The size change is signalled to the terminal's session, which this
	// process is not in.
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(sigwinch)
	}
	h.eventually("the new size", func() bool { return h.show("#{pane_width}x#{pane_height}") == "70x20" })

	tm.press("\x02d")
	tm.wait("[detached (from session hive-a)]")
	tm.done()
	if got := h.show("#{session_attached} #{pane_width}"); got != "0 70" {
		t.Errorf("after detaching: %q", got)
	}
	// raw mode undone, main screen back
	if out := tm.screen.String(); !strings.Contains(out, leaveTerminal) {
		t.Errorf("terminal not restored: %q", out)
	}
}

func TestMouse(t *testing.T) {
	h := newHost(t)
	h.must("new-session", "-d", "-s", "hive-a", thirtyLines)
	h.waitPane("line 30")
	h.must("set", "-g", "mouse", "on", ";", "set", "-g", "status-right", "#{?pane_in_mode,BACK #{scroll_position},LIVE}")
	tm := h.attach(60, 11, "attach", "-t", "hive-a")
	tm.wait("LIVE")
	tm.wait("\x1b[?1002h")
	tm.press("\x1b[<64;1;1M")
	tm.wait("BACK 5")
	tm.press("\x1b[<64;1")
	tm.press(";1M") // an event split over two reads
	tm.wait("BACK 10")
	tm.screen.Reset()
	tm.press("\x1b[<65;1;1M\x1b[<65;1;1M") // back to the bottom leaves the mode
	tm.wait("LIVE")

	// Drag over "line 2x" in the second row: the screen shows line 22 on.
	row := h.must("capture-pane", "-p", "-t", "hive-a", "-S", "1", "-E", "1")
	tm.press("\x1b[<0;1;2M\x1b[<32;1;2M\x1b[<32;4;2M")
	tm.press("\x1b[<0;4;2m")
	tm.wait("\x1b]52;c;bGluZQ==\x07") // "line"
	if got := h.must("show-buffer"); got != "line" {
		t.Errorf("dragging over %q copied %q", row, got)
	}
	tm.press("\x1b[<0;1;2M\x1b[<0;1;2m") // a plain click copies nothing
	tm.press("\x1b[<1;1;1M")             // nor does another button

	// Bottom to top, and with the clipboard switched off.
	h.must("set", "-s", "set-clipboard", "off")
	tm.screen.Reset()
	tm.press("\x1b[<0;6;2M\x1b[<32;6;2M\x1b[<32;3;2M\x1b[<0;3;2m")
	h.eventually("the second copy", func() bool { return h.must("show-buffer") == "ne 2" })
	if strings.Contains(tm.screen.String(), "\x1b]52") {
		t.Error("set-clipboard off still wrote to the terminal")
	}

	// A command that wants the mouse gets it, but not the status line's.
	in := filepath.Join(t.TempDir(), "in")
	h.must("respawn-pane", "-k", "-t", "hive-a", "stty raw -echo; printf '\\033[?1000h\\033[?1006h\\033]52;c;Y29waWVk\\007go'; exec cat > "+in)
	tm.wait("\x1b[?1000h")
	tm.press("\x1b[<64;3;3M\x1b[<64;3;11Mx")
	h.eventually("mouse input", func() bool { b, _ := os.ReadFile(in); return strings.HasSuffix(string(b), "x") })
	if b, _ := os.ReadFile(in); string(b) != "\x1b[<64;3;3Mx" {
		t.Errorf("the command read %q", b)
	}
	if strings.Contains(tm.screen.String(), "\x1b]52") {
		t.Error("the command reached the clipboard with set-clipboard off")
	}
	h.must("set", "-s", "set-clipboard", "on")
	h.must("respawn-pane", "-k", "-t", "hive-a", "printf '\\033]52;c;Y29waWVk\\007'; exec sleep 60")
	tm.wait("\x1b]52;c;Y29waWVk\x07") // "copied"
	h.must("kill-session", "-t", "hive-a")
	tm.wait("[exited]")
	tm.done()
}

func TestSeveralClients(t *testing.T) {
	h := newHost(t)
	big := h.attach(100, 31, "new-session", "-s", "hive-a", "exec cat")
	h.eventually("the first client", func() bool {
		out, ok := h.tmux("display-message", "-p", "-t", "hive-a", "#{pane_width}x#{pane_height}")
		return ok && out == "100x30"
	})
	ro := h.attach(40, 11, "attach", "-r", "-t", "hive-a")
	h.eventually("the read-only client", func() bool { return h.show("#{session_attached}") == "2" })
	ro.press("nothing\r")
	big.press("hello\r")
	ro.wait("hello")
	if got := h.show("#{pane_width}x#{pane_height}"); got != "100x30" {
		t.Errorf("a read-only client resized the pane to %s", got)
	}
	if out := h.must("capture-pane", "-p", "-t", "hive-a"); strings.Contains(out, "nothing") {
		t.Errorf("a read-only client typed: %q", out)
	}
	small := h.attach(50, 21, "new-session", "-A", "-s", "hive-a")
	h.eventually("the latest client's size", func() bool { return h.show("#{pane_width}x#{pane_height}") == "50x20" })
	big.press("x")
	h.eventually("the size of the client typing", func() bool { return h.show("#{pane_width}") == "100" })
	h.must("detach-client", "-t", big.tty.Name())
	big.wait("[detached")
	h.eventually("the remaining client's size", func() bool { return h.show("#{pane_width}") == "50" })
	h.must("set", "-g", "status", "off")
	h.eventually("the status line's row", func() bool { return h.show("#{pane_height}") == "21" })
	h.must("detach-client", "-a", "-t", small.tty.Name())
	ro.done()
	last := h.attach(50, 21, "attach", "-d", "-t", "hive-a")
	small.done()
	last.wait(enterTerminal)
	// What the kernel sends when a terminal goes away; last is the only
	// client left to receive it.
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(sighup)
	}
	h.eventually("the hung-up client to go", func() bool { return h.show("#{session_attached}") == "0" })
	last.done()
	again := h.attach(50, 21, "attach")
	h.eventually("the last client", func() bool { return h.show("#{session_attached}") == "1" })
	h.must("detach-client")
	again.done()
	again = h.attach(50, 21, "attach")
	h.eventually("the last client", func() bool { return h.show("#{session_attached}") == "1" })
	h.must("detach-client", "-s", "hive-a")
	again.done()
	again = h.attach(50, 21, "attach")
	h.eventually("the last client", func() bool { return h.show("#{session_attached}") == "1" })
	h.must("kill-server")
	again.wait("[server exited]")
}
