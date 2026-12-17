package hub

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Hive description in the Request-a-Hive wizard (#24810). A requester says
// what the hive works on; the text is stored on the request, copied onto the
// hive at approval, and delivered to the spoke with the claim push so it
// becomes project.description, the line contributors see next to the hive's
// name.

// TestRequestedDescriptionReachesProvisionedHive follows the description from
// the wizard's POST to the claim push the spoke adopts.
func TestRequestedDescriptionReachesProvisionedHive(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	const want = "Bug fixes and docs for the Bluefin images"
	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_desc_ok", "desc-request-user")
	w := postProvisionRequest(t, srv, "ghp_desc_ok",
		`{"org":"my-org","github_host":"github.com","repos":"repo1","primary_repo":"repo1","acmm_level":2,"full_name":"Ada Lovelace","description":"  `+want+`  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("request with description: expected 200, got %d (body %s)", w.Code, w.Body.String())
	}
	pr := loadProvisionRequest("desc-request-user")
	if pr == nil {
		t.Fatal("request was not persisted")
	}
	if pr.Description != want {
		t.Fatalf("stored request Description = %q, want the trimmed %q", pr.Description, want)
	}

	mkUser(t, hubAdminUsername)
	s := &HubServer{logger: slog.Default(), hubSecret: testHubSecret, saveCh: make(chan struct{}, 1), clusters: map[string]ClusterConfig{"hive-oke": *dynamicCluster()}}
	// A recycled placeholder still carrying a previous tenant's description:
	// approval must replace it with the new requester's.
	saveSaaSHive(&SaaSHive{ID: "desc-ph", Owner: hubAdminUsername, Status: statusAvailable, ClusterID: "hive-oke", Description: "previous tenant"})
	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodPost, "/approve-prov", `{"hive_id":"desc-ph"}`, hubAdminUsername), "username", "desc-request-user")
	s.handleApproveProvision(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: expected 200, got %d (body %s)", rec.Code, rec.Body.String())
	}
	h := loadSaaSHive("desc-ph")
	if h == nil {
		t.Fatal("assigned hive record missing after approve")
	}
	if h.Description != want {
		t.Fatalf("hive Description = %q, want %q", h.Description, want)
	}

	// The spoke still reports its placeholder project: the claim push carries
	// the description so the spoke sets project.description.
	got := projectConfigForHiveID("desc-ph", "placeholder-org", nil, "", 0, "", "")
	if got == nil {
		t.Fatal("no claim push for an undelivered claim")
	}
	if got.Description != want {
		t.Errorf("claim push Description = %q, want %q", got.Description, want)
	}
}

// TestDescriptionNotPushedAfterClaimDelivered: once the claim is delivered the
// spoke's Settings own project.description. A later push for another reason
// (here the vanity URL) must not carry it, or an owner who cleared the field
// would get the wizard text back.
func TestDescriptionNotPushedAfterClaimDelivered(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	saveSaaSHive(&SaaSHive{
		ID: "desc-delivered", Status: statusAssigned, Org: "my-org",
		Repos: []string{"repo1"}, PrimaryRepo: "repo1", ACMMLevel: 2,
		RequestedACMMLevel: 2, ACMMDelivered: true, ClaimDelivered: true,
		VanityURL: "https://my-org-repo1.hive.hivecommons.dev", Description: "wizard text",
	})
	got := projectConfigForHiveID("desc-delivered", "my-org", []string{"repo1"}, "repo1", 2, "https://old.example", "")
	if got == nil {
		t.Fatal("expected a vanity URL push")
	}
	if got.Description != "" {
		t.Errorf("post-delivery push carries Description = %q, want empty", got.Description)
	}
}

// TestRequestProvisionRejectsInvalidDescription: the description is public
// text, so it gets config.ValidateHiveDescription's rules at the door.
func TestRequestProvisionRejectsInvalidDescription(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	srv := newHubServerForTest(t)

	for i, bad := range []string{
		strings.Repeat("a", 201),
		"See https://example.com for details",
		"<b>bold</b> hive",
		"two\\nlines",
	} {
		token := "ghp_desc_bad_" + string(rune('a'+i))
		user := "desc-bad-user-" + string(rune('a'+i))
		authAsForgeTester(t, token, user)
		w := postProvisionRequest(t, srv, token,
			`{"org":"my-org","github_host":"github.com","repos":"repo1","full_name":"Ada Lovelace","description":"`+bad+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Errorf("description %q: expected 400, got %d (body %s)", bad, w.Code, w.Body.String())
			continue
		}
		if !strings.Contains(w.Body.String(), "description") {
			t.Errorf("description %q: error should name the field, got %s", bad, w.Body.String())
		}
		if loadProvisionRequest(user) != nil {
			t.Errorf("description %q: a refused request was persisted", bad)
		}
	}
}

// TestRequestProvisionWithoutDescriptionUnchanged: the field is optional; a
// request without it is accepted and stores no description.
func TestRequestProvisionWithoutDescriptionUnchanged(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_desc_absent", "desc-absent-user")

	w := postProvisionRequest(t, srv, "ghp_desc_absent",
		`{"org":"my-org","github_host":"github.com","repos":"repo1","full_name":"Ada Lovelace"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("request without description: expected 200, got %d (body %s)", w.Code, w.Body.String())
	}
	if pr := loadProvisionRequest("desc-absent-user"); pr == nil || pr.Description != "" {
		t.Fatalf("stored request = %+v, want one with an empty Description", pr)
	}
}

// TestGetStartedWizardSendsDescription pins the wizard half: the Request step
// has the field and the submit body carries it, so the server path above is
// reachable from the page.
func TestGetStartedWizardSendsDescription(t *testing.T) {
	b, err := staticFS.ReadFile("static/get-started.html")
	if err != nil {
		t.Fatalf("read embedded static/get-started.html: %v", err)
	}
	page := string(b)
	for _, snippet := range []string{
		`id="req-description"`,
		`What this hive works on`,
		`description: descriptionValue()`,
		`prefillDescription(repo);`,
		`if (!checkDescription())`,
	} {
		if !strings.Contains(page, snippet) {
			t.Errorf("get-started.html is missing %q: the description field is not wired", snippet)
		}
	}
}
