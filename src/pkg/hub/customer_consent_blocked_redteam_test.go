package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A blocked account keeps a valid signed session cookie until it expires. It
// must not be able to grant, list or withdraw profile-sharing consent: a grant
// made by a blocked person would start sending their profile values to a hive.
//
// The mutating requests carry a same-origin Origin header (with
// HIVE_HUB_PUBLIC_URL set) so they clear requireAuth's CSRF gate and actually
// reach the blocked-account refusal (requireAuth answers 403 "account blocked"
// before the handler runs; the handler's own Blocked check is defence in depth
// behind it and is not separately exercised here); an unblocked control user proves the same
// requests succeed, so the refusals below pin the Blocked flag and not CSRF.
func TestCustomerConsentRoutesRefuseBlockedAccount(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv(customersShareEnv, "true")
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.registerCustomerSharingRoutes()
	for _, u := range []*SaaSUser{
		{GitHubUsername: "mallory", Hives: map[string]string{"one": "viewer"}, Blocked: true},
		{GitHubUsername: "carol", Hives: map[string]string{"one": "viewer"}},
	} {
		if err := saveSaaSUser(u); err != nil {
			t.Fatal(err)
		}
	}

	const hubOrigin = "https://hub.example.com"
	grant := `{"text_version":"` + customerConsentTextVersion + `","fields":{"real_name":true}}`
	do := func(method, path, body, login string, origin string) *httptest.ResponseRecorder {
		t.Helper()
		r := reqWithUser(method, path, body, login)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	// Unblocked control: the same Origin-headered requests succeed, so the
	// refusals below are the blocked-account check and not the CSRF gate.
	if w := do("POST", consentTestAPI+"/one", grant, "carol", hubOrigin); w.Code != http.StatusNoContent {
		t.Fatalf("unblocked control POST: status %d, want 204: %s", w.Code, w.Body)
	}
	if w := do("DELETE", consentTestAPI+"/one", "", "carol", hubOrigin); w.Code != http.StatusNoContent {
		t.Fatalf("unblocked control DELETE: status %d, want 204: %s", w.Code, w.Body)
	}
	for _, c := range []struct{ method, path, body, origin string }{
		{"GET", consentTestAPI, "", ""},
		{"POST", consentTestAPI + "/one", grant, hubOrigin},
		{"DELETE", consentTestAPI + "/one", "", hubOrigin},
	} {
		w := do(c.method, c.path, c.body, "mallory", c.origin)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "blocked") {
			t.Fatalf("blocked account %s %s: status %d, want 403 account blocked: %s", c.method, c.path, w.Code, w.Body)
		}
	}
}
