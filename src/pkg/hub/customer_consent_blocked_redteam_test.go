package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A blocked account keeps a valid signed session cookie until it expires. It
// must not be able to grant, list or withdraw profile-sharing consent: a grant
// made by a blocked person would start sending their profile values to a hive.
func TestCustomerConsentRoutesRefuseBlockedAccount(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv(customersShareEnv, "true")
	s := newHandlerHub()
	s.mux = http.NewServeMux()
	s.registerCustomerSharingRoutes()
	if err := saveSaaSUser(&SaaSUser{
		GitHubUsername: "mallory",
		Hives:          map[string]string{"one": "viewer"},
		Blocked:        true,
	}); err != nil {
		t.Fatal(err)
	}

	grant := `{"text_version":"` + customerConsentTextVersion + `","fields":{"real_name":true}}`
	for _, c := range []struct{ method, path, body string }{
		{"GET", consentTestAPI, ""},
		{"POST", consentTestAPI + "/one", grant},
		{"DELETE", consentTestAPI + "/one", ""},
	} {
		r := reqWithUser(c.method, c.path, c.body, "mallory")
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Fatalf("blocked account %s %s: status %d, want 401 or 403: %s", c.method, c.path, w.Code, w.Body)
		}
	}
}
