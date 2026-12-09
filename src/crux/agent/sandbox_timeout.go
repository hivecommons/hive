package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/crux/sandbox"
)

// sandboxLastActionMax bounds the transcript line kept as a timeout's
// "last action": enough for a command and its first output, short enough for
// a card tooltip and a bead title.
const sandboxLastActionMax = 240

const (
	// sandboxUncommittedMax bounds the uncommitted workspace entries a failed
	// or timed-out kick records; the total is kept beside the list.
	sandboxUncommittedMax = 20
	// sandboxUncommittedEntryMax bounds one recorded entry (a porcelain line).
	sandboxUncommittedEntryMax = 200
	// sandboxUncommittedTimeout bounds the git status read. It runs on a
	// context detached from the kick's, which a cancel has already ended.
	sandboxUncommittedTimeout = 30 * time.Second
)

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

// uncommittedEntries reads the workspace's uncommitted changes after a run
// that timed out or failed, so `commits: 0` says whether work was lost at the
// kill (#22526). The workspace outlives the sandbox on every runtime (the Job
// claim mounts hive's own volume; the copy transport pulls it back before the
// Job goes), so this is a host-side read. A failed read records nothing and
// never fails the kick's bookkeeping.
func (e *SandboxExecutor) uncommittedEntries(ctx context.Context, workspace string) ([]string, int) {
	statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxUncommittedTimeout)
	defer cancel()
	out, err := e.runner().Run(statusCtx, workspace, pushbroker.PushEnv(os.Environ()), "git", "status", "--porcelain=v1", "--untracked-files=normal")
	if err != nil {
		return nil, 0
	}
	return parseUncommitted(string(out))
}

// parseUncommitted keeps the porcelain lines that are the agent's work: hive's
// own .hive/ files (prompt, transcript, report) are excluded. The list is
// bounded by sandboxUncommittedMax entries of sandboxUncommittedEntryMax runes;
// the returned total counts every entry.
func parseUncommitted(porcelain string) ([]string, int) {
	var entries []string
	total := 0
	for _, line := range strings.Split(strings.ReplaceAll(porcelain, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" || len(line) < 4 {
			continue
		}
		path := strings.TrimPrefix(line[3:], "\"")
		if path == ".hive" || strings.HasPrefix(path, ".hive/") {
			continue
		}
		total++
		if len(entries) < sandboxUncommittedMax {
			entries = append(entries, truncateRunes(line, sandboxUncommittedEntryMax))
		}
	}
	return entries, total
}
