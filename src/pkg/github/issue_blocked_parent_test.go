package github

import (
	"context"
	"strings"
	"testing"
)

// An open parent or child cannot hold an issue back (#29179).
func TestReconcileBlockedIssuesLiftsBlockOnRelatedIssue(t *testing.T) {
	for _, tc := range []struct {
		name    string
		target  string
		blocker string
	}{
		{
			name:    "parent",
			target:  `{"number":9500,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/2"}`,
			blocker: `{"number":2,"state":"open"}`,
		},
		{
			name:    "child",
			target:  `{"number":9500,"state":"open"}`,
			blocker: `{"number":2,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/9500"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBlockedSuccessorFake()
			f.issues["o/r#9500"] = tc.target
			f.issues["o/r#2"] = tc.blocker
			c := testClient(t, f.server(t).URL)
			rows := []RepoWorkIssue{blockedSuccessorRow(9500, "o/r#2")}
			res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
			if res.Unblocked != 1 || res.Errors != 0 {
				t.Fatalf("result = %+v, want Unblocked=1 Errors=0", res)
			}
			if len(f.removed) != 1 || f.removed[0] != "o/r#9500 blocked" {
				t.Fatalf("the blocked label must come off o/r#9500, removed=%v", f.removed)
			}
			if notes := f.posts["o/r#9500"]; len(notes) != 1 || !strings.Contains(notes[0], "o/r#2") || !strings.Contains(notes[0], "own parent or child") {
				t.Fatalf("want one note explaining why o/r#2 cannot hold the issue back, got %v", notes)
			}
			if f.called("GET /repos/o/r/issues/2/timeline") {
				t.Fatal("an open parent or child needs no merge to release the block")
			}
		})
	}
}

// A failed relationship lookup leaves the block for the next sweep (#29179).
func TestReconcileBlockedIssuesKeepsBlockWhenRelationshipLookupFails(t *testing.T) {
	f := newBlockedSuccessorFake()
	f.issues["o/r#2"] = `{"number":2,"state":"open"}`
	// The blocker reads successfully. Only the target's parent lookup fails.
	f.issues["o/r#9501"] = `{"number":9501,"state":"open","parent_issue_url":123}`
	c := testClient(t, f.server(t).URL)
	rows := []RepoWorkIssue{blockedSuccessorRow(9501, "o/r#2")}
	res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
	if res.Unblocked != 0 || res.Errors != 1 {
		t.Fatalf("result = %+v, want Unblocked=0 Errors=1", res)
	}
	if len(f.removed) != 0 || len(f.posts["o/r#9501"]) != 0 {
		t.Fatalf("lookup failure must leave the block in place without a note, removed=%v notes=%v", f.removed, f.posts)
	}
}
