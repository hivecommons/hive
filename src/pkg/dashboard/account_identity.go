package dashboard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rotation"
)

// Account identity (#20897): which GitHub account the hive's agents act as,
// and which account (login and stable id) the hive is signed in with at each
// AI provider whose plan its agents spend. It is shown on agent cards, on the
// Overview usage rows and in the mini usage gauge tooltip, and ONLY to
// viewers with write access or higher (viewerHasWriteAccess). For anyone else
// the field is absent from every response.
//
// Only display metadata leaves this file: never a token, key, refresh grant
// or any other credential material.

// accountIdentityTTL bounds how often credential files are re-read and the
// GitHub /user lookup is repeated. Sign-ins change rarely; the GitHub lookups
// are also cached per token underneath.
const accountIdentityTTL = 5 * time.Minute

// accountIdentityLookupTimeout bounds the one GitHub lookup an author
// identity may need.
const accountIdentityLookupTimeout = 10 * time.Second

// accountMethodAPIKey marks a provider signed in with an API key, which has
// no account login to show. The key itself is never read into the identity.
const accountMethodAPIKey = "api-key"

// accountMethodUnavailable marks a CLI with no safely discoverable account.
const accountMethodUnavailable = "account-unavailable"

// accountIdentity is one signed-in account: what the provider shows as the
// login (or the display name when it has no login), and its stable id.
type accountIdentity struct {
	Login  string `json:"login,omitempty"`
	ID     string `json:"id,omitempty"`
	Method string `json:"method,omitempty"`
}

func (a accountIdentity) empty() bool {
	return a.Login == "" && a.ID == "" && a.Method == ""
}

// agentAccountIdentity is one agent's identities.
type agentAccountIdentity struct {
	GitHub   *accountIdentity        `json:"github,omitempty"`
	Provider string                  `json:"provider,omitempty"`
	Account  *accountIdentity        `json:"account,omitempty"`
	Gateway  *gatewayAccountIdentity `json:"gateway,omitempty"`
}

// accountIdentityResponse is the GET /api/agents/identity payload for a
// write-access viewer. Everyone else gets an empty object.
type accountIdentityResponse struct {
	GitHub    *accountIdentity                `json:"github,omitempty"`
	Providers map[string]accountIdentity      `json:"providers,omitempty"`
	Agents    map[string]agentAccountIdentity `json:"agents,omitempty"`
}

// viewerHasWriteAccess is the dashboard's write-tier viewer check: a verified
// owner, or a session whose role is read-write or higher (read-write, merger).
// A claimed owner role without the server-set verification marker, a
// read-only session and an anonymous caller are all refused.
func viewerHasWriteAccess(r *http.Request) bool {
	role := r.Header.Get("X-Hive-Role")
	if isOwnerRole(role) && r.Header.Get(ownerRoleVerifiedHeader) != "true" {
		return false
	}
	return config.RoleAtLeast(role, config.RoleReadWrite)
}

type accountIdentityCache struct {
	mu        sync.Mutex
	at        time.Time
	resolving bool
	snap      *accountIdentitySnapshot
	// tokenKey/tokenID remember the GitHub account behind the current
	// Copilot token so a refresh only calls GET /user when the token changed.
	tokenKey string
	tokenID  accountIdentity
}

// accountIdentitySnapshot is one resolution of every identity.
type accountIdentitySnapshot struct {
	providers map[string]accountIdentity
	agents    map[string]agentAccountIdentity
	github    accountIdentity
}

// Seams so tests never read the host's credentials or reach GitHub.
var (
	lookupGitHubTokenIdentity = crux.GitHubTokenIdentity
	accountIdentityNow        = time.Now
	accountIdentityGetenv     = os.Getenv
	// accountIdentityHome is the shared CLI home whose sign-ins the agents'
	// CLIs share (the per-agent homes bridge to it).
	accountIdentityHome = func() string { return rotation.SharedCLIHomeDir() }
	// codexAuthPath is the auth.json the Codex usage probe reads.
	codexAuthPath = func() string { return rotation.CodexAuthFilePath() }
	// claudeAgentHomes maps each Claude agent to the HOME its CLI runs with,
	// where Claude Code keeps that agent's own .claude.json (deliberately not
	// shared between agents). See claudeAgentHomesFromRuntime.
	claudeAgentHomes = claudeAgentHomesFromRuntime
)

func (s *Server) handleAgentsIdentity(w http.ResponseWriter, r *http.Request) {
	// The answer depends on who is asking: never let an intermediary reuse it.
	w.Header().Set("Cache-Control", "no-store")
	if !viewerHasWriteAccess(r) {
		// No placeholder: the identity is simply absent.
		jsonResponse(w, struct{}{})
		return
	}
	jsonResponse(w, s.accountIdentities(r.Context()))
}

func (s *Server) accountIdentities(ctx context.Context) accountIdentityResponse {
	snap := s.cachedAccountIdentities(ctx, true)
	if snap == nil {
		return accountIdentityResponse{}
	}
	resp := accountIdentityResponse{Providers: snap.providers, Agents: snap.agents}
	if !snap.github.empty() {
		resp.GitHub = &snap.github
	}
	return resp
}

func (s *Server) identityAgentNames() []string {
	if s.deps == nil || s.deps.Config == nil {
		return nil
	}
	names := make([]string, 0, len(s.deps.Config.Agents))
	for name := range s.deps.Config.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// cachedAccountIdentities returns the last resolution. With refresh it
// re-resolves once accountIdentityTTL has passed: one caller at a time, with
// the file reads and GitHub lookups OUTSIDE the lock and on a detached,
// time-bounded context, so a slow GitHub never queues other requests and a
// cancelled request never caches an empty answer. Without refresh it never
// does I/O (the headroom response only attaches what is already known).
func (s *Server) cachedAccountIdentities(ctx context.Context, refresh bool) *accountIdentitySnapshot {
	c := &s.accountIDs
	c.mu.Lock()
	now := accountIdentityNow()
	if !refresh || c.resolving || (c.snap != nil && now.Sub(c.at) < accountIdentityTTL) {
		snap := c.snap
		c.mu.Unlock()
		return snap
	}
	c.resolving = true
	tokenKey, tokenID := c.tokenKey, c.tokenID
	c.mu.Unlock()

	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountIdentityLookupTimeout)
	defer cancel()
	snap, tokenKey, tokenID := s.resolveAccountIdentities(rctx, tokenKey, tokenID)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap, c.at, c.resolving = snap, now, false
	c.tokenKey, c.tokenID = tokenKey, tokenID
	return snap
}

func (s *Server) resolveAccountIdentities(ctx context.Context, tokenKey string, tokenID accountIdentity) (*accountIdentitySnapshot, string, accountIdentity) {
	snap := &accountIdentitySnapshot{providers: map[string]accountIdentity{}}
	cliAccounts := map[string]accountIdentity{}
	put := func(provider string, acct accountIdentity) {
		if !acct.empty() {
			snap.providers[provider] = acct
		}
	}
	// Claude: each Claude agent's own record first, then the shared one.
	var claudeLead accountIdentity
	homes := claudeAgentHomes(s)
	for _, name := range s.identityAgentNamesForBackend("claude") {
		if acct := claudeAccountIdentityIn(homes[name]); !acct.empty() {
			cliAccounts[name] = acct
			if claudeLead.empty() {
				claudeLead = acct
			}
		}
	}
	if claudeLead.empty() {
		claudeLead = claudeAccountIdentity()
	}
	put("anthropic", claudeLead)
	// Google: agy and the Gemini CLI keep separate sign-ins.
	agy, gemini := agyAccountIdentity(), geminiAccountIdentity()
	for _, name := range s.identityAgentNamesForBackend("agy") {
		if !agy.empty() {
			cliAccounts[name] = agy
		}
	}
	for _, name := range s.identityAgentNamesForBackend("gemini") {
		if !gemini.empty() {
			cliAccounts[name] = gemini
		}
	}
	if !agy.empty() {
		put("google", agy)
	} else {
		put("google", gemini)
	}
	tokenKey, tokenID = s.copilotAccountIdentity(tokenKey, tokenID)
	put("github", tokenID)
	put("openai", codexAccountIdentity())
	put("aws-kiro", apiKeyIdentity("KIRO_API_KEY"))
	put("deepseek", apiKeyIdentity("DEEPSEEK_API_KEY"))
	snap.github = s.githubAuthorIdentity(ctx)
	snap.agents = s.resolveAgentAccountIdentities(snap, cliAccounts)
	return snap, tokenKey, tokenID
}

// Keep backend identity and model route in the same snapshot. A dashboard
// model/backend switch can leave persisted config behind the running agent.
func (s *Server) resolveAgentAccountIdentities(snap *accountIdentitySnapshot, cliAccounts map[string]accountIdentity) map[string]agentAccountIdentity {
	if s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	var procs map[string]*crux.Process
	if s.deps.AgentMgr != nil {
		procs = s.deps.AgentMgr.AllStatuses()
	}
	var github *accountIdentity
	if !snap.github.empty() {
		github = &snap.github
	}
	type cliSelection struct{ backend, model string }
	local := map[cliSelection]*accountIdentity{}
	agents := make(map[string]agentAccountIdentity, len(cfg.Agents))
	for name, agent := range cfg.Agents {
		proc := procs[name]
		backend := strings.ToLower(strings.TrimSpace(effectiveBackendFromSnapshot(proc, agent.Backend)))
		model := agent.Model
		if proc != nil {
			model = proc.Config.Model
			if proc.ModelOverride != "" {
				model = proc.ModelOverride
			}
		}
		a := agentAccountIdentity{GitHub: github}
		if gateway := gatewayBackendAccountIdentity(backend, model, &cfg.Governor); gateway != nil {
			a.Gateway = gateway
			agents[name] = a
			continue
		}
		selection := cliSelection{backend, model}
		if local[selection] == nil {
			if acct, ok := cliBackendAccountIdentity(backend, model, &cfg.Governor); ok {
				local[selection] = &acct
			}
		}
		if acct := local[selection]; acct != nil {
			a.Provider, a.Account = backend, acct
		} else if provider := rotation.UsageProviderForBackend(backend, cfg.Governor.Rotation.Providers); provider != "" {
			a.Provider = provider
			// A persisted backend can have an agent-specific sign-in, but it
			// must not follow the agent across a runtime backend switch.
			acct, ok := cliAccounts[name]
			ok = ok && strings.EqualFold(strings.TrimSpace(agent.Backend), backend)
			if !ok {
				acct, ok = snap.providers[provider]
			}
			if ok {
				a.Account = &acct
			}
		}
		agents[name] = a
	}
	return agents
}

// claudeAgentHomesFromRuntime derives each Claude agent's HOME from the
// runtime's own credential candidates (<home>/.claude/.credentials.json,
// per-agent homes named after the agent), so the dashboard reads exactly the
// homes the runtime checks, through the existing Credentials seam.
func claudeAgentHomesFromRuntime(s *Server) map[string]string {
	homes := map[string]string{}
	if s.deps == nil || s.deps.AgentMgr == nil {
		return homes
	}
	claude := map[string]bool{}
	for _, name := range s.identityAgentNamesForBackend("claude") {
		claude[name] = true
	}
	for _, p := range s.deps.AgentMgr.ClaudeCredentialCandidatePaths() {
		home := filepath.Dir(filepath.Dir(p))
		if name := filepath.Base(home); claude[name] {
			if _, seen := homes[name]; !seen {
				homes[name] = home
			}
		}
	}
	return homes
}

func (s *Server) identityAgentNamesForBackend(backend string) []string {
	var out []string
	for _, name := range s.identityAgentNames() {
		if strings.EqualFold(strings.TrimSpace(s.deps.Config.Agents[name].Backend), backend) {
			out = append(out, name)
		}
	}
	return out
}

func copyAccountIdentities(in map[string]accountIdentity) map[string]accountIdentity {
	out := make(map[string]accountIdentity, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *Server) githubAuthorIdentity(ctx context.Context) accountIdentity {
	if s.deps == nil || s.deps.GHClient == nil {
		return accountIdentity{}
	}
	ctx, cancel := context.WithTimeout(ctx, accountIdentityLookupTimeout)
	defer cancel()
	login, id := s.deps.GHClient.AuthorIdentity(ctx)
	return githubIdentity(login, id)
}

func githubIdentity(login string, id int64) accountIdentity {
	login = strings.TrimSpace(login)
	if login == "" {
		return accountIdentity{}
	}
	out := accountIdentity{Login: login}
	if id > 0 {
		out.ID = strconv.FormatInt(id, 10)
	}
	return out
}

// claudeAccountIdentity reads the shared Claude sign-in record: the
// .claude.json in the home above the shared credentials (claudeCredPath).
func claudeAccountIdentity() accountIdentity {
	return claudeAccountIdentityIn(filepath.Dir(filepath.Dir(claudeCredPath)))
}

// claudeAccountIdentityIn reads the account Claude Code records in a home's
// .claude.json (oauthAccount): the email Claude shows as the account's
// login, and the account UUID. Nothing else in the file is read.
func claudeAccountIdentityIn(home string) accountIdentity {
	if home == "" {
		return accountIdentity{}
	}
	var data struct {
		OAuthAccount *struct {
			EmailAddress string `json:"emailAddress"`
			DisplayName  string `json:"displayName"`
			AccountUUID  string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if !readJSONFile(filepath.Join(home, ".claude.json"), &data) || data.OAuthAccount == nil {
		return accountIdentity{}
	}
	a := data.OAuthAccount
	login := firstNonEmpty(a.EmailAddress, a.DisplayName)
	if login == "" && strings.TrimSpace(a.AccountUUID) == "" {
		return accountIdentity{}
	}
	return accountIdentity{Login: login, ID: strings.TrimSpace(a.AccountUUID)}
}

// copilotAccountIdentity resolves the GitHub account behind the Copilot
// token the agents use (the same token copilotToken picks). The previous
// answer is reused while the token is unchanged.
func (s *Server) copilotAccountIdentity(prevKey string, prev accountIdentity) (string, accountIdentity) {
	token, _ := s.copilotToken()
	if token == "" {
		return "", accountIdentity{}
	}
	if prevKey == token && !prev.empty() {
		return prevKey, prev
	}
	login, id := lookupGitHubTokenIdentity(token)
	return token, githubIdentity(login, id)
}

// codexAccountIdentity reads Codex's auth.json: a ChatGPT sign-in carries an
// id_token whose claims hold the account email Codex shows and the ChatGPT
// account id; an API-key sign-in has no account login.
func codexAccountIdentity() accountIdentity {
	var data struct {
		AuthMode string  `json:"auth_mode"`
		APIKey   *string `json:"OPENAI_API_KEY"`
		Tokens   *struct {
			IDToken   string `json:"id_token"`
			AccountID string `json:"account_id"`
		} `json:"tokens"`
	}
	if !readJSONFile(codexAuthPath(), &data) {
		if accountIdentityGetenv("CODEX_API_KEY") != "" || accountIdentityGetenv("OPENAI_API_KEY") != "" {
			return accountIdentity{Method: accountMethodAPIKey}
		}
		return accountIdentity{}
	}
	if data.Tokens != nil {
		claims := jwtClaims(data.Tokens.IDToken)
		email, _ := claims["email"].(string)
		id := strings.TrimSpace(data.Tokens.AccountID)
		if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok && id == "" {
			id, _ = auth["chatgpt_account_id"].(string)
		}
		if strings.TrimSpace(email) != "" || strings.TrimSpace(id) != "" {
			return accountIdentity{Login: strings.TrimSpace(email), ID: strings.TrimSpace(id)}
		}
	}
	if strings.EqualFold(data.AuthMode, "apikey") || (data.APIKey != nil && strings.TrimSpace(*data.APIKey) != "") {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return accountIdentity{}
}

// geminiAccountIdentity reads the Gemini CLI's Google sign-in under .gemini:
// google_accounts.json names the active account,
// and oauth_creds.json's id_token carries its stable Google id (sub).
func geminiAccountIdentity() accountIdentity {
	home := accountIdentityHome()
	if home == "" {
		return accountIdentity{}
	}
	dir := filepath.Join(home, ".gemini")
	var accounts struct {
		Active string `json:"active"`
	}
	readJSONFile(filepath.Join(dir, "google_accounts.json"), &accounts)
	var creds struct {
		IDToken string `json:"id_token"`
	}
	readJSONFile(filepath.Join(dir, "oauth_creds.json"), &creds)
	claims := jwtClaims(creds.IDToken)
	email, _ := claims["email"].(string)
	sub, _ := claims["sub"].(string)
	login := firstNonEmpty(accounts.Active, email)
	if login != "" || strings.TrimSpace(sub) != "" {
		return accountIdentity{Login: login, ID: strings.TrimSpace(sub)}
	}
	if accountIdentityGetenv("GEMINI_API_KEY") != "" {
		return accountIdentity{Method: accountMethodAPIKey}
	}
	return accountIdentity{}
}

// agyAccountIdentity reads Antigravity's own sign-in
// (.gemini/antigravity-cli/antigravity-oauth-token). Only an OpenID id_token
// in it is used, for its email and stable Google id (sub); a token file that
// carries none yields nothing rather than a guess.
func agyAccountIdentity() accountIdentity {
	home := accountIdentityHome()
	if home == "" {
		return accountIdentity{}
	}
	var data map[string]any
	if !readJSONFile(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), &data) {
		return accountIdentity{}
	}
	idToken, _ := data["id_token"].(string)
	if idToken == "" {
		for _, v := range data {
			if nested, ok := v.(map[string]any); ok {
				if t, ok := nested["id_token"].(string); ok && t != "" {
					idToken = t
					break
				}
			}
		}
	}
	claims := jwtClaims(idToken)
	email, _ := claims["email"].(string)
	sub, _ := claims["sub"].(string)
	if strings.TrimSpace(email) == "" && strings.TrimSpace(sub) == "" {
		return accountIdentity{}
	}
	return accountIdentity{Login: strings.TrimSpace(email), ID: strings.TrimSpace(sub)}
}

// apiKeyIdentity reports an API-key sign-in for providers that have no
// account login (Kiro, DeepSeek). Only the key's presence is checked.
func apiKeyIdentity(env string) accountIdentity {
	if strings.TrimSpace(accountIdentityGetenv(env)) == "" {
		return accountIdentity{}
	}
	return accountIdentity{Method: accountMethodAPIKey}
}

// jwtClaims decodes a JWT's payload WITHOUT verifying it: the token is the
// CLI's own, read from its own file, and only display fields are taken from
// it. Anything malformed yields no claims.
func jwtClaims(token string) map[string]any {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return map[string]any{}
	}
	claims := map[string]any{}
	if json.Unmarshal(raw, &claims) != nil {
		return map[string]any{}
	}
	return claims
}

func readJSONFile(path string, v any) bool {
	if path == "" {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, v) == nil
}
