package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// #23647: a public path must not resolve identity from a Bearer token. The
// spoke's contributor registration token rides in Authorization on
// /api/knowledge/export; the hub must not send it to GitHub for validation.
// The cache is pre-seeded so the token would be accepted as a GitHub user
// if the hub consulted it: X-Hive-User must still be unset.
func TestSaaSAuthCheckPublicPathIgnoresBearerIdentity(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")

	const token = "reg-token-23647"
	ghTokenCacheMu.Lock()
	ghTokenCache[token] = ghTokenCacheEntry{username: "spoke-owner", expiresAt: time.Now().Add(time.Minute)}
	ghTokenCacheMu.Unlock()
	defer func() {
		ghTokenCacheMu.Lock()
		delete(ghTokenCache, token)
		ghTokenCacheMu.Unlock()
	}()

	req := httptest.NewRequest(http.MethodGet, "/api/saas/auth-check?hive=owned-hive", nil)
	req.Header.Set("X-Original-URI", knowledgeExportPath)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.handleSaaSAuthCheck(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("%s with bearer: status = %d, want 200", knowledgeExportPath, rec.Code)
	}
	if got := rec.Header().Get("X-Hive-User"); got != "" {
		t.Errorf("%s with bearer: X-Hive-User = %q, want unset - a public path must not identify a caller from an Authorization token", knowledgeExportPath, got)
	}
}

// #23647: the Bearer exclusion must not regress signed-in cookie users. A
// caller with a valid hub session who also sends a Bearer token on a public
// path is still identified from the cookie, and the token is never consulted.
func TestSaaSAuthCheckPublicPathCookieUserIdentifiedWithBearerPresent(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHandlerHub()
	demotedOwnerFixture(t, s, "spoke-owner", "owned-hive")

	req := reqWithUser(http.MethodGet, "/api/saas/auth-check?hive=owned-hive", "", "spoke-owner")
	req.Header.Set("X-Original-URI", knowledgeExportPath)
	req.Header.Set("Authorization", "Bearer reg-token-23647-cookie")
	rec := httptest.NewRecorder()
	s.handleSaaSAuthCheck(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("%s cookie user with bearer: status = %d, want 200", knowledgeExportPath, rec.Code)
	}
	if got := rec.Header().Get("X-Hive-User"); got != "spoke-owner" {
		t.Errorf("%s cookie user with bearer: X-Hive-User = %q, want spoke-owner - the hub session cookie must still identify a signed-in caller on a public path", knowledgeExportPath, got)
	}
	if got := rec.Header().Get("X-Hive-Role"); got != "owner" {
		t.Errorf("%s cookie user with bearer: X-Hive-Role = %q, want owner", knowledgeExportPath, got)
	}
}
