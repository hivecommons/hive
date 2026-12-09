package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// runTeeScript runs a sandboxTeeScript in dir and returns its stdout and exit
// code.
func runTeeScript(t *testing.T, dir, script string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out.String(), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("run tee script: %v", err)
	}
	return out.String(), 0
}

// The Job command tees the CLI's stdout to both sinks: the container log
// (the script's stdout) and the workspace agent log, and the CLI's exit
// status is the script's.
func TestSandboxTeeScriptWritesBothSinksAndKeepsStatus(t *testing.T) {
	dir := t.TempDir()
	logRel := sandboxAgentLogRelPath("k-test")
	script := sandboxTeeScript(`sh -c 'printf "{\"type\":\"system\"}\n"; printf "{\"type\":\"result\"}\n"; exit 7'`, logRel, sandboxAgentLogMaxBytes)
	stdout, code := runTeeScript(t, dir, script)
	want := "{\"type\":\"system\"}\n{\"type\":\"result\"}\n"
	if stdout != want {
		t.Errorf("container stdout = %q, want %q", stdout, want)
	}
	if code != 7 {
		t.Errorf("exit status = %d, want the CLI's 7", code)
	}
	got, err := os.ReadFile(filepath.Join(dir, logRel))
	if err != nil {
		t.Fatalf("agent log: %v", err)
	}
	if string(got) != want {
		t.Errorf("agent log = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, logRel+".fifo")); !os.IsNotExist(err) {
		t.Errorf("fifo left behind: %v", err)
	}
	if _, code := runTeeScript(t, dir, sandboxTeeScript("true", logRel, 16)); code != 0 {
		t.Errorf("successful CLI exit status = %d, want 0", code)
	}
}

// The file stops at the cap while the container log still gets every byte,
// and a full file neither blocks nor kills the agent.
func TestSandboxTeeScriptCapsTheFile(t *testing.T) {
	dir := t.TempDir()
	logRel := sandboxAgentLogRelPath("k-cap")
	const capBytes = 100
	// 200 lines of 11 bytes: far past the cap, then a status the script
	// must still report.
	script := sandboxTeeScript(`sh -c 'i=0; while [ $i -lt 200 ]; do echo 0123456789; i=$((i+1)); done; exit 3'`, logRel, capBytes)
	stdout, code := runTeeScript(t, dir, script)
	if len(stdout) != 200*11 {
		t.Errorf("container stdout = %d bytes, want all %d", len(stdout), 200*11)
	}
	if code != 3 {
		t.Errorf("exit status = %d, want 3", code)
	}
	got, err := os.ReadFile(filepath.Join(dir, logRel))
	if err != nil {
		t.Fatalf("agent log: %v", err)
	}
	if len(got) != capBytes {
		t.Errorf("agent log = %d bytes, want the %d-byte cap", len(got), capBytes)
	}
	if !strings.HasPrefix(stdout, string(got)) {
		t.Errorf("agent log is not the head of the output: %q", got)
	}
}

// A Job kick asks claude for stream-json (with the --verbose it requires)
// and tees it to .hive/agent-<kick>.log; the other runtimes run the same
// command as before.
func TestSandboxKickCommandJobStreamsAndTees(t *testing.T) {
	cfg := configSnapshot{Backend: "claude", Model: "opus"}
	spec := SandboxKickSpec{Runtime: config.SandboxRuntimeJob, KickID: "k-abc123", AgentConfig: cfg}
	cmd, err := sandboxKickCommand(spec, sandboxPromptRelPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cmd) != 3 || cmd[0] != "sh" || cmd[1] != "-lc" {
		t.Fatalf("Job command = %q, want sh -lc <script>", cmd)
	}
	for _, want := range []string{
		"-p --verbose --output-format stream-json",
		"< '" + sandboxPromptRelPath + "'",
		"tee '.hive/agent-k-abc123.log.fifo'",
		"head -c " + "33554432" + " > '.hive/agent-k-abc123.log'",
		"exit \"${status:-1}\"",
	} {
		if !strings.Contains(cmd[2], want) {
			t.Errorf("Job command missing %q:\n%s", want, cmd[2])
		}
	}

	// A kick with no queued ID still gets its own log.
	spec.KickID = ""
	cmd, err = sandboxKickCommand(spec, sandboxPromptRelPath)
	if err != nil || !strings.Contains(cmd[2], "'.hive/agent-"+generatedKickIDPrefix) {
		t.Fatalf("generated kick log missing: %v\n%v", err, cmd)
	}

	for _, runtime := range []string{"", config.SandboxRuntimePodman, config.SandboxRuntimeOpenShell, config.SandboxRuntimeSubstrate} {
		for _, c := range []configSnapshot{cfg, {Backend: "copilot", Model: "gpt-5"}, {Backend: "claude", LaunchCmd: "custom-cli --flag"}} {
			spec := SandboxKickSpec{Runtime: runtime, KickID: "k-abc123", AgentConfig: c}
			got, err := sandboxKickCommand(spec, sandboxPromptRelPath)
			if err != nil {
				t.Fatal(err)
			}
			want, err := sandboxCommand(c, sandboxPromptRelPath)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("runtime %q changed: %q, want %q", runtime, got, want)
			}
			if strings.Contains(got[2], "stream-json") || strings.Contains(got[2], "tee ") {
				t.Errorf("runtime %q streams or tees: %s", runtime, got[2])
			}
		}
	}
}

// Non-claude Job CLIs are teed without claude's stream flags.
func TestSandboxJobCommandNonClaudeTeesWithoutStreamFlags(t *testing.T) {
	cmd, err := sandboxJobCommand(configSnapshot{Backend: "copilot"}, sandboxPromptRelPath, "k-1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmd[2], "stream-json") || !strings.Contains(cmd[2], "tee '.hive/agent-k-1.log.fifo'") {
		t.Errorf("copilot Job command:\n%s", cmd[2])
	}
}

// A stream-json transcript's summary is the result record's text, and its
// usage is still parsed from the same record.
func TestSandboxTranscriptTailReadsStreamJSONResult(t *testing.T) {
	stdout := `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}
{"type":"result","subtype":"success","result":"Opened PR #1.","usage":{"input_tokens":10,"output_tokens":5}}
`
	if got := sandboxTranscriptTail(stdout, ""); got != "Opened PR #1." {
		t.Errorf("summary = %q, want the result text", got)
	}
	if u := parseSandboxUsage(stdout); u.Input != 10 || u.Output != 5 {
		t.Errorf("usage = %+v", u)
	}
	if got := sandboxTranscriptTail("plain answer\n", ""); got != "plain answer" {
		t.Errorf("plain summary = %q", got)
	}
}
