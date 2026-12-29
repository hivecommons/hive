package agent

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agentlimits"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/internal/testutil"
)

var stubBinDir string

func testTmuxCommand(args ...string) *exec.Cmd {
	return testTmuxCommandOnSocket(defaultTmuxSocket, args...)
}

func testTmuxCommandOnSocket(socket string, args ...string) *exec.Cmd {
	tmuxArgs := append([]string{"-L", socket}, args...)
	return exec.Command("tmux", tmuxArgs...)
}

func testEnvPairs(ap *AgentProcess) []agentEnvPair {
	m := NewManager(map[string]config.AgentConfig{
		ap.Name: ap.Config,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)), ProjectContext{})
	return m.agentEnvPairs(ap)
}

// productionWatchedHomeDirs is the production default of WatchedHomeDirs,
// snapshotted by TestMain before it redirects the walk roots into the
// hermetic temp tree. Pin tests on the production config read this.
var productionWatchedHomeDirs []string

// productionPlukRunDir is the production default of plukRunDir, snapshotted by
// TestMain before it redirects the run dir into the hermetic temp tree. Pin
// tests on the production path read this.
var productionPlukRunDir string

func TestMain(m *testing.M) {
	defaultTmuxSocket = fmt.Sprintf("ht%d", os.Getpid())
	// Never move the test runner's processes into real cgroups.
	newAgentLimitsController = func() *agentlimits.Controller { return nil }

	dir, err := os.MkdirTemp(".", ".hive-agent-stubs-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: MkdirTemp: %v\n", err)
		os.Exit(1)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: Abs: %v\n", err)
		os.Exit(1)
	}

	// The tmux socket dir must live under the SYSTEM temp dir, not "." like
	// the stub dir above: sockets are bound at TMUX_TMPDIR/tmux-<uid>/<name>,
	// and sun_path caps the whole path at ~108 bytes. Deep checkout paths can
	// push the socket path past the limit and fail every tmux-backed test with
	// "error connecting ... (File name too long)" (#9673). The agent-pane
	// guard's init already pointed TMUX_TMPDIR at a private ht-* directory
	// under the system temp dir, which satisfies that; reuse it as this
	// suite's socket dir instead of creating (and, before #24949, abandoning)
	// a second one.
	tmuxDir := os.Getenv("TMUX_TMPDIR")
	if tmuxDir == "" {
		// Unreachable while agentpane_guard_test.go's init runs in this
		// package; fail loudly if that wiring ever changes.
		fmt.Fprintf(os.Stderr, "TestMain: no private TMUX_TMPDIR from the agent-pane guard\n")
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}

	stubBinDir = dir
	// Keep NewManager hermetic on hosts that are real hives: this package can
	// run inside the pod, where /data/copilot-user-token
	// exists and would add COPILOT_GITHUB_TOKEN to every agentEnvPairs result).
	copilotUserTokenLoadPath = filepath.Join(dir, "absent-copilot-user-token")

	const stubScript = "#!/bin/sh\nexec cat\n"

	for _, name := range []string{"claude", "copilot", "gemini", "goose", "bob"} {
		path := fmt.Sprintf("%s/%s", dir, name)
		if err := os.WriteFile(path, []byte(stubScript), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: writing stub %s: %v\n", name, err)
			os.Exit(1)
		}
	}

	originalPath := os.Getenv("PATH")
	os.Setenv("PATH", dir+":"+originalPath)

	// Hermeticity seams (#4693/#4685): never read or touch host state.
	//
	// NewManager loads UIDMapPath whenever it exists; on a host running a live
	// hive the production /var/run/hive/uid-map.json maps real agents, so test
	// agents silently inherit real UIDs and per-UID tmux sockets (su-exec
	// routing, live-socket targeting, UID-collision assertion failures). Point
	// it into the test temp tree, where it never exists unless a test creates
	// it.
	UIDMapPath = filepath.Join(dir, "uid-map.json")
	PersistedUIDMapPath = filepath.Join(dir, "persisted-uid-map.json")
	// fixPermissions/ensureWatchedDirs walk (and chown/chmod!) the production
	// /data trees when they exist. Point every walk root into the temp tree so
	// no test can touch live agent data or spend minutes walking real dirs.
	permRoot := filepath.Join(dir, "perm")
	// The state-file writers (mode/caps/bootstrap below) need the directory to
	// exist, exactly as /tmp always does in production.
	if err := os.MkdirAll(permRoot, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: MkdirAll permRoot: %v\n", err)
		os.Exit(1)
	}
	// Snapshot the production list first: TestWatchedHomeDirsIncludesBob pins
	// the production default (bob's /data/home/.bob entry), not the override.
	productionWatchedHomeDirs = append([]string(nil), WatchedHomeDirs...)
	WatchedHomeDirs = []string{filepath.Join(permRoot, "home", ".claude")}
	SharedRepoParent = filepath.Join(permRoot, "home")
	GooseLogsDir = filepath.Join(permRoot, "home", ".local", "state", "goose", "logs", "cli")
	ModeFileGlob = filepath.Join(permRoot, ".hive-mode-*")
	CapsFileGlob = filepath.Join(permRoot, ".hive-caps-*")
	// The mode/caps/bootstrap WRITERS must land where the globs above scan —
	// and never in the real /tmp, where a live hive's gh-wrapper reads
	// .hive-mode-<agent>: a test rewriting that file would change a REAL
	// agent's enforcement mode (#4737/#4738).
	agentStateDir = permRoot
	// pluk is on PATH on live-hive hosts, so the launch path would otherwise
	// mkdir /var/run/pluk and create session logs there (#4737/#4738).
	productionPlukRunDir = plukRunDir
	plukRunDir = filepath.Join(dir, "pluk")

	// Pacing shrink (#4717/#4688): the suite's 440 tests pay production pacing
	// (1-3s sleeps, 60-120s poll deadlines) against stub CLIs that render
	// instantly, which accumulates past the default 10m `go test` timeout and
	// past coverage-hourly's 600s budget. Shrink the seams package-wide;
	// pacing-sensitive relationships (TestBobInputHandlerSettleDelay) are
	// preserved: bobInputHandlerSettleDelay stays distinct from the tmux pacing
	// delays and far below inputPromptTimeout. Timeout-class values stay in
	// whole seconds so slow CI runners keep real headroom. Poll intervals that
	// fork a tmux subprocess per tick (CLI-ready, input-prompt, trust watcher —
	// the last runs for each launched agent's whole lifetime) are shrunk to
	// ~100-250ms, NOT to single-digit milliseconds: a 20ms fork loop across the
	// suite's live agents is a measurable subprocess storm that starves tmux
	// rendering and flakes pane-content assertions.
	clearBeforeKickDelay = 20 * time.Millisecond
	enterDelay = 3 * time.Millisecond
	textToEnterDelay = 10 * time.Millisecond
	chunkDelay = 10 * time.Millisecond
	staleCheckDelay = 10 * time.Millisecond
	cliReadyPollInterval = 100 * time.Millisecond
	cliReadyTimeout = 5 * time.Second
	inputPromptPollInterval = 100 * time.Millisecond
	inputPromptTimeout = 8 * time.Second
	preLaunchShellClearDelay = 5 * time.Millisecond
	bobInputHandlerSettleDelay = 30 * time.Millisecond
	sessionReadyDelay = 20 * time.Millisecond
	paneCaptureSleep = 10 * time.Millisecond
	trustPollInterval = 250 * time.Millisecond
	trustCooldown = 30 * time.Millisecond
	trustReanswerAfter = 600 * time.Millisecond
	diagnosticTimeoutSec = 3
	diagnosticPollSec = 1

	// Env-resolved default paths (#4737/#4738): NewManager's default workDir is
	// /data/agents and the kick-log archive default is /data/logs/kicks — a test
	// that forgets to set these launches into (and the permission fixer walks)
	// LIVE agent workspaces on a host that runs a hive. Guard package-wide;
	// tests pinning the production defaults t.Setenv these to "" explicitly.
	originalWorkDir, hadWorkDir := os.LookupEnv("HIVE_WORK_DIR")
	originalKickLogDir, hadKickLogDir := os.LookupEnv(kickLogDirEnv)
	os.Setenv("HIVE_WORK_DIR", filepath.Join(dir, "work"))
	os.Setenv(kickLogDirEnv, filepath.Join(dir, "kicks"))

	// The detached reaper tears the run's tmux servers down even if this
	// process dies before the teardown below (panic, -timeout SIGQUIT).
	startTmuxReaper(tmuxDir)

	code := m.Run()

	// Kill the run's tmux servers (and with them the `-zsh` panes and the
	// `sh -c … pluk watch` pipe-pane children) BEFORE the socket dir is
	// removed below — once the socket is gone the server is unreachable and
	// leaks for good. Then fail the run if anything from it is still alive.
	if leakCode := teardownTestProcesses(tmuxDir, dir); leakCode != 0 && code == 0 {
		code = leakCode
	}

	if hadWorkDir {
		os.Setenv("HIVE_WORK_DIR", originalWorkDir)
	} else {
		os.Unsetenv("HIVE_WORK_DIR")
	}
	if hadKickLogDir {
		os.Setenv(kickLogDirEnv, originalKickLogDir)
	} else {
		os.Unsetenv(kickLogDirEnv)
	}

	os.Setenv("PATH", originalPath)
	_ = os.RemoveAll(dir)

	// Finish the agent-pane guard: probe that nothing reached the caller's
	// tmux server, and remove the private TMUX_TMPDIR the guard's init
	// created — which is this suite's tmuxDir — instead of leaking it
	// (hivecommons/hive#24949). TMUX/TMUX_TMPDIR are deliberately not
	// restored first: the process exits right after, and the probe must see
	// the private values IsolateTmux set.
	os.Exit(testutil.FinishTmuxProbe(code))
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stubUIDMapPath points UIDMapPath at a file inside this test's own temp dir
// and restores it on cleanup. Every test that can WRITE the uid-map must use
// it: AddAgent and ReconcileAgents both call uidMap.Save(UIDMapPath) whenever
// a UID map is live, and TestMain's shared uid-map.json path persists for the
// whole binary run. A map saved there is silently loaded by every later
// NewManager, whose AddAgent then allocates and RE-SAVES unrelated agent
// names — handing later tests' agents real UIDs, per-UID tmux sockets and
// per-UID homes. Under -shuffle=on that chain made TestWatchdogLastProduction
// inherit a UID for "a1" and scan the wrong HOME for production evidence
// (#5580).
func stubUIDMapPath(t *testing.T) string {
	t.Helper()
	old := UIDMapPath
	UIDMapPath = filepath.Join(t.TempDir(), "uid-map.json")
	t.Cleanup(func() { UIDMapPath = old })
	return UIDMapPath
}

func makeAgentConfig(backend, model string) config.AgentConfig {
	return config.AgentConfig{
		Backend: backend,
		Model:   model,
		Enabled: true,
	}
}

// ---------------------------------------------------------------------------
// NewManager
// ---------------------------------------------------------------------------

func TestNewManager_InitializesAgentsAsStopped(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"scanner": makeAgentConfig("claude", "claude-3-5-sonnet"),
		"worker":  makeAgentConfig("gemini", "gemini-pro"),
	}

	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if len(m.agents) != 2 {
		t.Fatalf("expected 2 agents, got %d", len(m.agents))
	}

	for name, ap := range m.agents {
		if ap.State != StateStopped {
			t.Errorf("agent %q: expected state %q, got %q", name, StateStopped, ap.State)
		}
		if ap.Name != name {
			t.Errorf("agent %q: Name field = %q, want %q", name, ap.Name, name)
		}
		if ap.PID != 0 {
			t.Errorf("agent %q: expected PID 0 before start, got %d", name, ap.PID)
		}
		if ap.StartedAt != nil {
			t.Errorf("agent %q: expected nil StartedAt before start", name)
		}
	}
}

func TestNewManager_EmptyAgentMap(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	if len(m.agents) != 0 {
		t.Fatalf("expected 0 agents, got %d", len(m.agents))
	}
}

func TestNewManager_ConfigPreserved(t *testing.T) {
	cfg := makeAgentConfig("gemini", "gemini-ultra")
	cfg.BeadsDir = "/tmp/beads"

	m := NewManager(map[string]config.AgentConfig{"agent1": cfg}, discardLogger(), ProjectContext{})

	ap := m.agents["agent1"]
	if ap.Config.Backend != "gemini" {
		t.Errorf("Config.Backend = %q, want %q", ap.Config.Backend, "gemini")
	}
	if ap.Config.Model != "gemini-ultra" {
		t.Errorf("Config.Model = %q, want %q", ap.Config.Model, "gemini-ultra")
	}
	if ap.Config.BeadsDir != "/tmp/beads" {
		t.Errorf("Config.BeadsDir = %q, want %q", ap.Config.BeadsDir, "/tmp/beads")
	}
}

// ---------------------------------------------------------------------------
// GetStatus
// ---------------------------------------------------------------------------

func TestGetStatus_ReturnsCorrectAgent(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"alpha": makeAgentConfig("claude", "opus"),
		"beta":  makeAgentConfig("gemini", "pro"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	ap, err := m.GetStatus("alpha")
	if err != nil {
		t.Fatalf("GetStatus(%q) unexpected error: %v", "alpha", err)
	}
	if ap.Name != "alpha" {
		t.Errorf("Name = %q, want %q", ap.Name, "alpha")
	}
	if ap.Config.Backend != "claude" {
		t.Errorf("Config.Backend = %q, want %q", ap.Config.Backend, "claude")
	}
}

func TestGetStatus_UnknownAgentReturnsError(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})

	_, err := m.GetStatus("nonexistent")
	if err == nil {
		t.Fatal("expected error for unknown agent, got nil")
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("error %q should mention the agent name", err.Error())
	}
}

func TestGetStatus_ReturnsConsistentSnapshots(t *testing.T) {
	cfgs := map[string]config.AgentConfig{"a": makeAgentConfig("claude", "haiku")}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	ap1, _ := m.GetStatus("a")
	ap2, _ := m.GetStatus("a")

	if ap1.Name != ap2.Name || ap1.State != ap2.State {
		t.Error("expected GetStatus to return consistent snapshots")
	}
}

// ---------------------------------------------------------------------------
// AllStatuses
// ---------------------------------------------------------------------------

func TestAllStatuses_ReturnsAllAgents(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"x": makeAgentConfig("claude", "opus"),
		"y": makeAgentConfig("gemini", "pro"),
		"z": makeAgentConfig("goose", ""),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	all := m.AllStatuses()

	if len(all) != 3 {
		t.Fatalf("AllStatuses() returned %d entries, want 3", len(all))
	}
	for _, name := range []string{"x", "y", "z"} {
		if _, ok := all[name]; !ok {
			t.Errorf("AllStatuses() missing agent %q", name)
		}
	}
}

func TestAllStatuses_ReturnsCopy(t *testing.T) {
	cfgs := map[string]config.AgentConfig{"a": makeAgentConfig("claude", "sonnet")}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	all := m.AllStatuses()
	delete(all, "a")

	all2 := m.AllStatuses()
	if _, ok := all2["a"]; !ok {
		t.Error("AllStatuses() returned the internal map instead of a copy — delete affected manager state")
	}
}

func TestAllStatuses_EmptyManager(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	all := m.AllStatuses()
	if len(all) != 0 {
		t.Errorf("expected empty map, got %d entries", len(all))
	}
}

// ---------------------------------------------------------------------------
// backendBinary
// ---------------------------------------------------------------------------

func TestBackendBinary_UnknownBackendReturnsError(t *testing.T) {
	_, err := backendBinary("nonexistent-backend")
	if err == nil {
		t.Fatal("expected error for unknown backend, got nil")
	}
	if !strings.Contains(err.Error(), "unknown backend") {
		t.Errorf("error %q should contain 'unknown backend'", err.Error())
	}
}

func TestBackendBinary_EmptyBackendReturnsError(t *testing.T) {
	_, err := backendBinary("")
	if err == nil {
		t.Fatal("expected error for empty backend, got nil")
	}
}

func TestBackendBinary_KnownBackendsResolveToStubs(t *testing.T) {
	knownBackends := []string{"claude", "copilot", "gemini", "goose", "bob"}

	for _, backend := range knownBackends {
		t.Run(backend, func(t *testing.T) {
			path, err := backendBinary(backend)
			if err != nil {
				t.Errorf("backendBinary(%q) unexpected error: %v", backend, err)
				return
			}
			if !strings.HasPrefix(path, "/") {
				t.Errorf("backendBinary(%q) returned non-absolute path %q", backend, path)
			}
			if path == "" {
				t.Errorf("backendBinary(%q) returned empty path", backend)
			}
		})
	}
}

func TestBackendBinary_ReturnsAbsolutePath(t *testing.T) {
	path, err := backendBinary("claude")
	if err != nil {
		t.Fatalf("backendBinary(claude) error: %v", err)
	}
	if !strings.HasPrefix(path, "/") {
		t.Errorf("expected absolute path, got %q", path)
	}
}

// ---------------------------------------------------------------------------
// agentEnvVars
// ---------------------------------------------------------------------------

func TestAgentEnvPairs_ContainsRequiredKeys(t *testing.T) {
	ap := &AgentProcess{
		Name: "test-agent",
		Config: config.AgentConfig{
			Backend: "claude",
			Model:   "claude-3-5-sonnet",
		},
	}

	pairs := testEnvPairs(ap)

	want := map[string]string{
		"HIVE_AGENT":   "test-agent",
		"HIVE_BACKEND": "claude",
		"HIVE_MODEL":   "claude-3-5-sonnet",
	}

	for _, p := range pairs {
		if expected, ok := want[p.Key]; ok {
			if p.Value != expected {
				t.Errorf("env var %q = %q, want %q", p.Key, p.Value, expected)
			}
			delete(want, p.Key)
		}
	}

	for missing := range want {
		t.Errorf("env var %q missing from agentEnvPairs output", missing)
	}
}

const baseEnvVarCount = 16 // HIVE_AGENT, HIVE_AGENT_DISPLAY_NAME, HIVE_BACKEND, HIVE_MODEL, HIVE_PLAIN_TEXT_AGENT_FOOTER, HIVE_ACMM_LEVEL, HIVE_AGENT_MODE, HTTPS_PROXY, HTTP_PROXY, NO_PROXY, no_proxy, HIVE_PROXY_AGENT, GIT_TERMINAL_PROMPT, NODE_EXTRA_CA_CERTS, GIT_SSL_CAINFO, HIVE_EXPLAIN_MODE

// clearAmbientHiveEnv blanks the process env vars that agentEnvPairs
// conditionally forwards (HIVE_ID, HIVE_SHA, HIVE_ADVISORY_ISSUE) so
// count-sensitive assertions are hermetic. On a live hive host these are
// exported into agent sessions, which made the exact-count tests below fail
// on pristine v4 (15/16 pairs observed vs 13/14 expected). t.Setenv restores
// the original values on cleanup and marks the test non-parallel, which is
// required anyway since agentEnvPairs reads the process environment.
// HIVE_CLAUDE_DANGEROUSLY_ALLOW_HOST_STATE is cleared for the same reason:
// claudeGuardDenyRules reads it, and a live host that opted out would change
// the claude count below.
func clearAmbientHiveEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HIVE_ID", "")
	t.Setenv("HIVE_SHA", "")
	t.Setenv("HIVE_ADVISORY_ISSUE", "")
	t.Setenv("HIVE_CLAUDE_DANGEROUSLY_ALLOW_HOST_STATE", "")
}

func TestAgentEnvPairs_BaseEntryCount(t *testing.T) {
	clearAmbientHiveEnv(t)
	ap := &AgentProcess{
		Name:   "agent",
		Config: config.AgentConfig{Backend: "gemini", Model: "pro"},
	}
	pairs := testEnvPairs(ap)
	if len(pairs) != baseEnvVarCount {
		t.Errorf("testEnvPairs() returned %d vars, want %d", len(pairs), baseEnvVarCount)
	}
}

func TestAgentEnvPairs_EmptyModelAllowed(t *testing.T) {
	ap := &AgentProcess{
		Name:   "nomodel",
		Config: config.AgentConfig{Backend: "goose", Model: ""},
	}
	pairs := testEnvPairs(ap)

	found := false
	for _, p := range pairs {
		if p.Key == "HIVE_MODEL" && p.Value == "" {
			found = true
		}
	}
	if !found {
		t.Error("expected HIVE_MODEL with empty value to be present when model is unset")
	}
}

// TestAgentEnvPairs_DurableCopilotLoginInjected pins the durable-file fallback
// that TestMain redirects away: when COPILOT_GITHUB_TOKEN is absent from the
// env but the dashboard's device-flow login file exists, NewManager injects it
// as COPILOT_GITHUB_TOKEN (secret) — one extra pair over the base count.
func TestAgentEnvPairs_DurableCopilotLoginInjected(t *testing.T) {
	clearAmbientHiveEnv(t)
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	orig := copilotUserTokenLoadPath
	copilotUserTokenLoadPath = filepath.Join(t.TempDir(), "copilot-user-token")
	t.Cleanup(func() { copilotUserTokenLoadPath = orig })
	if err := os.WriteFile(copilotUserTokenLoadPath, []byte("gho_durable\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ap := &AgentProcess{
		Name:   "agent",
		Config: config.AgentConfig{Backend: "gemini", Model: "pro"},
	}
	pairs := testEnvPairs(ap)
	if len(pairs) != baseEnvVarCount+1 {
		t.Errorf("testEnvPairs() returned %d vars, want %d (base + COPILOT_GITHUB_TOKEN)", len(pairs), baseEnvVarCount+1)
	}
	for _, p := range pairs {
		if p.Key == "COPILOT_GITHUB_TOKEN" {
			if p.Value != "gho_durable" || !p.Secret {
				t.Errorf("COPILOT_GITHUB_TOKEN = %+v, want value gho_durable marked secret", p)
			}
			return
		}
	}
	t.Error("COPILOT_GITHUB_TOKEN not injected from durable login file")
}

func TestAgentEnvPairs_BDDirFromBeadsDir(t *testing.T) {
	clearAmbientHiveEnv(t)
	ap := &AgentProcess{
		Name: "scanner",
		Config: config.AgentConfig{
			Backend:  "claude",
			Model:    "claude-sonnet-4-6",
			BeadsDir: "/data/beads/scanner",
		},
	}

	pairs := testEnvPairs(ap)

	found := false
	for _, p := range pairs {
		if p.Key == "BD_DIR" {
			found = true
			if p.Value != "/data/beads/scanner" {
				t.Errorf("BD_DIR = %q, want %q", p.Value, "/data/beads/scanner")
			}
		}
	}
	if !found {
		t.Error("BD_DIR should be present when BeadsDir is configured")
	}

	// Count should be baseEnvVarCount + 1 for BD_DIR + 1 for the Claude CLI's
	// CLAUDE_CODE_DISABLE_AUTO_MEMORY pin (hivecommons/hive#17032) + 1 for the
	// command-guard deny rules (HIVE_CMD_GUARD_DENY, hivecommons/hive#27900:
	// every claude agent carries at least the host-state floor).
	const expectedWithBDDir = baseEnvVarCount + 3
	if len(pairs) != expectedWithBDDir {
		t.Errorf("testEnvPairs() returned %d vars, want %d (base + BD_DIR + auto-memory pin + command guard rules)", len(pairs), expectedWithBDDir)
	}
}

func TestAgentEnvPairs_NoBDDirWhenEmpty(t *testing.T) {
	ap := &AgentProcess{
		Name:   "worker",
		Config: config.AgentConfig{Backend: "claude", Model: "sonnet"},
	}

	pairs := testEnvPairs(ap)

	for _, p := range pairs {
		if p.Key == "BD_DIR" {
			t.Error("BD_DIR should not be present when BeadsDir is empty")
		}
	}
}

func TestCopilotToken_NotInEnvPrefix(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"worker": {Backend: "copilot", Model: "sonnet"},
	}, discardLogger(), ProjectContext{})
	m.copilotAuthToken = "github_pat_secret123"

	ap := &AgentProcess{
		Name:   "worker",
		Config: config.AgentConfig{Backend: "copilot", Model: "sonnet"},
	}

	prefix := m.buildEnvPrefix(ap)
	if strings.Contains(prefix, "COPILOT_GITHUB_TOKEN") {
		t.Error("COPILOT_GITHUB_TOKEN must not appear in inline env prefix (visible in ps output)")
	}
	if strings.Contains(prefix, "github_pat_secret123") {
		t.Error("token value must not appear in inline env prefix")
	}

	pairs := m.agentEnvPairs(ap)
	found := false
	for _, p := range pairs {
		if p.Key == "COPILOT_GITHUB_TOKEN" {
			found = true
			if !p.Secret {
				t.Error("COPILOT_GITHUB_TOKEN must be marked as Secret")
			}
		}
	}
	if !found {
		t.Error("COPILOT_GITHUB_TOKEN should be in agentEnvPairs when token is set")
	}
}

// ---------------------------------------------------------------------------
// Pause / Resume
// ---------------------------------------------------------------------------

func TestPause_UnknownAgentReturnsError(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	err := m.Pause("ghost", "test", "test pause")
	if err == nil {
		t.Fatal("expected error pausing unknown agent, got nil")
	}
}

func TestPause_SetsPausedFlag(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.Pause("worker", "test", "test pause"); err != nil {
		t.Fatalf("Pause() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if !ap.Paused {
		t.Error("expected agent to be paused after Pause()")
	}
}

func TestResume_ClearsPausedFlag(t *testing.T) {
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})
	// Resume launches a real tmux session rooted in t.TempDir(); kill it
	// before the dir vanishes or its shell is left spinning on a deleted cwd.
	t.Cleanup(func() { _ = testTmuxCommand("kill-session", "-t", "hive-worker").Run() })

	_ = m.Pause("worker", "test", "test pause")
	if err := m.Resume(context.Background(), "worker", "test", "test resume"); err != nil {
		t.Fatalf("Resume() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if ap.Paused {
		t.Error("expected agent to not be paused after Resume()")
	}
}

// ---------------------------------------------------------------------------
// PinCLI / PinModel
// ---------------------------------------------------------------------------

func TestPinCLI_SetsValue(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.PinCLI("worker", "1.2.3"); err != nil {
		t.Fatalf("PinCLI() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if ap.PinnedCLI != "1.2.3" {
		t.Errorf("PinnedCLI = %q, want %q", ap.PinnedCLI, "1.2.3")
	}
}

func TestPinModel_SetsValue(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.PinModel("worker", "opus"); err != nil {
		t.Fatalf("PinModel() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if ap.PinnedModel != "opus" {
		t.Errorf("PinnedModel = %q, want %q", ap.PinnedModel, "opus")
	}
}

// ---------------------------------------------------------------------------
// ModelOverride / BackendOverride
// ---------------------------------------------------------------------------

func TestSetModelOverride(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.SetModelOverride("worker", "opus"); err != nil {
		t.Fatalf("SetModelOverride() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if ap.ModelOverride != "opus" {
		t.Errorf("ModelOverride = %q, want %q", ap.ModelOverride, "opus")
	}
}

func TestSetBackendOverride(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"worker": makeAgentConfig("claude", "sonnet"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.SetBackendOverride("worker", "gemini"); err != nil {
		t.Fatalf("SetBackendOverride() error: %v", err)
	}

	ap, _ := m.GetStatus("worker")
	if ap.BackendOverride != "gemini" {
		t.Errorf("BackendOverride = %q, want %q", ap.BackendOverride, "gemini")
	}
}

// ---------------------------------------------------------------------------
// SendKick — non-running agent
// ---------------------------------------------------------------------------

func TestSendKick_UnknownAgentReturnsError(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	err := m.SendKick("nobody", "hello")
	if err == nil {
		t.Fatal("expected error for unknown agent, got nil")
	}
	if !strings.Contains(err.Error(), "nobody") {
		t.Errorf("error %q should mention the agent name", err.Error())
	}
}

func TestSendKick_NonRunningAgentReturnsError(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"idle": makeAgentConfig("claude", "haiku"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	err := m.SendKick("idle", "wake up")
	if err == nil {
		t.Fatal("expected error kicking non-running agent, got nil")
	}
	// The message must name the SPECIFIC state. It used to read "agent idle
	// not running", which was identical for a deliberately paused agent, a
	// crashed one and a never-started one — and was read as a launch failure
	// during a live incident on agents that were paused exactly as intended.
	if !strings.Contains(err.Error(), "cannot be kicked") {
		t.Errorf("error %q should explain that the kick was refused", err.Error())
	}
	if !strings.Contains(err.Error(), "stopped") {
		t.Errorf("error %q should name the state that blocked the kick", err.Error())
	}
	if !strings.Contains(err.Error(), "idle") {
		t.Errorf("error %q should mention the agent name", err.Error())
	}
	// Never the old ambiguous phrasing.
	if strings.Contains(err.Error(), "not running") {
		t.Errorf("error %q reverted to the ambiguous wording", err.Error())
	}
}

// ---------------------------------------------------------------------------
// Stop
// ---------------------------------------------------------------------------

func TestStop_UnknownAgentReturnsError(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})
	err := m.Stop("ghost")
	if err == nil {
		t.Fatal("expected error stopping unknown agent, got nil")
	}
}

func TestStop_NonRunningAgentIsNoOp(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"idle": makeAgentConfig("claude", "haiku"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	if err := m.Stop("idle"); err != nil {
		t.Fatalf("Stop() on non-running agent returned error: %v", err)
	}

	ap, _ := m.GetStatus("idle")
	if ap.State != StateStopped {
		t.Errorf("State = %q after no-op Stop(), want %q", ap.State, StateStopped)
	}
}

// ---------------------------------------------------------------------------
// Start — error paths
// ---------------------------------------------------------------------------

func TestStart_UnknownAgentReturnsError(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{}, discardLogger(), ProjectContext{})

	err := m.Start(context.Background(), "ghost")
	if err == nil {
		t.Fatal("expected error starting unknown agent, got nil")
	}
	if !strings.Contains(err.Error(), "ghost") {
		t.Errorf("error %q should mention the agent name", err.Error())
	}
}

func TestStart_UnknownBackendSetsFailed(t *testing.T) {
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	cfgs := map[string]config.AgentConfig{
		"bad": makeAgentConfig("not-a-real-backend", ""),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})
	// Start creates the tmux session (and its pluk pipe-pane watcher) before
	// the unknown backend fails the launch; tear it down with the test.
	t.Cleanup(func() { _ = testTmuxCommand("kill-session", "-t", "hive-bad").Run() })

	_ = m.Start(context.Background(), "bad")
	ap, err := m.GetStatus("bad")
	if err != nil {
		t.Fatalf("GetStatus error: %v", err)
	}
	if ap.State != StateFailed {
		t.Errorf("expected state %q, got %q", StateFailed, ap.State)
	}
}

// ---------------------------------------------------------------------------
// Concurrency
// ---------------------------------------------------------------------------

func TestConcurrentGetStatus_NoPanic(t *testing.T) {
	cfgs := map[string]config.AgentConfig{
		"a": makeAgentConfig("claude", "haiku"),
		"b": makeAgentConfig("gemini", "pro"),
	}
	m := NewManager(cfgs, discardLogger(), ProjectContext{})

	done := make(chan struct{})
	for i := 0; i < 10; i++ {
		go func() {
			for j := 0; j < 100; j++ {
				m.GetStatus("a")
				m.GetStatus("b")
				m.AllStatuses()
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < 10; i++ {
		<-done
	}
}

// ---------------------------------------------------------------------------
// ProcessState constants sanity check
// ---------------------------------------------------------------------------

func TestProcessStateConstants(t *testing.T) {
	states := []ProcessState{StateIdle, StateRunning, StateStopped, StateFailed}
	seen := make(map[ProcessState]bool)
	for _, s := range states {
		if seen[s] {
			t.Errorf("duplicate ProcessState value: %q", s)
		}
		seen[s] = true
		if string(s) == "" {
			t.Error("ProcessState must not be empty string")
		}
	}
}

// ---------------------------------------------------------------------------
// backendBinary: PATH not found error branch
// ---------------------------------------------------------------------------

func TestBackendBinary_KnownBackendMissingFromPath(t *testing.T) {
	origPath := os.Getenv("PATH")
	os.Setenv("PATH", "/nonexistent-path-for-testing")
	defer os.Setenv("PATH", origPath)

	_, err := backendBinary("claude")
	if err == nil {
		t.Fatal("expected error when backend not in PATH, got nil")
	}
	if !strings.Contains(err.Error(), "not found in PATH") {
		t.Errorf("error %q should mention 'not found in PATH'", err.Error())
	}
}

// ---------------------------------------------------------------------------
// normalizeModelName
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// os.Environ integration
// ---------------------------------------------------------------------------

func TestStart_EnvIncludesHiveVars(t *testing.T) {
	ap := &AgentProcess{
		Name:   "env-test",
		Config: config.AgentConfig{Backend: "claude", Model: "opus"},
	}
	pairs := testEnvPairs(ap)

	found := false
	for _, p := range pairs {
		if p.Key == "HIVE_AGENT" && p.Value == "env-test" {
			found = true
			break
		}
	}
	if !found {
		t.Error("HIVE_AGENT=env-test not found in env pairs")
	}
}
