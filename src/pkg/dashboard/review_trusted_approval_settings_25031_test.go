package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// review.trusted_approval_satisfies (hivecommons/hive#24888, dashboard and
// admin-MCP control hivecommons/hive#25031) is off by default, owner only,
// set by PUT /api/config/review, left alone when the key is absent, audited
// as a config_review entry naming the caller, and read back by GET.
func TestReviewConfigPut_TrustedApprovalSatisfies(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.TrustedApprovalSatisfies {
		t.Fatal("review.trusted_approval_satisfies must default off")
	}

	if rec := doPutNoRole(s, "/api/config/review", `{"trusted_approval_satisfies":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Review.TrustedApprovalSatisfies {
		t.Fatal("refused write still turned trusted_approval_satisfies on")
	}

	putAs := func(user string, body map[string]any) *httptest.ResponseRecorder {
		var b bytes.Buffer
		if err := json.NewEncoder(&b).Encode(body); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/config/review", &b)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hive-User", user)
		markOwnerRequest(req)
		s.mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := putAs("alice", map[string]any{"trusted_approval_satisfies": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT trusted_approval_satisfies=true: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.TrustedApprovalSatisfies {
		t.Fatal("trusted_approval_satisfies=true not applied")
	}
	audited := false
	for _, row := range s.audit.Recent(0) {
		if row.Action == "config_review" && row.User == "alice" && row.Detail == "section=review" {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("the owner's PUT left no config_review audit entry naming alice: %+v", s.audit.Recent(0))
	}

	if rec := putAs("alice", map[string]any{"require_approval": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT without the key: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.TrustedApprovalSatisfies {
		t.Fatal("an absent trusted_approval_satisfies key changed the stored value")
	}
	if !s.deps.Config.Review.RequireApproval {
		t.Fatal("require_approval=true not applied")
	}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"trusted_approval_satisfies":true`) {
		t.Fatalf("GET review must expose the setting: %d %s", rec.Code, rec.Body.String())
	}

	if rec := putAs("alice", map[string]any{"trusted_approval_satisfies": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT trusted_approval_satisfies=false: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.TrustedApprovalSatisfies {
		t.Fatal("trusted_approval_satisfies=false not applied")
	}
}

// Settings → Review Gate has the owner's toggle for
// review.trusted_approval_satisfies, next to require_approval, with its YAML
// key and a help mark; the generic review toggle stages it for the review
// save.
func TestReviewGateTrustedApprovalSatisfiesControl(t *testing.T) {
	html := indexHTML(t)
	features := extractJSFunction(t, html, "renderGovFeatures")
	for _, want := range []string{
		`data-action="toggleConfigSwitch" data-section="review" data-key="trusted_approval_satisfies"`,
		"rv.trusted_approval_satisfies ? 'on' : ''",
		"yamlHint('review.trusted_approval_satisfies')",
		"settingHelpMark('review-swarm', 'a-trusted-approval-in-place-of-a-missing-verdict'",
	} {
		if !strings.Contains(features, want) {
			t.Fatalf("Settings → Review Gate has no %q", want)
		}
	}
}
