package dashboard

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	usedByOverrideAgent = "adjudicator"
	usedByCopilotAgent  = "brainstorm"
	usedByClaudeAgent   = "scanner"
)

// usedByOverrideServer is a hive whose adjudicator is configured on claude
// next to a copilot agent and a claude agent, all known to the runtime.
func usedByOverrideServer(t *testing.T) (*Server, *Dependencies) {
	t.Helper()
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	deps.Config.Agents[usedByOverrideAgent] = config.AgentConfig{Backend: config.ClaudeBackend, Model: dashedClaudeModel, Enabled: true}
	deps.Config.Agents[usedByCopilotAgent] = config.AgentConfig{Backend: "copilot", Model: dottedClaudeModel, Enabled: true}
	for _, name := range []string{usedByOverrideAgent, usedByCopilotAgent} {
		deps.AgentMgr.AddAgent(name, deps.Config.Agents[name])
	}
	return s, deps
}

func headroomUsedBy(t *testing.T, s *Server) map[string][]string {
	t.Helper()
	rec := doOwnerGet(s, "/api/providers/headroom")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%q", rec.Code, rec.Body.String())
	}
	var body struct {
		UsedBy map[string][]string `json:"used_by"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	return body.UsedBy
}

func assertOverrideAgentUnderCopilot(t *testing.T, s *Server, deps *Dependencies) {
	t.Helper()
	backend, ok := deps.AgentMgr.EffectiveBackend(usedByOverrideAgent)
	if !ok || backend != "copilot" {
		t.Fatalf("runtime effective backend = %q (ok=%v), want copilot", backend, ok)
	}
	want := map[string][]string{
		"github":    {usedByOverrideAgent, usedByCopilotAgent},
		"anthropic": {usedByClaudeAgent},
	}
	if got := headroomUsedBy(t, s); !reflect.DeepEqual(got, want) {
		t.Fatalf("used_by = %v, want %v (the gauge must follow the backend the agent launches with)", got, want)
	}
}

// After a restart the dashboard switch survives only as a runtime override
// restored at boot (state_restore calls SetBackendOverride); the saved config
// still says claude. The gauge must list the agent under Copilot, as the
// launcher runs it, and not under Claude.
func TestProvidersHeadroomUsedBy_RestoredOverrideAfterRestart(t *testing.T) {
	s, deps := usedByOverrideServer(t)
	if got := headroomUsedBy(t, s)["anthropic"]; !reflect.DeepEqual(got, []string{usedByOverrideAgent, usedByClaudeAgent}) {
		t.Fatalf("before the override, anthropic = %v", got)
	}

	if err := deps.AgentMgr.SetBackendOverride(usedByOverrideAgent, "copilot"); err != nil {
		t.Fatalf("SetBackendOverride: %v", err)
	}
	if got := deps.Config.Agents[usedByOverrideAgent].Backend; got != config.ClaudeBackend {
		t.Fatalf("restore must leave the saved config alone, got backend %q", got)
	}
	assertOverrideAgentUnderCopilot(t, s, deps)
}

// A live switch from the dashboard lists the agent under Copilot, and it
// stays there when the saved config later reads claude again (the state the
// hive boots into after a restart).
func TestProvidersHeadroomUsedBy_LiveSwitchThenConfigReverts(t *testing.T) {
	s, deps := usedByOverrideServer(t)
	rec := doPost(s, "/api/switch/"+usedByOverrideAgent+"/copilot", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("switch status = %d, body=%q", rec.Code, rec.Body.String())
	}
	assertOverrideAgentUnderCopilot(t, s, deps)

	ac := deps.Config.Agents[usedByOverrideAgent]
	ac.Backend = config.ClaudeBackend
	deps.Config.Agents[usedByOverrideAgent] = ac
	assertOverrideAgentUnderCopilot(t, s, deps)
}

// Without a runtime, or for an agent the runtime does not know, the saved
// config is the only source and is used as before.
func TestAgentEffectiveBackendFallsBackToConfig(t *testing.T) {
	s := &Server{deps: &Dependencies{Config: &config.Config{}}}
	if got := s.agentEffectiveBackend("ghost", "codex"); got != "codex" {
		t.Fatalf("no runtime: got %q, want codex", got)
	}
	s, _ = apiServer(t)
	if got := s.agentEffectiveBackend("ghost", "codex"); got != "codex" {
		t.Fatalf("unknown agent: got %q, want codex", got)
	}
	if got := (&Server{}).enabledAgentEffectiveBackends(); len(got) != 0 {
		t.Fatalf("no deps: got %v, want empty", got)
	}
}
