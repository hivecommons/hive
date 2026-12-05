package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// sandboxVenvDir is the Python virtualenv a kick commonly builds at the root
// of its workspace. One for a Python repo is ~53k files (hivecommons/hive#21499).
const sandboxVenvDir = ".venv"

// pruneFinishedSandboxWorkspace removes the Python virtualenv a finished kick
// left at the root of its workspace. The workspace itself stays: the dashboard
// reads its transcript and the kick log points at it until the hourly sweep
// removes it, but the virtualenv is rebuilt by every kick in a fresh clone,
// so keeping it on /data only holds the data janitor's file-count guard over
// its threshold (hivecommons/hive#21499).
//
// Only a real directory carrying pyvenv.cfg is removed: a symlink, a plain
// file or a directory that is not a virtualenv is left alone. It returns the
// removed path, or "" when there was nothing to remove.
func pruneFinishedSandboxWorkspace(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", nil
	}
	venv := filepath.Join(workspace, sandboxVenvDir)
	info, err := os.Lstat(venv)
	if err != nil || !info.IsDir() {
		return "", nil
	}
	cfg, err := os.Lstat(filepath.Join(venv, "pyvenv.cfg"))
	if err != nil || !cfg.Mode().IsRegular() {
		return "", nil
	}
	if err := os.RemoveAll(venv); err != nil {
		// os.RemoveAll's openat-based descent can fail on NFS-backed /data
		// where a shell rm succeeds (#5379).
		if out, rmErr := exec.Command("rm", "-rf", "--", venv).CombinedOutput(); rmErr != nil {
			return "", fmt.Errorf("removing %s: %w; rm -rf: %v: %s", venv, err, rmErr, strings.TrimSpace(string(out)))
		}
	}
	return venv, nil
}

// pruneFinishedKick runs pruneFinishedSandboxWorkspace at the end of runKick
// and logs the outcome. runKick defers it only once the sandbox has exited on
// its own, after publish verify (which may still need the virtualenv): a
// run-stage worktree is removed whole, and a kick that timed out or was
// cancelled is left to the hourly sweep, so nothing is pruned under a
// sandbox that may still run.
func (e *SandboxExecutor) pruneFinishedKick(agent, workspace string) {
	venv, err := pruneFinishedSandboxWorkspace(workspace)
	if e.Logger == nil {
		return
	}
	if err != nil {
		e.Logger.Warn("sandbox workspace: could not remove the finished kick's virtualenv; the hourly sweep removes the workspace later", "agent", agent, "workspace", workspace, "error", err)
	} else if venv != "" {
		e.Logger.Info("sandbox workspace: removed the finished kick's virtualenv", "agent", agent, "path", venv)
	}
}
