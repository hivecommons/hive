// Package tmux is one of the two places that may spawn the tmux binary
// (hivecommons/hive#13536, src/docs/design/crux.md); agent/tmuxcompat, which
// drives the control-mode server, is the other. Every consumer that needs a
// tmux operation calls one of the functions here; the Crux boundary ratchet
// in internal/testutil/crux_boundary_ratchet_test.go fails any other package
// that names the "tmux" binary directly.
//
// The surface is deliberately the operations callers use today. Add a
// function when a call site moves behind the funnel, not ahead of one.
package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Binary is the name of tmux itself. It is resolved through PATH by
// exec.Command, which keeps it as Args[0] so a constructed command reads as
// exactly `tmux <verb> ...` in logs and tests.
const Binary = "tmux"

const (
	// BackendEnv selects what agent sessions run on: "tmux" (default) or
	// "libghostty".
	BackendEnv = "CRUX_SESSION_BACKEND"
	// LibghosttyBinary takes tmux's command line and runs the sessions on
	// libghostty (cmd/crux-tmux, docs/crux-tmux.md).
	LibghosttyBinary = "crux-tmux"
)

// Program is the executable that hosts agent sessions: tmux, or crux-tmux
// when BackendEnv selects libghostty. The choice is per process, because
// everything that reaches a session has to agree on it. A value it does not
// know keeps tmux; LookPath reports it.
func Program() string {
	program, _ := selected()
	return program
}

func selected() (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv(BackendEnv))); v {
	case "", "tmux":
		return Binary, nil
	case "libghostty":
		return LibghosttyBinary, nil
	default:
		return Binary, fmt.Errorf("unknown %s %q (want tmux or libghostty)", BackendEnv, v)
	}
}

// LookPath reports where Program resolves on PATH, or why sessions cannot be
// started: the program is not installed ("<program> not found on PATH: ..."),
// or BackendEnv has an unknown value. The error text is what the health check
// quotes, so each cause names itself.
func LookPath() (string, error) {
	program, err := selected()
	if err != nil {
		return "", err
	}
	path, err := exec.LookPath(program)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH: %w", program, err)
	}
	return path, nil
}

// Command constructs, but does not run, `tmux args...`.
func Command(args ...string) *exec.Cmd {
	return exec.Command(Program(), args...) // #nosec G204 -- Program() is LookPath-resolved; every caller passes tmux subcommands with crux-built arguments
}

// CommandContext is Command bound to ctx.
func CommandContext(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, Program(), args...) // #nosec G204 -- Command bound to ctx; same LookPath-resolved binary and internal argv as Command
}

// Attach constructs `tmux attach -t <session>` for an interactive attach.
func Attach(session string) *exec.Cmd {
	return Command("attach", "-t", session)
}

// HasSession runs `tmux has-session -t <session>` and returns tmux's
// combined output alongside the exit error. tmux uses the same non-zero
// result for a missing server and a missing session; the output carries the
// distinction when the platform's tmux supplies it.
func HasSession(session string) ([]byte, error) {
	return Command("has-session", "-t", session).CombinedOutput()
}
