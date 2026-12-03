package dashboard

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	// modernc.org/sqlite is a pure-Go, CGO-free SQLite driver, so the hive
	// image's CGO_ENABLED=0 build is unchanged. It is imported for its driver
	// only and reads omp's agent.db; no SQLite write is ever issued.
	_ "modernc.org/sqlite"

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
		if backend == "omp" {
			// omp without a broker keeps its sign-in in the agent's OWN
			// agent.db, so two omp agents can be signed in differently and
			// the read is never shared.
			key += "\x00" + name
		}
		acct, ok := seen[key]
		if !ok {
			acct = s.cliBackendAccountIdentity(backend, agent.Model, name)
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
func (s *Server) cliBackendAccountIdentity(backend, model, agentName string) accountIdentity {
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
		return ompAccountIdentity(agentName, model)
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
// LLM_API_KEY or the llm_api_key its interactive setup saves in
// ~/.openhands/settings.json (checked for presence only).
func openhandsAccountIdentity(home string) accountIdentity {
	if acct := anyKeyEnv("LLM_API_KEY"); !acct.empty() {
		return acct
	}
	if home == "" {
		return accountIdentity{}
	}
	var settings struct {
		LLMAPIKey keyPresence `json:"llm_api_key"`
	}
	if readJSONFile(filepath.Join(home, ".openhands", "settings.json"), &settings) && bool(settings.LLMAPIKey) {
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
// account lives; the broker is never contacted.
//
// Without a broker, omp keeps its sign-ins in the agent's own SQLite store,
// <HOME>/.omp/agent/agent.db (or PI_CODING_AGENT_DIR). The account is read
// from that store's auth_credentials rows. The schema was verified against
// omp v19.4.1's published source (packages/ai/src/auth's
// sqlite-credential-store): the row carries provider, credential_type, a
// sealed data column and an identity_key, and identity_key is
// `email:<address>` (with an optional
// `|org:<id>` for org-scoped providers), `account:<id>` or `project:<id>`, and
// NULL for an API key. Only provider, credential_type and identity_key are
// selected; data and salt (the credential itself) are never read. A missing,
// locked, unreadable or older-schema store yields no account, never an error.
func ompAccountIdentity(agentName, model string) accountIdentity {
	if host := endpointHost(accountIdentityGetenv("OMP_AUTH_BROKER_URL")); host != "" {
		return accountIdentity{Method: accountMethodAuthBroker, Broker: host}
	}
	for _, path := range ompAgentDBPaths(agentName) {
		// A store that exists is authoritative for this agent even when it
		// holds no usable row: falling through to a broader home could show
		// another agent's account.
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return ompAccountIdentityFromDB(path, model)
		}
	}
	return accountIdentity{}
}

// ompAgentDBPaths lists the agent.db stores an omp agent may use, most
// specific first: an explicit PI_CODING_AGENT_DIR, the agent's per-UID home
// hive launches it with (/data/home/agents/<name>), then the shared CLI home
// (the legacy shared layout and contributor mode). A seam so tests never
// touch the host's stores.
var ompAgentDBPaths = func(agentName string) []string {
	var paths []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" {
			return
		}
		p := filepath.Join(dir, "agent.db")
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	add(strings.TrimSpace(accountIdentityGetenv("PI_CODING_AGENT_DIR")))
	if agentName != "" {
		add(filepath.Join(ompPerAgentHomeRoot, agentName, ".omp", "agent"))
	}
	if home := accountIdentityHome(); home != "" {
		add(filepath.Join(home, ".omp", "agent"))
	}
	return paths
}

// ompPerAgentHomeRoot is the parent of the per-agent homes hive runs
// interactive agents in (crux's interactiveHomeRoot). The dashboard names the
// same root in cli_models_omp.go's model probe.
var ompPerAgentHomeRoot = "/data/home/agents"

// ompAgentDBTimeout bounds one read of an agent.db. The read runs inside the
// TTL-bounded identity resolution, so a locked or slow store degrades to "no
// account" rather than holding the resolution open.
const ompAgentDBTimeout = 2 * time.Second

// ompCredentialRow is the part of one auth_credentials row that is ever
// decoded. data and salt are deliberately absent.
type ompCredentialRow struct {
	provider       string
	credentialType string
	identityKey    string
}

// ompAccountIdentityFromDB reads the signed-in provider accounts from one
// agent.db, read-only. Any failure (missing file, lock, corrupt or older
// schema without identity_key/disabled_cause) yields no account.
func ompAccountIdentityFromDB(path, model string) accountIdentity {
	ctx, cancel := context.WithTimeout(context.Background(), ompAgentDBTimeout)
	defer cancel()
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(500)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return accountIdentity{}
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, "SELECT provider, credential_type, identity_key FROM auth_credentials WHERE disabled_cause IS NULL ORDER BY id ASC")
	if err != nil {
		return accountIdentity{}
	}
	defer rows.Close()
	var stored []ompCredentialRow
	for rows.Next() {
		var r ompCredentialRow
		var provider, kind sql.NullString
		var key sql.NullString
		if err := rows.Scan(&provider, &kind, &key); err != nil {
			return accountIdentity{}
		}
		r.provider = strings.TrimSpace(provider.String)
		r.credentialType = strings.ToLower(strings.TrimSpace(kind.String))
		r.identityKey = strings.TrimSpace(key.String)
		stored = append(stored, r)
	}
	if rows.Err() != nil {
		return accountIdentity{}
	}
	return ompIdentityFromRows(stored, model)
}

// ompIdentityFromRows picks the account for the agent's model provider. An
// exact provider match wins; with no provider in the model, only an
// unambiguous store (one provider, or API keys only) shows anything. Several
// distinct accounts for the same provider are ambiguous and show nothing.
func ompIdentityFromRows(rows []ompCredentialRow, model string) accountIdentity {
	provider := modelProvider(model)
	if provider != "" {
		matching := make([]ompCredentialRow, 0, len(rows))
		for _, r := range rows {
			if strings.EqualFold(r.provider, provider) {
				matching = append(matching, r)
			}
		}
		if len(matching) == 0 {
			// The agent's model provider is not signed in.
			return accountIdentity{}
		}
		return ompRowsAccountIdentity(matching)
	}
	if len(rows) == 1 {
		return ompRowsAccountIdentity(rows)
	}
	for _, r := range rows {
		if r.credentialType != "api_key" {
			return accountIdentity{}
		}
	}
	if len(rows) > 0 {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return accountIdentity{}
}

// ompRowsAccountIdentity reduces one provider's rows to a single account. Org
// scopes give one provider several rows for the same email, so the rows are
// reduced by distinct login.
func ompRowsAccountIdentity(rows []ompCredentialRow) accountIdentity {
	var oauth []accountIdentity
	apiKey := false
	for _, r := range rows {
		switch r.credentialType {
		case "api_key":
			apiKey = true
		case "oauth":
			if acct := ompIdentityKeyAccount(r.identityKey); !acct.empty() {
				oauth = append(oauth, acct)
			}
		}
	}
	if len(oauth) == 0 {
		if apiKey {
			return accountIdentity{Method: accountMethodAPIKey}
		}
		return accountIdentity{}
	}
	first := oauth[0]
	sameID := true
	for _, acct := range oauth[1:] {
		if acct.Login != first.Login {
			// Two different accounts signed in to one provider: no
			// deterministic answer.
			return accountIdentity{}
		}
		if acct.ID != first.ID {
			sameID = false
		}
	}
	if !sameID {
		// One account, several org-scoped rows. The login is the account;
		// the org is a workspace, so it is not shown as the stable id when
		// the rows disagree on it.
		if first.Login == "" {
			return accountIdentity{}
		}
		return accountIdentity{Login: first.Login}
	}
	return first
}

// ompIdentityKeyAccount turns an omp identity_key into the account it names.
// `email:<address>` is the login, an optional `|org:<id>` or an
// `account:<id>` is the stable id. Keys with no account identity
// (`org:<id>` alone, `project:<id>`) show nothing.
func ompIdentityKeyAccount(key string) accountIdentity {
	var acct accountIdentity
	for _, part := range strings.Split(key, "|") {
		kind, value, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "email":
			acct.Login = value
		case "account":
			acct.ID = value
		}
	}
	if acct.ID == "" && acct.Login != "" {
		// An org-scoped row carries no account id; its org is the stable id
		// beside the login.
		for _, part := range strings.Split(key, "|") {
			kind, value, ok := strings.Cut(part, ":")
			if ok && strings.EqualFold(strings.TrimSpace(kind), "org") {
				acct.ID = strings.TrimSpace(value)
				break
			}
		}
	}
	return acct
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
