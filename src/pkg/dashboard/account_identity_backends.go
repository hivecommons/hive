package dashboard

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/config"
)

// Signed-in accounts for the backends hive does not measure (#20967): the CLI
// backends that keep their own sign-in, and the model gateways. Like the
// readers in account_identity.go these run only inside the TTL-bounded
// resolution (never in a request's hot path or under a lock), make no network
// call, and copy out only a login, a stable id or "api-key". Key and token
// values are never decoded into a field: an API-key sign-in is recognised by
// the presence of the key (a set env var, a non-empty key file, or a
// credential entry's type), never by its value.

// gatewayIdentity is the route a gateway agent's inference takes: the gateway
// name, its kind, the upstream host and model, and the labels hive's config
// records for its key and (watsonx) project. All of it is configuration that
// is safe to show; the endpoint is reduced to its host so a URL carrying
// credentials never leaves the server.
type gatewayIdentity struct {
	Name    string `json:"name"`
	Kind    string `json:"kind,omitempty"`
	Host    string `json:"host,omitempty"`
	Model   string `json:"model,omitempty"`
	Label   string `json:"label,omitempty"`
	Project string `json:"project,omitempty"`
}

// bobKeyFiles are the bob API key files BobConfig.ResolveAPIKey consults, in
// the same order. A seam so tests never consult the host's key files.
var bobKeyFiles = func(c config.BobConfig) []string {
	return []string{c.APIKeyFile, config.DefaultBobAPIKeyFile, config.WritableBobAPIKeyFile}
}

func identityBackend(backend string) string {
	return strings.ToLower(strings.TrimSpace(backend))
}

// resolveCLIBackendIdentities records, per agent, the sign-in of each CLI
// backend hive does not measure. Agents that share a backend and model
// provider share one read.
func (s *Server) resolveCLIBackendIdentities(snap *accountIdentitySnapshot) {
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	seen := map[string]accountIdentity{}
	for _, name := range s.identityAgentNames() {
		agent := s.deps.Config.Agents[name]
		backend := identityBackend(agent.Backend)
		key := backend + "\x00" + modelProvider(agent.Model)
		acct, ok := seen[key]
		if !ok {
			acct = s.cliBackendAccountIdentity(backend, agent.Model)
			seen[key] = acct
		}
		if !acct.empty() {
			snap.agents[name] = acct
		}
	}
}

// cliBackendAccountIdentity reads one CLI backend's sign-in from the shared
// CLI home. Backends whose sign-in is handled in account_identity.go, and
// backends with no known local sign-in record, yield nothing. Omnigent is one
// of those: hive pins `--server local`, where the account is that of the
// harness Omnigent picks at run time, and a saved remote-server login in
// ~/.omnigent/auth_tokens.json is not that account.
func (s *Server) cliBackendAccountIdentity(backend, model string) accountIdentity {
	home := accountIdentityHome()
	switch backend {
	case "goose":
		return gooseAccountIdentity(home)
	case "bob":
		return bobAccountIdentity(s.deps.Config.Governor.Bob)
	case "aider":
		return aiderAccountIdentity(model)
	case "opencode":
		return authFileAccountIdentity(xdgDataFile(home, "opencode", "auth.json"), model)
	case "kilo":
		// Kilo's CLI is OpenCode-derived and keeps the same auth.json layout
		// under its own data directory.
		return authFileAccountIdentity(xdgDataFile(home, "kilo", "auth.json"), model)
	case "pi":
		if home == "" {
			return accountIdentity{}
		}
		return authFileAccountIdentity(filepath.Join(home, ".pi", "agent", "auth.json"), model)
	case "openhands":
		return openhandsAccountIdentity(home)
	case "cline":
		return clineAccountIdentity(home, model)
	case "omp":
		return ompAccountIdentity()
	}
	return accountIdentity{}
}

func xdgDataFile(home string, parts ...string) string {
	if home == "" {
		return ""
	}
	return filepath.Join(append([]string{home, ".local", "share"}, parts...)...)
}

// modelProvider is the provider prefix of a "provider/model" id, lowercased,
// or "" when the model names none.
func modelProvider(model string) string {
	provider, _, ok := strings.Cut(strings.TrimSpace(model), "/")
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(provider))
}

// providerKeyEnv is the conventional API key variable for a provider
// ("openrouter" -> OPENROUTER_API_KEY).
func providerKeyEnv(provider string) string {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		return ""
	}
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(provider)) + "_API_KEY"
}

// anyKeyEnv reports an API-key sign-in when any of the named variables is
// set. Only presence is checked.
func anyKeyEnv(names ...string) accountIdentity {
	for _, name := range names {
		if name != "" && strings.TrimSpace(accountIdentityGetenv(name)) != "" {
			return accountIdentity{Method: accountMethodAPIKey}
		}
	}
	return accountIdentity{}
}

// fileHasContent reports a non-empty regular file without reading it.
func fileHasContent(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// keyPresence decodes a JSON value into whether it is set, without keeping
// the value: a key field is recognised, never copied.
type keyPresence bool

func (p *keyPresence) UnmarshalJSON(b []byte) error {
	v := strings.TrimSpace(string(b))
	*p = keyPresence(v != "" && v != "null" && v != `""`)
	return nil
}

// gooseAccountIdentity: goose authenticates to its provider with that
// provider's key only. The provider comes from GOOSE_PROVIDER (env, then
// config.yaml); a local provider such as ollama has no sign-in. The key is
// either in goose's secrets.yaml (checked for presence only, never read) or
// in the provider's key variable.
func gooseAccountIdentity(home string) accountIdentity {
	provider := strings.ToLower(strings.TrimSpace(accountIdentityGetenv("GOOSE_PROVIDER")))
	if provider == "" && home != "" {
		var cfg struct {
			Provider string `yaml:"GOOSE_PROVIDER"`
		}
		if b, err := os.ReadFile(filepath.Join(home, ".config", "goose", "config.yaml")); err == nil && yaml.Unmarshal(b, &cfg) == nil {
			provider = strings.ToLower(strings.TrimSpace(cfg.Provider))
		}
	}
	if provider == "" || provider == "ollama" {
		return accountIdentity{}
	}
	if home != "" && fileHasContent(filepath.Join(home, ".config", "goose", "secrets.yaml")) {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return anyKeyEnv(providerKeyEnv(provider))
}

// bobAccountIdentity: hive runs bob (IBM bobshell) with API-key auth only,
// because its SSO flow cannot complete headless. The key is present when any
// variable bob or hive reads it from is set, or one of the managed key files
// hive resolves it from is non-empty.
func bobAccountIdentity(c config.BobConfig) accountIdentity {
	if acct := anyKeyEnv(config.BobAPIKeyEnvVar, config.BobV2APIKeyEnvVar, c.APIKeyEnv, config.DefaultBobAPIKeyEnv); !acct.empty() {
		return acct
	}
	for _, f := range bobKeyFiles(c) {
		if f != "" && config.SecretFilePathAllowed(f) && fileHasContent(f) {
			return accountIdentity{Method: accountMethodAPIKey}
		}
	}
	return accountIdentity{}
}

// aiderKeyEnvs are the provider keys aider reads when the model names no
// provider.
var aiderKeyEnvs = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "OPENROUTER_API_KEY", "DEEPSEEK_API_KEY"}

// aiderAccountIdentity: aider has no account login at all; it calls the
// model's provider with that provider's key.
func aiderAccountIdentity(model string) accountIdentity {
	if provider := modelProvider(model); provider != "" {
		return anyKeyEnv(providerKeyEnv(provider))
	}
	return anyKeyEnv(aiderKeyEnvs...)
}

// authFileAccountIdentity reads the per-provider credential map OpenCode,
// Kilo and Pi keep in auth.json ({"<provider>": {"type": "oauth"|"api"|...}}).
// Only each entry's type and the account fields the CLI records beside an
// OAuth sign-in (email, accountId) are decoded. The entry used is the one for
// the agent's model provider (falling back to that provider's key variable
// when the file has none); for a model naming no provider, the only entry,
// or an API-key sign-in when every entry is a key. Anything else is
// ambiguous and shows nothing.
func authFileAccountIdentity(path, model string) accountIdentity {
	var entries map[string]authFileEntry
	if !readJSONFile(path, &entries) || len(entries) == 0 {
		return accountIdentity{}
	}
	if provider := modelProvider(model); provider != "" {
		for name, e := range entries {
			if strings.EqualFold(name, provider) {
				return e.identity()
			}
		}
		// Not in the file: these CLIs also read the provider's key variable.
		return anyKeyEnv(providerKeyEnv(provider))
	}
	allKeys := true
	var only authFileEntry
	for _, e := range entries {
		only = e
		allKeys = allKeys && e.isKey()
	}
	if len(entries) == 1 {
		return only.identity()
	}
	if allKeys {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return accountIdentity{}
}

// authFileEntry is the part of one auth.json entry that is ever decoded.
type authFileEntry struct {
	Type      string `json:"type"`
	Email     string `json:"email"`
	AccountID string `json:"accountId"`
}

func (e authFileEntry) isKey() bool {
	switch strings.ToLower(strings.TrimSpace(e.Type)) {
	case "api", "api_key", "apikey", "api-key", "wellknown":
		return true
	}
	return false
}

func (e authFileEntry) identity() accountIdentity {
	if e.isKey() {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	if strings.EqualFold(strings.TrimSpace(e.Type), "oauth") {
		return accountIdentity{Login: strings.TrimSpace(e.Email), ID: strings.TrimSpace(e.AccountID)}
	}
	return accountIdentity{}
}

// openhandsAccountIdentity: the OpenHands CLI calls its LLM with a key, from
// LLM_API_KEY or the llm.api_key its interactive setup saves in
// ~/.openhands/agent_settings.json (checked for presence only).
func openhandsAccountIdentity(home string) accountIdentity {
	if acct := anyKeyEnv("LLM_API_KEY"); !acct.empty() {
		return acct
	}
	if home == "" {
		return accountIdentity{}
	}
	var settings struct {
		LLM struct {
			APIKey keyPresence `json:"api_key"`
		} `json:"llm"`
	}
	if readJSONFile(filepath.Join(home, ".openhands", "agent_settings.json"), &settings) && bool(settings.LLM.APIKey) {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return accountIdentity{}
}

// clineAccountIdentity: hive's Cline worker accepts only an API-key provider
// (an OAuth provider is refused), configured with `cline auth` in
// <HIVE_CLINE_CONFIG_DIR or ~/.cline>/data/settings/providers.json for the
// provider the agent's model names. Only each provider's tokenSource is
// decoded.
func clineAccountIdentity(home, model string) accountIdentity {
	provider := modelProvider(model)
	if provider == "" {
		return accountIdentity{}
	}
	dir := strings.TrimSpace(accountIdentityGetenv("HIVE_CLINE_CONFIG_DIR"))
	if dir == "" {
		if home == "" {
			return accountIdentity{}
		}
		dir = filepath.Join(home, ".cline")
	}
	var stored struct {
		Version   int `json:"version"`
		Providers map[string]struct {
			TokenSource string `json:"tokenSource"`
		} `json:"providers"`
	}
	if !readJSONFile(filepath.Join(dir, "data", "settings", "providers.json"), &stored) || stored.Version != 1 {
		return accountIdentity{}
	}
	entry, ok := stored.Providers[provider]
	if !ok || strings.EqualFold(entry.TokenSource, "oauth") {
		return accountIdentity{}
	}
	return accountIdentity{Method: accountMethodAPIKey}
}

// ompAccountIdentity: with OMP_AUTH_BROKER_URL set (it wins over config.yml's
// auth.broker.url, and is how a hive fleet configures it), omp resolves its
// sign-ins through the fleet's auth broker, whose local snapshot cache is
// encrypted with the broker bearer. The broker's host is shown as where the
// account lives; the broker is never contacted. Without a broker, omp keeps
// its sign-ins in each agent's agent.db SQLite store, which this reader does
// not open, so it shows nothing.
func ompAccountIdentity() accountIdentity {
	if host := endpointHost(accountIdentityGetenv("OMP_AUTH_BROKER_URL")); host != "" {
		return accountIdentity{Method: accountMethodAuthBroker, Broker: host}
	}
	return accountIdentity{}
}

// gatewayIdentityFor describes the gateway route of an agent on a gateway
// backend: a configured gateway name, or one of the built-in inference
// backends (litellm, vllm, llm-d, watsonx). It reads only the in-memory
// config and the endpoint override variables, so it is safe per request.
// CLI backends have no gateway and yield nil.
func gatewayIdentityFor(gov config.AgentRuntimeGovernorConfig, backend, model string) *gatewayIdentity {
	backend = strings.TrimSpace(backend)
	if backend == "" || config.IsCLIBackend(strings.ToLower(backend)) {
		return nil
	}
	model = strings.TrimSpace(model)
	if model == "" {
		model = gov.DefaultInferenceModel(backend)
	}
	out := &gatewayIdentity{Name: backend, Model: model}
	var gw *config.GatewayConfig
	if strings.EqualFold(backend, config.LegacyLiteLLMGatewayName) {
		endpoint, routed, _ := gov.ResolveLiteLLMRemoteRoute(config.LegacyLiteLLMGatewayName, model)
		out.Kind, out.Host, out.Model = config.GatewayKindLiteLLM, endpointHost(endpoint), routed
		gw = gov.ExplicitLiteLLMGateway(config.LegacyLiteLLMGatewayName)
	} else {
		for _, candidate := range gov.ResolvedGateways() {
			if candidate.Name != "" && strings.EqualFold(candidate.Name, backend) {
				c := candidate
				gw = &c
				break
			}
		}
	}
	if gw != nil {
		out.Kind = firstNonEmpty(gw.Kind, out.Kind)
		out.Host = firstNonEmpty(endpointHost(gw.Endpoint), out.Host)
		out.Label = strings.TrimSpace(gw.KeyName)
		out.Project = strings.TrimSpace(gw.ProjectID)
		if out.Model == "" {
			out.Model = strings.TrimSpace(gw.DefaultModel)
		}
		return out
	}
	if !config.IsInferenceBackend(strings.ToLower(backend)) {
		return nil
	}
	if out.Kind == "" {
		out.Kind = strings.ToLower(backend)
	}
	if out.Host == "" {
		switch strings.ToLower(backend) {
		case "vllm":
			out.Host = endpointHost(firstEndpoint(accountIdentityGetenv(config.VLLMEndpointEnv)))
		case "llm-d":
			out.Host = endpointHost(firstEndpoint(accountIdentityGetenv(config.LLMDEndpointEnv)))
		}
	}
	return out
}

// firstEndpoint is the first of a comma-separated endpoint list.
func firstEndpoint(list string) string {
	first, _, _ := strings.Cut(list, ",")
	return strings.TrimSpace(first)
}

// endpointHost reduces an endpoint URL to host[:port], dropping any userinfo,
// path and query a URL might carry credentials in.
func endpointHost(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return ""
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}
