package main

import (
	"strings"
	"testing"

	cruxconfig "github.com/hivecommons/hive/crux/config"
)

// TestInferenceRouteEndpointCheck pins the checker bootAgents wires into the
// manager (hivecommons/hive#28487): it must refuse exactly the backends the
// setRoute decision tree in bootProxyWith would leave routeless, with a
// remedy naming what the operator must set, and answer nil for everything
// the tree can route.
func TestInferenceRouteEndpointCheck(t *testing.T) {
	t.Setenv("HIVE_VLLM_ENDPOINT", "")
	t.Setenv("HIVE_LLMD_ENDPOINT", "")

	gatewayCfg := &cruxconfig.AgentRuntimeGovernorConfig{Gateways: []cruxconfig.GatewayConfig{
		{Name: "openrouter", Kind: "openrouter", Endpoint: "https://openrouter.ai/api/v1"},
		{Name: "bare", Kind: "litellm"},
	}}

	tests := []struct {
		name       string
		gov        *cruxconfig.AgentRuntimeGovernorConfig
		backend    string
		wantErr    bool
		wantRemedy string
	}{
		{name: "vllm without endpoints", gov: &cruxconfig.AgentRuntimeGovernorConfig{}, backend: "vllm", wantErr: true, wantRemedy: "HIVE_VLLM_ENDPOINT"},
		{name: "llm-d keeps its default endpoint", gov: &cruxconfig.AgentRuntimeGovernorConfig{}, backend: "llm-d", wantErr: false},
		{name: "gateway with an endpoint", gov: gatewayCfg, backend: "openrouter", wantErr: false},
		{name: "gateway without an endpoint", gov: gatewayCfg, backend: "bare", wantErr: true, wantRemedy: "bare"},
		{name: "cli backend never refused", gov: &cruxconfig.AgentRuntimeGovernorConfig{}, backend: "claude", wantErr: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := inferenceRouteEndpointCheck(tc.gov, tc.backend)
			if (err != nil) != tc.wantErr {
				t.Fatalf("inferenceRouteEndpointCheck(%q) = %v, wantErr %v", tc.backend, err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), tc.wantRemedy) {
				t.Fatalf("error = %q, want it to mention %q", err.Error(), tc.wantRemedy)
			}
		})
	}
}

// TestInferenceRouteEndpointCheckReadsEndpointEnv: the env var the remedy
// names is the one that actually flips the answer, so an operator following
// it fixes the refusal.
func TestInferenceRouteEndpointCheckReadsEndpointEnv(t *testing.T) {
	t.Setenv("HIVE_VLLM_ENDPOINT", "")
	t.Setenv("HIVE_LLMD_ENDPOINT", "")
	gov := &cruxconfig.AgentRuntimeGovernorConfig{}
	if err := inferenceRouteEndpointCheck(gov, "vllm"); err == nil {
		t.Fatal("vllm check passed with HIVE_VLLM_ENDPOINT unset")
	}
	t.Setenv("HIVE_VLLM_ENDPOINT", "http://vllm-svc.hive.svc.cluster.local:8000")
	if err := inferenceRouteEndpointCheck(gov, "vllm"); err != nil {
		t.Fatalf("vllm check failed with HIVE_VLLM_ENDPOINT set: %v", err)
	}
}
