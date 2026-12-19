package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// TestCloseOnMergeRefsOnlyAndPartiallyAddressedStayOpen is v5 #19956 on v6's
// close-on-merge design: a claim (claim-ledger row or covered-by-PR comment,
// passed as claimMetadata, or a branch named after the issue) never outranks
// the merged PR's own non-closing reference, and hive/partially-addressed
// holds the issue open unless the PR names it with a closing keyword.
func TestCloseOnMergeRefsOnlyAndPartiallyAddressedStayOpen(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		head          string
		claimMetadata bool
		labels        []string
		wantClosed    bool
		wantAction    CloseOnMergeAction
		wantReason    string
	}{
		// (a) A claim plus `Refs #N` leaves the issue open.
		{name: "ledger or comment claim with Refs", body: "Refs #7", head: "scanner/other", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "partially_addressed"},
		{name: "ledger or comment claim with Part of", body: "Part of #7", head: "scanner/other", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "partially_addressed"},
		{name: "claim and issue branch with Refs", body: "Refs #7 (partial)", head: "scanner/fix-7", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "partially_addressed"},
		{name: "issue branch alone with Refs", body: "Refs #7", head: "scanner/fix-7", wantAction: CloseOnMergeSkipped, wantReason: "partially_addressed"},
		{name: "claim with closing keyword still closes", body: "Fixes #7", head: "scanner/fix-7", claimMetadata: true, wantClosed: true, wantAction: CloseOnMergeClosed, wantReason: "closed_completed"},
		// (c) #25114: a branch or claim never closes an issue when the PR closes a different one.
		{name: "issue branch and claim with a PR that closes another issue", body: "Closes #8\n\nRelated: #7 (not closed by this PR)", head: "scanner/fix-7", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "closes_other_issue"},
		{name: "issue branch with closing keywords for both issues closes", body: "Closes #8\nCloses #7", head: "scanner/fix-7", claimMetadata: true, wantClosed: true, wantAction: CloseOnMergeClosed, wantReason: "closed_completed"},
		{name: "issue branch with a prose closing keyword for another issue", body: "Fixes the crash in #8", head: "scanner/fix-7", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "closes_other_issue"},
		{name: "issue branch with a cross-repo closing keyword", body: "Closes other/repo#7", head: "scanner/fix-7", claimMetadata: true, wantAction: CloseOnMergeSkipped, wantReason: "closes_other_issue"},
		{name: "issue branch with a prose closing keyword for this issue closes", body: "Closes #8\nFixes the crash in #7", head: "scanner/fix-7", claimMetadata: true, wantClosed: true, wantAction: CloseOnMergeClosed, wantReason: "closed_completed"},
		// (b) hive/partially-addressed needs a closing keyword for the issue.
		{name: "partially addressed with claim only", body: "work", head: "scanner/other", claimMetadata: true, labels: []string{PartiallyAddressedLabel}, wantAction: CloseOnMergeSkipped, wantReason: "issue_marked_open"},
		{name: "partially addressed with issue branch only", body: "work", head: "scanner/fix-7", labels: []string{PartiallyAddressedLabel}, wantAction: CloseOnMergeSkipped, wantReason: "issue_marked_open"},
		{name: "partially addressed with Refs", body: "Refs #7", head: "scanner/fix-7", claimMetadata: true, labels: []string{PartiallyAddressedLabel}, wantAction: CloseOnMergeSkipped, wantReason: "partially_addressed"},
		{name: "partially addressed with closing keyword closes", body: "Fixes #7", head: "scanner/fix-7", claimMetadata: true, labels: []string{PartiallyAddressedLabel}, wantClosed: true, wantAction: CloseOnMergeClosed, wantReason: "closed_completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			closed := false
			issueLabels := make([]map[string]string, 0, len(tc.labels))
			for _, l := range tc.labels {
				issueLabels = append(issueLabels, map[string]string{"name": l})
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p := r.URL.Path
				switch {
				case r.Method == "GET" && p == "/repos/o/r/issues/7":
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "body": "body", "labels": issueLabels})
				case r.Method == "GET" && p == "/repos/o/r/issues/7/comments":
					_ = json.NewEncoder(w).Encode([]map[string]string{})
				case r.Method == "GET" && p == "/repos/o/r/issues/7/timeline":
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				case r.Method == "POST" && p == "/repos/o/r/issues/7/comments":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 1})
				case r.Method == "PATCH" && p == "/repos/o/r/issues/7":
					mu.Lock()
					closed = true
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "closed"})
				case r.Method == "DELETE" && strings.Contains(p, "/labels/"):
					w.WriteHeader(http.StatusNotFound)
				case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/labels/"):
					_ = json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(p, "/repos/o/r/labels/")})
				case r.Method == "POST" && p == "/repos/o/r/issues/7/labels":
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				default:
					t.Errorf("unexpected request %s %s", r.Method, p)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := newTestClient(t, srv, "o", []string{"r"})
			pr := mergedTestPR(42, "hive[bot]", tc.head, tc.body)
			res := c.closeIssueForMergedPRClaim(context.Background(), "o/r", 7, pr, tc.claimMetadata, CloseOnMergeOptions{
				Identity: HiveIdentity{AppLogin: "hive[bot]"},
			})
			mu.Lock()
			defer mu.Unlock()
			if closed != tc.wantClosed || res.Action != tc.wantAction || res.Reason != tc.wantReason {
				t.Fatalf("closed=%v result=%s/%s, want closed=%v %s/%s", closed, res.Action, res.Reason, tc.wantClosed, tc.wantAction, tc.wantReason)
			}
		})
	}
}
