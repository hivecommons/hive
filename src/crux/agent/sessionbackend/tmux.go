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
	c := tmux.Command(append([]string{"-L", b.socket}, args...)...)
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

// drainOnExit runs argv ("$@") as the pane's foreground program and holds
// the pane open until tmux has read everything argv wrote. tmux up to 3.6
// closes the pty as soon as it reaps the pane process, without reading what
// is still queued, so a program that prints and exits can lose its last
// output (#27382). The cursor position report is the barrier: tmux parses
// the pty in order, so its reply means all earlier output is on the screen.
// The read is bounded at 2s of silence in case no reply comes. /dev/tty is
// reopened because argv may have left O_NONBLOCK on the inherited
// descriptors. The exit status is argv's; the INT/QUIT traps keep a C-c
// meant for argv from ending the wrapper before the drain.
const drainOnExit = `trap : INT QUIT
(exec "$@")
rc=$?
{
	stty raw -echo min 0 time 20 && printf '\033[6n' &&
	while r=$(dd bs=64 count=1) && [ -n "$r" ]; do
		case $r in *R) break ;; esac
	done
} 2>/dev/null </dev/tty >/dev/tty
exit $rc`

type tmuxSession struct {
	backend *TmuxBackend
	id      string
	mu      sync.Mutex
	last    string
	lastAt  time.Time
}

func (b *TmuxBackend) Spawn(opts SpawnOptions) (Session, error) {
	if err := opts.defaults(); err != nil {
		return nil, err
	}
	if _, err := tmux.LookPath(); err != nil {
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
	// argv is passed as positional parameters, never parsed by the shell,
	// and shares the pane's process group, so Kill's hangup and its exit
	// status match the PTY backend.
	args = append(args, "--", "/bin/sh", "-c", drainOnExit, "sh")
	args = append(args, opts.Argv...)
	if out, err := b.cmd(args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("tmux new-session: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return &tmuxSession{backend: b, id: id, lastAt: time.Now()}, nil
}

func (s *tmuxSession) ID() string { return s.id }

func (s *tmuxSession) Capture() (string, error) {
	out, err := s.backend.cmd("capture-pane", "-t", s.id, "-p", "-J", "-S", fmt.Sprintf("-%d", captureHistoryRows)).Output()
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
	if out, err := s.backend.cmd("paste-buffer", "-b", buf, "-t", s.id, "-p", "-d").CombinedOutput(); err != nil {
		return fmt.Errorf("tmux paste-buffer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s *tmuxSession) SendKeys(keys ...string) error {
	args := append([]string{"send-keys", "-t", s.id}, keys...)
	return s.backend.cmd(args...).Run()
}

func (s *tmuxSession) Exited() bool {
	out, err := s.backend.cmd("list-panes", "-t", s.id, "-F", "#{pane_dead}").Output()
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
	_ = s.backend.cmd("kill-session", "-t", s.id).Run()
	return nil
}
