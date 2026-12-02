package dashboard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// Secret material planted in the fake credential files. None of it may ever
// appear in an API response.
var identitySecrets = []string{"sk-ant-oat-SECRET", "refresh-SECRET", "ghu_COPILOTSECRET", "codex-access-SECRET", "ya29.GOOGLESECRET", "kiro-SECRET", "deepseek-SECRET", "sk-openai-SECRET"}

func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".sig-SECRET"
}

func writeIdentityFile(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// identityFixture signs the fake host in to every provider hive measures.
func identityFixture(t *testing.T) *Server {
	t.Helper()
	home := t.TempDir()
	origCred, origCodex, origHome, origEnv, origLookup, origAgentHome := claudeCredPath, codexAuthPath, accountIdentityHome, accountIdentityGetenv, lookupGitHubTokenIdentity, claudeAgentHomes
	t.Cleanup(func() {
		claudeCredPath, codexAuthPath, accountIdentityHome, accountIdentityGetenv, lookupGitHubTokenIdentity, claudeAgentHomes = origCred, origCodex, origHome, origEnv, origLookup, origAgentHome
	})
	agentHomes := t.TempDir()
	claudeAgentHomes = func(s *Server) map[string]string {
		homes := map[string]string{}
		for _, name := range s.identityAgentNamesForBackend("claude") {
			homes[name] = filepath.Join(agentHomes, name)
		}
		return homes
	}
	claudeCredPath = filepath.Join(home, ".claude", ".credentials.json")
	writeIdentityFile(t, claudeCredPath, map[string]any{"claudeAiOauth": map[string]any{"accessToken": "sk-ant-oat-SECRET", "refreshToken": "refresh-SECRET"}})
	writeIdentityFile(t, filepath.Join(home, ".claude.json"), map[string]any{"oauthAccount": map[string]any{
		"emailAddress": "owner@example.com", "accountUuid": "8f3c-claude-uuid", "displayName": "Owner", "organizationUuid": "org-uuid"}})
	codex := filepath.Join(home, ".codex", "auth.json")
	writeIdentityFile(t, codex, map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "tokens": map[string]any{
		"id_token":      fakeJWT(t, map[string]any{"email": "dev@example.com", "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-codex-1"}}),
		"access_token":  "codex-access-SECRET",
		"refresh_token": "refresh-SECRET",
		"account_id":    "acct-codex-1",
	}})
	codexAuthPath = func() string { return codex }
	writeIdentityFile(t, filepath.Join(home, ".gemini", "google_accounts.json"), map[string]any{"active": "g@example.com", "old": []string{}})
	writeIdentityFile(t, filepath.Join(home, ".gemini", "oauth_creds.json"), map[string]any{"access_token": "ya29.GOOGLESECRET", "refresh_token": "refresh-SECRET",
		"id_token": fakeJWT(t, map[string]any{"sub": "1098765", "email": "g@example.com"})})
	accountIdentityHome = func() string { return home }
	env := map[string]string{"KIRO_API_KEY": "kiro-SECRET", "DEEPSEEK_API_KEY": "deepseek-SECRET"}
	accountIdentityGetenv = func(k string) string { return env[k] }
	t.Setenv("COPILOT_GITHUB_TOKEN", "ghu_COPILOTSECRET")
	lookupGitHubTokenIdentity = func(token string) (string, int64) {
		if token != "ghu_COPILOTSECRET" {
			t.Errorf("Copilot lookup got token %q", token)
		}
		return "copilot-user", 4242
	}
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{
		"fixer":   {Enabled: true, Backend: "claude"},
		"scanner": {Enabled: true, Backend: "copilot"},
		"router":  {Enabled: true, Backend: "litellm"},
	}
	return &Server{deps: &Dependencies{Config: cfg}}
}

func identityRequest(s *Server, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	switch path {
	case "/api/agents/identity":
		s.handleAgentsIdentity(rec, req)
	case "/api/providers/headroom":
		s.handleProvidersHeadroom(rec, req)
	}
	return rec
}

var identityViewers = []struct {
	name    string
	headers map[string]string
	allowed bool
}{
	{"owner", map[string]string{"X-Hive-Role": config.RoleOwner, ownerRoleVerifiedHeader: "true"}, true},
	{"merger", map[string]string{"X-Hive-Role": config.RoleMerger}, true},
	{"write", map[string]string{"X-Hive-Role": config.RoleReadWrite}, true},
	{"read-only", map[string]string{"X-Hive-Role": config.RoleRead}, false},
	{"anonymous", map[string]string{}, false},
	{"unverified owner claim", map[string]string{"X-Hive-Role": config.RoleOwner}, false},
}

func assertNoSecrets(t *testing.T, body string) {
	t.Helper()
	for _, secret := range identitySecrets {
		if strings.Contains(body, secret) {
			t.Fatalf("response leaks credential material %q: %s", secret, body)
		}
	}
	if strings.Contains(body, "org-uuid") {
		t.Fatalf("response carries fields beyond login and id: %s", body)
	}
}

func TestAgentsIdentityGatedToWriteAccess(t *testing.T) {
	for _, v := range identityViewers {
		t.Run(v.name, func(t *testing.T) {
			s := identityFixture(t)
			rec := identityRequest(s, "/api/agents/identity", v.headers)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (a 401/403 would drop the browser's stored token)", rec.Code)
			}
			body := rec.Body.String()
			assertNoSecrets(t, body)
			if !v.allowed {
				if strings.TrimSpace(body) != "{}" {
					t.Fatalf("%s must get no identity field at all, got %s", v.name, body)
				}
				return
			}
			var got accountIdentityResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]accountIdentity{
				"anthropic": {Login: "owner@example.com", ID: "8f3c-claude-uuid"},
				"github":    {Login: "copilot-user", ID: "4242"},
				"openai":    {Login: "dev@example.com", ID: "acct-codex-1"},
				"google":    {Login: "g@example.com", ID: "1098765"},
				"aws-kiro":  {Method: accountMethodAPIKey},
				"deepseek":  {Method: accountMethodAPIKey},
			}
			for provider, acct := range want {
				if got.Providers[provider] != acct {
					t.Errorf("provider %s = %+v, want %+v", provider, got.Providers[provider], acct)
				}
			}
			fixer := got.Agents["fixer"]
			if fixer.Provider != "anthropic" || fixer.Account == nil || fixer.Account.Login != "owner@example.com" {
				t.Errorf("fixer identity = %+v", fixer)
			}
			scanner := got.Agents["scanner"]
			if scanner.Provider != "github" || scanner.Account == nil || scanner.Account.Login != "copilot-user" {
				t.Errorf("scanner identity = %+v", scanner)
			}
			if router := got.Agents["router"]; router.Account != nil || router.Gateway == nil || router.Gateway.Name != "litellm" {
				t.Errorf("a gateway agent has a route, not a plan account: %+v", router)
			}
		})
	}
}

type identityStatusesRuntime struct {
	crux.Runtime
	procs map[string]*crux.Process
}

func (r identityStatusesRuntime) AllStatuses() map[string]*crux.Process { return r.procs }

// No runtime token: use the fake environment token set by identityFixture.
func (identityStatusesRuntime) CopilotToken() string { return "" }

func TestAgentsIdentityUsesRuntimeBackendAndModel(t *testing.T) {
	s := identityFixture(t)
	s.deps.Config.Governor.Gateways = []config.GatewayConfig{{
		Name: "team", Kind: "openrouter", DefaultModel: "anthropic/default",
		KeyName: "Team inference", APIKeyEnv: "SURFACE_TEST_KEY",
		Endpoint: "https://gateway-user:gateway-secret@gateway.invalid/",
	}}
	s.deps.AgentMgr = identityStatusesRuntime{procs: map[string]*crux.Process{
		"fixer":   {Config: s.deps.Config.Agents["fixer"], BackendOverride: "team", ModelOverride: "openai/selected"},
		"scanner": {Config: s.deps.Config.Agents["scanner"], BackendOverride: "goose"},
	}}
	t.Setenv("SURFACE_TEST_KEY", "gateway-env-secret")

	for _, v := range identityViewers {
		t.Run(v.name, func(t *testing.T) {
			rec := identityRequest(s, "/api/agents/identity", v.headers)
			body := rec.Body.String()
			assertNoSecrets(t, body)
			for _, secret := range []string{"gateway-secret", "gateway-env-secret", "gateway.invalid", "SURFACE_TEST_KEY"} {
				if strings.Contains(body, secret) {
					t.Fatalf("response leaked gateway auth or endpoint details: %s", body)
				}
			}
			if !v.allowed {
				if strings.TrimSpace(body) != "{}" {
					t.Fatalf("identity escaped the write gate: %s", body)
				}
				return
			}
			var got accountIdentityResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			fixer := got.Agents["fixer"]
			g := fixer.Gateway
			if fixer.Account != nil || g == nil || g.Name != "team" || g.Model != "openai/selected" || g.Provider != "openai" || g.KeyName != "Team inference" {
				t.Fatalf("switched gateway agent = %s", body)
			}
			scanner := got.Agents["scanner"]
			if scanner.Provider != "goose" || scanner.Account == nil || scanner.Account.Login == "copilot-user" {
				t.Fatalf("switched CLI agent = %s", body)
			}
		})
	}
}

// The Overview usage rows read the identity from the headroom response, which
// stays owner-only: write, read-only and anonymous viewers are refused the
// whole response, so the identity never reaches them there either.
func TestProvidersHeadroomAccountsOwnerOnly(t *testing.T) {
	for _, v := range identityViewers {
		t.Run(v.name, func(t *testing.T) {
			s := identityFixture(t)
			// The identities are resolved by the identity endpoint; the
			// headroom response only attaches what is already known.
			identityRequest(s, "/api/agents/identity", identityViewers[0].headers)
			rec := identityRequest(s, "/api/providers/headroom", v.headers)
			body := rec.Body.String()
			assertNoSecrets(t, body)
			if v.name != "owner" {
				if rec.Code != http.StatusForbidden || strings.Contains(body, "accounts") || strings.Contains(body, "@example.com") {
					t.Fatalf("%s: status %d body %s; the headroom response is owner-only", v.name, rec.Code, body)
				}
				return
			}
			var got struct {
				Accounts map[string]accountIdentity `json:"accounts"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Accounts["anthropic"].Login != "owner@example.com" || got.Accounts["github"].ID != "4242" {
				t.Fatalf("owner accounts = %+v", got.Accounts)
			}
		})
	}
}

func TestAccountIdentityAPIKeySignIns(t *testing.T) {
	s := identityFixture(t)
	codex := codexAuthPath()
	writeIdentityFile(t, codex, map[string]any{"auth_mode": "apikey", "OPENAI_API_KEY": "sk-openai-SECRET"})
	if got := codexAccountIdentity(); got != (accountIdentity{Method: accountMethodAPIKey}) {
		t.Fatalf("codex API-key sign-in = %+v", got)
	}
	accountIdentityGetenv = func(string) string { return "" }
	if got := apiKeyIdentity("KIRO_API_KEY"); !got.empty() {
		t.Fatalf("no key, no identity: %+v", got)
	}
	_ = s
}

func TestAccountIdentityMissingSignInsAreAbsent(t *testing.T) {
	s := identityFixture(t)
	empty := t.TempDir()
	claudeCredPath = filepath.Join(empty, ".claude", ".credentials.json")
	codexAuthPath = func() string { return filepath.Join(empty, "auth.json") }
	accountIdentityHome = func() string { return empty }
	accountIdentityGetenv = func(string) string { return "" }
	t.Setenv("COPILOT_GITHUB_TOKEN", "")
	snap := s.cachedAccountIdentities(context.Background(), true)
	if snap == nil || len(snap.providers) != 0 {
		t.Fatalf("no sign-ins must yield no identities, got %+v", snap)
	}
}

func TestJWTClaimsMalformed(t *testing.T) {
	for _, tok := range []string{"", "nodots", "a.!!!.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".c"} {
		if got := jwtClaims(tok); len(got) != 0 {
			t.Fatalf("jwtClaims(%q) = %v, want empty", tok, got)
		}
	}
}

func TestViewerHasWriteAccessIsTheKickDetailCheck(t *testing.T) {
	for _, v := range identityViewers {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		for k, val := range v.headers {
			req.Header.Set(k, val)
		}
		if viewerHasWriteAccess(req) != v.allowed || canSeeKickOutcomeDetail(req) != v.allowed {
			t.Fatalf("%s: viewerHasWriteAccess=%v canSeeKickOutcomeDetail=%v, want %v", v.name, viewerHasWriteAccess(req), canSeeKickOutcomeDetail(req), v.allowed)
		}
	}
}

// Claude Code keeps each per-UID agent's .claude.json in that agent's own
// home, so an agent signed in to a different Claude account shows its own.
func TestClaudeIdentityPerAgentHome(t *testing.T) {
	s := identityFixture(t)
	writeIdentityFile(t, filepath.Join(claudeAgentHomes(s)["fixer"], ".claude.json"), map[string]any{"oauthAccount": map[string]any{
		"emailAddress": "fixer@example.com", "accountUuid": "uuid-fixer"}})
	s.deps.Config.Agents["second"] = config.AgentConfig{Enabled: true, Backend: "claude"}
	got := s.accountIdentities(context.Background())
	if a := got.Agents["fixer"].Account; a == nil || a.Login != "fixer@example.com" || a.ID != "uuid-fixer" {
		t.Fatalf("fixer = %+v", a)
	}
	if a := got.Agents["second"].Account; a == nil || a.Login != "fixer@example.com" {
		t.Fatalf("an agent without its own record falls back to the provider account: %+v", a)
	}
}

// Antigravity's own token is preferred for the Google provider and for agy
// agents; Gemini CLI agents keep the Gemini CLI account.
func TestGoogleIdentityAgyAndGemini(t *testing.T) {
	s := identityFixture(t)
	home := accountIdentityHome()
	writeIdentityFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), map[string]any{
		"token": map[string]any{"access_token": "ya29.GOOGLESECRET", "id_token": fakeJWT(t, map[string]any{"email": "agy@example.com", "sub": "777"})}})
	s.deps.Config.Agents["agy-one"] = config.AgentConfig{Enabled: true, Backend: "agy"}
	s.deps.Config.Agents["gem-one"] = config.AgentConfig{Enabled: true, Backend: "gemini"}
	got := s.accountIdentities(context.Background())
	if got.Providers["google"] != (accountIdentity{Login: "agy@example.com", ID: "777"}) {
		t.Fatalf("google = %+v", got.Providers["google"])
	}
	if a := got.Agents["agy-one"].Account; a == nil || a.Login != "agy@example.com" {
		t.Fatalf("agy agent = %+v", a)
	}
	if a := got.Agents["gem-one"].Account; a == nil || a.Login != "g@example.com" || a.ID != "1098765" {
		t.Fatalf("gemini agent = %+v", a)
	}
	b, _ := json.Marshal(got)
	assertNoSecrets(t, string(b))
}

func TestAgentsIdentityNotCached(t *testing.T) {
	s := identityFixture(t)
	rec := identityRequest(s, "/api/agents/identity", identityViewers[0].headers)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

type claudePathsRuntime struct {
	crux.Runtime
	paths []string
}

func (r claudePathsRuntime) ClaudeCredentialCandidatePaths() []string { return r.paths }

// The per-agent homes come from the runtime's own Claude credential
// candidates, keyed by the agent the home is named after; the shared home and
// non-Claude agents are not per-agent homes.
func TestClaudeAgentHomesFromRuntime(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{"fixer": {Backend: "claude"}, "scanner": {Backend: "copilot"}}
	s := &Server{deps: &Dependencies{Config: cfg, AgentMgr: claudePathsRuntime{paths: []string{
		"/data/agents/fixer/.claude/.credentials.json",
		"/data/agents/scanner/.claude/.credentials.json",
		"/data/home/.claude/.credentials.json",
	}}}}
	got := claudeAgentHomesFromRuntime(s)
	if len(got) != 1 || got["fixer"] != "/data/agents/fixer" {
		t.Fatalf("homes = %v", got)
	}
	if len(claudeAgentHomesFromRuntime(&Server{})) != 0 {
		t.Fatal("no runtime, no homes")
	}
}
