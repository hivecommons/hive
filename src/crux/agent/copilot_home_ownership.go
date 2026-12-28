package agent

import (
	"fmt"
	"os"
	"path/filepath"
)

// copilotSessionStateDirName is the directory under ~/.copilot where Copilot
// CLI keeps one directory per session. Copilot CLI 1.0.129's native runtime
// takes a per-session ownership lock in that tree while it builds a session
// (session_base/locks); when the agent UID cannot write there, the CLI exits
// with "failed to register ownership for session '<id>': Permission denied
// (os error 13)" before it ever shows a prompt (hivecommons/hive#27754).
const copilotSessionStateDirName = "session-state"

// copilotHomeWedgePaths are the per-agent Copilot paths whose ownership the
// launch checks, relative to HOME. Only fixed paths are inspected, with
// os.Lstat: no directory is enumerated, because Go's directory reads fail on
// the NFSv3 /data PVC (#5379) and the recursive repair below is an exec'd
// `chown -Rh` for the same reason.
var copilotHomeWedgePaths = []string{
	copilotHomeDirName,
	filepath.Join(copilotHomeDirName, copilotSessionStateDirName),
}

// healCopilotHomeOwnership re-owns an agent's per-agent ~/.copilot tree when
// it, or its session-state directory, belongs to another UID that leaves the
// agent unable to write there. /data is persistent, so a stale owner survives
// every restart: an agent renamed or re-assigned a UID keeps the previous
// owner's tree, and a Copilot run under another identity with this HOME
// leaves a session-state the agent cannot add a session to. Every launch then
// dies at session construction and the startup kick is dropped as
// agent_pane_timeout. setupPerAgentCLIHome only chowns the top directory and
// only when it creates it, so nothing repaired this before.
//
// The repair mirrors healCodexHomeOwnership: an in-place recursive chown to
// the agent UID through the root su-exec helper (chownTreeAsRoot), so the
// lane's session history is kept. -h leaves the config.json bridge to the
// shared login as a link and never re-owns the shared file through it. A
// tree that cannot be re-owned is left alone with an Error naming the path,
// the owner and the manual fix.
func (m *Manager) healCopilotHomeOwnership(agentName, home string, uid int) {
	if uid <= 0 {
		return
	}
	dir := filepath.Join(home, copilotHomeDirName)
	wedged, owner := copilotHomeWedged(home, uid)
	if wedged == "" {
		return
	}
	spec := fmt.Sprintf("%d:%d", uid, os.Getgid())
	if err := chownTreeAsRoot(dir, spec); err != nil {
		m.logger.Error("copilot home is owned by another UID and could not be re-owned; copilot cannot start a session until it is chowned to the agent",
			"agent", agentName, "path", wedged, "ownerUID", owner, "wantUID", uid,
			"fix", "chown -Rh "+spec+" "+dir, "error", err, "see", "hivecommons/hive#27754")
		return
	}
	m.logger.Warn("re-owned copilot home that another UID owned; session state preserved",
		"agent", agentName, "path", wedged, "ownerUID", owner, "wantUID", uid)
}

// copilotHomeWedged returns the first copilotHomeWedgePaths entry under home
// that is a real directory owned by a UID other than uid and not writable by
// everyone, with its owner. A world-writable directory is not wedged: the
// unprivileged fallback in ownAgentDir leaves .copilot owned by the manager at
// interactiveHomeSharedDirMode, which the agent can still write, and no chown
// is possible there anyway. Absent paths and symlinks are skipped; the CLI
// creates the former as the agent, and the latter are never followed.
func copilotHomeWedged(home string, uid int) (string, int) {
	for _, rel := range copilotHomeWedgePaths {
		path := filepath.Join(home, rel)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			continue
		}
		owner := fileOwnerUID(path)
		if owner < 0 || owner == uid || info.Mode().Perm()&0o002 != 0 {
			continue
		}
		return path, owner
	}
	return "", -1
}
