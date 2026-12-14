package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestAppIdentityResolvesOwnerSlugAndPermissions pins the fix for the
// permission banner's 404ing link: the App owner comes from GET /app, not from
// the installation's account.
func TestAppIdentityResolvesOwnerSlugAndPermissions(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, testKeyBits)
	if err != nil {
		t.Fatalf("generating test key: %v", err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got == "" {
			t.Errorf("GET /app carried no App JWT")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 12345,
			"slug": "hivecommons-hive",
			"owner": {"login": "kubestellar", "type": "Organization"},
			"permissions": {"issues": "write", "contents": "read", "organization_hooks": "write"}
		}`))
	}))
	defer srv.Close()

	auth := &AppAuth{appID: 5686, installationID: 1, key: key, logger: appStateTestLogger(), apiURL: srv.URL}
	got, err := auth.Identity(context.Background())
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if got.Owner != "kubestellar" || got.OwnerType != "Organization" || got.Slug != "hivecommons-hive" {
		t.Fatalf("identity = %+v, want owner kubestellar/slug hivecommons-hive", got)
	}
	if got.Permissions["organization_hooks"] != "write" || got.Permissions["contents"] != "read" {
		t.Fatalf("permissions = %v", got.Permissions)
	}

	// A second call is served from cache: no extra GET /app.
	if _, err := auth.Identity(context.Background()); err != nil {
		t.Fatalf("cached Identity: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("GET /app calls = %d, want 1 (cached)", n)
	}
}

func TestAppIdentityErrorsWhenOwnerMissing(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, testKeyBits)
	if err != nil {
		t.Fatalf("generating test key: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// No owner: a settings link cannot be built safely.
		_, _ = w.Write([]byte(`{"slug":"hive-app","permissions":{"issues":"write"}}`))
	}))
	defer srv.Close()
	auth := &AppAuth{appID: 5686, installationID: 1, key: key, logger: appStateTestLogger(), apiURL: srv.URL}
	if _, err := auth.Identity(context.Background()); err == nil {
		t.Fatal("Identity returned no error without an App owner")
	}
}

// TestAppPermissionsURLUsesAppOwnerNotInstallationAccount pins the URL shape
// the bug report asked for.
func TestAppPermissionsURLUsesAppOwnerNotInstallationAccount(t *testing.T) {
	d := AppAuthDiagnosis{
		ExpectedAccount: "hivecommons", // installation account — deliberately wrong for the link
		AppOwner:        "kubestellar",
		AppOwnerType:    "Organization",
		AppSlug:         "hivecommons-hive",
	}
	if got, want := d.AppPermissionsURL(), "https://github.com/organizations/kubestellar/settings/apps/hivecommons-hive/permissions"; got != want {
		t.Fatalf("AppPermissionsURL = %q, want %q", got, want)
	}
	// No App owner resolved: no guessed link.
	unknown := AppAuthDiagnosis{ExpectedAccount: "hivecommons", AppSlug: "hivecommons-hive"}
	if got := unknown.AppPermissionsURL(); got != "" {
		t.Fatalf("AppPermissionsURL without an App owner = %q, want empty", got)
	}
	// A user-owned App uses the personal settings form.
	user := AppAuthDiagnosis{AppOwner: "someone", AppOwnerType: "User", AppSlug: "hive-app"}
	if got, want := user.AppPermissionsURL(), "https://github.com/settings/apps/hive-app/permissions"; got != want {
		t.Fatalf("user-owned AppPermissionsURL = %q, want %q", got, want)
	}
}
