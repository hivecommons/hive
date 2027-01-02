package sessionbackend

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux/agent/tmux"
)

// TmuxBackend drives sessions through a private tmux server (own socket,
// so it never collides with the Manager's or a human's tmux).
type TmuxBackend struct {
	socket string
	seq    atomic.Int64
}

// NewTmux returns a tmux backend on a process-private socket.
func NewTmux() *TmuxBackend {
	return &TmuxBackend{socket: fmt.Sprintf("crux-sb-%d", os.Getpid())}
}

func (b *TmuxBackend) Kind() Kind { return KindTmux }

// cmd runs tmux on the private socket with a scrubbed client
// environment. The client that starts the server seeds the server's
// global environment, which every pane inherits on top of its -e pairs,
// so passing the supervisor's full environ here would leak its secrets
// into agent sessions no matter what Spawn passes with -e.
func (b *TmuxBackend) cmd(args ...string) *exec.Cmd {
	c := exec.Command(tmux.Binary, append([]string{"-L", b.socket}, args...)...) // #nosec G204 -- tmux.Binary is LookPath-resolved and the socket is the backend's own generated path; args come from internal callers
	c.Env = tmuxClientEnv()
	return c
}

// tmuxClientEnv is scrubbedEnv plus what the tmux client itself needs to
// find the private socket.
func tmuxClientEnv() []string {
	env := scrubbedEnv(nil)
	if v, ok := os.LookupEnv("TMUX_TMPDIR"); ok {
		env = append(env, "TMUX_TMPDIR="+v)
	}
	return env
}

type tmuxSession struct {
	backend *TmuxBackend
	id      string
	mu      sync.Mutex
	last    string
	lastAt  time.Time
}

// drainOnExit is the sh script every pane runs its argv under. tmux closes
// a pane's PTY as soon as it reaps the pane's process, without reading what
// is still queued there, so a command run as that process loses its last
// output whenever the server is slow to read it (hivecommons/hive#27382).
// The script outlives the command until the terminal answers a status query
// (DSR 5): tmux parses the PTY in order, so the answer means everything
// written before the query is on the screen. The wait is capped at 2s of
// silence (stty time 20). Interrupts reach the command, not the script,
// and the command's exit status is passed on.
const drainOnExit = `trap : INT QUIT
(exec "$@")
st=$?
trap '' INT QUIT TTIN TTOU
exec 2>/dev/null
if old=$(stty -g) && stty -icanon -echo min 0 time 20; then
  printf '\033[5n'
  while r=$(dd bs=256 count=1) && [ -n "$r" ]; do
    case $r in *"[0n"*) break ;; esac
  done
  stty "$old"
fi
exit "$st"`

// spawnTries bounds how often Spawn runs into an exiting server.
const spawnTries = 5

func (b *TmuxBackend) Spawn(opts SpawnOptions) (Session, error) {
	if err := opts.defaults(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath(tmux.Binary); err != nil {
		return nil, fmt.Errorf("tmux backend: %w", err)
	}
	id := opts.ID
	if id == "" {
		id = fmt.Sprintf("s%d", b.seq.Add(1))
	}
	// Server-wide options go in the same command list as new-session,
	// ahead of it, so they hold from the pane's first instant: a
	// set-option after new-session races a fast-exiting argv (the pane is
	// gone before remain-on-exit lands) and history-limit only applies to
	// panes created after it is set. update-environment is emptied so the
	// client's SSH_AUTH_SOCK, DISPLAY, KRB5CCNAME etc. are not copied into
	// the session environment.
	args := []string{
		"set-option", "-g", "remain-on-exit", "on", ";",
		"set-option", "-g", "history-limit", fmt.Sprint(scrollbackRows), ";",
		"set-option", "-g", "update-environment", "", ";",
		"new-session", "-d", "-s", id,
		"-x", fmt.Sprint(opts.Cols), "-y", fmt.Sprint(opts.Rows)}
	if opts.Dir != "" {
		args = append(args, "-c", opts.Dir)
	}
	for _, kv := range scrubbedEnv(opts.Env) {
		args = append(args, "-e", kv)
	}
	// argv is passed as positional parameters, never parsed by the shell.
	args = append(args, "--", "sh", "-c", drainOnExit, "sh")
	args = append(args, opts.Argv...)
	if opts.PipeCommand != "" {
		// Same command list as new-session, so the pipe is open before the
		// server reads the pane's first output.
		args = append(args, ";", "pipe-pane", "-t", exact(id), tmuxLiteral(opts.PipeCommand))
	}
	for try := 1; ; try++ {
		out, err := b.cmd(args...).CombinedOutput()
		if err == nil {
			break
		}
		// A tmux server exits with its last session. A client that reaches
		// it while it is exiting gets this error and no session; a new
		// client starts a new server.
		if try < spawnTries && strings.Contains(string(out), "server exited unexpectedly") {
			time.Sleep(time.Duration(try) * 10 * time.Millisecond)
			continue
		}
		return nil, fmt.Errorf("tmux new-session: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return &tmuxSession{backend: b, id: id, lastAt: time.Now()}, nil
}

func (s *tmuxSession) ID() string { return s.id }

func (s *tmuxSession) Capture() (string, error) {
	out, err := s.backend.cmd("capture-pane", "-t", exact(s.id), "-p", "-J", "-S", fmt.Sprintf("-%d", captureHistoryRows)).Output()
	if err != nil {
		return "", fmt.Errorf("tmux capture-pane: %w", err)
	}
	s.mu.Lock()
	if string(out) != s.last {
		s.last, s.lastAt = string(out), time.Now()
	}
	s.mu.Unlock()
	return string(out), nil
}

func (s *tmuxSession) Send(text string) error {
	// load-buffer + paste-buffer -p: tmux wraps in bracketed-paste
	// markers only when the pane application enabled DECSET 2004.
	f, err := os.CreateTemp("", "crux-sb-paste-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	f.Close()
	buf := "sb-" + s.id
	if out, err := s.backend.cmd("load-buffer", "-b", buf, filepath.Clean(f.Name())).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux load-buffer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := s.backend.cmd("paste-buffer", "-b", buf, "-t", exact(s.id), "-p", "-d").CombinedOutput(); err != nil {
		return fmt.Errorf("tmux paste-buffer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// exact targets one session by its full name; a bare -t matches prefixes.
func exact(id string) string { return "=" + id + ":" }

// tmuxLiteral escapes a pipe-pane command, which tmux expands as a format
// and through strftime before running it.
func tmuxLiteral(command string) string {
	command = strings.ReplaceAll(command, "%", "%%")
	command = strings.ReplaceAll(command, "#", "##")
	// tmux keeps runs of # before '[' as style syntax.
	return tmuxArg(strings.ReplaceAll(command, "##[", "#{l:#[}"))
}

// tmuxArg protects a trailing ';', which tmux takes as a command separator.
func tmuxArg(arg string) string {
	if strings.HasSuffix(arg, ";") {
		return arg[:len(arg)-1] + "\\;"
	}
	return arg
}

func (s *tmuxSession) run(args ...string) error {
	if out, err := s.backend.cmd(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *tmuxSession) Screen() (string, error) {
	out, err := s.backend.cmd("capture-pane", "-t", exact(s.id), "-p").Output()
	if err != nil {
		return "", fmt.Errorf("tmux capture-pane: %w", err)
	}
	return string(out), nil
}

func (s *tmuxSession) Type(text string) error {
	return s.run("send-keys", "-l", "-t", exact(s.id), "--", tmuxArg(text))
}

func (s *tmuxSession) SendKeys(keys ...string) error {
	args := []string{"send-keys", "-t", exact(s.id), "--"}
	for _, k := range keys {
		args = append(args, tmuxArg(k))
	}
	return s.run(args...)
}

func (s *tmuxSession) Pipe(command string) error {
	if command == "" {
		return s.run("pipe-pane", "-t", exact(s.id))
	}
	return s.run("pipe-pane", "-t", exact(s.id), tmuxLiteral(command))
}

func (s *tmuxSession) Piped() bool {
	out, err := s.backend.cmd("list-panes", "-t", exact(s.id), "-F", "#{pane_pipe}").Output()
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

func (s *tmuxSession) Resize(cols, rows int) error {
	if err := checkSize(cols, rows); err != nil {
		return err
	}
	return s.run("resize-window", "-t", exact(s.id), "-x", fmt.Sprint(cols), "-y", fmt.Sprint(rows))
}

func (s *tmuxSession) Exited() bool {
	out, err := s.backend.cmd("list-panes", "-t", exact(s.id), "-F", "#{pane_dead}").Output()
	return err != nil || strings.TrimSpace(string(out)) == "1"
}

func (s *tmuxSession) WaitIdle(ctx context.Context, idleFor time.Duration) error {
	for {
		if s.Exited() {
			return nil
		}
		if _, err := s.Capture(); err != nil {
			return err
		}
		s.mu.Lock()
		idle := time.Since(s.lastAt)
		s.mu.Unlock()
		if idle >= idleFor {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (s *tmuxSession) Kill() error {
	_ = s.backend.cmd("kill-session", "-t", exact(s.id)).Run()
	return nil
}
