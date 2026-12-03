package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// ompAuthSchema is the auth_credentials DDL verified against omp v19.4.1's
// published source (packages/ai/src/auth/sqlite-credential-store.ts). Tests
// use it verbatim so a column rename upstream cannot pass silently.
const ompAuthSchema = `CREATE TABLE auth_credentials (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	provider TEXT NOT NULL,
	credential_type TEXT NOT NULL,
	data TEXT NOT NULL,
	salt TEXT DEFAULT NULL,
	disabled_cause TEXT DEFAULT NULL,
	identity_key TEXT DEFAULT NULL,
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0
)`

// writeOMPAgentDB creates an agent.db at path from the given statements.
func writeOMPAgentDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func useOMPAgentDB(t *testing.T, path string) {
	t.Helper()
	orig := ompAgentDBPaths
	t.Cleanup(func() { ompAgentDBPaths = orig })
	ompAgentDBPaths = func(string) []string { return []string{path} }
}

// omp without a broker shows the account from the agent's agent.db, and the
// sealed credential columns (data, salt) never leave the process.
func TestOMPAgentDBIdentity(t *testing.T) {
	s := identityFixture(t)
	dbPath := filepath.Join(t.TempDir(), "agent", "agent.db")
	writeOMPAgentDB(t, dbPath, ompAuthSchema,
		`INSERT INTO auth_credentials (provider, credential_type, data, salt, identity_key)
		 VALUES ('anthropic', 'oauth', '{"access":"omp-db-SECRET"}', 'omp-salt-SECRET', 'email:omp@example.com')`,
		`INSERT INTO auth_credentials (provider, credential_type, data, salt, identity_key)
		 VALUES ('openai-codex', 'api_key', '{"key":"omp-key-SECRET"}', 'salt-SECRET', NULL)`)
	useOMPAgentDB(t, dbPath)
	s.deps.Config.Agents["omp-1"] = config.AgentConfig{Enabled: true, Backend: "omp", Model: "anthropic/claude-sonnet-4"}

	rec := identityRequest(s, "/api/agents/identity", identityViewers[0].headers)
	body := rec.Body.String()
	assertNoSecrets(t, body)
	if strings.Contains(body, "omp-salt-SECRET") || strings.Contains(body, "omp-db-SECRET") || strings.Contains(body, "omp-key-SECRET") {
		t.Fatalf("the omp credential store's data/salt leaked: %s", body)
	}
	var got accountIdentityResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if acct := got.Agents["omp-1"].Account; acct == nil || *acct != (accountIdentity{Login: "omp@example.com"}) {
		t.Fatalf("omp account = %+v, want the email identity_key only", acct)
	}

	// An API-key row for the agent's provider is "API key (no account login)".
	if acct := ompAccountIdentityFromDB(dbPath, "openai-codex/gpt-5"); acct != (accountIdentity{Method: accountMethodAPIKey}) {
		t.Errorf("omp API-key provider = %+v", acct)
	}
	// A provider that is not signed in shows nothing.
	if acct := ompAccountIdentityFromDB(dbPath, "google-antigravity/gemini-3"); !acct.empty() {
		t.Errorf("omp unsigned provider = %+v", acct)
	}
}

// An org-scoped identity_key carries the org beside the email; the org is the
// stable id, and several orgs for one email still reduce to one account.
func TestOMPAgentDBOrgScopedIdentity(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "agent.db")
	writeOMPAgentDB(t, dbPath, ompAuthSchema,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key)
		 VALUES ('anthropic', 'oauth', '{}', 'email:omp@example.com|org:team-1')`,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key)
		 VALUES ('anthropic', 'oauth', '{}', 'email:omp@example.com|org:team-2')`)
	// Two workspaces of one email are one account; the org is not shown as
	// a stable id when the rows disagree on it.
	if got := ompAccountIdentityFromDB(dbPath, "anthropic/claude-sonnet-4"); got != (accountIdentity{Login: "omp@example.com"}) {
		t.Errorf("multi-org account = %+v", got)
	}
	// A single org-scoped row keeps its org as the stable id.
	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}
	writeOMPAgentDB(t, dbPath, ompAuthSchema,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key)
		 VALUES ('anthropic', 'oauth', '{}', 'email:omp@example.com|org:team-1')`)
	if got := ompAccountIdentityFromDB(dbPath, "anthropic/claude-sonnet-4"); got != (accountIdentity{Login: "omp@example.com", ID: "team-1"}) {
		t.Errorf("org-scoped account = %+v", got)
	}
	// Two different accounts for one provider are ambiguous: show nothing.
	if err := os.Remove(dbPath); err != nil {
		t.Fatal(err)
	}
	writeOMPAgentDB(t, dbPath, ompAuthSchema,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key) VALUES ('anthropic', 'oauth', '{}', 'email:a@example.com')`,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key) VALUES ('anthropic', 'oauth', '{}', 'email:b@example.com')`)
	if got := ompAccountIdentityFromDB(dbPath, "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("ambiguous accounts = %+v, want none", got)
	}
}

// A missing, locked or older-schema store yields no account and no error.
func TestOMPAgentDBDegrades(t *testing.T) {
	useOMPAgentDB(t, filepath.Join(t.TempDir(), "missing", "agent.db"))
	if got := ompAccountIdentity("omp-1", "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("missing store = %+v, want none", got)
	}

	// An older schema (before identity_key existed) degrades cleanly.
	oldPath := filepath.Join(t.TempDir(), "old", "agent.db")
	writeOMPAgentDB(t, oldPath, `CREATE TABLE auth_credentials (
		id INTEGER PRIMARY KEY AUTOINCREMENT, provider TEXT NOT NULL, credential_type TEXT NOT NULL,
		data TEXT NOT NULL, disabled_cause TEXT DEFAULT NULL, created_at INTEGER, updated_at INTEGER)`,
		`INSERT INTO auth_credentials (provider, credential_type, data) VALUES ('anthropic', 'oauth', '{}')`)
	if got := ompAccountIdentityFromDB(oldPath, "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("older schema = %+v, want none", got)
	}

	// A store another process holds locked is skipped, not an error.
	lockedPath := filepath.Join(t.TempDir(), "locked", "agent.db")
	writeOMPAgentDB(t, lockedPath, ompAuthSchema,
		`INSERT INTO auth_credentials (provider, credential_type, data, identity_key) VALUES ('anthropic', 'oauth', '{}', 'email:omp@example.com')`)
	locker, err := sql.Open("sqlite", "file:"+lockedPath)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	locker.SetMaxOpenConns(1)
	if _, err := locker.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	if got := ompAccountIdentityFromDB(lockedPath, "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("locked store = %+v, want none", got)
	}
	_, _ = locker.Exec("ROLLBACK")
}

// cliIdentityFixture extends identityFixture with an agent on every CLI
// backend #20967 covers, each CLI signed in through its own local record or
// key, with secret material planted beside every field that is read.
func cliIdentityFixture(t *testing.T) (*Server, map[string]string) {
	t.Helper()
	s := identityFixture(t)
	home := accountIdentityHome()
	writeRaw := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRaw(filepath.Join(home, ".config", "goose", "config.yaml"), "GOOSE_PROVIDER: anthropic\nGOOSE_MODEL: claude-sonnet-4\n")
	writeRaw(filepath.Join(home, ".config", "goose", "secrets.yaml"), "ANTHROPIC_API_KEY: goose-SECRET\n")
	writeIdentityFile(t, filepath.Join(home, ".local", "share", "opencode", "auth.json"), map[string]any{
		"anthropic":  map[string]any{"type": "oauth", "access": "opencode-access-SECRET", "refresh": "refresh-SECRET", "expires": 1},
		"openai":     map[string]any{"type": "oauth", "access": "opencode-access-SECRET", "refresh": "refresh-SECRET", "accountId": "acct-oc-1", "email": "oc@example.com"},
		"openrouter": map[string]any{"type": "api", "key": "sk-or-SECRET"},
	})
	writeIdentityFile(t, filepath.Join(home, ".local", "share", "kilo", "auth.json"), map[string]any{
		"kilo": map[string]any{"type": "oauth", "access": "kilo-access-SECRET", "refresh": "refresh-SECRET", "accountId": "kilo-acct-1"},
	})
	writeIdentityFile(t, filepath.Join(home, ".pi", "agent", "auth.json"), map[string]any{
		"anthropic": map[string]any{"type": "api_key", "key": "pi-key-SECRET"},
	})
	writeIdentityFile(t, filepath.Join(home, ".openhands", "settings.json"), map[string]any{"llm_model": "openai/gpt-5", "llm_api_key": "openhands-SECRET"})
	writeIdentityFile(t, filepath.Join(home, ".cline", "data", "settings", "providers.json"), map[string]any{"version": 1, "providers": map[string]any{
		"openrouter": map[string]any{"tokenSource": "manual", "settings": map[string]any{"apiKey": "cline-SECRET"}},
	}})
	// A saved remote Omnigent login: not the account of the local harness
	// hive runs Omnigent with, so never shown.
	writeIdentityFile(t, filepath.Join(home, ".omnigent", "auth_tokens.json"), map[string]any{
		"https://omnigent.example": map[string]any{"token": "omnigent-SECRET", "user_id": "remote-omnigent@example.com", "expires_at": 1750000000.0},
	})
	env := map[string]string{"KIRO_API_KEY": "kiro-SECRET", "DEEPSEEK_API_KEY": "deepseek-SECRET", "BOBSHELL_API_KEY": "bob-SECRET", "OPENROUTER_API_KEY": "aider-SECRET",
		"OMP_AUTH_BROKER_URL": "https://user:pw-SECRET@broker.tailnet:8765/v1?token=query-SECRET", "OMP_AUTH_BROKER_TOKEN": "omp-broker-SECRET"}
	accountIdentityGetenv = func(k string) string { return env[k] }
	origBobFiles := bobKeyFiles
	t.Cleanup(func() { bobKeyFiles = origBobFiles })
	bobKeyFiles = func(config.BobConfig) []string { return nil }
	for name, a := range map[string]config.AgentConfig{
		"goose-1":    {Enabled: true, Backend: "goose"},
		"bob-1":      {Enabled: true, Backend: "bob"},
		"aider-1":    {Enabled: true, Backend: "aider", Model: "openrouter/anthropic/claude-sonnet-4"},
		"oc-openai":  {Enabled: true, Backend: "opencode", Model: "openai/gpt-5"},
		"oc-router":  {Enabled: true, Backend: "opencode", Model: "openrouter/anthropic/claude-sonnet-4"},
		"oc-claude":  {Enabled: true, Backend: "opencode", Model: "anthropic/claude-sonnet-4"},
		"kilo-1":     {Enabled: true, Backend: "kilo"},
		"pi-1":       {Enabled: true, Backend: "pi", Model: "anthropic/claude-sonnet-4"},
		"openhands1": {Enabled: true, Backend: "openhands"},
		"cline-1":    {Enabled: true, Backend: "cline", Model: "openrouter/anthropic/claude-sonnet-4"},
		"muse-1":     {Enabled: true, Backend: "muse"},
		"omp-1":      {Enabled: true, Backend: "omp", Model: "anthropic/claude-sonnet-4"},
		"omnigent-1": {Enabled: true, Backend: "omnigent"},
	} {
		s.deps.Config.Agents[name] = a
	}
	return s, env
}

func cliIdentityResponse(t *testing.T, s *Server) (accountIdentityResponse, string) {
	t.Helper()
	rec := identityRequest(s, "/api/agents/identity", identityViewers[0].headers)
	body := rec.Body.String()
	assertNoSecrets(t, body)
	var got accountIdentityResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got, body
}

func TestCLIBackendIdentities(t *testing.T) {
	s, _ := cliIdentityFixture(t)
	got, _ := cliIdentityResponse(t, s)
	apiKey := accountIdentity{Method: accountMethodAPIKey}
	want := map[string]*accountIdentity{
		"goose-1":    &apiKey,
		"bob-1":      &apiKey,
		"aider-1":    &apiKey,
		"oc-openai":  {Login: "oc@example.com", ID: "acct-oc-1"},
		"oc-router":  &apiKey,
		"kilo-1":     {ID: "kilo-acct-1"},
		"pi-1":       &apiKey,
		"openhands1": &apiKey,
		"cline-1":    &apiKey,
		"omp-1":      {Method: accountMethodAuthBroker, Broker: "broker.tailnet:8765"},
		// An OAuth sign-in that records no account shows nothing rather than
		// a guess, and a backend with no known local record shows nothing.
		"oc-claude":  nil,
		"muse-1":     nil,
		"omnigent-1": nil,
	}
	for name, acct := range want {
		a, ok := got.Agents[name]
		if !ok {
			t.Fatalf("agent %s missing: %+v", name, got.Agents)
		}
		if a.Gateway != nil {
			t.Errorf("%s is a CLI agent, not a gateway: %+v", name, a.Gateway)
		}
		if acct == nil {
			if a.Account != nil {
				t.Errorf("%s account = %+v, want none", name, a.Account)
			}
			continue
		}
		if a.Account == nil || *a.Account != *acct {
			t.Errorf("%s account = %+v, want %+v", name, a.Account, *acct)
			continue
		}
		if backend := s.deps.Config.Agents[name].Backend; a.Provider != backend {
			t.Errorf("%s provider = %q, want the backend %q", name, a.Provider, backend)
		}
	}
	// The new readers add no usage providers: those stay the measured ones.
	for _, backend := range []string{"goose", "bob", "aider", "opencode", "kilo", "pi", "openhands", "cline", "omp", "omnigent"} {
		if _, ok := got.Providers[backend]; ok {
			t.Errorf("providers gained %q", backend)
		}
	}
}

func TestCLIBackendIdentitiesNeverShowRemoteOmnigentLogin(t *testing.T) {
	s, _ := cliIdentityFixture(t)
	_, body := cliIdentityResponse(t, s)
	if strings.Contains(body, "remote-omnigent@example.com") {
		t.Fatalf("a saved remote Omnigent login is not the local harness's account: %s", body)
	}
}

func TestCLIBackendIdentitiesGatedToWriteAccess(t *testing.T) {
	for _, v := range identityViewers {
		t.Run(v.name, func(t *testing.T) {
			s, _ := cliIdentityFixture(t)
			rec := identityRequest(s, "/api/agents/identity", v.headers)
			body := rec.Body.String()
			assertNoSecrets(t, body)
			if !v.allowed && strings.TrimSpace(body) != "{}" {
				t.Fatalf("%s must get no identity field at all, got %s", v.name, body)
			}
			if v.allowed && !strings.Contains(body, "kilo-acct-1") {
				t.Fatalf("%s should see the CLI identities: %s", v.name, body)
			}
		})
	}
}

func TestCLIBackendIdentitiesAbsentWithoutSignIn(t *testing.T) {
	s, _ := cliIdentityFixture(t)
	empty := t.TempDir()
	accountIdentityHome = func() string { return empty }
	accountIdentityGetenv = func(string) string { return "" }
	useOMPAgentDB(t, filepath.Join(empty, "no-agent.db"))
	got, _ := cliIdentityResponse(t, s)
	for _, name := range []string{"goose-1", "bob-1", "aider-1", "oc-openai", "oc-router", "kilo-1", "pi-1", "openhands1", "cline-1", "omp-1"} {
		if a := got.Agents[name].Account; a != nil {
			t.Errorf("%s has no sign-in but shows %+v", name, a)
		}
	}
}

func TestCLIBackendIdentityReaders(t *testing.T) {
	identityFixture(t)
	dir := t.TempDir()
	env := map[string]string{}
	accountIdentityGetenv = func(k string) string { return env[k] }

	// goose: a local provider has no sign-in, even with a key around.
	write := func(rel, body string) string {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write(".config/goose/config.yaml", "GOOSE_PROVIDER: ollama\n")
	env["ANTHROPIC_API_KEY"] = "goose-SECRET"
	if got := gooseAccountIdentity(dir); !got.empty() {
		t.Errorf("goose on ollama = %+v, want none", got)
	}
	env["GOOSE_PROVIDER"] = "anthropic"
	if got := gooseAccountIdentity(dir); got.Method != accountMethodAPIKey {
		t.Errorf("goose with the provider key = %+v", got)
	}
	delete(env, "ANTHROPIC_API_KEY")
	if got := gooseAccountIdentity(dir); !got.empty() {
		t.Errorf("goose without a key = %+v, want none", got)
	}

	// bob: a custom key variable counts; a key file outside the managed
	// secrets directories is never consulted.
	planted := write("bob_api_key", "bob-SECRET")
	origBobFiles := bobKeyFiles
	t.Cleanup(func() { bobKeyFiles = origBobFiles })
	bobKeyFiles = func(c config.BobConfig) []string { return []string{c.APIKeyFile} }
	if got := bobAccountIdentity(config.BobConfig{APIKeyFile: planted}); !got.empty() {
		t.Errorf("bob key file outside the secrets dirs = %+v, want none", got)
	}
	env["MY_BOB_KEY"] = "bob-SECRET"
	if got := bobAccountIdentity(config.BobConfig{APIKeyEnv: "MY_BOB_KEY"}); got.Method != accountMethodAPIKey {
		t.Errorf("bob with api_key_env = %+v", got)
	}

	// aider: the model's provider key, else any of the common ones.
	env["DEEPSEEK_API_KEY"] = "aider-SECRET"
	if got := aiderAccountIdentity("openrouter/x"); !got.empty() {
		t.Errorf("aider without the model provider's key = %+v", got)
	}
	if got := aiderAccountIdentity("sonnet"); got.Method != accountMethodAPIKey {
		t.Errorf("aider with a provider key = %+v", got)
	}

	// auth.json: ambiguous several-entry files with an OAuth entry show
	// nothing; all-key files are an API-key sign-in; junk is nothing.
	mixed := write("mixed/auth.json", `{"anthropic":{"type":"oauth","access":"opencode-access-SECRET"},"openrouter":{"type":"api","key":"sk-or-SECRET"}}`)
	if got := authFileAccountIdentity(mixed, "sonnet"); !got.empty() {
		t.Errorf("ambiguous auth.json = %+v, want none", got)
	}
	if got := authFileAccountIdentity(mixed, "openai/gpt-5"); !got.empty() {
		t.Errorf("provider absent from auth.json and no key variable = %+v, want none", got)
	}
	env["OPENAI_API_KEY"] = "sk-openai-SECRET"
	if got := authFileAccountIdentity(mixed, "openai/gpt-5"); got.Method != accountMethodAPIKey {
		t.Errorf("provider key variable = %+v", got)
	}
	keys := write("keys/auth.json", `{"openai":{"type":"api","key":"sk-or-SECRET"},"openrouter":{"type":"wellknown","key":"sk-or-SECRET"}}`)
	if got := authFileAccountIdentity(keys, ""); got.Method != accountMethodAPIKey {
		t.Errorf("all-key auth.json = %+v", got)
	}
	junk := write("junk/auth.json", `not json`)
	if got := authFileAccountIdentity(junk, ""); !got.empty() {
		t.Errorf("malformed auth.json = %+v", got)
	}

	// openhands: an empty saved key is no sign-in.
	write(".openhands/settings.json", `{"llm_api_key":""}`)
	if got := openhandsAccountIdentity(dir); !got.empty() {
		t.Errorf("openhands with an empty key = %+v", got)
	}
	env["LLM_API_KEY"] = "openhands-SECRET"
	if got := openhandsAccountIdentity(dir); got.Method != accountMethodAPIKey {
		t.Errorf("openhands with LLM_API_KEY = %+v", got)
	}

	// cline: an OAuth provider is refused by hive's worker, so it is no
	// sign-in; the config dir follows HIVE_CLINE_CONFIG_DIR.
	write("cline-src/data/settings/providers.json", `{"version":1,"providers":{"cline":{"tokenSource":"oauth","settings":{"refreshToken":"refresh-SECRET"}},"openrouter":{"settings":{"apiKey":"cline-SECRET"}}}}`)
	env["HIVE_CLINE_CONFIG_DIR"] = filepath.Join(dir, "cline-src")
	if got := clineAccountIdentity("", "cline/x"); !got.empty() {
		t.Errorf("cline OAuth provider = %+v, want none", got)
	}
	if got := clineAccountIdentity("", "openrouter/x"); got.Method != accountMethodAPIKey {
		t.Errorf("cline API-key provider = %+v", got)
	}
	if got := clineAccountIdentity("", "anthropic/x"); !got.empty() {
		t.Errorf("cline unconfigured provider = %+v, want none", got)
	}

	// omp: only a parseable broker URL names a broker, reduced to its host.
	// With no broker and no agent.db on these paths, there is no account.
	origOMPPaths := ompAgentDBPaths
	t.Cleanup(func() { ompAgentDBPaths = origOMPPaths })
	ompAgentDBPaths = func(string) []string { return []string{filepath.Join(dir, "absent", "agent.db")} }
	if got := ompAccountIdentity("omp-1", "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("omp without a broker or store = %+v, want none", got)
	}
	env["OMP_AUTH_BROKER_URL"] = "not a url"
	if got := ompAccountIdentity("omp-1", "anthropic/claude-sonnet-4"); !got.empty() {
		t.Errorf("omp with an unparseable broker URL = %+v, want none", got)
	}
	env["OMP_AUTH_BROKER_URL"] = "http://10.0.0.5:8765"
	if got := ompAccountIdentity("omp-1", "anthropic/claude-sonnet-4"); got != (accountIdentity{Method: accountMethodAuthBroker, Broker: "10.0.0.5:8765"}) {
		t.Errorf("omp with a broker = %+v", got)
	}
}

// The Gemini CLI signs in with the auth type saved in settings.json, else
// the one its environment implies; a Google account left in
// google_accounts.json is shown only for a Google sign-in.
func TestGeminiIdentityFollowsAuthType(t *testing.T) {
	identityFixture(t)
	settings := filepath.Join(accountIdentityHome(), ".gemini", "settings.json")
	env := map[string]string{}
	accountIdentityGetenv = func(k string) string { return env[k] }
	google := accountIdentity{Login: "g@example.com", ID: "1098765"}
	apiKey := accountIdentity{Method: accountMethodAPIKey}
	for _, tc := range []struct {
		name     string
		selected string
		env      map[string]string
		want     accountIdentity
	}{
		{name: "no auth type: the saved Google account", want: google},
		{name: "Google sign-in wins over a key in the environment", selected: "oauth-personal", env: map[string]string{"GEMINI_API_KEY": "gemini-SECRET"}, want: google},
		{name: "saved API-key auth hides a stale Google account", selected: "gemini-api-key", want: apiKey},
		{name: "API key from the environment", env: map[string]string{"GEMINI_API_KEY": "gemini-SECRET"}, want: apiKey},
		{name: "Google sign-in forced by the environment", env: map[string]string{"GOOGLE_GENAI_USE_GCA": "true", "GEMINI_API_KEY": "gemini-SECRET"}, want: google},
		{name: "Vertex AI express-mode key", selected: "vertex-ai", env: map[string]string{"GOOGLE_API_KEY": "google-key-SECRET"}, want: apiKey},
		{name: "Vertex AI with application default credentials", selected: "vertex-ai", env: map[string]string{"GOOGLE_CLOUD_PROJECT": "p", "GOOGLE_CLOUD_LOCATION": "us-central1"}},
		{name: "Vertex AI from the environment", env: map[string]string{"GOOGLE_GENAI_USE_VERTEXAI": "true", "GEMINI_API_KEY": "gemini-SECRET"}},
		{name: "gateway", selected: "gateway", env: map[string]string{"GEMINI_API_KEY": "gemini-SECRET"}},
		{name: "compute ADC", selected: "compute-default-credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(settings)
			if tc.selected != "" {
				writeIdentityFile(t, settings, map[string]any{"security": map[string]any{"auth": map[string]any{"selectedType": tc.selected}}})
			}
			env = tc.env
			if got := geminiAccountIdentity(); got != tc.want {
				t.Errorf("gemini identity = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// gemini-cli accepts comments in settings.json; a file this reader cannot
// parse may name a key sign-in, so the Google account left in
// google_accounts.json is not shown for it.
func TestGeminiIdentityUnparsedSettings(t *testing.T) {
	identityFixture(t)
	accountIdentityGetenv = func(string) string { return "" }
	settings := filepath.Join(accountIdentityHome(), ".gemini", "settings.json")
	commented := "{\n  // switched to a key\n  \"security\": {\"auth\": {\"selectedType\": \"gemini-api-key\"}}\n}\n"
	if err := os.WriteFile(settings, []byte(commented), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := geminiAccountIdentity(); !got.empty() {
		t.Fatalf("gemini identity with an unparsed settings.json = %+v, want none", got)
	}
}

func TestGatewayIdentities(t *testing.T) {
	s := identityFixture(t)
	t.Setenv(config.LiteLLMEndpointEnv, "")
	env := map[string]string{config.VLLMEndpointEnv: "http://vllm.internal:8000/v1, http://second:8000/v1"}
	accountIdentityGetenv = func(k string) string { return env[k] }
	gov := &s.deps.Config.Governor
	gov.LiteLLM.Endpoint = "https://litellm.example.com:4000"
	gov.LiteLLM.DefaultModel = "gpt-legacy"
	gov.Gateways = []config.GatewayConfig{
		{Name: "corp", Kind: "openrouter", Endpoint: "https://user:pw-SECRET@openrouter.ai/api/v1?key=query-SECRET", KeyName: "Team key", DefaultModel: "anthropic/claude-sonnet-4", APIKeyEnv: "OR_KEY"},
		{Name: "wx", Kind: "watsonx", Endpoint: "https://us-south.ml.cloud.ibm.com/ml/gateway", ProjectID: "proj-1", KeyName: "ibm"},
	}
	s.deps.Config.Agents["corp-agent"] = config.AgentConfig{Enabled: true, Backend: "corp"}
	s.deps.Config.Agents["wx-agent"] = config.AgentConfig{Enabled: true, Backend: "wx", Model: "ibm/granite-3"}
	s.deps.Config.Agents["vllm-agent"] = config.AgentConfig{Enabled: true, Backend: "vllm", Model: "qwen"}
	got, body := cliIdentityResponse(t, s)
	if strings.Contains(body, "OR_KEY") {
		t.Fatalf("the key's variable name is not part of the route: %s", body)
	}
	want := map[string]*gatewayIdentity{
		"corp-agent": {Name: "corp", Kind: "openrouter", Host: "openrouter.ai", Model: "anthropic/claude-sonnet-4", Label: "Team key"},
		"wx-agent":   {Name: "wx", Kind: "watsonx", Host: "us-south.ml.cloud.ibm.com", Model: "ibm/granite-3", Label: "ibm", Project: "proj-1"},
		"vllm-agent": {Name: "vllm", Kind: "vllm", Host: "vllm.internal:8000", Model: "qwen"},
		// The built-in litellm backend follows the legacy block when no
		// explicit gateway is named litellm.
		"router": {Name: "litellm", Kind: "litellm", Host: "litellm.example.com:4000", Model: "gpt-legacy"},
		"fixer":  nil,
	}
	for name, gw := range want {
		a := got.Agents[name]
		if gw == nil {
			if a.Gateway != nil {
				t.Errorf("%s is a CLI agent: gateway %+v", name, a.Gateway)
			}
			continue
		}
		if a.Gateway == nil || *a.Gateway != *gw {
			t.Errorf("%s gateway = %+v, want %+v", name, a.Gateway, *gw)
		}
		if a.Account != nil {
			t.Errorf("%s: a gateway has no plan account: %+v", name, a.Account)
		}
	}
}

func TestGatewayIdentityReadOnlyGetsNothing(t *testing.T) {
	s := identityFixture(t)
	s.deps.Config.Governor.Gateways = []config.GatewayConfig{{Name: "corp", Kind: "openrouter", Endpoint: "https://openrouter.ai/api/v1", KeyName: "Team key"}}
	s.deps.Config.Agents["corp-agent"] = config.AgentConfig{Enabled: true, Backend: "corp"}
	for _, v := range identityViewers {
		if v.allowed {
			continue
		}
		rec := identityRequest(s, "/api/agents/identity", v.headers)
		if body := strings.TrimSpace(rec.Body.String()); body != "{}" {
			t.Fatalf("%s got %s", v.name, body)
		}
	}
}

func TestEndpointHostDropsCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw-SECRET@gw.example.com:8443/v1?key=query-SECRET": "gw.example.com:8443",
		"http://vllm:8000":  "vllm:8000",
		"not a url":         "",
		"":                  "",
		"/relative/only/v1": "",
	} {
		if got := endpointHost(in); got != want {
			t.Errorf("endpointHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// The CLI readers run only inside the TTL-bounded resolution: a second
// request inside the TTL serves the cached snapshot even after the sign-in
// changed on disk.
func TestCLIBackendIdentitiesCached(t *testing.T) {
	s, _ := cliIdentityFixture(t)
	first, _ := cliIdentityResponse(t, s)
	if first.Agents["kilo-1"].Account == nil {
		t.Fatal("kilo identity missing")
	}
	if err := os.Remove(filepath.Join(accountIdentityHome(), ".local", "share", "kilo", "auth.json")); err != nil {
		t.Fatal(err)
	}
	second := s.accountIdentities(context.Background())
	if second.Agents["kilo-1"].Account == nil {
		t.Fatal("a request inside the TTL re-read the CLI's credential file")
	}
}
