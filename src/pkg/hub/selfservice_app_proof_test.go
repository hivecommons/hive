package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	selfServiceAppTestInstallToken = "ghs_selfservice_app_proof_install"
	selfServiceAppTestInstallation = 4242
)

// selfServiceAppStub is a GitHub that hides acme/* repos from the stored
// sign-in token (404, as for a private repo) and answers the App endpoints.
type selfServiceAppStub struct {
	mu sync.Mutex
	// installed is the set of repos the hub's App is installed on.
	installed map[string]bool
	// permission is what the collaborator-permission endpoint reports.
	permission string
	// visible makes GET /repos/{o}/{r} answer the stored token with a real
	// verdict (permissions.admin=false) instead of a 404.
	visible bool
	// signInRejected makes GitHub reject the stored token.
	signInRejected bool

	installLookups  int
	failFirstLookup bool
	mintBodies      []map[string]any
	permissionURLs  []string
}

func (st *selfServiceAppStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		auth := r.Header.Get("Authorization")
		stored := auth == "Bearer "+selfServiceTestToken
		install := auth == "Bearer "+selfServiceAppTestInstallToken
		jwt := strings.HasPrefix(auth, "Bearer ey")
		path := r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case stored && st.signInRejected:
			w.WriteHeader(http.StatusUnauthorized)
		case path == "/user" && stored:
			_ = json.NewEncoder(w).Encode(map[string]string{"login": selfServiceTestUser})
		case strings.HasSuffix(path, "/installation") && jwt:
			st.installLookups++
			if st.failFirstLookup && st.installLookups == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			repo := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/installation")
			if !st.installed[repo] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			owner, _, _ := strings.Cut(repo, "/")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": selfServiceAppTestInstallation, "account": map[string]string{"login": owner}})
		case r.Method == http.MethodPost && path == "/app/installations/4242/access_tokens" && jwt:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			st.mintBodies = append(st.mintBodies, body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"token": selfServiceAppTestInstallToken, "expires_at": "2030-01-01T00:00:00Z"})
		case strings.Contains(path, "/collaborators/") && install:
			st.permissionURLs = append(st.permissionURLs, path)
			login := strings.TrimSuffix(path[strings.Index(path, "/collaborators/")+len("/collaborators/"):], "/permission")
			_ = json.NewEncoder(w).Encode(map[string]any{"permission": st.permission, "user": map[string]string{"login": login}})
		case strings.HasPrefix(path, "/repos/") && stored:
			if !st.visible {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]bool{"admin": false}})
		default:
			t.Errorf("unexpected GitHub call %s %s (auth %q)", r.Method, path, strings.SplitN(auth, " ", 2)[0])
			w.WriteHeader(http.StatusUnauthorized)
		}
	}
}

// newSelfServiceAppEnv is the registration env with the stub above and, when
// withKey, a github.com cluster whose App key the hub holds.
func newSelfServiceAppEnv(t *testing.T, st *selfServiceAppStub, withKey bool) *selfServiceTestEnv {
	t.Helper()
	env := newSelfServiceTestEnv(t)
	srv := httptest.NewServer(st.handler(t))
	t.Cleanup(srv.Close)
	env.s.selfServiceOwnership = &selfServiceOwnershipChecker{apiBase: srv.URL, client: srv.Client()}
	withTempAppKeyDir(t)
	if withKey {
		storeKeyFor(t, "hive-oke")
		env.s.clusters = map[string]ClusterConfig{"hive-oke": {ID: "hive-oke", GitHubAppID: testGitHubComAppID}}
	}
	return env
}

func TestSelfServiceAppProofOrgOwnerPrivateRepo(t *testing.T) {
	st := &selfServiceAppStub{installed: map[string]bool{"acme/private": true}, permission: "admin"}
	env := newSelfServiceAppEnv(t, st, true)
	rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/private"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	// The role asked about is the stored token's account, and the token the
	// App mints reaches only this repo with metadata:read.
	if len(st.permissionURLs) != 1 || st.permissionURLs[0] != "/repos/acme/private/collaborators/"+selfServiceTestUser+"/permission" {
		t.Fatalf("permission checks = %v", st.permissionURLs)
	}
	if len(st.mintBodies) != 1 {
		t.Fatalf("mints = %v", st.mintBodies)
	}
	mint, _ := json.Marshal(st.mintBodies[0])
	if string(mint) != `{"permissions":{"metadata":"read"},"repositories":["private"]}` {
		t.Fatalf("mint request = %s", mint)
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "verified through the hub GitHub App") || strings.Contains(logs, selfServiceAppTestInstallToken) {
		t.Fatalf("audit line missing or installation token logged: %s", logs)
	}
	if strings.Contains(rec.Body.String(), selfServiceAppTestInstallToken) {
		t.Fatal("installation token echoed in the response")
	}
}

func TestSelfServiceAppProofVerdicts(t *testing.T) {
	cases := []struct {
		name        string
		installed   bool
		permission  string
		visible     bool
		withKey     bool
		wantReason  string
		wantInstall bool
		wantText    string
	}{
		{name: "app says write", installed: true, permission: "write", withKey: true, wantReason: selfServiceReasonNotAdmin, wantInstall: true, wantText: "is not an admin of acme/private"},
		{name: "app says none", installed: true, permission: "none", withKey: true, wantReason: selfServiceReasonUnverifiable, wantInstall: true, wantText: "could not verify"},
		{name: "app says empty", installed: true, permission: "", withKey: true, wantReason: selfServiceReasonUnverifiable, wantInstall: true, wantText: "could not verify"},
		{name: "app not installed", withKey: true, wantReason: selfServiceReasonUnverifiable, wantInstall: true, wantText: "install the Hive GitHub App"},
		{name: "no app key on hub", installed: true, permission: "admin", wantReason: selfServiceReasonUnverifiable, wantText: "could not verify"},
		// A real stored-token verdict is final: the App is not asked.
		{name: "stored token verdict", installed: true, permission: "admin", visible: true, withKey: true, wantReason: selfServiceReasonNotAdmin, wantText: "is not an admin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &selfServiceAppStub{installed: map[string]bool{"acme/private": tc.installed}, permission: tc.permission, visible: tc.visible}
			env := newSelfServiceAppEnv(t, st, tc.withKey)
			rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/private"]}`)
			body := decodeError(t, rec)
			if rec.Code != http.StatusForbidden || body["reason"] != tc.wantReason || body["repo"] != "acme/private" || !strings.Contains(body["error"], tc.wantText) {
				t.Fatalf("status = %d body %v", rec.Code, body)
			}
			st.mu.Lock()
			looked := st.installLookups > 0
			st.mu.Unlock()
			if looked != tc.wantInstall {
				t.Fatalf("App installation looked up = %v, want %v", looked, tc.wantInstall)
			}
			if _, ok := env.s.selfService.get("byo-alice--lab"); ok {
				t.Fatal("refused registration was stored")
			}
		})
	}
}

func TestSelfServiceAppProofInstallationRetry(t *testing.T) {
	st := &selfServiceAppStub{installed: map[string]bool{}, permission: "admin"}
	env := newSelfServiceAppEnv(t, st, true)
	request := `{"name":"lab","org":"acme","repos":["acme/private"]}`
	rec := env.register(t, selfServiceTestUser, request)
	if rec.Code != http.StatusForbidden || decodeError(t, rec)["reason"] != selfServiceReasonUnverifiable {
		t.Fatalf("first registration: %d %s", rec.Code, rec.Body.String())
	}
	st.mu.Lock()
	st.installed["acme/private"] = true
	st.mu.Unlock()
	rec = env.register(t, selfServiceTestUser, request)
	if rec.Code != http.StatusCreated {
		t.Fatalf("after installation: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSelfServiceAppProofTriesNextKey(t *testing.T) {
	st := &selfServiceAppStub{installed: map[string]bool{"acme/private": true}, permission: "admin", failFirstLookup: true}
	env := newSelfServiceAppEnv(t, st, true)
	storeKeyFor(t, "second-app")
	env.s.clusters["second-app"] = ClusterConfig{ID: "second-app", GitHubAppID: testGitHubComAppID + 1}
	rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/private"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("registration after first App failed: %d %s", rec.Code, rec.Body.String())
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.installLookups != 2 {
		t.Fatalf("installation lookups = %d, want 2", st.installLookups)
	}
}

func TestSelfServiceRejectedSignInCarriesNoInstallLink(t *testing.T) {
	st := &selfServiceAppStub{signInRejected: true}
	env := newSelfServiceAppEnv(t, st, true)
	rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/project"]}`)
	body := decodeError(t, rec)
	if rec.Code != http.StatusForbidden || body["reason"] != "github_sign_in_rejected" || !strings.Contains(body["error"], "Sign out and sign in again") {
		t.Fatalf("status = %d body %v", rec.Code, body)
	}
	if body["repo"] != "" || body["install_url"] != "" {
		t.Fatalf("sign-in refusal offered repo-specific advice: %v", body)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.installLookups != 0 {
		t.Fatalf("App installation lookups = %d, want 0", st.installLookups)
	}
}

func TestSelfServiceRefusalInstallLink(t *testing.T) {
	const wantURL = "https://github.com/apps/hivecommons-hive/installations/new"
	for _, withKey := range []bool{true, false} {
		st := &selfServiceAppStub{installed: map[string]bool{}}
		env := newSelfServiceAppEnv(t, st, withKey)
		rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/private"]}`)
		body := decodeError(t, rec)
		if rec.Code != http.StatusForbidden || body["reason"] != selfServiceReasonUnverifiable {
			t.Fatalf("withKey=%v: %d %v", withKey, rec.Code, body)
		}
		hasLink := strings.Contains(body["error"], wantURL+" and select acme/private")
		if withKey && (body["install_url"] != wantURL || !hasLink) {
			t.Fatalf("install link missing: %v", body)
		}
		// A hub with no App key cannot check through an install, so it must not ask for one.
		if !withKey && (body["install_url"] != "" || strings.Contains(body["error"], "install the Hive GitHub App")) {
			t.Fatalf("hub without an App key offered an install: %v", body)
		}
	}
}

func TestSelfServiceNotAdminCarriesNoInstallLink(t *testing.T) {
	st := &selfServiceAppStub{installed: map[string]bool{"acme/private": true}, permission: "write"}
	env := newSelfServiceAppEnv(t, st, true)
	rec := env.register(t, selfServiceTestUser, `{"name":"lab","org":"acme","repos":["acme/private"]}`)
	if body := decodeError(t, rec); body["reason"] != selfServiceReasonNotAdmin || body["install_url"] != "" {
		t.Fatalf("body = %v", body)
	}
}
