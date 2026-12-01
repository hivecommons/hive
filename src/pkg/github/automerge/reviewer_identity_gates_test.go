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

// The merge gates stay on the author App when a reviewer App identity is
// installed (#20561, folded into #20562).

const testReviewerAppLogin = "example-reviewer[bot]"

func TestReviewerAppApprovalIsNotAQueueApproval(t *testing.T) {
	hc := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	hc.SetAppBotLogin(testHiveAppBotLogin)
	hc.SetReviewerIdentity(gh.NewClient(nil), testReviewerAppLogin)
	c := New(hc, Options{})
	reviewer := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr(testReviewerAppLogin)}}
	if c.isHiveAppReviewAuthor(reviewer) {
		t.Fatal("a reviewer App review must never count as the hive's queue approval")
	}
	author := &gh.PullRequestReview{User: &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}}
	if !c.isHiveAppReviewAuthor(author) {
		t.Fatal("the author App review must still count as the hive's queue approval")
	}
}

func TestReviewerAppChangeRequestBlocksMerge(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/reviews" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 2, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-02T00:00:00Z", "user": map[string]string{"login": testReviewerAppLogin}},
				{"id": 1, "state": "COMMENTED", "submitted_at": "2026-11-01T00:00:00Z", "user": map[string]string{"login": testHiveAppBotLogin}},
			})
			return
		}
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	}))
	defer api.Close()
	hc := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	hc.SetAppBotLogin(testHiveAppBotLogin)
	hc.SetReviewerIdentity(gh.NewClient(nil), testReviewerAppLogin)
	engine := New(hc, Options{})
	if st, err := engine.hasOutstandingChangesRequested(context.Background(), "acme", "widget", 7, ""); err != nil || !st.onHead {
		t.Fatalf("blocked=%v err=%v, want a standing reviewer App change request to block the merge", st.onHead, err)
	}
}
