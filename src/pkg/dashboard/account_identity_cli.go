package dashboard

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/hivecommons/hive/pkg/config"
	"gopkg.in/yaml.v3"
)

// cliBackendAccountIdentity reports only identity metadata for the selected
// provider or an explicitly configured key mode. It doesn't test credentials.
func cliBackendAccountIdentity(backend, model string, gov *config.GovernorConfig) (accountIdentity, bool) {
	unavailable := accountIdentity{Method: accountMethodUnavailable}
	key := accountIdentity{Method: accountMethodAPIKey}
	provider, modelID, _ := strings.Cut(strings.TrimSpace(model), "/")
	if modelID == "" {
		provider = ""
	}

	switch backend {
	case "bob":
		if bobCLIUsesKey(gov) {
			return key, true
		}
	case "opencode":
		return typedCLIAuthIdentity(provider, "api", accountIdentityGetenv("OPENCODE_AUTH_CONTENT"),
			cliIdentityPath(".local/share/opencode/auth.json")), true
	case "pi":
		dir := accountIdentityGetenv("PI_CODING_AGENT_DIR")
		// By default each Hive agent has its own HOME; the identity reader
		// must not attribute an unrelated login in the operator's shared home.
		if dir == "" && accountIdentityGetenv("HIVE_SHARED_AGENT_HOME") == "1" {
			dir = cliIdentityPath(".pi/agent")
		}
		if dir != "" {
			return typedCLIAuthIdentity(provider, "api_key", "", filepath.Join(dir, "auth.json")), true
		}
	case "goose", "aider":
		if backend == "goose" {
			// Goose chooses the provider independently of its model name.
			provider = gooseIdentityProvider()
		}
		if env := cliProviderKeyEnv(provider); env != "" && cliKeyEnvPresent(env) {
			return key, true
		}
	case "kilo":
		// Kilo's own gateway can also use a browser session. Its explicit
		// environment key is distinguishable; a token in auth content is not.
		if provider == "kilo" {
			if accountIdentityGetenv("KILO_CONFIG_CONTENT") == "" && accountIdentityGetenv("KILO_AUTH_CONTENT") == "" && cliKeyEnvPresent("KILO_API_KEY") {
				return key, true
			}
		} else if auth := accountIdentityGetenv("KILO_AUTH_CONTENT"); auth != "" {
			return typedCLIAuthIdentity(provider, "api", auth, ""), true
		}
	case "muse":
		// Muse documents the environment key taking priority over browser auth.
		if cliKeyEnvPresent("META_API_KEY") {
			return key, true
		}
	case "openhands":
		// The Hive relay runs OpenHands with --override-with-envs.
		if cliKeyEnvPresent("LLM_API_KEY") {
			return key, true
		}
	case "cline":
		if clineCLIUsesKey(provider) {
			return key, true
		}
	case "omp", "omnigent":
		// OMP's credential store is per-agent; Omnigent may use session auth
		// or delegate to another harness. No shared login can be attributed.
	default:
		return accountIdentity{}, false
	}
	return unavailable, true
}

func cliIdentityPath(rel string) string {
	if home := accountIdentityHome(); home != "" {
		return filepath.Join(home, rel)
	}
	return ""
}

func gooseIdentityProvider() string {
	if provider := strings.TrimSpace(accountIdentityGetenv("GOOSE_PROVIDER")); provider != "" {
		return provider
	}
	var cfg struct {
		Provider string `yaml:"GOOSE_PROVIDER"`
	}
	data := readCLIIdentityFile(cliIdentityPath(".config/goose/config.yaml"))
	if len(data) != 0 && yaml.Unmarshal(data, &cfg) == nil {
		return strings.TrimSpace(cfg.Provider)
	}
	return ""
}

const cliIdentityFileLimit = 1 << 20

// Identity files can be written by a CLI. Bound reads and refuse special
// files; a FIFO must not stall the shared identity refresh.
func readCLIIdentityFile(path string) []byte {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > cliIdentityFileLimit {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, cliIdentityFileLimit+1))
	if err != nil || len(data) > cliIdentityFileLimit {
		return nil
	}
	return data
}

func readCLIIdentityJSON(path string, dst any) bool {
	data := readCLIIdentityFile(path)
	return len(data) != 0 && json.Unmarshal(data, dst) == nil
}

func cliKeyEnvPresent(env string) bool {
	return env != "" && strings.TrimSpace(accountIdentityGetenv(env)) != ""
}

// Only known provider/env pairs, not arbitrary names derived from the model.
func cliProviderKeyEnv(provider string) string {
	switch provider {
	case "anthropic":
		return "ANTHROPIC_API_KEY"
	case "deepseek":
		return "DEEPSEEK_API_KEY"
	case "gemini":
		return "GEMINI_API_KEY"
	case "google":
		return "GOOGLE_API_KEY"
	case "openai":
		return "OPENAI_API_KEY"
	case "openrouter":
		return "OPENROUTER_API_KEY"
	default:
		return ""
	}
}

// OpenCode, Kilo, and Pi store provider-indexed entries. Project only the
// auth discriminator and separately persisted OAuth account ID; never decode
// access tokens, refresh tokens, keys, or the provider's other settings.
func typedCLIAuthIdentity(provider, apiKeyType, inline, path string) accountIdentity {
	unavailable := accountIdentity{Method: accountMethodUnavailable}
	if provider == "" {
		return unavailable
	}
	var entries map[string]struct {
		Type      string `json:"type"`
		AccountID string `json:"accountId"`
	}
	if inline != "" {
		if len(inline) > cliIdentityFileLimit || json.Unmarshal([]byte(inline), &entries) != nil {
			return unavailable
		}
	} else if !readCLIIdentityJSON(path, &entries) {
		return unavailable
	}
	entry := entries[provider]
	switch entry.Type {
	case apiKeyType:
		return accountIdentity{Method: accountMethodAPIKey}
	case "oauth":
		id := strings.TrimSpace(entry.AccountID)
		if id != "" && len(id) <= 128 && strings.IndexFunc(id, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) < 0 {
			return accountIdentity{ID: id}
		}
	}
	return unavailable
}

func bobCLIUsesKey(gov *config.GovernorConfig) bool {
	// Hive's launch gate and env pin force key auth when its key is configured.
	var bob config.BobConfig
	if gov != nil {
		bob = gov.Bob
	}
	if cliKeyEnvPresent(bob.APIKeyEnv) || cliKeyEnvPresent(config.DefaultBobAPIKeyEnv) {
		return true
	}
	for _, path := range [...]string{bob.APIKeyFile, config.DefaultBobAPIKeyFile, config.WritableBobAPIKeyFile} {
		if config.SecretFilePathAllowed(path) {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				return true
			}
		}
	}

	// The shared file is bridged into each agent home. Prefer a persisted
	// bobshell 2.x provider choice to legacy 1.x settings when both exist.
	var v2 struct {
		Provider string `json:"provider"`
	}
	if readCLIIdentityJSON(cliIdentityPath(config.BobV2SettingsRelPath), &v2) && v2.Provider != "" {
		return v2.Provider == config.BobV2ProviderHarness
	}
	var v1 struct {
		Security struct {
			Auth struct {
				SelectedType string `json:"selectedType"`
				EnforcedType string `json:"enforcedType"`
			} `json:"auth"`
		} `json:"security"`
	}
	if !readCLIIdentityJSON(cliIdentityPath(config.BobSettingsRelPath), &v1) {
		return false
	}
	auth := v1.Security.Auth
	return auth.SelectedType == config.BobAuthTypeAPIKey && (auth.EnforcedType == "" || auth.EnforcedType == config.BobAuthTypeAPIKey)
}

// cliJSONKeyPresence records a configured string field without decoding it.
type cliJSONKeyPresence bool

func (p *cliJSONKeyPresence) UnmarshalJSON(raw []byte) error {
	*p = len(raw) > 2 && raw[0] == '"'
	return nil
}

func clineCLIUsesKey(provider string) bool {
	if provider == "" {
		return false
	}
	dir := accountIdentityGetenv("HIVE_CLINE_CONFIG_DIR")
	if dir == "" {
		dir = cliIdentityPath(".cline")
	}
	if dir == "" {
		return false
	}
	var cfg struct {
		Version   int `json:"version"`
		Providers map[string]struct {
			TokenSource string `json:"tokenSource"`
			Settings    struct {
				APIKey       cliJSONKeyPresence `json:"apiKey"`
				RefreshToken cliJSONKeyPresence `json:"refreshToken"`
			} `json:"settings"`
		} `json:"providers"`
	}
	if !readCLIIdentityJSON(filepath.Join(dir, "data/settings/providers.json"), &cfg) || cfg.Version != 1 {
		return false
	}
	entry := cfg.Providers[provider]
	return entry.TokenSource == "manual" && bool(entry.Settings.APIKey) && !bool(entry.Settings.RefreshToken)
}
