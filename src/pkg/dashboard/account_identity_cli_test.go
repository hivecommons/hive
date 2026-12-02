package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestCLIBackendAccountIdentity(t *testing.T) {
	const (
		openCodeAuth = `.local/share/opencode/auth.json`
		openCodeData = `{
			"openai":{"type":"oauth","accountId":"acct-openai","access":"DO-NOT-EXPOSE-oauth","refresh":"DO-NOT-EXPOSE-refresh","enterpriseUrl":"https://DO-NOT-EXPOSE.invalid"},
			"anthropic":{"type":"api","key":"DO-NOT-EXPOSE-API","accountId":"DO-NOT-EXPOSE-not-an-oauth-id"},
			"github-copilot":{"type":"oauth","access":"DO-NOT-EXPOSE-pat","login":"DO-NOT-EXPOSE-unverified-login"},
			"corp":{"type":"wellknown","key":"DO-NOT-EXPOSE-env-name","token":"DO-NOT-EXPOSE-known-token","accountId":"DO-NOT-EXPOSE-wellknown-id"},
			"bad":{"type":"oauth","accountId":"https://DO-NOT-EXPOSE.invalid/account"}
		}`
		bobLegacy   = `{"security":{"auth":{"selectedType":"api-key","enforcedType":"api-key","apiKey":"DO-NOT-EXPOSE-bob-v1"}},"teamId":"DO-NOT-EXPOSE-bob-team"}`
		bobSSO      = `{"security":{"auth":{"selectedType":"w3id","accessToken":"DO-NOT-EXPOSE-bob-SSO"}},"ibm_secrets":{"token":"DO-NOT-EXPOSE-bob-ibm"}}`
		clineConfig = `{"version":1,"lastUsedProvider":"openrouter","providers":{
			"openrouter":{"tokenSource":"manual","settings":{"apiKey":"DO-NOT-EXPOSE-cline-key","baseUrl":"https://DO-NOT-EXPOSE.invalid"}},
			"openai":{"tokenSource":"oauth","settings":{"apiKey":"DO-NOT-EXPOSE-cline-access","refreshToken":"DO-NOT-EXPOSE-cline-refresh"}},
			"mixed":{"tokenSource":"manual","settings":{"apiKey":"DO-NOT-EXPOSE-cline-bearer","refreshToken":"DO-NOT-EXPOSE-cline-mixed-refresh"}},
			"empty":{"tokenSource":"manual","settings":{"apiKey":""}}
		}}`
	)
	key := accountIdentity{Method: accountMethodAPIKey}
	unavailable := accountIdentity{Method: accountMethodUnavailable}
	cases := []struct {
		name, backend, model string
		env, files           map[string]string
		bob                  config.BobConfig
		want                 accountIdentity
	}{
		{name: "opencode OAuth ID", backend: "opencode", model: "openai/gpt-5", files: map[string]string{openCodeAuth: openCodeData}, want: accountIdentity{ID: "acct-openai"}},
		{name: "opencode explicit key type", backend: "opencode", model: "anthropic/claude-sonnet-4-6", files: map[string]string{openCodeAuth: openCodeData}, want: key},
		{name: "opencode inline auth takes precedence", backend: "opencode", model: "openai/gpt-5", files: map[string]string{openCodeAuth: openCodeData}, env: map[string]string{"OPENCODE_AUTH_CONTENT": `{"openai":{"type":"api","key":"DO-NOT-EXPOSE-inline"}}`}, want: key},
		{name: "opencode unknown selection", backend: "opencode", model: "gpt-5", files: map[string]string{openCodeAuth: openCodeData}, want: unavailable},
		{name: "opencode other provider's account is not selected", backend: "opencode", model: "google/gemini", files: map[string]string{openCodeAuth: openCodeData}, want: unavailable},
		{name: "opencode does not guess OAuth login", backend: "opencode", model: "github-copilot/gpt-5", files: map[string]string{openCodeAuth: openCodeData}, want: unavailable},
		{name: "opencode rejects well-known credentials", backend: "opencode", model: "corp/model", files: map[string]string{openCodeAuth: openCodeData}, want: unavailable},
		{name: "opencode rejects URL in account field", backend: "opencode", model: "bad/model", files: map[string]string{openCodeAuth: openCodeData}, want: unavailable},
		{name: "opencode ignores malformed config", backend: "opencode", model: "openai/gpt-5", env: map[string]string{"OPENCODE_AUTH_CONTENT": `{"openai":{"access":"DO-NOT-EXPOSE-truncated"`}, want: unavailable},
		{name: "opencode ignores oversized config", backend: "opencode", model: "openai/gpt-5",
			files: map[string]string{openCodeAuth: openCodeData + strings.Repeat(" ", cliIdentityFileLimit)}, want: unavailable},
		{name: "bob v1 auth mode", backend: "bob", files: map[string]string{config.BobSettingsRelPath: bobLegacy}, want: key},
		{name: "bob v2 harness mode", backend: "bob", files: map[string]string{
			config.BobSettingsRelPath: bobSSO, config.BobV2SettingsRelPath: `{"provider":"harness","apiKey":"DO-NOT-EXPOSE-bob-v2"}`,
		}, want: key},
		{name: "bob non-key provider", backend: "bob", files: map[string]string{
			config.BobSettingsRelPath: bobLegacy, config.BobV2SettingsRelPath: `{"provider":"DO-NOT-EXPOSE-provider-name","accessToken":"DO-NOT-EXPOSE-bob-v2-token"}`,
		}, want: unavailable},
		{name: "bob SSO has no safe account metadata", backend: "bob", files: map[string]string{config.BobSettingsRelPath: bobSSO}, want: unavailable},
		{name: "bob configured env forces key mode", backend: "bob", env: map[string]string{"DO-NOT-EXPOSE-bob-env-name": "DO-NOT-EXPOSE-bob-env-key"},
			files: map[string]string{config.BobSettingsRelPath: bobSSO}, bob: config.BobConfig{APIKeyEnv: "DO-NOT-EXPOSE-bob-env-name", KeyName: "Finance Team Key"}, want: key},
		{name: "bob mounted key presence", backend: "bob", files: map[string]string{"keys/DO-NOT-EXPOSE-bob-path": "DO-NOT-EXPOSE-bob-file-key"},
			bob: config.BobConfig{APIKeyFile: "$HOME/keys/DO-NOT-EXPOSE-bob-path"}, want: key},
		{name: "goose provider key", backend: "goose", model: "claude-sonnet-4-6", env: map[string]string{"GOOSE_PROVIDER": "anthropic", "ANTHROPIC_API_KEY": "DO-NOT-EXPOSE-goose-key"}, want: key},
		{name: "goose provider from shared config", backend: "goose", env: map[string]string{"ANTHROPIC_API_KEY": "DO-NOT-EXPOSE-goose-key"},
			files: map[string]string{".config/goose/config.yaml": "GOOSE_PROVIDER: anthropic\nANTHROPIC_API_KEY: DO-NOT-EXPOSE-goose-config\n"}, want: key},
		{name: "goose ignores unused provider key", backend: "goose", env: map[string]string{"GOOSE_PROVIDER": "ollama", "ANTHROPIC_API_KEY": "DO-NOT-EXPOSE-unused"}, want: unavailable},
		{name: "aider selected provider key", backend: "aider", model: "openrouter/anthropic/claude-sonnet-4-6", env: map[string]string{"OPENROUTER_API_KEY": "DO-NOT-EXPOSE-aider-key"}, want: key},
		{name: "aider key for other provider", backend: "aider", model: "openai/gpt-5", env: map[string]string{"ANTHROPIC_API_KEY": "DO-NOT-EXPOSE-other-aider-key"}, want: unavailable},
		{name: "pi explicit shared credential store", backend: "pi", model: "openai-codex/gpt-5", env: map[string]string{"PI_CODING_AGENT_DIR": "$HOME/pi-state"},
			files: map[string]string{"pi-state/auth.json": `{"openai-codex":{"type":"oauth","accountId":"acct-pi","refresh":"DO-NOT-EXPOSE-pi-refresh","access":"DO-NOT-EXPOSE-pi-access"}}`}, want: accountIdentity{ID: "acct-pi"}},
		{name: "pi shared home key mode", backend: "pi", model: "anthropic/claude-sonnet-4-6", env: map[string]string{"HIVE_SHARED_AGENT_HOME": "1"},
			files: map[string]string{".pi/agent/auth.json": `{"anthropic":{"type":"api_key","key":"DO-NOT-EXPOSE-pi-key","env":{"ANTHROPIC_BASE_URL":"https://DO-NOT-EXPOSE.invalid"}}}`}, want: key},
		{name: "pi shared-file login not used by per-agent defaults", backend: "pi", model: "openai-codex/gpt-5",
			files: map[string]string{".pi/agent/auth.json": `{"openai-codex":{"type":"oauth","accountId":"acct-wrong-user","access":"DO-NOT-EXPOSE-pi-shared"}}`}, want: unavailable},
		{name: "kilo key mode", backend: "kilo", model: "kilo/anthropic/claude-sonnet-4-6", env: map[string]string{"KILO_API_KEY": "DO-NOT-EXPOSE-kilo-key", "KILO_ORG_ID": "DO-NOT-EXPOSE-kilo-org"}, want: key},
		{name: "kilo account credential is ambiguous", backend: "kilo", model: "kilo/auto", env: map[string]string{"KILO_AUTH_CONTENT": `{"kilo":{"type":"api","key":"DO-NOT-EXPOSE-kilo-login"}}`}, want: unavailable},
		{name: "kilo provider OAuth ID", backend: "kilo", model: "openai/gpt-5", env: map[string]string{"KILO_AUTH_CONTENT": `{"openai":{"type":"oauth","accountId":"acct-kilo-openai","access":"DO-NOT-EXPOSE-kilo-access","refresh":"DO-NOT-EXPOSE-kilo-refresh"}}`}, want: accountIdentity{ID: "acct-kilo-openai"}},
		{name: "kilo custom config does not prove a key mode", backend: "kilo", model: "kilo/auto", env: map[string]string{"KILO_API_KEY": "DO-NOT-EXPOSE-kilo-key", "KILO_CONFIG_CONTENT": `{"provider":{"kilo":{"options":{"apiKey":"DO-NOT-EXPOSE-kilo-custom"}}}}`}, want: unavailable},
		{name: "muse key overrides sign-in", backend: "muse", env: map[string]string{"META_API_KEY": "DO-NOT-EXPOSE-muse-key"},
			files: map[string]string{".config/muse/auth.json": `{"accessToken":"DO-NOT-EXPOSE-muse-session"}`}, want: key},
		{name: "muse browser session not guessed", backend: "muse", files: map[string]string{".config/muse/auth.json": `{"accessToken":"DO-NOT-EXPOSE-muse-session"}`}, want: unavailable},
		{name: "omp does not attribute agent-specific credential", backend: "omp", model: "openai/gpt-5",
			files: map[string]string{"agents/fixer/.omp/agent/agent.db": "DO-NOT-EXPOSE-omp-db", ".omp/agent/config.yml": "modelRoles: DO-NOT-EXPOSE-omp-config"}, want: unavailable},
		{name: "openhands key override", backend: "openhands", env: map[string]string{"LLM_API_KEY": "DO-NOT-EXPOSE-openhands-key", "LLM_BASE_URL": "https://DO-NOT-EXPOSE.invalid"}, want: key},
		{name: "openhands settings alone are not a login", backend: "openhands", files: map[string]string{".openhands/settings.json": `{"llm_api_key":"DO-NOT-EXPOSE-openhands-stored"}`}, want: unavailable},
		{name: "omnigent mixed auth", backend: "omnigent", env: map[string]string{"DATABRICKS_TOKEN": "DO-NOT-EXPOSE-databricks"},
			files: map[string]string{".omnigent/auth_tokens.json": `{"access_token":"DO-NOT-EXPOSE-omnigent"}`, ".omnigent/config.yaml": `api_key: DO-NOT-EXPOSE-omnigent-custom`}, want: unavailable},
		{name: "cline dedicated key", backend: "cline", model: "openrouter/anthropic/claude-sonnet-4-6", env: map[string]string{"HIVE_CLINE_CONFIG_DIR": "$HOME/dedicated-cline"},
			files: map[string]string{"dedicated-cline/data/settings/providers.json": clineConfig}, want: key},
		{name: "cline does not attribute a different provider", backend: "cline", model: "openai/gpt-5", files: map[string]string{".cline/data/settings/providers.json": clineConfig}, want: unavailable},
		{name: "cline refresh credential is not a manual key", backend: "cline", model: "mixed/model", files: map[string]string{".cline/data/settings/providers.json": clineConfig}, want: unavailable},
		{name: "cline empty key is not configured", backend: "cline", model: "empty/model", files: map[string]string{".cline/data/settings/providers.json": clineConfig}, want: unavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			prevHome, prevEnv := accountIdentityHome, accountIdentityGetenv
			accountIdentityHome = func() string { return home }
			accountIdentityGetenv = func(name string) string { return strings.ReplaceAll(tc.env[name], "$HOME", home) }
			t.Cleanup(func() { accountIdentityHome, accountIdentityGetenv = prevHome, prevEnv })
			t.Cleanup(config.SetSecretFileRootsForTest(home))
			for rel, content := range tc.files {
				path := filepath.Join(home, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bob := tc.bob
			bob.APIKeyFile = strings.ReplaceAll(bob.APIKeyFile, "$HOME", home)
			gov := &config.GovernorConfig{AgentRuntimeGovernorConfig: config.AgentRuntimeGovernorConfig{Bob: bob}}
			got, supported := cliBackendAccountIdentity(tc.backend, tc.model, gov)
			wire, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), "DO-NOT-EXPOSE") {
				t.Fatal("serialized identity contains credential or unrelated private metadata")
			}
			if !supported || got != tc.want {
				t.Fatalf("identity = %+v, supported = %v; want %+v, true", got, supported, tc.want)
			}
		})
	}
}

func TestCLIBackendAccountIdentityDoesNotClaimUnknownBackend(t *testing.T) {
	got, supported := cliBackendAccountIdentity("unknown-backend", "openai/model", nil)
	if supported || !got.empty() {
		t.Fatalf("unsupported backend returned identity %+v, supported %v", got, supported)
	}
}
