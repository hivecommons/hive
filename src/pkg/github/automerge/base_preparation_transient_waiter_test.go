package automerge

import (
	"slices"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// On hivecommons/hive on 2026-12-28 a release was cut while ten approved pull
// requests waited for the refresh slot of v6. Each sweep that saw one of them
// during the release deleted its ticket, so when the slot came free the line
// was empty and the next pull request the sweep happened to read took it, ahead
// of the ones that had waited longest.
func TestWaitingTicketSurvivesATransientReason(t *testing.T) {
	for _, reason := range []string{releaseInProgressStatusContext, prstage.StageReasonMergeableUnknown} {
		t.Run(reason, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			for n, head := range []string{"head1", "head2", "head3"} {
				if _, _, _, err := preparationGate(c, n+1, "main", head); err != nil {
					t.Fatal(err)
				}
			}
			for _, n := range []int{2, 3} {
				c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", api.prs[n], reason, false, nil)
			}
			if front, waiting := lineOf(t, c); front != 1 || !slices.Equal(waiting, []int{2, 3}) {
				t.Fatalf("after %s: front #%d, waiting %v; want front #1 and waiting [2 3]", reason, front, waiting)
			}

			// The slot comes free and #3 is read first: #2 is still ahead of it.
			api.prs[1].State = gh.Ptr("closed")
			if ev, got, _, err := preparationGate(c, 3, "main", "head3"); err != nil || ev.BranchUpdated || got != fixtureWaits(t, c, 2) {
				t.Fatalf("#3 passed #2 after %s: %+v %q %v", reason, ev, got, err)
			}

			// A new head must still qualify again.
			api.prs[2].Head.SHA = gh.Ptr("pushed2")
			c.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", api.prs[2], reason, false, nil)
			if _, waiting := lineOf(t, c); slices.Contains(waiting, 2) {
				t.Fatalf("a pushed head kept its ticket through %s: waiting %v", reason, waiting)
			}
		})
	}
}
