package automerge

import (
	"context"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#27210, 2026-12-26: another pull request merged, and GitHub
// reported the conflict with the new base only when the merge train read the
// pull request again. The head had not moved, but the wait said the snapshot
// changed. The stage then alternated between two reasons on one head until the
// stall fallback parked the pull request for a person.
func TestBasePreparationNamesAConflictFoundAtAdmission(t *testing.T) {
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	admit := func(head string) string {
		t.Helper()
		reason, err := c.admitBasePreparation(context.Background(), "acme", "widget", "main", 1, head, stageLaneTrusted, false)
		if err != nil {
			t.Fatal(err)
		}
		return reason
	}
	api.prs[1].Mergeable, api.prs[1].MergeableState = gh.Ptr(false), gh.Ptr("dirty")
	if got, want := admit("older-head"), basePreparationPrefix+"snapshot-changed"; got != want {
		t.Fatalf("the head moved: reason = %q, want %q", got, want)
	}
	if got := admit("head1"); got != "conflicting" {
		t.Fatalf("a conflict on an unchanged head: reason = %q, want %q", got, "conflicting")
	}
	if api.updates[1] != 0 {
		t.Fatalf("branch updates = %d, want none on a conflicting head", api.updates[1])
	}
}
