package config

import (
	"strings"
	"testing"
)

func TestResolveIoscanClassifier(t *testing.T) {
	off := false
	on := true

	t.Run("disabled", func(t *testing.T) {
		cfg := &Config{Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &off}}}
		r := ResolveIoscanClassifier(cfg, 5, "claude")
		if r.Enabled {
			t.Fatal("expected Enabled=false")
		}
		if r.Problem != IoscanClassifierReady {
			t.Fatalf("got Problem=%v, want Ready", r.Problem)
		}
	})

	t.Run("no endpoint", func(t *testing.T) {
		cfg := &Config{Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on}}}
		r := ResolveIoscanClassifier(cfg, 5, "")
		if !r.Enabled || !r.FailClosed {
			t.Fatalf("expected Enabled=true, FailClosed=true at L5, got %+v", r)
		}
		if r.Problem != IoscanClassifierNoEndpoint {
			t.Fatalf("got Problem=%v, want NoEndpoint", r.Problem)
		}
	})

	t.Run("unsupported backend", func(t *testing.T) {
		cfg := &Config{Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on, Backend: "codex"}}}
		r := ResolveIoscanClassifier(cfg, 5, "")
		if r.Problem != IoscanClassifierUnsupportedBackend {
			t.Fatalf("got Problem=%v, want UnsupportedBackend", r.Problem)
		}
	})

	t.Run("model required on omp without model", func(t *testing.T) {
		cfg := &Config{Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on, Backend: "omp"}}}
		r := ResolveIoscanClassifier(cfg, 5, "")
		if r.Problem != IoscanClassifierModelRequired {
			t.Fatalf("got Problem=%v, want ModelRequired", r.Problem)
		}
	})

	t.Run("omp satisfied by agent model", func(t *testing.T) {
		cfg := &Config{
			Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on, Backend: "omp"}},
			Agents: map[string]AgentConfig{"scanner": {Backend: "omp", Model: "sonnet"}},
		}
		r := ResolveIoscanClassifier(cfg, 5, "")
		if r.Problem != IoscanClassifierReady {
			t.Fatalf("got Problem=%v, want Ready", r.Problem)
		}
	})

	t.Run("gateway fallback", func(t *testing.T) {
		cfg := &Config{
			Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on}},
			Governor: GovernorConfig{
				AgentRuntimeGovernorConfig: AgentRuntimeGovernorConfig{
					Gateways: []GatewayConfig{
						{Name: "gw", Kind: GatewayKindLiteLLM, Endpoint: "https://gw.example.com/", DefaultModel: "gpt-4o"},
					},
				},
			},
		}
		r := ResolveIoscanClassifier(cfg, 4, "")
		if r.Problem != IoscanClassifierReady {
			t.Fatalf("got Problem=%v, want Ready", r.Problem)
		}
		if r.Endpoint != "https://gw.example.com" || r.Model != "gpt-4o" {
			t.Fatalf("unexpected gateway resolution: %+v", r)
		}
		if !strings.Contains(r.EndpointSource, "model gateway") {
			t.Fatalf("unexpected EndpointSource: %q", r.EndpointSource)
		}
	})

	t.Run("cli fallback backend", func(t *testing.T) {
		cfg := &Config{Ioscan: IoscanConfig{Classifier: IoscanClassifierConfig{Enabled: &on}}}
		r := ResolveIoscanClassifier(cfg, 4, "claude")
		if r.Problem != IoscanClassifierReady || !r.Fallback || r.Backend != "claude" {
			t.Fatalf("unexpected fallback resolution: %+v", r)
		}
	})
}
