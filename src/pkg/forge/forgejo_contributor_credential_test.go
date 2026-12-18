package forge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeContributorForgejo answers GET /user with userStatus/userBody and every
// GET /repos/{owner}/{repo} with repoAnswer[repo]. Unset, the credential's own
// repository (acme/widgets) answers 200 with push permission and any other
// repository answers 404.
type fakeContributorForgejo struct {
	mu         sync.Mutex
	userStatus int
	userBody   string
	repoAnswer map[string]repoAnswer
	requests   []string
}

type repoAnswer struct {
	status int
	body   string
}

const (
	ownRepoBody        = `{"full_name":"acme/widgets","private":true,"permissions":{"admin":false,"push":true,"pull":true}}`
	publicReadOnlyRepo = `{"full_name":"acme/gadgets","private":false,"permissions":{"admin":false,"push":false,"pull":true}}`
)

func (f *fakeContributorForgejo) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token contributor-jwt" {
			t.Errorf("%s %s: unexpected Authorization header", r.Method, r.URL.Path)
		}
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user":
			w.WriteHeader(f.userStatus)
			_, _ = io.WriteString(w, f.userBody)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/"):
			repo := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/")
			ans, ok := f.repoAnswer[repo]
			if !ok && repo == "acme/widgets" {
				ans = repoAnswer{http.StatusOK, ownRepoBody}
			} else if !ok {
				ans = repoAnswer{status: http.StatusNotFound}
			}
			w.WriteHeader(ans.status)
			_, _ = io.WriteString(w, ans.body)
		default:
			t.Errorf("unexpected request %s %s (the check must only read)", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
}

func contributorCheck(srv *httptest.Server) ForgejoContributorCheck {
	return ForgejoContributorCheck{
		BaseURL:          srv.URL,
		Token:            "contributor-jwt",
		Repo:             "acme/widgets",
		HiveLogin:        "hive-bot",
		ContributorLogin: "relay-bot",
		ProbeRepos:       []string{"acme/widgets", "acme/gadgets"},
		HTTP:             srv.Client(),
	}
}

func TestVerifyForgejoContributorCredentialRefusesHiveIdentity(t *testing.T) {
	fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"Hive-Bot"}`}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()

	// The integration acts as the hive's own user: refused, whatever
	// contributor_login claims, and before any scope probe.
	_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
	if !errors.Is(err, ErrForgejoContributorIsHive) {
		t.Fatalf("hive-identity credential: err = %v, want ErrForgejoContributorIsHive", err)
	}
	for _, req := range fake.requests {
		if strings.HasPrefix(req, "GET /api/v1/repos/") {
			t.Fatalf("probed scope for a refused identity: %v", fake.requests)
		}
	}

	// contributor_login itself names the hive: refused without a request.
	fake.requests = nil
	in := contributorCheck(srv)
	in.ContributorLogin = "HIVE-BOT"
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); !errors.Is(err, ErrForgejoContributorIsHive) {
		t.Fatalf("contributor_login = hive login: err = %v", err)
	}
	if len(fake.requests) != 0 {
		t.Fatalf("made requests for a contributor_login that is the hive: %v", fake.requests)
	}

	// An unknown hive identity cannot be compared, so it fails closed.
	in = contributorCheck(srv)
	in.HiveLogin = ""
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil {
		t.Fatal("credential accepted with no hive login to compare against")
	}
}

func TestVerifyForgejoContributorCredentialRequiresContributorLogin(t *testing.T) {
	fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"someone-else"}`}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()
	if _, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv)); err == nil || !strings.Contains(err.Error(), "someone-else") {
		t.Fatalf("credential acting as another user: err = %v", err)
	}
	in := contributorCheck(srv)
	in.ContributorLogin = ""
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil {
		t.Fatal("credential accepted with no contributor_login")
	}
}

func TestVerifyForgejoContributorCredentialRefusesUnrestrictedScope(t *testing.T) {
	cases := map[string]repoAnswer{
		"push permission":       {http.StatusOK, `{"private":false,"permissions":{"admin":false,"push":true,"pull":true}}`},
		"admin permission":      {http.StatusOK, `{"private":false,"permissions":{"admin":true,"push":false,"pull":true}}`},
		"private repository":    {http.StatusOK, `{"private":true,"permissions":{"admin":false,"push":false,"pull":true}}`},
		"internal repository":   {http.StatusOK, `{"private":false,"internal":true,"permissions":{"admin":false,"push":false,"pull":true}}`},
		"no permissions object": {http.StatusOK, `{"private":false}`},
		"unreadable answer":     {http.StatusOK, `not json`},
		"redirect":              {status: http.StatusFound},
		"conflict":              {status: http.StatusConflict},
		"server error":          {status: http.StatusInternalServerError},
	}
	for name, ans := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, repoAnswer: map[string]repoAnswer{"acme/gadgets": ans}}
			srv := httptest.NewTLSServer(fake.handler(t))
			defer srv.Close()
			_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
			if !errors.Is(err, ErrForgejoContributorScope) {
				t.Fatalf("probe answered %d %s: err = %v, want ErrForgejoContributorScope", ans.status, ans.body, err)
			}
		})
	}
}

// TestVerifyForgejoContributorCredentialPushWithPullsDisabled: a probe
// repository with pull requests turned off answers 404 to a PR write even for
// a token that can push there. The check reads the repository instead, so
// push permission is caught however the repository's units are set.
func TestVerifyForgejoContributorCredentialPushWithPullsDisabled(t *testing.T) {
	fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, repoAnswer: map[string]repoAnswer{
		"acme/gadgets": {http.StatusOK, `{"private":false,"has_pull_requests":false,"permissions":{"admin":false,"push":true,"pull":true}}`},
	}}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()
	if _, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv)); !errors.Is(err, ErrForgejoContributorScope) {
		t.Fatalf("push access to a repository with pulls disabled: err = %v, want ErrForgejoContributorScope", err)
	}
	for _, req := range fake.requests {
		if !strings.HasPrefix(req, "GET ") {
			t.Fatalf("the check sent a non-read request: %v", fake.requests)
		}
	}
}

func TestVerifyForgejoContributorCredentialAcceptsRestrictedScope(t *testing.T) {
	cases := map[string]repoAnswer{
		"unauthorized":      {status: http.StatusUnauthorized},
		"forbidden":         {status: http.StatusForbidden},
		"not found":         {status: http.StatusNotFound},
		"public, read only": {http.StatusOK, publicReadOnlyRepo},
	}
	for name, ans := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, repoAnswer: map[string]repoAnswer{"acme/gadgets": ans}}
			srv := httptest.NewTLSServer(fake.handler(t))
			defer srv.Close()
			login, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
			if err != nil || login != "relay-bot" {
				t.Fatalf("probe answered %d: login %q, err %v", ans.status, login, err)
			}
			got := strings.Join(fake.requests, "\n")
			if !strings.Contains(got, "GET /api/v1/repos/acme/widgets") || !strings.Contains(got, "GET /api/v1/repos/acme/gadgets") {
				t.Fatalf("missing the positive control or the probe read: %v", fake.requests)
			}
		})
	}
}

// TestVerifyForgejoContributorCredentialNeedsPositiveControl: if the
// credential's own repository does not answer 200 with push permission, a
// refusal from the probes proves nothing, so the credential is refused.
func TestVerifyForgejoContributorCredentialNeedsPositiveControl(t *testing.T) {
	cases := map[string]repoAnswer{
		"not found":             {status: http.StatusNotFound},
		"forbidden":             {status: http.StatusForbidden},
		"read only":             {http.StatusOK, `{"private":true,"permissions":{"admin":false,"push":false,"pull":true}}`},
		"no permissions object": {http.StatusOK, `{"private":true}`},
		"unreadable answer":     {http.StatusOK, `<html>`},
		"admin":                 {http.StatusOK, `{"private":true,"permissions":{"admin":true,"push":true,"pull":true}}`},
	}
	for name, ans := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, repoAnswer: map[string]repoAnswer{"acme/widgets": ans}}
			srv := httptest.NewTLSServer(fake.handler(t))
			defer srv.Close()
			if _, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv)); err == nil {
				t.Fatalf("own repository answered %d %s: credential accepted", ans.status, ans.body)
			}
			for _, req := range fake.requests {
				if req == "GET /api/v1/repos/acme/gadgets" {
					t.Fatalf("probed other repositories after a failed positive control: %v", fake.requests)
				}
			}
		})
	}
}

// TestVerifyForgejoContributorCredentialRequiresANamedUser: a credential
// Forgejo does not accept (401) or that fails reading GET /user for any other
// reason than a scope refusal cannot name its user, and could be acting as
// the hive's, so it is refused, not trusted on the configured
// contributor_login.
func TestVerifyForgejoContributorCredentialRequiresANamedUser(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusInternalServerError} {
		fake := &fakeContributorForgejo{userStatus: status}
		srv := httptest.NewTLSServer(fake.handler(t))
		_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
		srv.Close()
		if err == nil {
			t.Fatalf("GET /user %d: credential accepted", status)
		}
	}
}

// Forgejo refuses read:user on an integration limited to specific
// repositories, so a correctly scoped credential gets 403 from GET /user.
const (
	hivePermissionPath  = "acme/widgets/collaborators/hive-bot/permission"
	relayPermissionPath = "acme/widgets/collaborators/relay-bot/permission"
	relayPermissionBody = `{"permission":"write","role_name":"write","user":{"login":"Relay-Bot"}}`
	scopeRefusal        = `{"message":"token does not have at least one of required scope(s): [read:user]"}`
)

// TestVerifyForgejoContributorCredentialProvesIdentityWithoutUserRead: with
// GET /user refused for scope, the credential is accepted only when Forgejo
// refuses it the hive's permission on its own repository and answers it
// contributor_login's, which Forgejo does only for the caller itself.
func TestVerifyForgejoContributorCredentialProvesIdentityWithoutUserRead(t *testing.T) {
	fake := &fakeContributorForgejo{userStatus: http.StatusForbidden, userBody: scopeRefusal, repoAnswer: map[string]repoAnswer{
		hivePermissionPath:  {status: http.StatusForbidden},
		relayPermissionPath: {http.StatusOK, relayPermissionBody},
	}}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()
	login, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
	if err != nil || login != "Relay-Bot" {
		t.Fatalf("login %q, err %v; want Relay-Bot accepted", login, err)
	}
	got := strings.Join(fake.requests, "\n")
	for _, want := range []string{"GET /api/v1/repos/" + hivePermissionPath, "GET /api/v1/repos/" + relayPermissionPath, "GET /api/v1/repos/acme/gadgets"} {
		if !strings.Contains(got, want) {
			t.Errorf("requests %v: missing %s", fake.requests, want)
		}
	}
}

// TestVerifyForgejoContributorCredentialPermissionProofRefusals: without
// GET /user, any answer but "hive refused, contributor_login answered"
// refuses the credential before a scope probe.
func TestVerifyForgejoContributorCredentialPermissionProofRefusals(t *testing.T) {
	cases := map[string]struct {
		hive, relay repoAnswer
		isHive      bool
	}{
		// The hive's user, a site administrator or a repository
		// administrator can read the hive's permission.
		"hive or administrator": {hive: repoAnswer{http.StatusOK, `{"permission":"admin","user":{"login":"hive-bot"}}`}, relay: repoAnswer{http.StatusOK, relayPermissionBody}, isHive: true},
		"hive login unknown":    {hive: repoAnswer{status: http.StatusNotFound}, relay: repoAnswer{http.StatusOK, relayPermissionBody}},
		"another user":          {hive: repoAnswer{status: http.StatusForbidden}, relay: repoAnswer{status: http.StatusForbidden}},
		"answer names another":  {hive: repoAnswer{status: http.StatusForbidden}, relay: repoAnswer{http.StatusOK, `{"permission":"write","user":{"login":"someone-else"}}`}},
		"unreadable answer":     {hive: repoAnswer{status: http.StatusForbidden}, relay: repoAnswer{http.StatusOK, `<html>`}},
		"server error":          {hive: repoAnswer{status: http.StatusForbidden}, relay: repoAnswer{status: http.StatusInternalServerError}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fake := &fakeContributorForgejo{userStatus: http.StatusForbidden, userBody: scopeRefusal, repoAnswer: map[string]repoAnswer{
				hivePermissionPath:  tc.hive,
				relayPermissionPath: tc.relay,
			}}
			srv := httptest.NewTLSServer(fake.handler(t))
			defer srv.Close()
			_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
			if err == nil {
				t.Fatalf("credential accepted; requests %v", fake.requests)
			}
			if tc.isHive != errors.Is(err, ErrForgejoContributorIsHive) {
				t.Errorf("err = %v; ErrForgejoContributorIsHive wanted: %v", err, tc.isHive)
			}
			for _, req := range fake.requests {
				if req == "GET /api/v1/repos/acme/gadgets" {
					t.Fatalf("probed scope for an unproven identity: %v", fake.requests)
				}
			}
		})
	}
}

func TestVerifyForgejoContributorCredentialNeedsAProbeAndHTTPS(t *testing.T) {
	fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()
	in := contributorCheck(srv)
	in.ProbeRepos = []string{"ACME/Widgets", " "}
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil || !strings.Contains(err.Error(), "contributor_scope_probe_repos") {
		t.Fatalf("no probe repository: err = %v", err)
	}
	in = contributorCheck(srv)
	in.ProbeRepos = []string{"acme/../x"}
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil {
		t.Fatal("invalid probe repository accepted")
	}
	in = contributorCheck(srv)
	in.BaseURL = strings.Replace(srv.URL, "https://", "http://", 1)
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil {
		t.Fatal("http forge accepted")
	}
	in = contributorCheck(srv)
	in.Token = " "
	if _, err := VerifyForgejoContributorCredential(context.Background(), in); err == nil {
		t.Fatal("empty token accepted")
	}
}
