package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// A reviewer's standing review is their latest by submission time
// (reviewgate.Standing), not the last one the API happened to list.
func TestHasOutstandingChangesRequestedUsesSubmissionOrder(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 2, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-02T00:00:00Z", "user": map[string]string{"login": "reviewer"}},
				{"id": 1, "state": "APPROVED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": "reviewer"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/8/reviews":
			json.NewEncoder(w).Encode([]map[string]any{
				{"id": 4, "state": "APPROVED", "submitted_at": "2026-11-02T00:00:00Z", "user": map[string]string{"login": "Reviewer"}},
				{"id": 3, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": "reviewer"}},
			})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer api.Close()
	engine := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{})

	if st, err := engine.hasOutstandingChangesRequested(context.Background(), "acme", "widget", 7, ""); err != nil || !st.onHead {
		t.Fatalf("PR 7 blocked=%v err=%v, want the later-submitted change request to stand", st.onHead, err)
	}
	if st, err := engine.hasOutstandingChangesRequested(context.Background(), "acme", "widget", 8, ""); err != nil || st.reason("changes-requested") != "" {
		t.Fatalf("PR 8 blocked=%v err=%v, want the later-submitted approval to clear it", st.reason("changes-requested") != "", err)
	}
}

func TestStageStandingReviewsUseSubmissionOrder(t *testing.T) {
	const listing = `[
		{"id": 2, "state": "APPROVED", "submitted_at": "2026-11-02T00:00:00Z", "user": {"login": "reviewer", "type": "User"}},
		{"id": 1, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-01T00:00:00Z", "user": {"login": "reviewer", "type": "User"}}
	]`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/pulls/8/reviews" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(listing))
	}))
	defer api.Close()
	engine := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{})

	t.Run("person takeover", func(t *testing.T) {
		obs := stageObservation{Owner: "acme", Repo: "widget", Number: 8}
		if requester, err := engine.personChangeRequester(context.Background(), obs, StageLabelPolicy{}); err != nil || requester != "" {
			t.Fatalf("personChangeRequester = %q, %v, want no standing request", requester, err)
		}
	})
	t.Run("stage labels", func(t *testing.T) {
		var reviews []*gh.PullRequestReview
		if err := json.Unmarshal([]byte(listing), &reviews); err != nil {
			t.Fatal(err)
		}
		if requests := engine.standingChangeRequests(reviews); len(requests) != 0 {
			t.Fatalf("standingChangeRequests = %+v, want no standing request", requests)
		}
	})
}

func TestCurrentHeadApprovalsUsesSubmissionOrderAndReviewID(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id": 2, "state": "APPROVED", "commit_id": "head", "submitted_at": "2026-11-02T00:00:00Z", "user": {"login": "reviewer", "type": "User"}},
			{"id": 1, "state": "CHANGES_REQUESTED", "commit_id": "head", "submitted_at": "2026-11-02T00:00:00Z", "user": {"login": "reviewer", "type": "User"}},
			{"id": 3, "state": "APPROVED", "commit_id": "head", "submitted_at": "2026-11-02T00:00:00Z", "user": {"login": "other", "type": "User"}},
			{"id": 4, "state": "CHANGES_REQUESTED", "commit_id": "head", "submitted_at": "2026-11-01T00:00:00Z", "user": {"login": "other", "type": "User"}}
		]`))
	}))
	defer api.Close()
	engine := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{})
	approvals, _, err := engine.currentHeadApprovals(context.Background(), "acme", "widget", 8, "head")
	if err != nil || !approvals["reviewer"] || !approvals["other"] {
		t.Fatalf("currentHeadApprovals = %v, %v, want approvals 2 and 3 to stand", approvals, err)
	}
}
