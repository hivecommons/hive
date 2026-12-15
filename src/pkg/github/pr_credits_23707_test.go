package github

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// The enumeration reads a PR body's role credit marker into Credits, in
// order, for actionable, held and sidelined PRs alike, so the Activity
// Monitor can badge a PR row (hivecommons/hive#23707).
func TestFetchPRsCarriesCredits(t *testing.T) {
	want := []string{"spektacular", "decomposer:scanner", "consolidator:bundle"}
	marker := CreditMarker(want)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/pulls", prsHandler(t, []wirePR{
		{Number: 101, Title: "fix: bundled", Body: "Bundle.\n\n" + marker, User: wireUser{Login: "bot"}, CreatedAt: "2026-09-01T00:00:00Z"},
		{Number: 102, Title: "fix: held", Body: "Held.\n\n" + marker, User: wireUser{Login: "bot"}, Labels: []wireLabel{{Name: "hold"}}, CreatedAt: "2026-09-01T00:00:00Z"},
		{Number: 103, Title: "fix: plain", Body: "No marker.", User: wireUser{Login: "bot"}, CreatedAt: "2026-09-01T00:00:00Z"},
	}))
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widget"})

	actionable, _, heldPRs, _, _, _, _, err := c.fetchPRs(t.Context(), "widget", nil)
	if err != nil {
		t.Fatalf("fetchPRs: %v", err)
	}
	byNumber := map[int]PullRequest{}
	for _, pr := range actionable {
		byNumber[pr.Number] = pr
	}
	if got := byNumber[101].Credits; !reflect.DeepEqual(got, want) {
		t.Errorf("actionable #101 credits = %v, want %v", got, want)
	}
	if got := byNumber[103].Credits; len(got) != 0 {
		t.Errorf("unmarked #103 credits = %v, want none", got)
	}
	if len(heldPRs) != 1 || !reflect.DeepEqual(heldPRs[0].Credits, want) {
		t.Errorf("held PRs = %+v, want #102 with credits %v", heldPRs, want)
	}
	work := c.repoWorkPR("acme/widget", &gh.PullRequest{Number: gh.Ptr(104), Body: gh.Ptr("Draft.\n\n" + marker)}, nil, false, workBucketPRDraft, "Held draft")
	if !reflect.DeepEqual(work.Credits, want) {
		t.Errorf("sidelined draft credits = %v, want %v", work.Credits, want)
	}
}
