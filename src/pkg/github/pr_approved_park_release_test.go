package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// TestClearApprovedDecisionPark: a trusted merger's Approve on the current
// head answers a decision park the hive wrote before it (hivecommons/hive#27759).
func TestClearApprovedDecisionPark(t *testing.T) {
	for _, tc := range []struct {
		name, parkedBy, reviewer, state, commit, submitted, extraLabel string
		wantClear, olderRequest                                        bool
	}{
		{name: "trusted approval of this head after the park", wantClear: true},
		{name: "older change request listed after approval", wantClear: true, olderRequest: true},
		{name: "approval before the park", submitted: "2026-12-28T09:00:00Z"},
		{name: "approval of another head", commit: "oldhead"},
		{name: "untrusted reviewer", reviewer: "mallory"},
		{name: "changes requested", state: "CHANGES_REQUESTED"},
		{name: "a person applied needs-human", parkedBy: "maintainer"},
		{name: "held", extraLabel: "hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			or := func(v, def string) string {
				if v != "" {
					return v
				}
				return def
			}
			removes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/repos/o/r/issues/399/timeline":
					json.NewEncoder(w).Encode([]map[string]any{
						{"event": "labeled", "label": map[string]string{"name": "needs-human"}, "actor": map[string]string{"login": or(tc.parkedBy, testHiveAppBotLogin)}, "created_at": "2026-12-28T10:36:48Z"},
					})
				case r.URL.Path == "/repos/o/r/pulls/399/reviews":
					reviews := []map[string]any{
						{"state": or(tc.state, "APPROVED"), "commit_id": or(tc.commit, "head1"), "submitted_at": or(tc.submitted, "2026-12-28T12:30:00Z"), "user": map[string]string{"login": or(tc.reviewer, "bob"), "type": "User"}},
					}
					if tc.olderRequest {
						reviews = append(reviews, map[string]any{
							"state": "CHANGES_REQUESTED", "commit_id": "head1", "submitted_at": "2026-12-28T11:00:00Z",
							"user": map[string]string{"login": "bob", "type": "User"},
						})
					}
					json.NewEncoder(w).Encode(reviews)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/399/labels/"):
					removes++
					fmt.Fprint(w, "[]")
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := NewClientForTest(srv.URL, "o/r", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			c.SetAppBotLogin(testHiveAppBotLogin)
			c.SetMergeReviewVerdictGate(nil, func(login string) bool { return login == "bob" })

			labels := []string{"needs-human", PRNeedsDecisionStageLabel, "bug"}
			if tc.extraLabel != "" {
				labels = append(labels, tc.extraLabel)
			}
			pr := &gh.PullRequest{Number: gh.Ptr(399), Head: &gh.PullRequestBranch{SHA: gh.Ptr("head1")}}
			got := c.clearApprovedDecisionPark(context.Background(), "o/r", pr, labels)
			cleared := !hasExactLabel(got, "needs-human") && !hasExactLabel(got, PRNeedsDecisionStageLabel)
			if cleared != tc.wantClear {
				t.Fatalf("labels = %v, want clear %v", got, tc.wantClear)
			}
			if !hasExactLabel(got, "bug") {
				t.Fatal("unrelated label removed")
			}
			want := 0
			if tc.wantClear {
				want = 2
			}
			if removes != want {
				t.Fatalf("removes = %d, want %d", removes, want)
			}
		})
	}
}
