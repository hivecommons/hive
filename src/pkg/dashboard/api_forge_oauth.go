package dashboard

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// GitLab and Gitea dashboard sign-in (hivecommons/hive#22087), the non-GitHub
// analogue of the GitHub device flow in api_auth.go. Neither forge offers a
// device flow, so this is a standard authorization-code redirect: start sends
// the browser to the forge's authorize endpoint with a single-use state, the
// callback exchanges the code for a token, resolves the contributor's forge
// identity, and mints the same per-user session the GitHub flow does.
//
// The login is identity-only, like the GitHub device flow (issue #1927): the
// access token proves who signed in and is then discarded. It is never
// persisted, stored on the session, or installed as a hive write identity.
//
// Login config leaves (named by full hive.yaml path):
//
//	gitlab.oauth_client_id        - the GitLab OAuth application's client id
//	gitlab.oauth_client_secret_env (default GITLAB_OAUTH_CLIENT_SECRET) - the
//	    env var holding that application's client secret
//	gitea.oauth_client_id         - the Gitea OAuth application's client id
//	gitea.oauth_client_secret_env (default GITEA_OAUTH_CLIENT_SECRET) - the
//	    env var holding that application's client secret
//
// A hive offers its forge's login only when project.forge selects that forge
// and its client id is configured; every other hive serves the unchanged
// GitHub (or hub) sign-in page.
const (
	// gitlabAuthStartPath begins the GitLab sign-in redirect.
	gitlabAuthStartPath = "/api/forge-auth/gitlab/start"
	// gitlabAuthCallbackPath is the PUBLIC path GitLab redirects the browser
	// back to with the authorization code. The single-use state in the query
	// is the credential, verified server-side before anything is minted.
	gitlabAuthCallbackPath = "/api/forge-auth/gitlab/callback"
	// giteaAuthStartPath begins the Gitea sign-in redirect.
	giteaAuthStartPath = "/api/forge-auth/gitea/start"
	// giteaAuthCallbackPath is the PUBLIC Gitea OAuth return.
	giteaAuthCallbackPath = "/api/forge-auth/gitea/callback"

	// forgeOAuthStateTTL bounds how long a sign-in state may sit pending
	// before its callback is refused.
	forgeOAuthStateTTL = 10 * time.Minute
	// forgeOAuthHTTPTimeout bounds the code exchange and the identity read.
	forgeOAuthHTTPTimeout = 15 * time.Second
)

// forgeOAuthHTTPClient is shared by both forges' token and user calls.
var forgeOAuthHTTPClient = &http.Client{Timeout: forgeOAuthHTTPTimeout}

// forgeOAuthFlow is one pending sign-in: the forge it was started for, the
// same-origin return path to land on afterwards, and when the single-use
// state expires.
type forgeOAuthFlow struct {
	Kind      string
	Next      string
	ExpiresAt time.Time
}

func (s *Server) registerForgeOAuthRoutes() {
	s.mux.HandleFunc("GET "+gitlabAuthStartPath, s.handleForgeOAuthStart(config.ForgeGitLab))
	s.mux.HandleFunc("GET "+gitlabAuthCallbackPath, s.handleForgeOAuthCallback(config.ForgeGitLab))
	s.mux.HandleFunc("GET "+giteaAuthStartPath, s.handleForgeOAuthStart(config.ForgeGitea))
	s.mux.HandleFunc("GET "+giteaAuthCallbackPath, s.handleForgeOAuthCallback(config.ForgeGitea))
}

// forgeSignInProvider reports which non-GitHub forge's login this hive
// offers: its project.forge with a configured OAuth client id. "" means none,
// and the sign-in page keeps its GitHub (or hub) behaviour.
func (s *Server) forgeSignInProvider() string {
	if s.deps == nil || s.deps.Config == nil {
		return ""
	}
	cfg := s.deps.Config
	switch cfg.Project.ForgeKind() {
	case config.ForgeGitLab:
		if strings.TrimSpace(cfg.GitLab.OAuthClientID) != "" {
			return config.ForgeGitLab
		}
	case config.ForgeGitea:
		if strings.TrimSpace(cfg.Gitea.OAuthClientID) != "" && strings.TrimSpace(cfg.Gitea.InstanceURL()) != "" {
			return config.ForgeGitea
		}
	}
	return ""
}

// forgeOAuthClient returns the client id, client secret and instance root
// for kind's OAuth application, or ok=false when the login is not configured
// (no client id, no secret, or no instance URL).
func (s *Server) forgeOAuthClient(kind string) (clientID, clientSecret, baseURL string, ok bool) {
	if s.deps == nil || s.deps.Config == nil {
		return "", "", "", false
	}
	cfg := s.deps.Config
	switch kind {
	case config.ForgeGitLab:
		clientID = strings.TrimSpace(cfg.GitLab.OAuthClientID)
		clientSecret = cfg.GitLab.OAuthClientSecret()
		baseURL = strings.TrimRight(cfg.GitLab.InstanceURL(), "/")
	case config.ForgeGitea:
		clientID = strings.TrimSpace(cfg.Gitea.OAuthClientID)
		clientSecret = cfg.Gitea.OAuthClientSecret()
		baseURL = strings.TrimRight(cfg.Gitea.InstanceURL(), "/")
	default:
		return "", "", "", false
	}
	return clientID, clientSecret, baseURL, clientID != "" && clientSecret != "" && baseURL != ""
}

// forgeOAuthCallbackPathFor is kind's public callback path.
func forgeOAuthCallbackPathFor(kind string) string {
	if kind == config.ForgeGitea {
		return giteaAuthCallbackPath
	}
	return gitlabAuthCallbackPath
}

// handleForgeOAuthStart sends the browser to the forge's authorize endpoint.
// The state is a fresh 128-bit secret stored server-side with the flow; a
// callback without it, or with an unknown, expired, replayed or wrong-forge
// state, gets nothing.
func (s *Server) handleForgeOAuthStart(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		clientID, _, baseURL, ok := s.forgeOAuthClient(kind)
		if !ok {
			jsonError(w, "forge sign-in is not configured on this hive (set "+kind+" OAuth client id and secret)", http.StatusServiceUnavailable)
			return
		}
		state, err := newForgeOAuthState()
		if err != nil {
			jsonError(w, "failed to start sign-in", http.StatusInternalServerError)
			return
		}
		next := r.URL.Query().Get("next")
		if !isSafeLocalNext(next) {
			next = ""
		}
		s.rememberForgeOAuthFlow(kind, state, next)
		s.auditFromRequest(r, "forge_auth_start", auditDetail("forge", kind), "")
		http.Redirect(w, r, forgeAuthorizeURL(kind, baseURL, clientID, s.forgeOAuthCallbackURL(r, kind), state), http.StatusFound)
	}
}

// handleForgeOAuthCallback is the PUBLIC OAuth return. It consumes the
// single-use state, exchanges the code, resolves the contributor's identity,
// enforces the local allowlist, and mints the per-user session. Any failure
// terminates with an explanatory page, never a redirect back into the flow.
func (s *Server) handleForgeOAuthCallback(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		code := strings.TrimSpace(q.Get("code"))
		state := strings.TrimSpace(q.Get("state"))
		clientID, clientSecret, baseURL, ok := s.forgeOAuthClient(kind)
		if code == "" || state == "" || !ok {
			writeForgeLoginError(w, r, http.StatusBadRequest, "FORGE_LOGIN_BAD_REQUEST",
				"This sign-in link is incomplete, or the hive's "+kind+" sign-in is not configured.",
				"Go back to the dashboard and start the sign-in again.")
			return
		}
		flow, valid := s.consumeForgeOAuthFlow(kind, state)
		if !valid {
			writeForgeLoginError(w, r, http.StatusUnauthorized, "FORGE_LOGIN_STATE_REJECTED",
				"The sign-in state was rejected: it is expired, already used, or was issued for a different flow.",
				"Go back to the dashboard and start the sign-in again.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), forgeOAuthHTTPTimeout)
		defer cancel()
		username, _, err := forgeOAuthIdentity(ctx, kind, baseURL, clientID, clientSecret, code, s.forgeOAuthCallbackURL(r, kind))
		if err != nil || username == "" {
			s.forgeLoginLog().Warn("forge login failed", "forge", kind, "error", errString(err))
			s.audit.Log("unknown", "login_error", auditDetail("reason", "could not verify "+kind+" identity", "forge", kind), "")
			writeForgeLoginError(w, r, http.StatusUnauthorized, "FORGE_LOGIN_IDENTITY_FAILED",
				"The hive could not verify your "+kind+" identity.",
				"Retry the sign-in; if it persists, ask the hive operator to check the "+kind+" OAuth application.")
			return
		}

		// Per-hive authorization, the same rule the GitHub device flow
		// enforces: on a direct-route spoke only allowlisted users get a
		// session, and the role comes from the local allowlist.
		role := config.RoleOwner
		if s.directRouteAuthzEnabled() {
			resolvedRole, authorized := s.deps.Config.Dashboard.AuthorizedRole(username)
			if !authorized {
				s.forgeLoginLog().Warn("forge login rejected: user not authorized for this hive", "username", username, "forge", kind)
				s.audit.Log(username, "login_denied", auditDetail("reason", "not authorized for this hive", "forge", kind), "")
				writeForgeLoginError(w, r, http.StatusForbidden, "FORGE_LOGIN_NOT_AUTHORIZED",
					"Your "+kind+" account ("+username+") is not authorized to access this hive.",
					"Contact the hive owner to request access.")
				return
			}
			role = resolvedRole
		}
		sid := s.createUserSession(username, role)
		if sid == "" {
			writeForgeLoginError(w, r, http.StatusInternalServerError, "FORGE_LOGIN_SESSION_FAILED",
				"The hive could not create a login session for you.",
				"Retry in a moment; if it persists, ask the hive operator to check the dashboard logs.")
			return
		}
		setSessionCookie(w, r, sid)
		s.setTerminalAssertionCookie(w, r, username, role)
		s.forgeLoginLog().Info("user authenticated via forge oauth", "username", username, "role", role, "forge", kind)
		s.audit.Log(username, "login", auditDetail("method", kind+" oauth", "role", role), "")
		target := "/"
		if isSafeLocalNext(flow.Next) {
			target = flow.Next
		}
		http.Redirect(w, r, target, http.StatusFound)
	}
}

// forgeOAuthCallbackURL builds THIS hive's redirect_uri from an allowlisted
// own origin (see oauthPublicOrigin); it never accepts a client-supplied
// origin, so a code can only be redeemed back to this server.
func (s *Server) forgeOAuthCallbackURL(r *http.Request, kind string) string {
	return s.oauthPublicOrigin(r) + forgeOAuthCallbackPathFor(kind)
}

// forgeSignInPage renders the sign-in page a GitLab or Gitea hive serves
// instead of the GitHub device-flow page: one button to the forge's authorize
// redirect. It carries no script and no secret; the start handler mints the
// state. startURL already carries a validated ?next= return path when the
// browser arrived on a deep link.
func forgeSignInPage(forge, logo, startURL string) string {
	return `<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
` + dashboardRobotsMetaTag + `
<title>Hive Sign In</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;
  background:#0f172a;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh}
.card{background:#1e293b;border-radius:12px;padding:40px;max-width:420px;width:90%;text-align:center;
  box-shadow:0 4px 24px rgba(0,0,0,.4)}
h1{font-size:1.5rem;margin-bottom:8px;color:#f8fafc}
.subtitle{color:#94a3b8;margin-bottom:28px;font-size:.9rem}
.logo{font-size:2.5rem;margin-bottom:16px}
.btn{display:block;background:#238636;color:#fff;padding:12px 24px;border-radius:8px;font-size:1rem;
  font-weight:600;text-decoration:none}
.btn:hover{background:#2ea043}
</style></head><body>
<div class="card">
  <div class="logo">` + logo + `</div>
  <h1>Hive</h1>
  <p class="subtitle">Sign in with your ` + forge + ` identity to access this dashboard</p>
  <a class="btn" href="` + html.EscapeString(startURL) + `">Sign in with ` + html.EscapeString(forge) + `</a>
</div>
</body></html>`
}

// forgeSignInPageFor is the sign-in page a hive whose project.forge is
// kind serves: forgeSignInPage pointed at the start route, with a validated
// deep-link return path attached when next is a safe local path.
func forgeSignInPageFor(kind, next string) string {
	forge, logo, start := "GitLab", "&#129418;", gitlabAuthStartPath
	if kind == config.ForgeGitea {
		forge, logo, start = "Gitea", "&#9935;", giteaAuthStartPath
	}
	startURL := start
	if isSafeLocalNext(next) {
		startURL = start + "?next=" + url.QueryEscape(next)
	}
	return forgeSignInPage(forge, logo, startURL)
}

// rememberForgeOAuthFlow stores a pending state, dropping expired ones so a
// idle browser cannot grow the map without bound.
func (s *Server) rememberForgeOAuthFlow(kind, state, next string) {
	s.forgeOAuthMu.Lock()
	defer s.forgeOAuthMu.Unlock()
	if s.forgeOAuthFlows == nil {
		s.forgeOAuthFlows = make(map[string]forgeOAuthFlow)
	}
	now := time.Now()
	for k, f := range s.forgeOAuthFlows {
		if now.After(f.ExpiresAt) {
			delete(s.forgeOAuthFlows, k)
		}
	}
	s.forgeOAuthFlows[state] = forgeOAuthFlow{Kind: kind, Next: next, ExpiresAt: now.Add(forgeOAuthStateTTL)}
}

// consumeForgeOAuthFlow removes and returns the flow a state names. False
// when the state is unknown, expired, or was issued for another forge.
func (s *Server) consumeForgeOAuthFlow(kind, state string) (forgeOAuthFlow, bool) {
	s.forgeOAuthMu.Lock()
	defer s.forgeOAuthMu.Unlock()
	flow, ok := s.forgeOAuthFlows[state]
	if ok {
		delete(s.forgeOAuthFlows, state)
	}
	if !ok || time.Now().After(flow.ExpiresAt) || flow.Kind != kind {
		return forgeOAuthFlow{}, false
	}
	return flow, true
}

// newForgeOAuthState mints the opaque per-flow secret, like newDeviceFlowID.
func newForgeOAuthState() (string, error) {
	buf := make([]byte, 16)
	if _, err := cryptorand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// forgeAuthorizeURL builds the forge's authorize endpoint URL.
func forgeAuthorizeURL(kind, baseURL, clientID, redirectURI, state string) string {
	v := url.Values{}
	v.Set("client_id", clientID)
	v.Set("redirect_uri", redirectURI)
	v.Set("response_type", "code")
	v.Set("state", state)
	if kind == config.ForgeGitLab {
		v.Set("scope", "read_user")
		return baseURL + "/oauth/authorize?" + v.Encode()
	}
	return baseURL + "/login/oauth/authorize?" + v.Encode()
}

// forgeOAuthIdentity exchanges the authorization code for an access token,
// resolves the signed-in user, and returns the login and avatar URL. The
// token is used for this one read and then dropped.
func forgeOAuthIdentity(ctx context.Context, kind, baseURL, clientID, clientSecret, code, redirectURI string) (username, avatarURL string, err error) {
	token, err := forgeOAuthExchange(ctx, kind, baseURL, clientID, clientSecret, code, redirectURI)
	if err != nil {
		return "", "", err
	}
	userURL := baseURL + "/api/v4/user"
	authHeader := "Bearer " + token
	if kind == config.ForgeGitea {
		userURL = baseURL + "/api/v1/user"
		authHeader = "token " + token
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Accept", "application/json")
	resp, err := forgeOAuthHTTPClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("forge user endpoint returned %s", resp.Status)
	}
	var user struct {
		Username  string `json:"username"`
		Login     string `json:"login"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, forgeWebhookMaxBodyBytes)).Decode(&user); err != nil {
		return "", "", err
	}
	if kind == config.ForgeGitea {
		return strings.TrimSpace(user.Login), strings.TrimSpace(user.AvatarURL), nil
	}
	return strings.TrimSpace(user.Username), strings.TrimSpace(user.AvatarURL), nil
}

// forgeOAuthExchange redeems the authorization code at the forge's token
// endpoint. Both forges take a form POST and answer JSON.
func forgeOAuthExchange(ctx context.Context, kind, baseURL, clientID, clientSecret, code, redirectURI string) (string, error) {
	tokenURL := baseURL + "/oauth/token"
	if kind == config.ForgeGitea {
		tokenURL = baseURL + "/login/oauth/access_token"
	}
	v := url.Values{}
	v.Set("grant_type", "authorization_code")
	v.Set("code", code)
	v.Set("redirect_uri", redirectURI)
	v.Set("client_id", clientID)
	v.Set("client_secret", clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(v.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := forgeOAuthHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("forge token endpoint returned %s", resp.Status)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, forgeWebhookMaxBodyBytes)).Decode(&tok); err != nil {
		return "", err
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return "", fmt.Errorf("forge token endpoint returned no access token")
	}
	return tok.AccessToken, nil
}

// errString renders err for a log line, nil-safe.
func errString(err error) string {
	if err == nil {
		return "no identity"
	}
	return err.Error()
}

// forgeLoginLog is the logger the OAuth path writes to, nil-safe.
func (s *Server) forgeLoginLog() *slog.Logger {
	if s.deps != nil && s.deps.Logger != nil {
		return s.deps.Logger
	}
	return s.webhookLogger()
}

// writeForgeLoginError terminates a failed forge sign-in with a
// self-contained page that says what failed and what to do, the OAuth
// analogue of writeSSOError. A failed sign-in must never redirect back into
// the flow, and must not be cached.
func writeForgeLoginError(w http.ResponseWriter, r *http.Request, status int, code, what, action string) {
	clearSessionCookie(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, forgeLoginErrorPage, html.EscapeString(code), html.EscapeString(what), html.EscapeString(action))
}

// forgeLoginErrorPage is the terminal shell for a failed forge sign-in.
// Format verbs in order: %[1]s error code, %[2]s what happened, %[3]s what
// to do.
const forgeLoginErrorPage = `<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign-in failed - Hive</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;background:#0d1117;color:#e6edf3;display:flex;justify-content:center;align-items:center;min-height:100vh;padding:24px}
.card{background:#161b22;border:1px solid #30363d;border-radius:12px;padding:40px;max-width:560px}
h1{font-size:1.5rem;margin-bottom:16px}
p{color:#8b949e;line-height:1.6;margin-bottom:16px}
.action{color:#e6edf3}
code{background:#0d1117;border:1px solid #30363d;border-radius:6px;padding:2px 8px;font-size:0.8rem;color:#f0883e}
.btn{display:inline-block;padding:10px 20px;border-radius:8px;text-decoration:none;font-weight:600;font-size:0.9rem;margin-top:16px;background:#238636;color:#fff}
</style></head><body>
<div class="card">
<h1>Sign-in didn't complete</h1>
<p>%[2]s</p>
<p class="action">%[3]s</p>
<p>Error code: <code>%[1]s</code></p>
<a class="btn" href="/">Back to the dashboard</a>
</div>
</body></html>`
