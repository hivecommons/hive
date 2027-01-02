package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A valid signed browser session must not be usable together with an
// Authorization header on the profile-sharing routes: those routes are the
// person's own consent surface, so an API bearer (which requireAuth accepts
// elsewhere) must never stand in for, or ride along with, the session.
func TestCustomerConsentRoutesRejectBearerWithSession(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv(customersShareEnv, "true")
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.registerCustomerSharingRoutes()
	mkUser(t, "alice")

	for _, path := range []string{"/api/saas/me/profile-share", consentTestAPI} {
		r := reqWithUser("GET", path, "", "alice")
		r.Header.Set("Authorization", "Bearer not-a-real-token")
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s with session and bearer: status %d, want 401: %s", path, w.Code, w.Body)
		}

		r = reqWithUser("GET", path, "", "alice")
		w = httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s with session only: status %d, want 200: %s", path, w.Code, w.Body)
		}
	}
}
