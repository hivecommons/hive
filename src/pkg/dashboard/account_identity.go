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
	GitHub   *accountIdentity `json:"github,omitempty"`
	Provider string           `json:"provider,omitempty"`
	Account  *accountIdentity `json:"account,omitempty"`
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
	providers map[string]accountIdentity
	github    accountIdentity
	tokenKey  string
	tokenID   accountIdentity
}

// Seams so tests never read the host's credentials or reach GitHub.
var (
	lookupGitHubTokenIdentity = crux.GitHubTokenIdentity
	accountIdentityNow        = time.Now
	accountIdentityGetenv     = os.Getenv
	// accountIdentityHome is the shared CLI home whose credential files the
	// agents' CLIs share (the per-agent homes bridge to it).
	accountIdentityHome = func() string { return rotation.SharedCLIHomeDir() }
	// codexAuthPath is the auth.json the Codex usage probe reads.
	codexAuthPath = func() string { return rotation.CodexAuthFilePath() }
)

func (s *Server) handleAgentsIdentity(w http.ResponseWriter, r *http.Request) {
	if !viewerHasWriteAccess(r) {
		// No placeholder: the identity is simply absent.
		jsonResponse(w, struct{}{})
		return
	}
	jsonResponse(w, s.accountIdentities(r.Context()))
}

func (s *Server) accountIdentities(ctx context.Context) accountIdentityResponse {
	providers, gh := s.cachedAccountIdentities(ctx)
	resp := accountIdentityResponse{Providers: providers, Agents: map[string]agentAccountIdentity{}}
	if !gh.empty() {
		g := gh
		resp.GitHub = &g
	}
	if s.deps == nil || s.deps.Config == nil {
		return resp
	}
	configured := s.deps.Config.Governor.Rotation.Providers
	names := make([]string, 0, len(s.deps.Config.Agents))
	for name := range s.deps.Config.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent := s.deps.Config.Agents[name]
		a := agentAccountIdentity{GitHub: resp.GitHub}
		if provider := rotation.UsageProviderForBackend(agent.Backend, configured); provider != "" {
			a.Provider = provider
			if acct, ok := providers[provider]; ok {
				acct := acct
				a.Account = &acct
			}
		}
		resp.Agents[name] = a
	}
	return resp
}

// cachedAccountIdentities returns every provider account the hive is signed
// in with plus the GitHub author identity, re-resolved at most once per
// accountIdentityTTL.
func (s *Server) cachedAccountIdentities(ctx context.Context) (map[string]accountIdentity, accountIdentity) {
	c := &s.accountIDs
	c.mu.Lock()
	defer c.mu.Unlock()
	now := accountIdentityNow()
	if c.providers != nil && now.Sub(c.at) < accountIdentityTTL {
		return copyAccountIdentities(c.providers), c.github
	}
	providers := map[string]accountIdentity{}
	for provider, resolve := range providerAccountResolvers {
		if acct := resolve(s, c); !acct.empty() {
			providers[provider] = acct
		}
	}
	c.providers = providers
	c.github = s.githubAuthorIdentity(ctx)
	c.at = now
	return copyAccountIdentities(providers), c.github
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

// providerAccountResolvers maps each usage provider (rotation's provider ids,
// the same ones the usage gauge rows use) to how its signed-in account is
// read. Every provider hive measures is listed; one signed in with an API key
// reports method "api-key" and no login.
var providerAccountResolvers = map[string]func(*Server, *accountIdentityCache) accountIdentity{
	"anthropic": func(*Server, *accountIdentityCache) accountIdentity { return claudeAccountIdentity() },
	"github":    copilotAccountIdentity,
	"openai":    func(*Server, *accountIdentityCache) accountIdentity { return codexAccountIdentity() },
	"google":    func(*Server, *accountIdentityCache) accountIdentity { return geminiAccountIdentity() },
	"aws-kiro":  func(*Server, *accountIdentityCache) accountIdentity { return apiKeyIdentity("KIRO_API_KEY") },
	"deepseek":  func(*Server, *accountIdentityCache) accountIdentity { return apiKeyIdentity("DEEPSEEK_API_KEY") },
}

// claudeAccountIdentity reads the account Claude Code records next to its
// credentials (.claude.json's oauthAccount): the email Claude shows as the
// account's login, and the account UUID. With CLAUDE_CONFIG_DIR the file sits
// in that directory; otherwise in the home directory above .claude/.
func claudeAccountIdentity() accountIdentity {
	dir := filepath.Dir(claudeCredPath)
	for _, p := range []string{filepath.Join(dir, ".claude.json"), filepath.Join(filepath.Dir(dir), ".claude.json")} {
		var data struct {
			OAuthAccount *struct {
				EmailAddress string `json:"emailAddress"`
				DisplayName  string `json:"displayName"`
				AccountUUID  string `json:"accountUuid"`
			} `json:"oauthAccount"`
		}
		if !readJSONFile(p, &data) || data.OAuthAccount == nil {
			continue
		}
		a := data.OAuthAccount
		login := firstNonEmpty(a.EmailAddress, a.DisplayName)
		if login == "" && a.AccountUUID == "" {
			continue
		}
		return accountIdentity{Login: login, ID: strings.TrimSpace(a.AccountUUID)}
	}
	return accountIdentity{}
}

// copilotAccountIdentity resolves the GitHub account behind the Copilot
// token the agents use (the same token copilotToken picks), cached per token.
func copilotAccountIdentity(s *Server, c *accountIdentityCache) accountIdentity {
	token, _ := s.copilotToken()
	if token == "" {
		return accountIdentity{}
	}
	if c.tokenKey == token && !c.tokenID.empty() {
		return c.tokenID
	}
	login, id := lookupGitHubTokenIdentity(token)
	c.tokenKey, c.tokenID = token, githubIdentity(login, id)
	return c.tokenID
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

// geminiAccountIdentity reads the Google sign-in the Gemini and Antigravity
// CLIs share under .gemini: google_accounts.json names the active account,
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
