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
	"github.com/hivecommons/hive/crux/claude"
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
// Only a login (or display name) and a stable id ever leave this file: never
// a token, key, refresh grant or any other credential material, and no email
// beyond what the provider itself uses as the account's login.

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

// accountMethodAuthBroker marks a CLI whose sign-ins live with a credential
// broker (omp's fleet auth broker) rather than on this host: Broker names the
// broker's host, and the account itself is not known locally.
const accountMethodAuthBroker = "auth-broker"

// accountIdentity is one signed-in account: what the provider shows as the
// login (or the display name when it has no login), and its stable id.
type accountIdentity struct {
	Login  string `json:"login,omitempty"`
	ID     string `json:"id,omitempty"`
	Method string `json:"method,omitempty"`
	// Broker is the host[:port] of the credential broker holding the
	// sign-in, for method auth-broker. Never a URL: no userinfo or path.
	Broker string `json:"broker,omitempty"`
}

func (a accountIdentity) empty() bool {
	return a.Login == "" && a.ID == "" && a.Method == "" && a.Broker == ""
}

// agentAccountIdentity is one agent's identities.
type agentAccountIdentity struct {
	GitHub   *accountIdentity `json:"github,omitempty"`
	Provider string           `json:"provider,omitempty"`
	Account  *accountIdentity `json:"account,omitempty"`
	// Gateway is set for an agent routed through a model gateway (#20967).
	Gateway *gatewayIdentity `json:"gateway,omitempty"`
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
	// agents holds an agent's own provider account where its CLI keeps its
	// own sign-in record (Claude's per-agent .claude.json, agy versus the
	// Gemini CLI); other agents use their provider's account.
	agents map[string]accountIdentity
	github accountIdentity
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
	resp := accountIdentityResponse{Providers: map[string]accountIdentity{}, Agents: map[string]agentAccountIdentity{}}
	if snap == nil {
		return resp
	}
	resp.Providers = copyAccountIdentities(snap.providers)
	if !snap.github.empty() {
		g := snap.github
		resp.GitHub = &g
	}
	if s.deps == nil || s.deps.Config == nil {
		return resp
	}
	configured := s.deps.Config.Governor.Rotation.Providers
	for _, name := range s.identityAgentNames() {
		agent := s.deps.Config.Agents[name]
		a := agentAccountIdentity{GitHub: resp.GitHub}
		if provider := rotation.UsageProviderForBackend(agent.Backend, configured); provider != "" {
			a.Provider = provider
			acct, ok := snap.agents[name]
			if !ok {
				acct, ok = snap.providers[provider]
			}
			if ok && !acct.empty() {
				a.Account = &acct
			}
		} else if acct, ok := snap.agents[name]; ok {
			// A CLI backend hive does not measure: its own sign-in (#20967).
			a.Provider = identityBackend(agent.Backend)
			a.Account = &acct
		}
		a.Gateway = gatewayIdentityFor(s.deps.Config.Governor.AgentRuntimeGovernorConfig, agent.Backend, agent.Model)
		resp.Agents[name] = a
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

// invalidateAccountIdentities makes the next identity request re-resolve
// rather than wait out accountIdentityTTL, after a sign-in changed one.
func (s *Server) invalidateAccountIdentities() {
	s.accountIDs.mu.Lock()
	s.accountIDs.at = time.Time{}
	s.accountIDs.mu.Unlock()
}

func (s *Server) resolveAccountIdentities(ctx context.Context, tokenKey string, tokenID accountIdentity) (*accountIdentitySnapshot, string, accountIdentity) {
	snap := &accountIdentitySnapshot{providers: map[string]accountIdentity{}, agents: map[string]accountIdentity{}}
	// Muse has an agent-card identity, but no measured provider plan.
	if names := s.identityAgentNamesForBackend("muse"); len(names) != 0 {
		if acct := museAccountIdentity(); !acct.empty() {
			for _, name := range names {
				snap.agents[name] = acct
			}
		}
	}
	put := func(provider string, acct accountIdentity) {
		if !acct.empty() {
			snap.providers[provider] = acct
		}
	}
	// Claude: each Claude agent's own record first, then the shared one. The
	// account a dashboard sign-in recorded on the token wins over a
	// .claude.json oauthAccount naming another account (#24383).
	homes := claudeAgentHomes(s)
	shared := claude.LoadTokens(claudeCredPath)
	sharedRecorded := claudeAccountIdentity()
	sharedSignIn := claudeSignInIdentity(shared)
	claudeLead := reconcileClaudeIdentity(sharedRecorded, sharedSignIn)
	for _, name := range s.identityAgentNamesForBackend("claude") {
		signIn := claudeAgentSignIn(homes[name], shared)
		recorded := claudeAccountIdentityIn(homes[name])
		if recorded.empty() {
			recorded = sharedRecorded
		}
		if acct := reconcileClaudeIdentity(recorded, signIn); !acct.empty() {
			snap.agents[name] = acct
		}
	}
	put("anthropic", claudeLead)
	// Google: agy and the Gemini CLI keep separate sign-ins.
	agy, gemini := agyAccountIdentity(), geminiAccountIdentity()
	for _, name := range s.identityAgentNamesForBackend("agy") {
		if !agy.empty() {
			snap.agents[name] = agy
		}
	}
	for _, name := range s.identityAgentNamesForBackend("gemini") {
		// Recorded even when empty, so a Gemini agent that has no account
		// never falls back to the google provider, which is agy's account.
		snap.agents[name] = gemini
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
	s.resolveCLIBackendIdentities(snap)
	snap.github = s.githubAuthorIdentity(ctx)
	return snap, tokenKey, tokenID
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
	isClaude := map[string]bool{}
	for _, name := range s.identityAgentNamesForBackend("claude") {
		isClaude[name] = true
	}
	for _, p := range s.deps.AgentMgr.ClaudeCredentialCandidatePaths() {
		home := filepath.Dir(filepath.Dir(p))
		if name := filepath.Base(home); isClaude[name] {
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

// claudeSignInIdentity is the account a dashboard sign-in recorded on a
// token (hiveSignInAccount): its email (or display name) and account UUID.
// Empty when the token carries no such record, as one Claude Code rewrote.
func claudeSignInIdentity(tokens *claude.OAuthTokens) accountIdentity {
	if tokens == nil || tokens.SignInAccount == nil {
		return accountIdentity{}
	}
	a := tokens.SignInAccount
	id := strings.TrimSpace(a.AccountUUID)
	if id == "" {
		return accountIdentity{}
	}
	return accountIdentity{Login: firstNonEmpty(strings.TrimSpace(a.EmailAddress), strings.TrimSpace(a.DisplayName)), ID: id}
}

// claudeAgentSignIn is the dashboard sign-in behind the token an agent runs
// with: its own credentials file when that records one, else the shared
// sign-in, unless the agent's file holds a different token than the shared
// one (a private credential whose account is not known here).
func claudeAgentSignIn(home string, shared *claude.OAuthTokens) accountIdentity {
	if home == "" {
		return claudeSignInIdentity(shared)
	}
	own := claude.LoadTokens(filepath.Join(home, ".claude", ".credentials.json"))
	if own == nil {
		return claudeSignInIdentity(shared)
	}
	if acct := claudeSignInIdentity(own); !acct.empty() {
		return acct
	}
	if shared != nil && own.AccessToken == shared.AccessToken {
		return claudeSignInIdentity(shared)
	}
	return accountIdentity{}
}

// reconcileClaudeIdentity makes the token the source of truth for which
// Claude account is signed in. Claude Code's oauthAccount record is kept
// when it names the token's account (it may carry the email the sign-in
// record lacks); when it names another account, or none, the sign-in's
// account is shown instead, so a switched sign-in never shows the old email.
func reconcileClaudeIdentity(recorded, signIn accountIdentity) accountIdentity {
	if signIn.ID == "" {
		return recorded
	}
	if recorded.ID == signIn.ID {
		if recorded.Login == "" {
			recorded.Login = signIn.Login
		}
		return recorded
	}
	return signIn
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

// Gemini CLI auth types (settings.json security.auth.selectedType), as
// defined by gemini-cli 0.71's AuthType.
const (
	geminiAuthLoginWithGoogle = "oauth-personal"
	geminiAuthAPIKey          = "gemini-api-key"
	geminiAuthVertexAI        = "vertex-ai"
	// geminiAuthUnparsed is not a CLI auth type: settings.json exists but is
	// not plain JSON (gemini-cli accepts comments in it). It may name any
	// auth type, so no account is shown rather than a guessed one.
	geminiAuthUnparsed = "unparsed-settings"
)

// geminiAuthType is the sign-in method the Gemini CLI uses, as the CLI picks
// it: the selectedType saved in the user settings.json, else the one its
// environment implies (GOOGLE_GENAI_USE_GCA, GOOGLE_GENAI_USE_VERTEXAI,
// GOOGLE_GEMINI_BASE_URL, GEMINI_API_KEY, in that order). Other auth types
// (gateway, Cloud Shell, compute ADC) are returned as named. "" when neither
// names one; geminiAuthUnparsed when settings.json exists but does not parse.
func geminiAuthType(dir string) string {
	var settings struct {
		Security struct {
			Auth struct {
				SelectedType string `json:"selectedType"`
			} `json:"auth"`
		} `json:"security"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		if json.Unmarshal(b, &settings) != nil {
			return geminiAuthUnparsed
		}
		if t := strings.TrimSpace(settings.Security.Auth.SelectedType); t != "" {
			return t
		}
	}
	switch {
	case accountIdentityGetenv("GOOGLE_GENAI_USE_GCA") == "true":
		return geminiAuthLoginWithGoogle
	case accountIdentityGetenv("GOOGLE_GENAI_USE_VERTEXAI") == "true":
		return geminiAuthVertexAI
	case accountIdentityGetenv("GOOGLE_GEMINI_BASE_URL") != "":
		return "gateway"
	case accountIdentityGetenv("GEMINI_API_KEY") != "":
		return geminiAuthAPIKey
	}
	return ""
}

// geminiAccountIdentity reads the Gemini CLI's sign-in under .gemini, for the
// auth type the CLI actually uses (geminiAuthType), so a Google account left
// in google_accounts.json is not shown for an agent that now runs on a key.
// A Google sign-in: google_accounts.json names the active account, and an
// oauth_creds.json id_token, when the CLI still keeps one there, carries its
// stable Google id (sub). A Gemini API key (env or the CLI's stored key) and
// a Vertex AI express-mode key (GOOGLE_API_KEY) have no account login.
// Vertex AI through application default credentials and the other auth
// types have no local account record and show nothing.
func geminiAccountIdentity() accountIdentity {
	home := accountIdentityHome()
	if home == "" {
		return accountIdentity{}
	}
	dir := filepath.Join(home, ".gemini")
	switch geminiAuthType(dir) {
	case geminiAuthAPIKey:
		return accountIdentity{Method: accountMethodAPIKey}
	case geminiAuthVertexAI:
		return apiKeyIdentity("GOOGLE_API_KEY")
	case geminiAuthLoginWithGoogle, "":
	default:
		return accountIdentity{}
	}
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
