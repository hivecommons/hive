package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// beatCharter posts one heartbeat for hiveID carrying the given charter wire
// fragment ("" = omit the field entirely, like an older spoke).
func beatCharter(t *testing.T, srv *HubServer, hiveID, wire string) {
	t.Helper()
	body := `{"hive_id":"` + hiveID + `","org":"testorg","primary_repo":"testrepo","is_public":true` + wire + `}`
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// registryCharter reads the effective charter and source for one hive from
// GET /api/registry. ok is false when the hive is not in the public payload.
func registryCharter(t *testing.T, srv *HubServer, hiveID string) (charter, source string, ok bool) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("registry status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Hives []struct {
			ID            string `json:"id"`
			Charter       string `json:"charter"`
			CharterSource string `json:"charterSource"`
		} `json:"hives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode registry: %v", err)
	}
	for _, h := range resp.Hives {
		if h.ID == hiveID {
			return h.Charter, h.CharterSource, true
		}
	}
	return "", "", false
}

// serveWithSessionKey serves req with the hub secret the test cookies are
// signed under. The heartbeat leg of these tests runs with an empty secret
// (open heartbeats), but a signed session cookie only verifies against the
// real one, so the override routes need it restored for the call.
func serveWithSessionKey(srv *HubServer, rec *httptest.ResponseRecorder, req *http.Request) {
	srv.setHubSecret(testHubSecret)
	defer srv.setHubSecret("")
	srv.mux.ServeHTTP(rec, req)
}

// charterOverrideReq builds an authenticated request for the charter override
// endpoints. Same-origin Origin so the CSRF gate in requireAdmin sees a
// first-party mutation, and the hub admin's session cookie for identity.
func charterOverrideReq(method, target, body string) *http.Request {
	req := reqWithUser(method, target, body, hubAdminUsername)
	req.Header.Set("Origin", "http://localhost")
	return req
}

func TestRegistryCharterFromHeartbeat(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.setHubSecret("")

	for _, step := range []struct {
		name        string
		wire        string
		wantCharter string
		wantSource  string
	}{
		{name: "publish charter", wire: `,"charter":"  OS, images, installers, and packaging  "`, wantCharter: "OS, images, installers, and packaging", wantSource: CharterSourceSpoke},
		{name: "legacy heartbeat", wantCharter: "OS, images, installers, and packaging", wantSource: CharterSourceSpoke},
		{name: "clear charter", wire: `,"charter":""`},
		{name: "omit whitespace", wire: `,"charter":"  "`},
		{name: "omit markup", wire: `,"charter":"<b>Markup</b>"`},
		{name: "omit link", wire: `,"charter":"see https://example.com"`},
		{name: "omit multiple lines", wire: `,"charter":"first\nsecond"`},
		{name: "omit overlong charter", wire: `,"charter":"` + strings.Repeat("é", 201) + `"`},
		{name: "publish updated charter", wire: `,"charter":"Docs and community"`, wantCharter: "Docs and community", wantSource: CharterSourceSpoke},
	} {
		t.Run(step.name, func(t *testing.T) {
			beatCharter(t, srv, "charter-hive", step.wire)
			charter, source, ok := registryCharter(t, srv, "charter-hive")
			if !ok {
				t.Fatal("expected public charter-hive row in registry")
			}
			if charter != step.wantCharter {
				t.Errorf("charter = %q, want %q", charter, step.wantCharter)
			}
			if source != step.wantSource {
				t.Errorf("charterSource = %q, want %q", source, step.wantSource)
			}
		})
	}
}

func TestRegistryCharterOverride(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // default admin set: hubAdminUsername is admin
	// mkUser saves through the package-level saasUsersDir, whose production
	// default (/data/saas/users) is not creatable on a CI runner: point it at
	// a temp dir first (the authorized_users_heartbeat_test pattern), or the
	// first save fails with "no such file or directory".
	origUsers := saasUsersDir
	saasUsersDir = filepath.Join(t.TempDir(), "users")
	t.Cleanup(func() { saasUsersDir = origUsers })
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	mkUser(t, hubAdminUsername)

	beatCharter(t, srv, "charter-hive", `,"charter":"OS and images"`)

	// Non-admin is refused even though the route is otherwise correct.
	mkUser(t, "someone-else")
	rec := httptest.NewRecorder()
	req := reqWithUser(http.MethodPut, "/api/saas/hives/charter-hive/charter", `{"charter":"nope"}`, "someone-else")
	req.Header.Set("Origin", "http://localhost")
	serveWithSessionKey(srv, rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin override status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// Admin sets an override; the fleet view shows it with hub provenance.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, charterOverrideReq(http.MethodPut, "/api/saas/hives/charter-hive/charter", `{"charter":"Packaging and release engineering"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("override status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if charter, source, _ := registryCharter(t, srv, "charter-hive"); charter != "Packaging and release engineering" || source != CharterSourceHub {
		t.Fatalf("after override: charter=%q source=%q, want hub override", charter, source)
	}

	// The public registry never names the admin who set the override: the
	// unauthenticated payload must not carry updated_by at all.
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("public registry status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "updated_by") {
		t.Fatalf("public registry leaks override provenance: body = %s", rec.Body.String())
	}

	// A later heartbeat carries the spoke's own charter; the override wins.
	beatCharter(t, srv, "charter-hive", `,"charter":"OS and images"`)
	if charter, source, _ := registryCharter(t, srv, "charter-hive"); charter != "Packaging and release engineering" || source != CharterSourceHub {
		t.Fatalf("after heartbeat under override: charter=%q source=%q, want override preserved", charter, source)
	}

	// An empty override value retires the charter rather than falling back.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, charterOverrideReq(http.MethodPut, "/api/saas/hives/charter-hive/charter", `{"charter":""}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("retire status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if charter, source, _ := registryCharter(t, srv, "charter-hive"); charter != "" || source != CharterSourceHub {
		t.Fatalf("after retire: charter=%q source=%q, want empty hub-sourced charter", charter, source)
	}

	// Removing the override restores the spoke-reported charter.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, charterOverrideReq(http.MethodDelete, "/api/saas/hives/charter-hive/charter", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete override status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if charter, source, _ := registryCharter(t, srv, "charter-hive"); charter != "OS and images" || source != CharterSourceSpoke {
		t.Fatalf("after delete: charter=%q source=%q, want spoke charter restored", charter, source)
	}

	// An invalid override value is rejected with the validator's reason.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, charterOverrideReq(http.MethodPut, "/api/saas/hives/charter-hive/charter", `{"charter":"see https://example.com"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid override status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// Unknown hive IDs are a 404, not a silent ok.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, charterOverrideReq(http.MethodPut, "/api/saas/hives/nowhere/charter", `{"charter":"x"}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown hive status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
}
