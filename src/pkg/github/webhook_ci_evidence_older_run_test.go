package github

import (
	"testing"
	"time"
)

// An older run of a check can finish after a newer one, as a hung job does when
// it is cancelled at its time limit. The newer run is still the head's answer.
func TestOlderRunThatFinishesLastDoesNotReplaceTheNewerRun(t *testing.T) {
	passedAt := time.Date(2026, 12, 29, 5, 50, 6, 0, time.UTC)
	cancelledAt := time.Date(2026, 12, 29, 5, 50, 59, 0, time.UTC)
	listedAt := passedAt.Add(time.Second)
	restore := ResetCIEvidenceForTest(func() time.Time { return cancelledAt.Add(time.Second) })
	defer restore()

	appID := githubActionsAppID
	const name = "Sign-off survives the squash"
	passed := PRActivityCheck{Name: name, State: "completed", Conclusion: "success", ID: 162284414921, NodeID: "CR_new", AppID: &appID, Head: "sha-1", Since: &passedAt}
	cancelled := PRActivityCheck{Name: name, State: "completed", Conclusion: "cancelled", ID: 162282953403, NodeID: "CR_old", AppID: &appID, Head: "sha-1", Since: &cancelledAt}

	RecordCIListingForTest("org/repo", "sha-1", &PRCIActivity{Head: "sha-1", ObservedAt: &listedAt, Checks: []PRActivityCheck{passed}})
	RecordCIEvidenceForTest("org/repo", "sha-1", []PRActivityCheck{cancelled})

	got := HeadCIActivity("org/repo", "sha-1", nil)
	if len(got.Checks) != 1 || got.Checks[0].Conclusion != "success" {
		t.Fatalf("the older cancelled run replaced the newer pass: %+v", got.Checks)
	}
}

// The same pair delivered oldest first: the newer pass replaces the older
// cancelled run although it completed earlier.
func TestNewerRunReplacesAnOlderRunThatFinishedLater(t *testing.T) {
	passedAt := time.Date(2026, 12, 29, 5, 50, 6, 0, time.UTC)
	cancelledAt := time.Date(2026, 12, 29, 5, 50, 59, 0, time.UTC)
	restore := ResetCIEvidenceForTest(func() time.Time { return cancelledAt.Add(time.Second) })
	defer restore()

	appID := githubActionsAppID
	const name = "Sign-off survives the squash"
	passed := PRActivityCheck{Name: name, State: "completed", Conclusion: "success", ID: 162284414921, NodeID: "CR_new", AppID: &appID, Since: &passedAt}
	cancelled := PRActivityCheck{Name: name, State: "completed", Conclusion: "cancelled", ID: 162282953403, NodeID: "CR_old", AppID: &appID, Since: &cancelledAt}

	RecordCIEvidenceForTest("org/repo", "sha-1", []PRActivityCheck{cancelled})
	RecordCIEvidenceForTest("org/repo", "sha-1", []PRActivityCheck{passed})

	got := HeadCIActivity("org/repo", "sha-1", nil)
	if len(got.Checks) != 1 || got.Checks[0].Conclusion != "success" {
		t.Fatalf("the newer pass did not replace the older cancelled run: %+v", got.Checks)
	}
}
