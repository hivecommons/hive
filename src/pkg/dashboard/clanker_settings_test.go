package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Tests for the dashboard half of the clanker-requested settings
// (hivecommons/hive#23935): the hive-wide policy and per-repository overrides
// round-trip, a bad value is refused, and the account and notice helpers work
// without owner or with an unknown login refused.

func TestHandleGovernorLabels_ClankerPolicyRoundTrip(t *testing.T) {
	srv := newFullServer(t)
	body := `{"reporter_trust":{"clanker_requested":true,"clanker_requested_action":"close",
		"clanker_requested_approved_tiers":[],
		"clanker_requested_approved_users":[{"id":1234567,"login":"someone"}],
		"clanker_requested_close_message":"closed: see the relay","clanker_requested_park_message":"parked"}}`
	w := httptest.NewRecorder()
	srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", body))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	rt := srv.deps.Config.Project.IssueFilter.ReporterTrust
	if got := rt.EffectiveClankerRequestedAction().String(); got != "close" {
		t.Errorf("action = %q, want close", got)
	}
	if rt.ClankerRequestedApprovedTiers == nil || len(*rt.ClankerRequestedApprovedTiers) != 0 {
		t.Errorf("approved tiers = %v, want an explicit empty set", rt.ClankerRequestedApprovedTiers)
	}
	if len(rt.ClankerRequestedApprovedUsers) != 1 || rt.ClankerRequestedApprovedUsers[0].ID != 1234567 {
		t.Errorf("approved users = %+v", rt.ClankerRequestedApprovedUsers)
	}
	if rt.ClankerRequestedCloseMessage != "closed: see the relay" || rt.ClankerRequestedParkMessage != "parked" {
		t.Errorf("messages = %q / %q", rt.ClankerRequestedCloseMessage, rt.ClankerRequestedParkMessage)
	}
	got := decodeGovernorConfigGet(t, srv)["reporterTrust"].(map[string]any)
	if got["clankerRequestedAction"] != "close" {
		t.Errorf("GET clankerRequestedAction = %v, want close", got["clankerRequestedAction"])
	}
	if tiers, ok := got["clankerRequestedApprovedTiers"].([]any); !ok || len(tiers) != 0 {
		t.Errorf("GET clankerRequestedApprovedTiers = %v, want an explicit empty list", got["clankerRequestedApprovedTiers"])
	}
	if got["knownContributorTiers"] == nil || got["defaultClankerCloseMessage"] == "" {
		t.Error("GET lacks the tier vocabulary or the default notice wording the editor resets to")
	}
}

func TestHandleGovernorLabels_ClankerPolicyRejectsBadValues(t *testing.T) {
	cases := map[string]string{
		"unknown tier":      `{"reporter_trust":{"clanker_requested_approved_tiers":["wizard"]}}`,
		"unknown action":    `{"reporter_trust":{"clanker_requested_action":"delete"}}`,
		"malformed account": `{"reporter_trust":{"clanker_requested_approved_users":[{"id":0,"login":"x"}]}}`,
		"over-long notice":  `{"reporter_trust":{"clanker_requested_close_message":"` + strings.Repeat("x", 4001) + `"}}`,
	}
	for name, body := range cases {
		srv := newFullServer(t)
		w := httptest.NewRecorder()
		srv.handleGovernorLabels(w, ownerPUT(t, "/api/config/governor/labels", body))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: code = %d, want 400; body = %s", name, w.Code, w.Body.String())
		}
	}
}

func TestHandleGovernorRepos_ClankerOverrides(t *testing.T) {
	srv := newFullServer(t)
	body := `{"repoClankerRequested":{"testrepo":{"action":"close","approvedTiers":[],
		"approvedUsers":[{"id":5,"login":"maint"}],"closeMessage":"bye"}}}`
	w := httptest.NewRecorder()
	srv.handleGovernorRepos(w, ownerPUT(t, "/api/config/governor/repos", body))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	p := srv.deps.Config.ClankerRequestedPolicyForRepo("testrepo")
	if p.Action != "close" {
		t.Errorf("action = %q, want close", p.Action)
	}
	if p.ApprovedTiers == nil || len(p.ApprovedTiers) != 0 {
		t.Errorf("tiers = %v, want an explicitly empty set distinct from inherit", p.ApprovedTiers)
	}
	if _, ok := p.ApprovedIDs[5]; !ok {
		t.Errorf("approved account 5 missing from %v", p.ApprovedIDs)
	}

	// A JSON null clears every override for the repository.
	w = httptest.NewRecorder()
	srv.handleGovernorRepos(w, ownerPUT(t, "/api/config/governor/repos", `{"repoClankerRequested":{"testrepo":null}}`))
	if w.Code != http.StatusOK {
		t.Fatalf("clear code = %d, body = %s", w.Code, w.Body.String())
	}
	if _, ok := srv.deps.Config.RepoPolicyFor("testrepo"); ok {
		if rp, _ := srv.deps.Config.RepoPolicyFor("testrepo"); rp.ClankerRequestedAction != nil {
			t.Fatalf("clearing left the action override: %+v", rp)
		}
	}
}

func TestHandleGovernorRepos_ClankerOverrideRefused(t *testing.T) {
	srv := newFullServer(t)
	w := httptest.NewRecorder()
	srv.handleGovernorRepos(w, ownerPUT(t, "/api/config/governor/repos", `{"repoClankerRequested":{"testrepo":{"action":"park"}}}`))
	// park is a valid action; this asserts the happy path is accepted...
	if w.Code != http.StatusOK {
		t.Fatalf("valid action refused: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	srv.handleGovernorRepos(w, ownerPUT(t, "/api/config/governor/repos", `{"repoClankerRequested":{"testrepo":{"action":"delete"}}}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid action code = %d, want 400", w.Code)
	}
}

func TestHandleClankerAccountResolve(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/alice" {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 4242, "login": "alice"})
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	srv := newFullServer(t)
	srv.deps.GHClient = ghpkg.NewClientForTest(ts.URL, "o", []string{"r"}, slog.Default())

	req := httptest.NewRequest("POST", "/api/clanker-requested/accounts/resolve", strings.NewReader(`{"login":"alice"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w := httptest.NewRecorder()
	srv.handleClankerAccountResolve(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	var got map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got["id"] != float64(4242) || got["login"] != "alice" {
		t.Fatalf("resolved = %v, want id 4242 login alice", got)
	}

	req = httptest.NewRequest("POST", "/api/clanker-requested/accounts/resolve", strings.NewReader(`{"login":"ghost"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w = httptest.NewRecorder()
	srv.handleClankerAccountResolve(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown login code = %d, want 404", w.Code)
	}
}

func TestHandleClankerAccountResolveRefusesNonOwner(t *testing.T) {
	srv := newFullServer(t)
	req := httptest.NewRequest("POST", "/api/clanker-requested/accounts/resolve", strings.NewReader(`{"login":"alice"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleClankerAccountResolve(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403 for a non-owner", w.Code)
	}
}

func TestHandleClankerNoticePreview(t *testing.T) {
	srv := newFullServer(t)
	req := httptest.NewRequest("POST", "/api/clanker-requested/notice/preview",
		strings.NewReader(`{"kind":"close","message":"Closed; see {linked_issues}. Setup: {relay_setup_url}","addendum":"Be kind."}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w := httptest.NewRecorder()
	srv.handleClankerNoticePreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	var got map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if !strings.Contains(got["rendered"], "#123") || !strings.Contains(got["rendered"], "contributor-relay.md") {
		t.Fatalf("rendered preview lacks the example issue or relay link: %q", got["rendered"])
	}
	if !strings.HasSuffix(got["rendered"], "Be kind.") {
		t.Fatalf("addendum did not render after the notice: %q", got["rendered"])
	}
	// The preview answers both cases the built-in wording splits on
	// (hivecommons/hive#28580): with and without a linked issue.
	if !strings.HasSuffix(got["renderedWithoutLinkedIssues"], "Be kind.") {
		t.Fatalf("no-issue preview lacks the addendum: %q", got["renderedWithoutLinkedIssues"])
	}
	if strings.Contains(got["renderedWithoutLinkedIssues"], "{linked_issues}") || strings.Contains(got["renderedWithoutLinkedIssues"], "#123") {
		t.Fatalf("no-issue preview must drop the linked-issue line: %q", got["renderedWithoutLinkedIssues"])
	}

	over := httptest.NewRequest("POST", "/api/clanker-requested/notice/preview",
		strings.NewReader(`{"kind":"close","message":"`+strings.Repeat("x", 4001)+`"}`))
	over.Header.Set("Content-Type", "application/json")
	over.Header.Set("X-Hive-Role", "owner")
	over.Header.Set(ownerRoleVerifiedHeader, "true")
	w = httptest.NewRecorder()
	srv.handleClankerNoticePreview(w, over)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("over-long preview code = %d, want 400", w.Code)
	}
}

func TestHandleClankerNoticePreview_ContributeURL(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.Config.Dashboard.PublicURL = "https://hive.example.test"
	req := httptest.NewRequest("POST", "/api/clanker-requested/notice/preview",
		strings.NewReader(`{"kind":"close","message":"Join at {contribute_url}."}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(ownerRoleVerifiedHeader, "true")
	w := httptest.NewRecorder()
	srv.handleClankerNoticePreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	var got map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	want := "Join at [this hive's contributor page](https://hive.example.test/contribute)."
	if !strings.Contains(got["rendered"], want) {
		t.Fatalf("rendered preview lacks %q: %q", want, got["rendered"])
	}
}
