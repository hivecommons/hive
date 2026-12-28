package config

import (
	"strings"
	"testing"
)

// pinQuorumPodEnv neutralizes the env overrides the gate reads, so the
// tests stay hermetic on hosts that set them (a live hive may export
// HIVE_SESSIONS_ENABLED or HIVE_MEETINGS_ENABLED) and the config fields
// decide.
func pinQuorumPodEnv(t *testing.T) {
	t.Helper()
	t.Setenv(MeetingsEnabledEnv, "")
	t.Setenv(EnvSessionsEnabled, "")
}

// quorumPodGateFixture is a config whose Quorum pod mode is on and whose
// gate is met: one agent on the job runtime, sessions off, no Spektacular
// hub executor. Each test breaks one thing. It clears every other gate in
// ValidateWithOptions the way validatableConfig does.
func quorumPodGateFixture() *Config {
	yes := true
	no := false
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
		"scanner": {Backend: "claude", Sandbox: &AgentSandboxOverride{Enabled: &yes, Runtime: SandboxRuntimeJob}},
	}}}
	cfg.Project.Org = "my-org"
	cfg.GitHub.Token = "ghp_tok"
	cfg.AgentSandbox.Enabled = true
	cfg.Meetings = MeetingsConfig{
		Enabled: true,
		Quorum:  MeetingsQuorumConfig{Mode: MeetingsQuorumModePod},
	}
	cfg.Dashboard.Sessions.Enabled = &no
	return cfg
}

func TestValidateQuorumPodGateOff(t *testing.T) {
	pinQuorumPodEnv(t)
	// Child mode, and a disabled meetings block, never trigger the gate,
	// even with everything else running in the hive pod.
	child := quorumPodGateFixture()
	child.Meetings.Quorum.Mode = MeetingsQuorumModeChild
	child.Dashboard.Sessions.Enabled = nil // on by default
	if err := child.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("child mode: %v", err)
	}
	if child.Meetings.QuorumPodMode() {
		t.Fatal("child mode must not report pod mode")
	}
	if got := (&MeetingsConfig{}).QuorumModeOrDefault(); got != MeetingsQuorumModeChild {
		t.Fatalf("an unset mode defaults to child, got %q", got)
	}
	off := quorumPodGateFixture()
	off.Meetings.Enabled = false
	off.Agents = map[string]AgentConfig{"scanner": {}}
	if err := off.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("meetings off: %v", err)
	}
}

func TestValidateQuorumPodGateAgents(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	delete(cfg.Agents, "scanner")
	cfg.Agents["scanner"] = AgentConfig{}
	err := cfg.ValidateQuorumPodGate()
	if err == nil || !strings.Contains(err.Error(), `"scanner"`) || !strings.Contains(err.Error(), "agents.scanner.sandbox") {
		t.Fatalf("an agent in the hive pod must be refused naming the agent and its setting, got %v", err)
	}
	// A paused agent counts: it can be resumed without touching meetings.
	paused := quorumPodGateFixture()
	ac := paused.Agents["scanner"]
	ac.Paused = true
	paused.Agents["scanner"] = ac
	if err := paused.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("a paused job-runtime agent must pass: %v", err)
	}
	unsandboxedPaused := quorumPodGateFixture()
	uc := AgentConfig{}
	uc.Paused = true
	unsandboxedPaused.Agents["scanner"] = uc
	if err := unsandboxedPaused.ValidateQuorumPodGate(); err == nil {
		t.Fatal("a paused agent without the job runtime must still be refused")
	}
	// A disabled agent runs nothing until it is enabled, and enabling it is
	// checked then (ValidateQuorumPodAgent), so it passes here.
	disabled := quorumPodGateFixture()
	dc := AgentConfig{}
	dc.Enabled = false
	dc.MarkExplicit(true, false)
	disabled.Agents["scanner"] = dc
	if err := disabled.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("a disabled agent must pass: %v", err)
	}
	if err := disabled.ValidateQuorumPodAgent("scanner", AgentConfig{}); err == nil {
		t.Fatal("enabling a disabled agent that would run in the hive pod must be refused")
	}
	// A removed (tombstoned) agent is not coming back.
	removed := quorumPodGateFixture()
	removed.Agents["ghost"] = AgentConfig{}
	removed.RemovedAgents = []string{"ghost"}
	if err := removed.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("a tombstoned agent must pass: %v", err)
	}
	// Writing an agent under the removed name lifts the tombstone, so the
	// per-agent check must judge it.
	if err := removed.ValidateQuorumPodAgent("ghost", AgentConfig{}); err == nil {
		t.Fatal("re-adding a removed agent that would run in the hive pod must be refused")
	}
}

func TestValidateQuorumPodGateSessions(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	cfg.Dashboard.Sessions.Enabled = nil // on by default
	err := cfg.ValidateQuorumPodGate()
	if err == nil || !strings.Contains(err.Error(), "dashboard.sessions.enabled") {
		t.Fatalf("sessions on must be refused naming the setting, got %v", err)
	}
}

func TestValidateQuorumPodGateHubExecutor(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	cfg.Runs.Spektacular = SpektacularConfig{Enabled: true}
	err := cfg.ValidateQuorumPodGate()
	if err == nil || !strings.Contains(err.Error(), "runs.spektacular.hub_executor.enabled") {
		t.Fatalf("the hub executor on must be refused naming the setting, got %v", err)
	}
	// An explicit false is fine too.
	no := false
	cfg.Runs.Spektacular.HubExecutor.Enabled = &no
	if err := cfg.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("explicit off must pass: %v", err)
	}
}

func TestValidateQuorumPodGateMet(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	if err := cfg.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("a met gate must pass: %v", err)
	}
	if !cfg.Meetings.QuorumPodMode() {
		t.Fatal("the fixture must be in pod mode")
	}
}

func TestValidateQuorumPodAgentWritePaths(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	yes := true
	// A write that moves the agent off the job runtime is refused...
	if err := cfg.ValidateQuorumPodAgent("scanner", AgentConfig{}); err == nil {
		t.Fatal("a write that unsandboxes the agent must be refused")
	}
	// ...and one that keeps it there is not.
	if err := cfg.ValidateQuorumPodAgent("scanner", AgentConfig{Sandbox: &AgentSandboxOverride{Enabled: &yes, Runtime: SandboxRuntimeJob}}); err != nil {
		t.Fatalf("a write that keeps the job runtime must pass: %v", err)
	}
	// A brand-new agent is judged the same way.
	if err := cfg.ValidateQuorumPodAgent("fresh", AgentConfig{}); err == nil {
		t.Fatal("creating an agent that would run in the hive pod must be refused")
	}
}

func TestMeetingsQuorumModeValidation(t *testing.T) {
	// Neutralize the quorum env overrides so the config fields decide.
	t.Setenv(MeetingsQuorumModeEnv, "")
	t.Setenv(MeetingsQuorumBinaryEnv, "")
	t.Setenv(MeetingsQuorumListenEnv, "")
	base := func() MeetingsConfig {
		return MeetingsConfig{Enabled: true}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("child mode by default must validate: %v", err)
	}
	pod := base()
	pod.Quorum.Mode = MeetingsQuorumModePod
	if err := pod.Validate(); err != nil {
		t.Fatalf("pod mode on its own must validate: %v", err)
	}
	bad := base()
	bad.Quorum.Mode = "sidecar"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "meetings.quorum.mode") {
		t.Fatalf("an unknown mode must be refused, got %v", err)
	}
	withListen := base()
	withListen.Quorum.Mode = MeetingsQuorumModePod
	withListen.Quorum.Listen = "127.0.0.1:9000"
	if err := withListen.Validate(); err == nil || !strings.Contains(err.Error(), "meetings.quorum.listen") {
		t.Fatalf("pod mode with listen must be refused, got %v", err)
	}
	withBinary := base()
	withBinary.Quorum.Mode = MeetingsQuorumModePod
	withBinary.Quorum.Binary = "/opt/quorum.mjs"
	if err := withBinary.Validate(); err == nil || !strings.Contains(err.Error(), "meetings.quorum.binary") {
		t.Fatalf("pod mode with a non-default binary must be refused, got %v", err)
	}
}

func TestValidateQuorumPodGateInValidate(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	cfg.Dashboard.Sessions.Enabled = nil // on by default
	if err := cfg.ValidateWithOptions(ValidateOptions{RequireAgents: false}); err == nil ||
		!strings.Contains(err.Error(), "meetings.quorum.mode pod") {
		t.Fatalf("Validate must run the gate, got %v", err)
	}
}

func TestValidateSaveGuardQuorumPodGate(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	cfg.Dashboard.Sessions.Enabled = nil // on by default
	cfg.Project.Org = "org"
	if err := cfg.validateSaveGuard(); err == nil || !strings.Contains(err.Error(), "dashboard.sessions.enabled") {
		t.Fatalf("the save guard must refuse a write that breaks the gate, got %v", err)
	}
	// The same config with the gate met saves.
	met := quorumPodGateFixture()
	met.Project.Org = "org"
	if err := met.validateSaveGuard(); err != nil {
		t.Fatalf("a met gate must save: %v", err)
	}
}

func TestValidateAgentOverlayQuorumPodGate(t *testing.T) {
	pinQuorumPodEnv(t)
	cfg := quorumPodGateFixture()
	yes := true
	// An overlay that would put the agent back in the hive pod is rejected,
	// so the loader keeps the base config's agent instead of adopting a
	// config the whole-config gate refuses.
	if err := cfg.validateAgentOverlay("scanner", AgentConfig{}); err == nil ||
		!strings.Contains(err.Error(), "meetings.quorum.mode pod") {
		t.Fatalf("a gate-breaking overlay must be rejected, got %v", err)
	}
	if err := cfg.validateAgentOverlay("scanner", AgentConfig{Sandbox: &AgentSandboxOverride{Enabled: &yes, Runtime: SandboxRuntimeJob}}); err != nil {
		t.Fatalf("an overlay that keeps the job runtime must pass: %v", err)
	}
	// Off mode: the overlay is judged by the other rules only.
	child := quorumPodGateFixture()
	child.Meetings.Quorum.Mode = MeetingsQuorumModeChild
	if err := child.validateAgentOverlay("scanner", AgentConfig{}); err != nil {
		t.Fatalf("child mode must not gate the overlay: %v", err)
	}
}
