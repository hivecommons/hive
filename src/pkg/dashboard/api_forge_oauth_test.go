package dashboard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// newGitLabOAuthStub stands in for a GitLab instance: it answers the token
// exchange and the identity read, recording the calls it served.
func newGitLabOAuthStub(t *testing.T, username string) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth/token":
			if err := r.ParseForm(); err != nil || r.Form.Get("code") != "good-code" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"user-token","token_type":"bearer"}`))
		case "/api/v4/user":
			if r.Header.Get("Authorization") != "Bearer user-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"username":"` + username + `","avatar_url":"https://gitlab.example.com/a.png"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func newForgeOAuthTestServer(t *testing.T, cfg *config.Config) *Server {
	t.Helper()
	s := newTestServer()
	s.deps = &Dependencies{Config: cfg, Logger: s.logger}
	return s
}

func gitLabOAuthConfig(instance string) *config.Config {
	cfg := &config.Config{}
	cfg.Project.Forge = config.ForgeGitLab
	cfg.GitLab.URL = instance
	cfg.GitLab.OAuthClientID = "client-id"
	cfg.Dashboard.AuthorizedUsers = []string{"alice"}
	return cfg
}

// The start route sends the browser to the forge's authorize endpoint with a
// single-use state, and refuses when the login is not configured.
func TestForgeOAuthStartRedirects(t *testing.T) {
	t.Setenv(config.DefaultGitLabOAuthSecretEnv, "client-secret")
	s := newForgeOAuthTestServer(t, gitLabOAuthConfig("https://gitlab.example.com"))

	rec := httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath, nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Host != "gitlab.example.com" || loc.Path != "/oauth/authorize" {
		t.Fatalf("authorize location = %q", rec.Header().Get("Location"))
	}
	q := loc.Query()
	if q.Get("client_id") != "client-id" || q.Get("response_type") != "code" || q.Get("state") == "" {
		t.Fatalf("authorize query = %v", q)
	}
	if !strings.HasPrefix(q.Get("redirect_uri"), "http") || !strings.HasSuffix(q.Get("redirect_uri"), gitlabAuthCallbackPath) {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	s.forgeOAuthMu.Lock()
	pending := len(s.forgeOAuthFlows)
	s.forgeOAuthMu.Unlock()
	if pending != 1 {
		t.Fatalf("pending flows = %d, want 1", pending)
	}

	// A deep-link return path rides through the state, anything unsafe is
	// dropped.
	rec = httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath+"?next=/snapshot/x", nil))
	loc, _ = url.Parse(rec.Header().Get("Location"))
	if got := loc.Query().Get("state"); got == "" {
		t.Fatal("second start minted no state")
	}
	s.forgeOAuthMu.Lock()
	pending = len(s.forgeOAuthFlows)
	s.forgeOAuthMu.Unlock()
	if pending != 2 {
		t.Fatalf("pending flows = %d, want 2", pending)
	}
}

func TestForgeOAuthStartRefusesUnconfigured(t *testing.T) {
	s := newForgeOAuthTestServer(t, &config.Config{})
	for _, kind := range []string{config.ForgeGitLab, config.ForgeGitea} {
		rec := httptest.NewRecorder()
		s.handleForgeOAuthStart(kind)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s start: status = %d, want 503", kind, rec.Code)
		}
	}
}

// The callback must present the single-use state the start route minted: an
// unknown, replayed or wrong-forge state gets nothing.
func TestForgeOAuthCallbackRejectsBadState(t *testing.T) {
	t.Setenv(config.DefaultGitLabOAuthSecretEnv, "client-secret")
	stub, calls := newGitLabOAuthStub(t, "alice")
	s := newForgeOAuthTestServer(t, gitLabOAuthConfig(stub.URL))

	get := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.handleForgeOAuthCallback(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	for _, target := range []string{
		gitlabAuthCallbackPath,
		gitlabAuthCallbackPath + "?code=good-code",
		gitlabAuthCallbackPath + "?state=unknown",
		gitlabAuthCallbackPath + "?code=good-code&state=unknown",
	} {
		if rec := get(target); rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 400/401", target, rec.Code)
		}
	}

	// A real state, consumed twice: the first callback succeeds, the replay
	// is refused.
	rec := httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath, nil))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	state := loc.Query().Get("state")
	target := gitlabAuthCallbackPath + "?code=good-code&state=" + url.QueryEscape(state)
	if rec := get(target); rec.Code != http.StatusFound {
		t.Fatalf("first callback: status = %d, want 302: %s", rec.Code, rec.Body.String())
	}
	if rec := get(target); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed state: status = %d, want 401", rec.Code)
	}
	if len(*calls) == 0 {
		t.Fatal("the stub instance was never consulted")
	}
}

// The full happy path: exchange, identity, allowlist, session cookie.
func TestForgeOAuthCallbackFullFlow(t *testing.T) {
	t.Setenv(config.DefaultGitLabOAuthSecretEnv, "client-secret")
	stub, calls := newGitLabOAuthStub(t, "alice")
	s := newForgeOAuthTestServer(t, gitLabOAuthConfig(stub.URL))

	rec := httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath, nil))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	state := loc.Query().Get("state")

	rec = httptest.NewRecorder()
	s.handleForgeOAuthCallback(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet,
		gitlabAuthCallbackPath+"?code=good-code&state="+url.QueryEscape(state), nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302: %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Fatalf("landing = %q, want /", loc)
	}
	var sessionCookie bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value != "" {
			sessionCookie = true
		}
	}
	if !sessionCookie {
		t.Fatal("no session cookie was set on the callback")
	}
	joined := strings.Join(*calls, ",")
	if !strings.Contains(joined, "/oauth/token") || !strings.Contains(joined, "/api/v4/user") {
		t.Fatalf("stub calls = %v, want the token exchange and the identity read", *calls)
	}
}

// A user not on the hive's allowlist is refused before any session is minted.
func TestForgeOAuthCallbackRejectsUnapprovedUser(t *testing.T) {
	t.Setenv(config.DefaultGitLabOAuthSecretEnv, "client-secret")
	stub, _ := newGitLabOAuthStub(t, "mallory")
	s := newForgeOAuthTestServer(t, gitLabOAuthConfig(stub.URL))

	rec := httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet, gitlabAuthStartPath, nil))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	state := loc.Query().Get("state")

	rec = httptest.NewRecorder()
	s.handleForgeOAuthCallback(config.ForgeGitLab)(rec, httptest.NewRequest(http.MethodGet,
		gitlabAuthCallbackPath+"?code=good-code&state="+url.QueryEscape(state), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "FORGE_LOGIN_NOT_AUTHORIZED") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// A Gitea hive exchanges against the Gitea endpoints and signs its identity
// read with the token header style Gitea expects.
func TestGiteaOAuthFlow(t *testing.T) {
	t.Setenv(config.DefaultGiteaOAuthSecretEnv, "client-secret")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_, _ = w.Write([]byte(`{"access_token":"gitea-token"}`))
		case "/api/v1/user":
			if r.Header.Get("Authorization") != "token gitea-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"login":"alice","avatar_url":"https://gitea.example.com/a.png"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &config.Config{}
	cfg.Project.Forge = config.ForgeGitea
	cfg.Gitea.URL = srv.URL
	cfg.Gitea.OAuthClientID = "client-id"
	cfg.Dashboard.AuthorizedUsers = []string{"alice"}
	s := newForgeOAuthTestServer(t, cfg)

	rec := httptest.NewRecorder()
	s.handleForgeOAuthStart(config.ForgeGitea)(rec, httptest.NewRequest(http.MethodGet, giteaAuthStartPath, nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("start status = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || !strings.HasSuffix(loc.Path, "/login/oauth/authorize") {
		t.Fatalf("authorize location = %q", rec.Header().Get("Location"))
	}
	state := loc.Query().Get("state")

	rec = httptest.NewRecorder()
	s.handleForgeOAuthCallback(config.ForgeGitea)(rec, httptest.NewRequest(http.MethodGet,
		giteaAuthCallbackPath+"?code=good-code&state="+url.QueryEscape(state), nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302: %s", rec.Code, rec.Body.String())
	}
}

// A gitlab hive with a configured client serves its own sign-in page; without
// one it keeps the GitHub page, and so does a GitHub hive.
func TestSignInPagePerForge(t *testing.T) {
	t.Setenv(config.DefaultGitLabOAuthSecretEnv, "client-secret")
	cfg := gitLabOAuthConfig("https://gitlab.example.com")
	s := newForgeOAuthTestServer(t, cfg)
	page := s.signInPage()
	if !strings.Contains(page, "Sign in with GitLab") || !strings.Contains(page, gitlabAuthStartPath) {
		t.Fatalf("gitlab page = %.200s", page)
	}
	next := s.signInPageFor("/snapshot/x")
	if !strings.Contains(next, gitlabAuthStartPath+"?next=%2Fsnapshot%2Fx") {
		t.Fatalf("gitlab page with next = %.200s", next)
	}
	if strings.Contains(next, "data-next") {
		t.Fatal("the forge page must not carry the GitHub page's data-next hook")
	}

	cfg.GitLab.OAuthClientID = ""
	if page := s.signInPage(); strings.Contains(page, "Sign in with GitLab") {
		t.Fatal("an unconfigured gitlab hive serves the gitlab page")
	}
	giteaCfg := &config.Config{}
	giteaCfg.Project.Forge = config.ForgeGitea
	giteaCfg.Gitea.URL = "https://gitea.example.com"
	giteaCfg.Gitea.OAuthClientID = "client-id"
	t.Setenv(config.DefaultGiteaOAuthSecretEnv, "client-secret")
	s.deps.Config = giteaCfg
	if page := s.signInPage(); !strings.Contains(page, "Sign in with Gitea") || !strings.Contains(page, giteaAuthStartPath) {
		t.Fatalf("gitea page = %.200s", page)
	}

	s.deps.Config = &config.Config{}
	if page := s.signInPage(); !strings.Contains(page, "gh-user-auth") {
		t.Fatal("a GitHub hive no longer serves the device-flow page")
	}
}
