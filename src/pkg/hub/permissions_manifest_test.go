package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const manifestV1 = `{"app_slug":"hive-app","version":1,"permissions":[
 {"name":"issues","level":"write","feature":"issue tracking","min_hive_version":"v6.0.0","rationale":"agents file issues","since":"2026-12-01"},
 {"name":"workflows","level":"write","feature":"merging workflow edits"}]}`

// useManifestFile points the manifest loader at a temp file for one test.
func useManifestFile(t *testing.T) string {
	t.Helper()
	t.Setenv(permissionsManifestEnv, "")
	path := filepath.Join(t.TempDir(), "app-permissions-manifest.json")
	old := permissionsManifestPath
	permissionsManifestPath = path
	t.Cleanup(func() { permissionsManifestPath = old })
	return path
}

func writeManifest(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func manifestVersion(s *HubServer) int {
	if m := s.currentPermissionsManifest(); m != nil {
		return m.Version
	}
	return 0
}

func TestPermissionsManifestAbsentFileIsNotAnError(t *testing.T) {
	useManifestFile(t)
	s := newActivityHub()
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatalf("absent manifest: %v, want nil", err)
	}
	if m := s.currentPermissionsManifest(); m != nil {
		t.Fatalf("manifest = %+v, want none", m)
	}
}

func TestPermissionsManifestRefusalKeepsLastGood(t *testing.T) {
	path := useManifestFile(t)
	s := newActivityHub()
	writeManifest(t, path, manifestV1)
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatalf("valid manifest refused: %v", err)
	}
	if got := manifestVersion(s); got != 1 {
		t.Fatalf("version = %d, want 1", got)
	}

	bad := map[string]string{
		"not json":            `{"app_slug":`,
		"bad level":           `{"app_slug":"hive-app","version":2,"permissions":[{"name":"issues","level":"owner"}]}`,
		"no version":          `{"app_slug":"hive-app","permissions":[{"name":"issues","level":"write"}]}`,
		"no permissions":      `{"app_slug":"hive-app","version":2,"permissions":[]}`,
		"duplicate name":      `{"app_slug":"hive-app","version":2,"permissions":[{"name":"issues","level":"read"},{"name":"issues","level":"write"}]}`,
		"bad name":            `{"app_slug":"hive-app","version":2,"permissions":[{"name":"Issues!","level":"read"}]}`,
		"bad slug":            `{"app_slug":"Hive App","version":2,"permissions":[{"name":"issues","level":"read"}]}`,
		"zero version":        `{"app_slug":"hive-app","version":0,"permissions":[{"name":"issues","level":"read"}]}`,
		"same version edited": `{"app_slug":"hive-app","version":1,"permissions":[{"name":"issues","level":"admin"}]}`,
	}
	for name, body := range bad {
		writeManifest(t, path, body)
		if err := s.reloadPermissionsManifest(); err == nil {
			t.Errorf("%s: accepted, want refused", name)
		}
		m := s.currentPermissionsManifest()
		if m == nil || m.Version != 1 || len(m.Permissions) != 2 || m.Permissions[0].Level != "write" {
			t.Fatalf("%s: last good manifest not kept: %+v", name, m)
		}
	}

	// The file vanishing after a load keeps the last good manifest too.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.reloadPermissionsManifest(); err == nil {
		t.Error("removed manifest: accepted, want refused")
	}
	if got := manifestVersion(s); got != 1 {
		t.Fatalf("after removal version = %d, want 1", got)
	}

	// Re-reading the identical manifest is a no-op, and a newer one wins.
	writeManifest(t, path, manifestV1)
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatalf("unchanged manifest refused: %v", err)
	}
	writeManifest(t, path, `{"app_slug":"hive-app","version":2,"permissions":[{"name":"issues","level":"admin"}]}`)
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatalf("newer manifest refused: %v", err)
	}
	if got := manifestVersion(s); got != 2 {
		t.Fatalf("version = %d, want 2", got)
	}

	// Rolling the file back to an older version is refused.
	writeManifest(t, path, manifestV1)
	if err := s.reloadPermissionsManifest(); err == nil {
		t.Error("older manifest: accepted, want refused")
	}
	if got := manifestVersion(s); got != 2 {
		t.Fatalf("after rollback version = %d, want 2", got)
	}
}

func TestPermissionsManifestEnvOverridesPath(t *testing.T) {
	useManifestFile(t)
	alt := filepath.Join(t.TempDir(), "configmap.json")
	writeManifest(t, alt, manifestV1)
	t.Setenv(permissionsManifestEnv, alt)
	s := newActivityHub()
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatal(err)
	}
	if got := manifestVersion(s); got != 1 {
		t.Fatalf("version = %d, want 1 from %s", got, permissionsManifestEnv)
	}
}

func getManifest(s *HubServer, bearer, hiveID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/hub/permissions-manifest", nil)
	if bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
	if hiveID != "" {
		req.Header.Set("X-Hive-ID", hiveID)
	}
	rec := httptest.NewRecorder()
	s.handlePermissionsManifest(rec, req)
	return rec
}

func TestPermissionsManifestEndpoint(t *testing.T) {
	path := useManifestFile(t)
	s := newActivityHub()

	if rec := getManifest(s, heartbeatBearer(testHubSecret, "mf-hive"), "mf-hive"); rec.Code != http.StatusNotFound {
		t.Fatalf("no manifest: status %d, want 404", rec.Code)
	}

	writeManifest(t, path, manifestV1)
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatal(err)
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"no bearer":         getManifest(s, "", "mf-hive"),
		"no hive id":        getManifest(s, heartbeatBearer(testHubSecret, "mf-hive"), ""),
		"other hive bearer": getManifest(s, heartbeatBearer(testHubSecret, "other-hive"), "mf-hive"),
		"wrong secret":      getManifest(s, heartbeatBearer("not-the-secret", "mf-hive"), "mf-hive"),
	} {
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "workflows") {
			t.Errorf("%s: manifest leaked to an unauthenticated caller", name)
		}
	}

	rec := getManifest(s, heartbeatBearer(testHubSecret, "mf-hive"), "mf-hive")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != `"1"` {
		t.Errorf("ETag = %q, want \"1\"", got)
	}
	var m PermissionsManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.AppSlug != "hive-app" || m.Version != 1 || len(m.Permissions) != 2 {
		t.Fatalf("served manifest = %+v", m)
	}
	p := m.Permissions[0]
	if p.Name != "issues" || p.Level != "write" || p.Feature != "issue tracking" || p.MinHiveVersion != "v6.0.0" || p.Rationale != "agents file issues" || p.Since != "2026-12-01" {
		t.Errorf("permission fields not served intact: %+v", p)
	}
}

const manifestHeartbeatBody = `{"hive_id":"proto-hive","org":"acme","primary_repo":"r","repos":["r"],
 "github_app_slug":"hive-app","github_app_id":7,"github_installation_id":42}`

func grantLookup(grants map[int64]installationGrantView) func(int64) (installationGrantView, bool) {
	return func(id int64) (installationGrantView, bool) {
		g, ok := grants[id]
		return g, ok
	}
}

func TestHeartbeatCarriesManifestVersionAndRecheck(t *testing.T) {
	path := useManifestFile(t)

	// No manifest configured: neither field is sent.
	s := newActivityHub()
	raw := postProtocolHeartbeat(t, s, manifestHeartbeatBody)
	if _, ok := raw["permissions_manifest_version"]; ok {
		t.Fatalf("no manifest: response carries permissions_manifest_version: %s", raw["permissions_manifest_version"])
	}

	writeManifest(t, path, manifestV1)
	cases := []struct {
		name        string
		grant       *installationGrantView
		wantMissing []PermissionGap
	}{
		{name: "no recorded grant"},
		{
			name:  "grant meets manifest",
			grant: &installationGrantView{Account: "acme", AppID: 7, Permissions: map[string]string{"issues": "admin", "workflows": "write"}},
		},
		{
			name:  "grant short",
			grant: &installationGrantView{Account: "ACME", AppID: 7, Permissions: map[string]string{"issues": "read"}},
			wantMissing: []PermissionGap{
				{Name: "issues", Required: "write", Granted: "read"},
				{Name: "workflows", Required: "write"},
			},
		},
		{
			name:  "short grant belongs to another org",
			grant: &installationGrantView{Account: "victim", AppID: 7, Permissions: map[string]string{}},
		},
		{
			name:  "short grant for another App",
			grant: &installationGrantView{Account: "acme", AppID: 99, Permissions: map[string]string{}},
		},
		{
			name:  "suspended installation",
			grant: &installationGrantView{Account: "acme", AppID: 7, Permissions: map[string]string{}, Suspended: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newActivityHub()
			if err := s.reloadPermissionsManifest(); err != nil {
				t.Fatal(err)
			}
			grants := map[int64]installationGrantView{}
			if tc.grant != nil {
				grants[42] = *tc.grant
			}
			s.installationGrantLookup = grantLookup(grants)

			raw := postProtocolHeartbeat(t, s, manifestHeartbeatBody)
			var version int
			if err := json.Unmarshal(raw["permissions_manifest_version"], &version); err != nil || version != 1 {
				t.Fatalf("permissions_manifest_version = %s, want 1", raw["permissions_manifest_version"])
			}
			field, ok := raw["permission_recheck"]
			if tc.wantMissing == nil {
				if ok {
					t.Fatalf("permission_recheck = %s, want absent", field)
				}
				return
			}
			if !ok {
				t.Fatal("permission_recheck absent, want present")
			}
			var rc PermissionRecheck
			if err := json.Unmarshal(field, &rc); err != nil {
				t.Fatal(err)
			}
			if rc.ManifestVersion != 1 || rc.InstallationID != 42 {
				t.Errorf("recheck = %+v, want manifest_version 1, installation_id 42", rc)
			}
			if len(rc.Missing) != len(tc.wantMissing) {
				t.Fatalf("missing = %+v, want %+v", rc.Missing, tc.wantMissing)
			}
			for i := range tc.wantMissing {
				if rc.Missing[i] != tc.wantMissing[i] {
					t.Errorf("missing[%d] = %+v, want %+v", i, rc.Missing[i], tc.wantMissing[i])
				}
			}
		})
	}
}

func TestHeartbeatRecheckRequiresManifestApp(t *testing.T) {
	path := useManifestFile(t)
	writeManifest(t, path, manifestV1)
	s := newActivityHub()
	if err := s.reloadPermissionsManifest(); err != nil {
		t.Fatal(err)
	}
	s.installationGrantLookup = grantLookup(map[int64]installationGrantView{
		42: {Account: "acme", Permissions: map[string]string{}},
	})
	body := strings.Replace(manifestHeartbeatBody, `"github_app_slug":"hive-app"`, `"github_app_slug":"ghe-app"`, 1)
	raw := postProtocolHeartbeat(t, s, body)
	if field, ok := raw["permission_recheck"]; ok {
		t.Fatalf("hive on another App got permission_recheck: %s", field)
	}
}
