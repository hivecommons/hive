package crux

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultWorkDir is the agent manager's work dir when HIVE_WORK_DIR is
	// unset.
	DefaultWorkDir = "/data/agents"
	// sandboxRunsDirName holds one <agent>.json per sandboxed agent (its last
	// run) and runs.jsonl, the append-only history.
	sandboxRunsDirName    = "sandbox-runs"
	sandboxRunHistoryName = "runs.jsonl"
)

// WorkDir is the agent manager's work dir: $HIVE_WORK_DIR or DefaultWorkDir.
// The host and the runtime (in-process or sidecar) share it through /data.
func WorkDir() string {
	if d := os.Getenv("HIVE_WORK_DIR"); d != "" {
		return d
	}
	return DefaultWorkDir
}

// SandboxRunsDir is where sandbox run records live under workDir.
func SandboxRunsDir(workDir string) string {
	return filepath.Join(workDir, sandboxRunsDirName)
}

// SandboxRunHistoryPath is the append-only sandbox run history under
// workDir, one SandboxRun history entry per line. The token collector reads
// it to attribute sandbox usage per agent.
func SandboxRunHistoryPath(workDir string) string {
	return filepath.Join(SandboxRunsDir(workDir), sandboxRunHistoryName)
}

// sandboxRunHistoryEntry is the subset of one runs.jsonl line the timeout
// postmortem reads. The file is written by crux/agent's SandboxRunHistoryEntry;
// this local shape keeps the read on the exported crux surface so cmd/hive
// does not couple to the runtime package (Crux boundary ratchet).
type sandboxRunHistoryEntry struct {
	Agent string     `json:"agent"`
	Run   SandboxRun `json:"run"`
}

const (
	// SandboxTimeoutPostmortemWindow is how far back a kick's postmortem
	// looks for the agent's own timed-out runs.
	SandboxTimeoutPostmortemWindow = 24 * time.Hour
	// SandboxTimeoutPostmortemMax bounds how many timeout records ride a kick.
	SandboxTimeoutPostmortemMax = 3
	// sandboxRunHistoryReadMax bounds the history file read; the file itself
	// is compacted at 2 MiB, so this only guards a torn or unexpectedly large
	// file.
	sandboxRunHistoryReadMax = 4 << 20
)

// RecentSandboxTimeouts returns the agent's timed-out runs for repo (all
// repos when repo is empty) inside window, newest first, at most limit. It
// reads the same runs.jsonl the token collector and the run history do, and
// fails soft: an unreadable history is an empty postmortem, never a failed
// kick.
func RecentSandboxTimeouts(workDir, agentName, repo string, now time.Time, window time.Duration, limit int) []SandboxRun {
	if window <= 0 || limit <= 0 {
		return nil
	}
	data, err := os.ReadFile(SandboxRunHistoryPath(workDir))
	if err != nil {
		return nil
	}
	if len(data) > sandboxRunHistoryReadMax {
		data = data[len(data)-sandboxRunHistoryReadMax:]
		if i := strings.IndexByte(string(data), '\n'); i >= 0 {
			data = data[i+1:]
		}
	}
	cutoff := now.Add(-window)
	seen := map[int64]bool{}
	var out []SandboxRun
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var entry sandboxRunHistoryEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		run := entry.Run
		if entry.Agent != agentName || !run.TimedOut || run.StartedAt.IsZero() || run.StartedAt.Before(cutoff) {
			continue
		}
		if repo != "" && run.Repo != "" && run.Repo != repo {
			continue
		}
		key := run.StartedAt.UnixNano()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, run)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
