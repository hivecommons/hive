package agent

import (
	"encoding/json"
	"strconv"
	"strings"
)

// A Job-runtime kick runs the agent CLI as the container's main process, with
// no tmux pane in the pod. The claude CLI on a non-terminal stdin prints only
// its final answer, so a kick killed at its deadline left an empty container
// log. The Job command therefore asks claude for stream-json and tees the
// CLI's stdout to the container log and a bounded file in the workspace
// (hivecommons/hive#22527).

const (
	// sandboxAgentLogMaxBytes caps .hive/agent-<kick>.log so a runaway agent
	// cannot fill the workspace volume. The container log still gets every
	// byte; only the file stops growing.
	sandboxAgentLogMaxBytes = 32 << 20
	// sandboxAgentLogDir is where the agent log lives, beside the prompt.
	sandboxAgentLogDir = ".hive"
)

// sandboxClaudeStreamFlags make a print-mode claude emit one NDJSON event per
// step as it runs; claude only emits stream-json with --verbose in -p mode.
// The final {"type":"result"} record is what parseSandboxUsage reads.
const sandboxClaudeStreamFlags = " -p --verbose --output-format stream-json"

// sandboxAgentLogRelPath is the workspace-relative agent log for kickID.
func sandboxAgentLogRelPath(kickID string) string {
	return sandboxAgentLogDir + "/agent-" + kickID + ".log"
}

// sandboxJobCommand is the Job runtime's agent command: the CLI (asked for
// stream-json when it is claude) with its stdout teed to the container log
// and to .hive/agent-<kickID>.log, capped at sandboxAgentLogMaxBytes. An
// empty kickID gets a generated one.
func sandboxJobCommand(cfg configSnapshot, promptRel, kickID string) ([]string, error) {
	cli, err := sandboxCLICommand(cfg, true)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(kickID) == "" || !kickIDPattern.MatchString(kickID) {
		if kickID, err = newKickID(); err != nil {
			return nil, err
		}
	}
	return []string{"sh", "-lc", sandboxTeeScript(cli+" < "+shellQuote(promptRel), sandboxAgentLogRelPath(kickID), sandboxAgentLogMaxBytes)}, nil
}

// sandboxTeeScript runs run with its stdout copied to the script's stdout and
// to logPath, the file capped at maxBytes. It is POSIX sh, which has no
// pipefail: the CLI's exit status travels out of the pipeline on fd 3 and is
// the script's exit status. The file side reads a FIFO and keeps draining
// past the cap, so a full log never blocks or SIGPIPEs the agent. When the
// FIFO cannot be made the CLI still runs, without the file.
func sandboxTeeScript(run, logPath string, maxBytes int) string {
	log := shellQuote(logPath)
	fifo := shellQuote(logPath + ".fifo")
	var b strings.Builder
	b.WriteString("mkdir -p " + shellQuote(sandboxAgentLogDir) + " && rm -f " + fifo + " && mkfifo " + fifo + " || { " + run + "; exit $?; }\n")
	b.WriteString("{ head -c " + strconv.Itoa(maxBytes) + " > " + log + "; cat > /dev/null; } < " + fifo + " &\n")
	b.WriteString("exec 4>&1\n")
	b.WriteString("status=$( { { " + run + " 3>&- 4>&-; echo $? >&3; } | tee " + fifo + " >&4; } 3>&1 )\n")
	b.WriteString("wait\n")
	b.WriteString("rm -f " + fifo + "\n")
	b.WriteString("exit \"${status:-1}\"")
	return b.String()
}

// claudeStreamResultText is the final answer of a claude stream-json
// transcript: the text of its last {"type":"result"} record. ok is false when
// stdout holds no such record, so plain-text transcripts are left alone.
func claudeStreamResultText(stdout string) (string, bool) {
	var text string
	ok := false
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, `"result"`) {
			continue
		}
		var r struct {
			Type   string  `json:"type"`
			Result *string `json:"result"`
		}
		if json.Unmarshal([]byte(line), &r) != nil || r.Type != "result" || r.Result == nil {
			continue
		}
		text, ok = *r.Result, true
	}
	return text, ok
}
