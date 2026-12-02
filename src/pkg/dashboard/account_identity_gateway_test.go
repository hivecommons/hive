package dashboard

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestGatewayBackendAccountIdentity(t *testing.T) {
	const (
		endpoint = "https://endpoint-user:endpoint-password@private-endpoint.invalid/v1"
		keyEnv   = "IDENTITY_GATEWAY_SECRET_ENV"
		envKey   = "planted-gateway-env-key"
		fileKey  = "planted-gateway-file-key"
	)
	root := t.TempDir()
	keyFile := filepath.Join(root, "private-gateway-key-file")
	if err := os.WriteFile(keyFile, []byte(fileKey), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.AllowSecretFileRoot(root))
	t.Setenv(keyEnv, envKey)
	t.Setenv(config.DefaultLiteLLMAPIKeyEnv, "planted-gateway-default-key")
	t.Setenv(config.LiteLLMEndpointEnv, "")

	gateway := func(name, kind, model, keyName string) config.GatewayConfig {
		return config.GatewayConfig{
			Name: name, Kind: kind, Endpoint: endpoint, DefaultModel: model, KeyName: keyName,
			APIKeyEnv: keyEnv, APIKeyFile: keyFile, CABundle: filepath.Join(root, "private-gateway-ca"),
		}
	}
	legacy := config.LiteLLMConfig{
		Endpoint: endpoint, DefaultModel: "deepseek/legacy", APIKeyEnv: keyEnv, APIKeyFile: keyFile,
	}
	watsonx := gateway("ibm-team", "watsonx", "ibm/granite", "IBM team key")
	watsonx.Endpoint = "" // Built-in watsonx supports a region-only gateway.
	watsonx.Region = "eu-de"
	watsonx.ProjectID = "team-project"
	namedWatsonx := watsonx
	namedWatsonx.Endpoint = endpoint
	preferredWatsonx := gateway("WaTsOnX", "watsonx", "ibm/preferred", "IBM preferred key")
	preferredWatsonx.ProjectID = "preferred-project"
	lite := gateway("LiteLLM", "litellm", "anthropic/team-default", "Team proxy key")
	openrouter := gateway("openrouter", "openrouter", "google/gemini", "Router team key")
	openrouter.APIKeyEnv = "" // Exercise non-secret method inference from a file reference alone.
	custom := gateway("corp-inference", "custom", "internal-alias", "Internal team key")
	discoveryOnly := config.InferenceAuthConfig{Endpoint: endpoint, APIKeyEnv: keyEnv, APIKeyFile: keyFile}

	for _, tc := range []struct {
		name, backend, model string
		endpointEnv          string
		runtime              config.AgentRuntimeGovernorConfig
		want                 map[string]string
	}{
		{
			name: "explicit LiteLLM gateway beats legacy and environment", backend: "litellm", endpointEnv: endpoint,
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{lite}, LiteLLM: legacy},
			want:    map[string]string{"name": "LiteLLM", "provider": "anthropic", "model": "anthropic/team-default", "key_name": "Team proxy key", "method": "api-key"},
		},
		{
			name: "LiteLLM local proxy keeps the configured key source but wins for model", backend: "litellm",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{lite},
				LiteLLM:  config.LiteLLMConfig{LocalProxy: true, Endpoint: endpoint, DefaultModel: "local-alias"},
			},
			want: map[string]string{"name": "litellm", "model": "local-alias", "key_name": "Team proxy key", "method": "api-key"},
		},
		{
			name: "legacy LiteLLM follows the environment endpoint and its own default", backend: "litellm", endpointEnv: endpoint,
			runtime: config.AgentRuntimeGovernorConfig{LiteLLM: config.LiteLLMConfig{DefaultModel: legacy.DefaultModel, APIKeyFile: keyFile}},
			want:    map[string]string{"name": "litellm", "provider": "deepseek", "model": "deepseek/legacy", "method": "api-key"},
		},
		{
			name: "explicit agent model beats gateway default and backend mapping", backend: "litellm", model: "openai/gpt-5",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{lite},
				Rotation: config.RotationConfig{Providers: map[string]config.ProviderRotationConfig{
					"deepseek": {Backends: []string{"litellm"}},
				}},
			},
			want: map[string]string{"name": "LiteLLM", "provider": "openai", "model": "openai/gpt-5", "key_name": "Team proxy key", "method": "api-key"},
		},
		{
			name: "built-in vLLM does not use a gateway with the same name", backend: "vllm", model: "meta-llama/served",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{gateway("vllm", "vllm", "ignored-default", "Ignored key")}, VLLM: discoveryOnly,
			},
			want: map[string]string{"name": "vllm", "provider": "meta-llama", "model": "meta-llama/served"},
		},
		{
			name: "built-in llm-d has no default route model or discovery key", backend: "llm-d",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{gateway("llm-d", "llm-d", "ignored-default", "Ignored key")}, LLMD: discoveryOnly,
			},
			want: map[string]string{"name": "llm-d"},
		},
		{
			name: "OpenRouter named route", backend: "openrouter",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{openrouter}},
			want:    map[string]string{"name": "openrouter", "provider": "google", "model": "google/gemini", "key_name": "Router team key", "method": "api-key"},
		},
		{
			name: "watsonx prefers a matching name over first matching kind", backend: "watsonx",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{watsonx, preferredWatsonx}},
			want:    map[string]string{"name": "WaTsOnX", "provider": "ibm", "model": "ibm/preferred", "key_name": "IBM preferred key", "project_id": "preferred-project", "method": "api-key"},
		},
		{
			name: "watsonx falls back to kind and a region-only route", backend: "watsonx", model: "granite-alias",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{gateway("watsonx", "custom", "wrong-kind", "Wrong key"), watsonx}},
			want:    map[string]string{"name": "ibm-team", "model": "granite-alias", "key_name": "IBM team key", "project_id": "team-project", "method": "api-key"},
		},
		{
			name: "named watsonx route", backend: "ibm-team",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{namedWatsonx}},
			want:    map[string]string{"name": "ibm-team", "provider": "ibm", "model": "ibm/granite", "key_name": "IBM team key", "project_id": "team-project", "method": "api-key"},
		},
		{
			name: "named gateway alias with explicit rotation mapping", backend: "Corp-Inference",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{custom},
				Rotation: config.RotationConfig{Providers: map[string]config.ProviderRotationConfig{
					"deepseek": {Backends: []string{"corp-inference"}},
				}},
			},
			want: map[string]string{"name": "corp-inference", "provider": "deepseek", "model": "internal-alias", "key_name": "Internal team key", "method": "api-key"},
		},
		{
			name: "named gateway alias with ambiguous rotation mapping", backend: "corp-inference",
			runtime: config.AgentRuntimeGovernorConfig{
				Gateways: []config.GatewayConfig{custom},
				Rotation: config.RotationConfig{Providers: map[string]config.ProviderRotationConfig{
					"deepseek": {Backends: []string{"corp-inference"}},
					"openai":   {Backends: []string{"corp-inference"}},
				}},
			},
			want: map[string]string{"name": "corp-inference", "model": "internal-alias", "key_name": "Internal team key", "method": "api-key"},
		},
		{
			name: "named keyless vLLM does not pick up a legacy key", backend: "lab-vllm",
			runtime: config.AgentRuntimeGovernorConfig{
				LiteLLM: legacy,
				Gateways: []config.GatewayConfig{{
					Name: "lab-vllm", Kind: "vllm", Endpoint: endpoint, DefaultModel: "dev-alias",
				}},
			},
			want: map[string]string{"name": "lab-vllm", "model": "dev-alias"},
		},
		{
			name: "unconfigured OpenRouter does not route by kind", backend: "openrouter",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{gateway("other-router", "openrouter", "wrong-model", "Wrong key")}},
			want:    map[string]string{"name": "openrouter"},
		},
		{
			name: "unconfigured watsonx does not route by name alone", backend: "watsonx",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{gateway("watsonx", "custom", "wrong-model", "Wrong key")}},
			want:    map[string]string{"name": "watsonx"},
		},
		{
			name: "unconfigured LiteLLM omits its unused default and key", backend: "litellm",
			runtime: config.AgentRuntimeGovernorConfig{LiteLLM: config.LiteLLMConfig{DefaultModel: legacy.DefaultModel, APIKeyEnv: keyEnv}},
			want:    map[string]string{"name": "litellm"},
		},
		{
			name:    "blank backend must not select the first gateway",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{custom}},
		},
		{
			name: "regular CLI backend is not a gateway", backend: "claude",
			runtime: config.AgentRuntimeGovernorConfig{Gateways: []config.GatewayConfig{custom}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.endpointEnv != "" {
				t.Setenv(config.LiteLLMEndpointEnv, tc.endpointEnv)
			}
			got := gatewayBackendAccountIdentity(tc.backend, tc.model, &config.GovernorConfig{AgentRuntimeGovernorConfig: tc.runtime})
			if tc.want == nil {
				if got != nil {
					t.Errorf("unexpected gateway identity: %+v", got)
				}
				return
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, hidden := range []string{envKey, fileKey, "planted-gateway-default-key", keyEnv, keyFile, "private-gateway-ca", "endpoint-password", "private-endpoint.invalid"} {
				if strings.Contains(string(data), hidden) {
					t.Fatal("gateway identity exposed a planted secret, reference or endpoint")
				}
			}
			var fields map[string]string
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(fields, tc.want) {
				t.Errorf("identity = %s, want fields %v", data, tc.want)
			}
		})
	}
}
