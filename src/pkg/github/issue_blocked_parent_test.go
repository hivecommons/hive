package github

import (
	"context"
	"strings"
	"testing"
)

func TestReconcileBlockedIssuesLiftsBlockOnOwnParent(t *testing.T) {
	f := newBlockedSuccessorFake()
	f.issues["o/r#9500"] = `{"number":9500,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/2"}`
	f.issues["o/r#2"] = `{"number":2,"state":"open"}`
	c := testClient(t, f.server(t).URL)
	rows := []RepoWorkIssue{blockedSuccessorRow(9500, "o/r#2")}
	res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
	if res.Unblocked != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Unblocked=1 Errors=0", res)
	}
	if len(f.removed) != 1 || f.removed[0] != "o/r#9500 blocked" {
		t.Fatalf("the blocked label must come off o/r#9500, removed=%v", f.removed)
	}
	if notes := f.posts["o/r#9500"]; len(notes) != 1 || !strings.Contains(notes[0], "o/r#2") {
		t.Fatalf("want one note naming the parent, got %v", notes)
	}
	if f.called("GET /repos/o/r/issues/2/timeline") {
		t.Fatal("an open parent needs no merge to release the child")
	}
}
