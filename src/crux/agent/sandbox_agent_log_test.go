package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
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
			want, err := sandboxCommand(c, sandboxPromptRelPath, false)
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
	cmd, err := sandboxJobCommand(configSnapshot{Backend: "copilot"}, sandboxPromptRelPath, "k-1", false)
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

// The executor reads the workspace agent log's tail back after the run: an
// existing file is carried, a missing one (another runtime, or a pod whose
// container never started) is skipped, and a stranger's tree cannot point the
// read at a symlink or hang it on a fifo.
func TestReadSandboxAgentLogTail(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, sandboxAgentLogDir), 0o770); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sandboxAgentLogRelPath("k-tail"))
	if err := os.WriteFile(path, []byte("{\"type\":\"result\"}\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if got := readSandboxAgentLogTail(dir, "k-tail"); got != "{\"type\":\"result\"}\n" {
		t.Errorf("tail = %q, want the file's content", got)
	}
	if got := readSandboxAgentLogTail(dir, "k-absent"); got != "" {
		t.Errorf("missing file = %q, want \"\"", got)
	}
	for _, bad := range []string{"", "k/../evil", "k bad"} {
		if got := readSandboxAgentLogTail(dir, bad); got != "" {
			t.Errorf("kickID %q = %q, want no read", bad, got)
		}
	}
	// A symlink where the log belongs is refused, not followed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte("elsewhere\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if got := readSandboxAgentLogTail(dir, "k-tail"); got != "" {
		t.Errorf("symlink = %q, want no read", got)
	}
	// A fifo would hang a plain open: it is not a regular file, so it is
	// refused before any read blocks.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readSandboxAgentLogTail(dir, "k-tail"); got != "" {
		t.Errorf("fifo = %q, want no read", got)
	}
}

// The tail read is bounded: only the last max bytes are kept, cut to start on
// a whole line, and a file within the cap is returned unchanged.
func TestReadFileTailBounded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log")
	lines := strings.Repeat("0123456789\n", 20) // 11 bytes per line, 220 in all
	if err := os.WriteFile(path, []byte(lines), 0o660); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}

	got, err := readFileTail(f, fi.Size(), 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 64 {
		t.Errorf("tail len = %d, want <= the 64-byte cap", len(got))
	}
	if !strings.HasPrefix(got, "0123456789\n") {
		t.Errorf("tail = %q, want it to start on a whole line", got)
	}
	if want := lines[len(lines)-len(got):]; got != want {
		t.Errorf("tail = %q, want the file's last %d bytes", got, len(got))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got, err = readFileTail(f, fi.Size(), sandboxAgentLogMaxBytes); err != nil || got != lines {
		t.Errorf("tail within the cap = %q, %v; want the file unchanged", got, err)
	}
}

// The kick archive carries the agent log tail beside the container log, so a
// kick whose pod log was empty or lost still leaves a transcript (#22528).
func TestSandboxKickLogBodyAgentLogSection(t *testing.T) {
	res := SandboxKickResult{
		Sandbox:  sandbox.Result{Stdout: "container log\n", ExitCode: 0},
		AgentLog: "stream line 1\nstream line 2",
	}
	body := sandboxKickLogBody("job", res, nil)
	for _, want := range []string{
		"---- stdout ----\ncontainer log\n",
		"---- agent log ----\nstream line 1\nstream line 2\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if body = sandboxKickLogBody("job", SandboxKickResult{Sandbox: sandbox.Result{Stdout: "ok\n"}}, nil); strings.Contains(body, "agent log") {
		t.Errorf("a run with no agent log must not render the section:\n%s", body)
	}
}

// agentLogLauncher stands in for the Job launcher: it reads the kick ID out of
// the tee command the executor built, writes the workspace agent log the real
// pod's tee would have written (#22527), and reports the container log.
type agentLogLauncher struct{ runs *int32 }

func (a agentLogLauncher) Run(_ context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	atomic.AddInt32(a.runs, 1)
	re := regexp.MustCompile(`agent-([A-Za-z0-9._:-]+)\.log'`)
	m := re.FindStringSubmatch(strings.Join(spec.Command, " "))
	if m == nil {
		return sandbox.Result{}, errors.New("no agent log path in the Job command")
	}
	path := filepath.Join(spec.Workspace, sandboxAgentLogRelPath(m[1]))
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		return sandbox.Result{}, err
	}
	if err := os.WriteFile(path, []byte("stream line 1\nstream line 2\n"), 0o660); err != nil {
		return sandbox.Result{}, err
	}
	return sandbox.Result{Stdout: "container log\n", ExitCode: 0}, nil
}

// A Job-runtime kick's archive carries the workspace agent log's tail beside
// the container log, on the kick's own kick ID (#22528).
func TestJobKickArchiveCarriesTheAgentLogTail(t *testing.T) {
	yes := true
	m := NewManager(map[string]config.AgentConfig{"deps": {Backend: "claude",
		Sandbox: &config.AgentSandboxOverride{Enabled: &yes, Runtime: config.SandboxRuntimeJob}}},
		quietTestLogger(), ProjectContext{Org: "torch-spyre", Repos: []string{"spyre-inference"}})
	m.SetSandboxConfig(config.AgentSandboxConfig{Enabled: true, Image: "dev-image",
		Job: &config.SandboxJobConfig{WorkspaceClaim: "hive-data"}, WorkspaceDir: t.TempDir()})
	var runs int32
	m.setSandboxJobLauncherFactoryForTest(func(job config.SandboxJobConfig) sandbox.Launcher {
		if job.WorkspaceClaim != "hive-data" {
			t.Errorf("factory got job.WorkspaceClaim=%q, want hive-data", job.WorkspaceClaim)
		}
		return agentLogLauncher{runs: &runs}
	})
	m.setSandboxRunnerForTest(&sandboxFakeRunner{})
	if err := m.Start(context.Background(), "deps"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	logDir := t.TempDir()
	m.SetKickLogDir(logDir)
	m.mu.Lock()
	m.kickLogRetention = 3
	m.mu.Unlock()

	if err := m.SendKick("deps", "bump torch"); err != nil {
		t.Fatalf("SendKick: %v", err)
	}
	waitIdle(t, m, "deps")
	if got := atomic.LoadInt32(&runs); got != 1 {
		t.Fatalf("job launcher runs = %d, want 1", got)
	}

	waitFor(t, "sandbox kick log archive", func() bool {
		run := m.AllStatuses()["deps"].SandboxLastRun
		if run == nil || run.LogID == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(logDir, "deps", run.LogID))
		return err == nil
	})
	got, err := m.CaptureFullLog("deps")
	if err != nil {
		t.Fatalf("CaptureFullLog: %v", err)
	}
	for _, want := range []string{
		"source: sandbox-job",
		"---- stdout ----\ncontainer log\n",
		"---- agent log ----\nstream line 1\nstream line 2\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("full log missing %q:\n%s", want, got)
		}
	}
}
