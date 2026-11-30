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
// POST /repos/{probe}/pulls with probeStatus[probe] (404 when unset).
type fakeContributorForgejo struct {
	mu          sync.Mutex
	userStatus  int
	userBody    string
	probeStatus map[string]int
	requests    []string
}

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
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/repos/") && strings.HasSuffix(r.URL.Path, "/pulls"):
			body, _ := io.ReadAll(r.Body)
			if string(body) != "{}" {
				t.Errorf("scope probe sent a body that could create something: %q", body)
			}
			repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/pulls")
			status, ok := f.probeStatus[repo]
			if !ok && repo == "acme/widgets" {
				status = http.StatusUnprocessableEntity // the credential's own repo
			} else if !ok {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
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
		if strings.HasPrefix(req, "POST") {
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
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusCreated, http.StatusConflict, http.StatusLocked, http.StatusFound, http.StatusInternalServerError} {
		fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, probeStatus: map[string]int{"acme/gadgets": status}}
		srv := httptest.NewTLSServer(fake.handler(t))
		_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
		srv.Close()
		if err == nil {
			t.Fatalf("probe answered %d: credential accepted", status)
		}
	}
	fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, probeStatus: map[string]int{"acme/gadgets": http.StatusUnprocessableEntity}}
	srv := httptest.NewTLSServer(fake.handler(t))
	defer srv.Close()
	if _, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv)); !errors.Is(err, ErrForgejoContributorScope) {
		t.Fatalf("write reached another repo: err = %v, want ErrForgejoContributorScope", err)
	}
}

func TestVerifyForgejoContributorCredentialAcceptsRestrictedScope(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, probeStatus: map[string]int{"acme/gadgets": status}}
		srv := httptest.NewTLSServer(fake.handler(t))
		login, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
		srv.Close()
		if err != nil || login != "relay-bot" {
			t.Fatalf("probe refused with %d: login %q, err %v", status, login, err)
		}
		if !strings.Contains(strings.Join(fake.requests, "\n"), "POST /api/v1/repos/acme/widgets/pulls") {
			t.Fatalf("no positive control write to the credential's own repository: %v", fake.requests)
		}
	}
}

// TestVerifyForgejoContributorCredentialNeedsPositiveControl: if the
// credential's own repository also refuses the body-less write, a refusal
// from the probes proves nothing, so the credential is refused.
func TestVerifyForgejoContributorCredentialNeedsPositiveControl(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusCreated} {
		fake := &fakeContributorForgejo{userStatus: http.StatusOK, userBody: `{"login":"relay-bot"}`, probeStatus: map[string]int{"acme/widgets": status}}
		srv := httptest.NewTLSServer(fake.handler(t))
		_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
		srv.Close()
		if err == nil {
			t.Fatalf("own repository answered %d: credential accepted", status)
		}
	}
}

// TestVerifyForgejoContributorCredentialRequiresUserRead: a credential that
// cannot name its user could be acting as the hive's (an integration made for
// the hive's user without read:user), so it is refused, not trusted on the
// configured contributor_login.
func TestVerifyForgejoContributorCredentialRequiresUserRead(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		fake := &fakeContributorForgejo{userStatus: status}
		srv := httptest.NewTLSServer(fake.handler(t))
		_, err := VerifyForgejoContributorCredential(context.Background(), contributorCheck(srv))
		srv.Close()
		if err == nil {
			t.Fatalf("GET /user %d: credential accepted", status)
		}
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
