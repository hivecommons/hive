package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/crux/sandbox"
)

// sandboxPublishWithheld returns why the run's commits must not be published,
// or "" when the gate is open. The order matters for the message an operator
// reads: the agent's own words first, the exit code second.
const (
	// sandboxVerifyTailMax bounds the verify output quoted on the card and in
	// the audit record; the full output lands in the kick log archive.
	sandboxVerifyTailMax = 600
	// sandboxVerifyOutputMax bounds what one verify command's combined output
	// keeps in memory and in the kick log.
	sandboxVerifyOutputMax      = 64 << 10
	defaultSandboxVerifyTimeout = 15 * time.Minute
)

// SandboxVerifyResult is one publish.verify command's outcome.
type SandboxVerifyResult struct {
	Command  string
	ExitCode int
	Output   string
	Err      string
	TimedOut bool
}

// Passed reports whether the command ran to completion with exit 0. A
// launcher that returned no error but could not read the exit code back
// (a Complete Job whose pod is already gone) counts as passed too: the
// Job's own success condition is the fact, the missing code is not a failure.
func (v SandboxVerifyResult) Passed() bool {
	if v.Err != "" || v.TimedOut {
		return false
	}
	return v.ExitCode == 0 || v.ExitCode == kubejob.ExitCodeUnknown
}

// runPublishVerify runs spec.PublishVerify in order and returns the
// withhold reason for the first failure, or "" when every command passed
// (or none were declared). Results are appended to res.Verify either way.
func (e *SandboxExecutor) runPublishVerify(ctx context.Context, spec SandboxKickSpec, workspace, baseSHA string, res *SandboxKickResult) string {
	if len(spec.PublishVerify) == 0 {
		return ""
	}
	changed := e.changedFiles(ctx, workspace, baseSHA)
	env := map[string]string{
		"HIVE_CHANGED_FILES": strings.Join(changed, "\n"),
		"HIVE_CHANGED_TESTS": strings.Join(changedTestFiles(changed), "\n"),
		"HIVE_BASE_SHA":      baseSHA,
	}
	for k, v := range sandboxVenvEnv(spec) {
		env[k] = v
	}
	timeout := spec.VerifyTimeout
	if timeout <= 0 {
		timeout = defaultSandboxVerifyTimeout
	}
	for i, cmd := range spec.PublishVerify {
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			continue
		}
		vres := SandboxVerifyResult{Command: cmd}
		vctx, cancel := context.WithTimeout(ctx, timeout)
		sres, err := e.launcher().Run(vctx, sandbox.LaunchSpec{
			Image:          spec.Image,
			Name:           "hive-" + sanitizeBranchPart(spec.Agent) + "-verify",
			Workspace:      workspace,
			WorkspaceMount: sandbox.DefaultWorkspaceMount,
			VenvCacheDir:   spec.VenvCacheDir,
			WorkDir:        sandbox.DefaultWorkspaceMount,
			Command:        []string{"sh", "-lc", cmd},
			Env:            env,
			EnvAllowlist:   spec.EnvAllowlist,
			NetworkMode:    spec.NetworkMode,
			PidsLimit:      spec.PidsLimit,
			MemoryLimit:    spec.Limits.MemoryMax,
			MemorySwap:     sandboxMemorySwap(spec.Limits),
			CPUs:           spec.Limits.CPUs,
		})
		vres.TimedOut = errors.Is(vctx.Err(), context.DeadlineExceeded)
		cancel()
		out := logscrub.ScrubString(sres.Stdout, logscrub.WithMarkers())
		if sres.Stderr != "" {
			out += "\n" + logscrub.ScrubString(sres.Stderr, logscrub.WithMarkers())
		}
		vres.Output = tailRunes(strings.TrimSpace(out), sandboxVerifyOutputMax)
		vres.ExitCode = sres.ExitCode
		if err != nil {
			vres.Err = err.Error()
		}
		res.Verify = append(res.Verify, vres)
		if vres.Passed() {
			continue
		}
		reason := fmt.Sprintf("verify failed (%d/%d): %s", i+1, len(spec.PublishVerify), cmd)
		switch {
		case vres.TimedOut:
			reason += fmt.Sprintf(" timed out after %s", timeout)
		case vres.Err != "":
			reason += ": " + vres.Err
		default:
			reason += fmt.Sprintf(" (exit %d)", vres.ExitCode)
		}
		if tail := tailRunes(vres.Output, sandboxVerifyTailMax); tail != "" {
			reason += "\n" + tail
		}
		return reason
	}
	return ""
}

// changedFiles lists paths touched by the run's commits (base..HEAD). An
// error yields nil so the verify commands still run, with empty env.
func (e *SandboxExecutor) changedFiles(ctx context.Context, workspace, baseSHA string) []string {
	out, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "diff", "--name-only", "--diff-filter=AMR", baseSHA, "HEAD")
	if err != nil {
		return nil
	}
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			files = append(files, line)
		}
	}
	return files
}

// changedTestFiles keeps the pytest/go/js-style test files out of a changed
// list so a verify command can run exactly the tests the run added.
func changedTestFiles(files []string) []string {
	var tests []string
	for _, f := range files {
		base := filepath.Base(f)
		switch {
		case strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
			strings.HasSuffix(base, "_test.py"),
			strings.HasSuffix(base, "_test.go"),
			strings.HasSuffix(base, ".test.js"), strings.HasSuffix(base, ".test.ts"),
			strings.HasSuffix(base, ".spec.js"), strings.HasSuffix(base, ".spec.ts"):
			tests = append(tests, f)
		}
	}
	return tests
}

// tailRunes keeps the last max runes of s.
func tailRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return "…" + string(r[len(r)-max:])
}

func sandboxPublishWithheld(res SandboxKickResult) string {
	if res.ReportStatus.PublishBlocked() {
		reason := "agent report status=" + string(res.ReportStatus)
		if res.Report != nil && strings.TrimSpace(res.Report.Summary) != "" {
			reason += ": " + truncateRunes(strings.TrimSpace(res.Report.Summary), sandboxWithheldReasonMax)
		}
		return reason
	}
	// A completed Job whose pod could not be read has no exit code; that is
	// not a failure, and the guessed 0 it used to carry was not a fact either.
	if code := res.Sandbox.ExitCode; code != 0 && code != kubejob.ExitCodeUnknown {
		return fmt.Sprintf("sandbox exited %d", res.Sandbox.ExitCode)
	}
	return ""
}
