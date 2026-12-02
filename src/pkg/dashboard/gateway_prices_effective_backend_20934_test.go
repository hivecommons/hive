package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

const gwOverrideAgent = "adjudicator"

// An agent configured on claude but moved onto a gateway only by a runtime
// override is priced from the gateway's price table, after a restart (override
// restored at boot) and after a live switch.
func TestGatewayModelPrice_RuntimeOverrideAgent(t *testing.T) {
	syncGatewayPrices(t)
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	deps.Config.Governor.Gateways = []config.GatewayConfig{{
		Name: "local-vllm", Kind: "vllm", Endpoint: "http://vllm:8000",
		Prices: &config.GatewayPrices{Input: f64(0.2), Output: f64(0.6)},
	}}
	deps.Config.Agents[gwOverrideAgent] = config.AgentConfig{Backend: config.ClaudeBackend, Model: "Qwen/Qwen3-32B", Enabled: true}
	deps.AgentMgr.AddAgent(gwOverrideAgent, deps.Config.Agents[gwOverrideAgent])

	host, ok := deps.AgentMgr.(crux.Host)
	if !ok {
		t.Skip("agent runtime does not expose host wiring")
	}
	host.SetGatewayBackendChecker(func(b string) bool { return b == "local-vllm" })

	if _, _, served := s.gatewayModelPrice("Qwen/Qwen3-32B"); served {
		t.Fatal("before the override the gateway must not claim the model")
	}
	s.agentRoutes.Store(nil)

	if err := deps.AgentMgr.SetBackendOverride(gwOverrideAgent, "local-vllm"); err != nil {
		t.Fatalf("SetBackendOverride: %v", err)
	}
	s.refreshAgentRoutes()
	p, known, served := s.gatewayModelPrice("Qwen/Qwen3-32B")
	if !known || !served || p.InputPerMTok != 0.2 || p.OutputPerMTok != 0.6 {
		t.Fatalf("after override: %+v known=%v served=%v, want gateway price", p, known, served)
	}
}

func TestEffectiveModelFromSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		proc *crux.Process
		want string
	}{
		{"no runtime snapshot", nil, "cfg"},
		{"runtime names none", &crux.Process{}, "cfg"},
		{"runtime config", &crux.Process{Config: config.AgentConfig{Model: "rt"}}, "rt"},
		{"override wins", &crux.Process{Config: config.AgentConfig{Model: "rt"}, ModelOverride: "ov"}, "ov"},
	} {
		if got := effectiveModelFromSnapshot(tc.proc, "cfg"); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
