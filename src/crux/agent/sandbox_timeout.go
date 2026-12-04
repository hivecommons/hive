package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/sandbox"
)

// sandboxLastActionMax bounds the transcript line kept as a timeout's
// "last action": enough for a command and its first output, short enough for
// a card tooltip and a bead title.
const sandboxLastActionMax = 240

// noteTimeout marks a run whose deadline fired: it records the phase, the
// last transcript line, and returns the error the manager reports. join keeps
// any error an earlier step of the run already produced.
func (res *SandboxKickResult) noteTimeout(spec SandboxKickSpec, sres sandbox.Result, join bool, runErr error) error {
	res.TimedOut = true
	res.TimeoutPhase = sandboxRunTimeoutPhase(spec)
	res.LastAction = lastSandboxAction(sres.Stdout, sres.Stderr)
	timeoutErr := fmt.Errorf("sandbox kick timed out after %s in phase %q", spec.Timeout, res.TimeoutPhase)
	if res.LastAction != "" {
		timeoutErr = fmt.Errorf("%w; last activity: %s", timeoutErr, res.LastAction)
	}
	if join {
		return errors.Join(timeoutErr, runErr)
	}
	return timeoutErr
}

// sandboxRunTimeoutPhase names what the bounded part of a kick was doing.
// The run deadline covers the launcher call only: workspace preparation and
// the publish/verify steps run under the manager's context, and a verify
// command has its own per-command timeout.
func sandboxRunTimeoutPhase(spec SandboxKickSpec) string {
	if spec.SetupConfigured {
		return "setting up then running agent"
	}
	return "running agent"
}

// lastSandboxAction returns the last non-empty transcript line, trimmed and
// bounded. It is deliberately the raw last line, not a guess at intent: when
// an agent hangs, the line it stopped on ("go mod tidy", a prompt) is the
// clue an operator needs.
func lastSandboxAction(stdout, stderr string) string {
	src := stdout
	if strings.TrimSpace(src) == "" {
		src = stderr
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return truncateRunes(line, sandboxLastActionMax)
		}
	}
	return ""
}
