// Package sessionbackend abstracts how Crux drives an agent CLI session:
// spawn, capture, send, wait-idle and kill (crux#209).
//
// tmux is the default backend. libghostty-vt is opt-in
// (CRUX_SESSION_BACKEND=libghostty, built with -tags libghostty): an
// in-process shadow terminal fed by a PTY, per docs/libghostty-pilot.md.
// This package is the seam hive-lite (and other hosts) select through
// without forking Crux, and the conformance tests here are the contract both
// backends must pass. The Manager speaks tmux's command line instead:
// agent/tmuxcompat serves that on top of this package's libghostty backend.
package sessionbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/agent/tmux"
)

// EnvVar selects the backend: "tmux" (default) or "libghostty".
const EnvVar = tmux.BackendEnv

// Retention and capture depth both backends configure the same way, so
// the A/B arms (crux#216) and Capture see the same window whatever
// backend a host selects (crux#209): tmux's history-limit and
// libghostty's scrollback line limit are one number, and Capture reads
// the newest captureHistoryRows rows of history plus the visible screen
// (tmux's capture-pane -S -5000).
const (
	scrollbackRows     = 50000
	captureHistoryRows = 5000
)

// Kind identifies a backend implementation.
type Kind string

const (
	KindTmux       Kind = "tmux"
	KindLibghostty Kind = "libghostty"
)

// SpawnOptions describes one agent session.
type SpawnOptions struct {
	ID   string   // unique session id; generated when empty
	Argv []string // command to run in the session
	Dir  string   // working directory; empty = inherit
	Env  []string // extra KEY=VALUE pairs, appended to a scrubbed base env
	Cols int      // terminal width; 0 = 120
	Rows int      // terminal height; 0 = 40
	// PipeCommand is run by sh -c with the session's raw output on its
	// stdin, from the first byte the command prints. See Session.Pipe.
	PipeCommand string

	// The rest is honoured by backends whose sessions implement Pane.

	// ExactEnv makes Env the command's whole environment, and gives pipe
	// commands this process's own.
	ExactEnv bool
	// ScrollbackLines is the scrollback limit; 0 = 50000.
	ScrollbackLines int
	// NoAlternateScreen starts the session with SetAlternateScreen(false).
	NoAlternateScreen bool
	// OnClipboard receives text the command copies with OSC 52. It must
	// not block or call the session.
	OnClipboard func(text string)
}

// environ is the environment the session's command starts with.
func (o *SpawnOptions) environ() []string {
	if o.ExactEnv {
		return o.Env
	}
	return scrubbedEnv(o.Env)
}

// Session is a live (or exited, retained for capture) agent session.
type Session interface {
	ID() string
	// Capture returns the plain-text screen including scrollback where
	// the backend retains it.
	Capture() (string, error)
	// Screen returns only the visible screen, one line per terminal row
	// (tmux capture-pane -p).
	Screen() (string, error)
	// Send pastes text, using bracketed paste only when the application
	// enabled DECSET 2004. Like tmux paste-buffer, LF becomes CR.
	Send(text string) error
	// Type writes text byte for byte, never as a paste (tmux send-keys -l).
	Type(text string) error
	// SendKeys sends tmux key names (Enter, C-c, M-x, Escape, PPage, ...).
	// Like tmux send-keys, an argument that names no key is typed as text.
	SendKeys(keys ...string) error
	// Pipe feeds everything the session prints from now on to the stdin of
	// "sh -c command", replacing any earlier pipe; "" closes it (tmux
	// pipe-pane). The pipe also closes when the session ends.
	Pipe(command string) error
	// Piped reports whether a pipe is open and its command still reading.
	Piped() bool
	// Resize changes the terminal size.
	Resize(cols, rows int) error
	// WaitIdle blocks until no output for idleFor, the session exits,
	// or ctx ends.
	WaitIdle(ctx context.Context, idleFor time.Duration) error
	Exited() bool
	// Kill terminates the session and frees backend resources.
	Kill() error
}

// Backend spawns sessions of one kind.
type Backend interface {
	Kind() Kind
	Spawn(opts SpawnOptions) (Session, error)
}

// ErrUnavailable is returned when a backend was selected but not built in.
var ErrUnavailable = errors.New("session backend not built in")

// Select returns the backend named by CRUX_SESSION_BACKEND (tmux default).
func Select() (Backend, error) { return New(os.Getenv(EnvVar)) }

// New returns the named backend; "" means tmux.
func New(name string) (Backend, error) {
	switch Kind(strings.ToLower(strings.TrimSpace(name))) {
	case "", KindTmux:
		return NewTmux(), nil
	case KindLibghostty:
		return NewLibghostty()
	default:
		return nil, fmt.Errorf("unknown %s %q (want tmux or libghostty)", EnvVar, name)
	}
}

// encodePaste wraps text in bracketed-paste markers only when the app
// enabled DECSET 2004; otherwise the markers would leak literally into
// e.g. cat/shell/startup states (crux#202 finding). Embedded end-markers
// are stripped so pasted text cannot break out of the paste.
//
// LF becomes CR, as in tmux paste-buffer: a raw-mode application reads CR
// as the Enter key and LF as C-j.
func encodePaste(text string, bracketed bool) string {
	text = strings.ReplaceAll(text, "\n", "\r")
	if !bracketed {
		return text
	}
	return BracketPaste(text)
}

// BracketPaste marks text as a paste, without letting it end the paste.
func BracketPaste(text string) string {
	// Repeat: removing one marker can join its neighbours into another.
	for strings.Contains(text, "\x1b[201~") {
		text = strings.ReplaceAll(text, "\x1b[201~", "")
	}
	return "\x1b[200~" + text + "\x1b[201~"
}

var envAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LANG": true,
	"TERM": true, "SHELL": true,
}

// scrubbedEnv is the base environment sessions start with: an allowlist
// of the host env plus TERM and the caller's explicit pairs. Secrets in
// the supervisor's environment never leak into agent sessions by default.
func scrubbedEnv(extra []string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if envAllow[strings.SplitN(kv, "=", 2)[0]] {
			env = append(env, kv)
		}
	}
	env = append(env, "TERM=xterm-256color")
	return append(env, extra...)
}

func (o *SpawnOptions) defaults() error {
	if len(o.Argv) == 0 || o.Argv[0] == "" {
		return errors.New("argv required")
	}
	if o.Cols == 0 {
		o.Cols = 120
	}
	if o.Rows == 0 {
		o.Rows = 40
	}
	return checkSize(o.Cols, o.Rows)
}

// maxDim is the largest terminal dimension tmux accepts.
const maxDim = 10000

func checkSize(cols, rows int) error {
	if cols < 1 || rows < 1 || cols > maxDim || rows > maxDim {
		return fmt.Errorf("terminal size %dx%d out of range", cols, rows)
	}
	return nil
}
