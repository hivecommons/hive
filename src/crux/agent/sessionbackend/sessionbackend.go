// Package sessionbackend abstracts how Crux drives an agent CLI session:
// spawn, capture, send, wait-idle and kill (crux#209).
//
// tmux is the default backend. libghostty-vt is opt-in
// (CRUX_SESSION_BACKEND=libghostty, built with -tags libghostty): an
// in-process shadow terminal fed by a PTY, per docs/libghostty-pilot.md.
// The Manager still drives tmux directly; this package is the seam
// hive-lite (and other hosts) select through without forking Crux, and
// the conformance tests here are the contract both backends must pass
// before the Manager is rewired onto it.
package sessionbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// EnvVar selects the backend: "tmux" (default) or "libghostty".
const EnvVar = "CRUX_SESSION_BACKEND"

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
}

// Session is a live (or exited, retained for capture) agent session.
type Session interface {
	ID() string
	// Capture returns the plain-text screen including scrollback where
	// the backend retains it.
	Capture() (string, error)
	// Send types text verbatim, using bracketed paste only when the
	// application enabled DECSET 2004.
	Send(text string) error
	// SendKeys sends named keys (Enter, C-c, Escape, ...).
	SendKeys(keys ...string) error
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
func encodePaste(text string, bracketed bool) string {
	if !bracketed {
		return text
	}
	text = strings.ReplaceAll(text, "\x1b[201~", "")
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
	return nil
}
