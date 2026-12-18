package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func externalVerdictBody() string {
	return `{"repo":"o/r","number":1,"head_sha":"0123456789abcdef0123456789abcdef01234567","body":"ok","report":{"kind":"review","perspective":"correctness","verdict":"approve","repo":"o/r","number":1}}`
}

// The external verdict route writes review state, so an anonymous caller is
// refused before anything is decoded into action.
func TestExternalReviewVerdictRejectsAnonymous(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(externalVerdictBody()))
	w := httptest.NewRecorder()

	srv.handleContributeReviewVerdict(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want %d; body=%s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}

// A bare X-Hive-User header is not an authenticated identity on this route:
// only a session or a GitHub token validated against the API is accepted.
func TestExternalReviewVerdictRejectsHeaderOnlyIdentity(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(externalVerdictBody()))
	req.Header.Set("X-Hive-User", "mallory")
	w := httptest.NewRecorder()

	srv.handleContributeReviewVerdict(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("header-only identity status = %d, want %d; body=%s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}

// A session's display name is the hub IdP name, not a proven GitHub login.
// An account named like a granted reviewer must not inherit the grant.
func TestExternalReviewVerdictRejectsUnlinkedSessionName(t *testing.T) {
	srv := &Server{}
	srv.userSessions = map[string]*userSession{
		"session-1": {Username: "granted", ExpiresAt: time.Now().Add(time.Hour)},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(externalVerdictBody()))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-1"})
	w := httptest.NewRecorder()

	srv.handleContributeReviewVerdict(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unlinked session status = %d, want %d; body=%s", w.Code, http.StatusUnauthorized, w.Body.String())
	}
}

func TestExternalReviewVerdictRejectsMalformedJSON(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(`{`))
	w := httptest.NewRecorder()

	srv.handleContributeReviewVerdict(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}
