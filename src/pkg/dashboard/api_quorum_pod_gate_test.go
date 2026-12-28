package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// newQuorumPodServer is a server whose hive runs Quorum in its own pod with
// the gate met: the one agent is a sandbox Job and sessions are off (#27251).
func newQuorumPodServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv(config.MeetingsEnabledEnv, "")
	t.Setenv(config.MeetingsQuorumModeEnv, "")
	t.Setenv(config.EnvSessionsEnabled, "")
	srv := newFullServer(t)
	cfg := srv.deps.Config
	yes, no := true, false
	scanner := cfg.Agents["scanner"]
	scanner.Sandbox = &config.AgentSandboxOverride{Enabled: &yes}
	cfg.Agents["scanner"] = scanner
	cfg.AgentSandbox.Enabled = true
	cfg.AgentSandbox.Runtime = config.SandboxRuntimeJob
	cfg.Dashboard.Sessions.Enabled = &no
	cfg.Meetings = config.MeetingsConfig{Enabled: true, Quorum: config.MeetingsQuorumConfig{Mode: config.MeetingsQuorumModePod}}
	if err := cfg.ValidateQuorumPodGate(); err != nil {
		t.Fatalf("fixture must meet the gate: %v", err)
	}
	return srv
}

func TestQuorumPodGateRefusesNewHivePodAgents(t *testing.T) {
	srv := newQuorumPodServer(t)
	cfg := srv.deps.Config
	cfg.RemovedAgents = []string{"ghost"}

	for _, name := range []string{"fresh", "ghost"} {
		req := httptest.NewRequest(http.MethodPost, "/api/config/governor/agents", strings.NewReader(`{"name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		markOwnerRequest(req)
		w := httptest.NewRecorder()
		srv.handleGovernorAddAgent(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "meetings.quorum.mode pod") {
			t.Errorf("governor add %q = %d %s, want 400 from the gate", name, w.Code, w.Body.String())
		}

		status, err := srv.addDefinedAgent(name, config.AgentConfig{Backend: "claude", Enabled: true}, "", nil)
		if err == nil || status != http.StatusBadRequest || !strings.Contains(err.Error(), "meetings.quorum.mode pod") {
			t.Errorf("import %q = %d, %v, want 400 from the gate", name, status, err)
		}
		if _, ok := cfg.Agents[name]; ok {
			t.Errorf("%q was added to the config", name)
		}
	}
	if !cfg.IsAgentRemoved("ghost") {
		t.Error("a refused re-add must leave the agent removed")
	}
}

func TestQuorumPodGateSkipsNewPackAgents(t *testing.T) {
	srv := newQuorumPodServer(t)
	_, err := srv.ApplyPack(5)
	if err == nil || !strings.Contains(err.Error(), "meetings.quorum.mode pod") {
		t.Fatalf("ApplyPack must report the agents the gate refused, got %v", err)
	}
	cfg := srv.deps.Config
	if err := cfg.ValidateQuorumPodGate(); err != nil {
		t.Errorf("the pack broke the gate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Data.AgentsDir, "reviewer.yaml")); !os.IsNotExist(err) {
		t.Errorf("a refused pack agent left an overlay file: %v", err)
	}
}

func TestQuorumPodGateRefusesSettingsBeforeTheyApply(t *testing.T) {
	cases := []struct {
		name, path string
		body       map[string]any
	}{
		{"sandbox off", "/api/config/governor/security", map[string]any{"agentSandboxEnabled": false}},
		{"sandbox runtime", "/api/config/governor/security", map[string]any{"agentSandboxRuntime": config.SandboxRuntimePodman}},
		{"sessions on", "/api/config/dashboard", map[string]any{"sessions": map[string]any{"enabled": true}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newQuorumPodServer(t)
			rec := doPut(srv, tc.path, tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "meetings.quorum.mode pod") {
				t.Fatalf("PUT = %d %s, want 400 from the gate", rec.Code, rec.Body.String())
			}
			if err := srv.deps.Config.ValidateQuorumPodGate(); err != nil {
				t.Fatalf("the refused change is live: %v", err)
			}
		})
	}
}

// TestQuorumPodGateRefusesTurningMeetingsOn covers a hive configured for pod
// mode while meetings are off, where the gate does not apply yet: turning
// meetings on must meet it before the live config or a secret changes.
func TestQuorumPodGateRefusesTurningMeetingsOn(t *testing.T) {
	srv := newQuorumPodServer(t)
	cfg := srv.deps.Config
	yes := true
	cfg.Dashboard.Sessions.Enabled = &yes
	cfg.Meetings.Enabled = false
	tokenFile := filepath.Join(t.TempDir(), "transcribe")
	cfg.Meetings.TranscribeTokenFile = tokenFile

	rec := meetingsOwnerPost(srv, "/api/meetings/settings", `{"enabled":true,"transcribe_token":"secret"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "meetings.quorum.mode pod") {
		t.Errorf("POST = %d %s, want 400 from the gate", rec.Code, rec.Body.String())
	}
	if cfg.Meetings.Enabled {
		t.Error("the refused change is live: meetings are on")
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Errorf("a refused change wrote the transcription token: %v", err)
	}
}

// TestQuorumPodGateRefusesFeaturesSpektacularToggle covers the Features
// page's two save branches: the write-back one persists through
// SaveWritebackEdit and used to return without the cfgBefore rollback the
// plain save has, so a Spektacular toggle that breaks the gate must be
// refused before the live config changes (the inline review of #27688).
func TestQuorumPodGateRefusesFeaturesSpektacularToggle(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*config.Config)
		body  map[string]any
	}{
		// Spektacular is off with the executor's nil default counting as
		// on, so enabling Spektacular alone breaks the gate.
		{"plain save", nil, map[string]any{"spektacularEnabled": true}},
		{"write-back save", nil, map[string]any{"spektacularEnabled": true, "writebackRequireLabels": true}},
		// With Spektacular on and the executor explicitly off, only the
		// hub-executor toggle breaks the gate.
		{"hub executor with write-back", func(c *config.Config) {
			no := false
			c.Runs.Spektacular.Enabled = true
			c.Runs.Spektacular.HubExecutor.Enabled = &no
		}, map[string]any{"spektacularHubExecutor": true, "writebackRequireLabels": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newQuorumPodServer(t)
			cfg := srv.deps.Config
			if tc.setup != nil {
				tc.setup(cfg)
			}
			if err := cfg.ValidateQuorumPodGate(); err != nil {
				t.Fatalf("fixture must meet the gate: %v", err)
			}
			before := cfg.Runs.Spektacular

			rec := doPut(srv, "/api/config/governor/features", tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "meetings.quorum.mode pod") {
				t.Fatalf("PUT = %d %s, want 400 from the gate", rec.Code, rec.Body.String())
			}
			if cfg.Runs.Spektacular.Enabled != before.Enabled ||
				!reflect.DeepEqual(cfg.Runs.Spektacular.HubExecutor.Enabled, before.HubExecutor.Enabled) {
				t.Error("the refused change is live in the Spektacular config")
			}
			if err := cfg.ValidateQuorumPodGate(); err != nil {
				t.Fatalf("the refused change is live: %v", err)
			}
		})
	}
}

// TestQuorumPodGateRefusedCreateLeavesNoPromptFile pins the create path's
// ordering: the gate runs before the prompt template is written, so a refused
// create leaves no orphan <name>.md behind (the inline review of #27688).
func TestQuorumPodGateRefusedCreateLeavesNoPromptFile(t *testing.T) {
	srv := newQuorumPodServer(t)
	body := `{"name":"fresh","agent":{"backend":"claude","prompt_template":"steer the meeting"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/agents", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	w := httptest.NewRecorder()
	srv.handleAgentCreate(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "meetings.quorum.mode pod") {
		t.Fatalf("create = %d %s, want 400 from the gate", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(promptTemplateSaveDir, "fresh.md")); !os.IsNotExist(err) {
		t.Errorf("a refused create left an orphan prompt template: %v", err)
	}
	if _, err := os.Stat(filepath.Join(srv.deps.Config.Data.AgentsDir, "fresh.yaml")); !os.IsNotExist(err) {
		t.Errorf("a refused create left an agent file: %v", err)
	}
	if _, ok := srv.deps.Config.Agents["fresh"]; ok {
		t.Error("a refused create added the agent to the config")
	}
}
