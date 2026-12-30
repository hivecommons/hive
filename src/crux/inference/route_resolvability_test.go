package inference

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// TestRouteEndpointResolvable pins the mirror between RouteEndpointResolvable
// and cmd/hive's route-install decision tree: every backend the tree would
// leave routeless must answer unresolvable with a remedy, and every backend
// it can route must answer resolvable. A drift in either direction breaks a
// launch — a false "unresolvable" refuses a working agent, a false
// "resolvable" relaunches the 502 loop this predicate exists to prevent
// (hivecommons/hive#28487).
func TestRouteEndpointResolvable(t *testing.T) {
	tests := []struct {
		name          string
		gov           *config.AgentRuntimeGovernorConfig
		backend       string
		vllmEndpoints []string
		llmdEndpoints []string
		wantOK        bool
		wantRemedy    string
	}{
		{
			name:          "vllm with endpoints",
			gov:           &config.AgentRuntimeGovernorConfig{},
			backend:       "vllm",
			vllmEndpoints: []string{"http://vllm-svc:8000"},
			wantOK:        true,
		},
		{
			name:       "vllm without endpoints",
			gov:        &config.AgentRuntimeGovernorConfig{},
			backend:    "vllm",
			wantOK:     false,
			wantRemedy: "HIVE_VLLM_ENDPOINT",
		},
		{
			name:          "llm-d with endpoints",
			gov:           &config.AgentRuntimeGovernorConfig{},
			backend:       "llm-d",
			llmdEndpoints: []string{"http://epp:8000"},
			wantOK:        true,
		},
		{
			name:       "llm-d without endpoints",
			gov:        &config.AgentRuntimeGovernorConfig{},
			backend:    "llm-d",
			wantOK:     false,
			wantRemedy: "HIVE_LLMD_ENDPOINT",
		},
		{
			name: "named gateway with endpoint",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "openrouter", Kind: "openrouter", Endpoint: "https://openrouter.ai/api/v1"},
			}},
			backend: "openrouter",
			wantOK:  true,
		},
		{
			name: "named gateway without endpoint",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "bare", Kind: "litellm"},
			}},
			backend:    "bare",
			wantOK:     false,
			wantRemedy: "bare",
		},
		{
			// The tree's gateway branch tests the endpoint with a raw
			// `endpoint == ""` compare, so it installs even a whitespace-only
			// endpoint as a route; the predicate refuses only what the tree
			// itself would leave routeless, so it must not trim here.
			name: "named gateway with a whitespace-only endpoint answers resolvable",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "padded", Kind: "litellm", Endpoint: "   "},
			}},
			backend: "padded",
			wantOK:  true,
		},
		{
			name: "litellm through the legacy block",
			gov: &config.AgentRuntimeGovernorConfig{LiteLLM: config.LiteLLMConfig{
				Endpoint: "https://litellm.example.test",
			}},
			backend: "litellm",
			wantOK:  true,
		},
		{
			name:    "litellm with nothing configured",
			gov:     &config.AgentRuntimeGovernorConfig{},
			backend: "litellm",
			wantOK:  false,
		},
		{
			name: "litellm through the local proxy",
			gov: &config.AgentRuntimeGovernorConfig{LiteLLM: config.LiteLLMConfig{
				LocalProxy: true,
			}},
			backend: "litellm",
			wantOK:  true,
		},
		{
			name:    "watsonx with no watsonx gateway",
			gov:     &config.AgentRuntimeGovernorConfig{},
			backend: "watsonx",
			wantOK:  false,
		},
		{
			name: "watsonx gateway with an endpoint",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "watsonx", Kind: "watsonx", Endpoint: "https://api.dataplatform.test"},
			}},
			backend: "watsonx",
			wantOK:  true,
		},
		{
			name: "watsonx gateway with only a region",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "watsonx", Kind: "watsonx", Region: "us-south"},
			}},
			backend: "watsonx",
			wantOK:  true,
		},
		{
			// The tree routes a watsonx gateway with neither an endpoint nor
			// a region: the empty endpoint falls back to the region template
			// and the empty region to watsonx.DefaultRegion, so the predicate
			// must answer resolvable — refusing here would turn away a launch
			// that routes (to the default region) without this PR.
			name: "watsonx gateway with neither endpoint nor region",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "watsonx", Kind: "watsonx"},
			}},
			backend: "watsonx",
			wantOK:  true,
		},
		{
			// A gateway literally named "vllm" must NOT satisfy the vllm
			// backend: the tree skips the gateway branch for built-in names
			// and reads the env list instead.
			name: "gateway named vllm does not satisfy the vllm backend",
			gov: &config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{
				{Name: "vllm", Kind: "vllm", Endpoint: "http://vllm-svc:8000"},
			}},
			backend: "vllm",
			wantOK:  false,
		},
		{
			// A CLI backend is never the launch path's concern: answer
			// resolvable so the predicate can only refuse what the tree
			// itself would leave routeless.
			name:    "cli backend answers resolvable",
			gov:     &config.AgentRuntimeGovernorConfig{},
			backend: "claude",
			wantOK:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ok, remedy := RouteEndpointResolvable(tc.gov, tc.backend, tc.vllmEndpoints, tc.llmdEndpoints)
			if ok != tc.wantOK {
				t.Fatalf("RouteEndpointResolvable(%q) = %v, want %v (remedy %q)", tc.backend, ok, tc.wantOK, remedy)
			}
			if tc.wantRemedy != "" && !strings.Contains(remedy, tc.wantRemedy) {
				t.Fatalf("remedy = %q, want it to mention %q", remedy, tc.wantRemedy)
			}
			if !ok && strings.TrimSpace(remedy) == "" {
				t.Fatal("unresolvable backend returned an empty remedy")
			}
			if ok && remedy != "" {
				t.Fatalf("resolvable backend returned a remedy: %q", remedy)
			}
		})
	}
}

// TestRouteEndpointResolvableNilGov pins the fail-open default: a nil
// governor (a bare setup) never refuses a launch.
func TestRouteEndpointResolvableNilGov(t *testing.T) {
	if ok, remedy := RouteEndpointResolvable(nil, "vllm", nil, nil); !ok || remedy != "" {
		t.Fatalf("nil governor: ok=%v remedy=%q, want resolvable with no remedy", ok, remedy)
	}
}
