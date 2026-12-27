package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Seen 2026-12-27 on hivecommons/hive#27428: twice the owner's
// `/hive decision approve` dropped the worker's "nothing to change" report
// that kept the pull request out of the fix queue, and one second later the
// queue handed the same head to a worker for the review the approval had just
// answered. The worker found nothing to change and the hive parked it again.
func TestFixRecoverLeavesAnApprovedHeadAlone(t *testing.T) {
	const head = "abc123"
	const askedForChanges = "reviewer-verdict:changes_requested"
	for _, tc := range []struct {
		name, reason, decidedHead, kind string
		want                            int
	}{
		{"approval on this head answers the review", askedForChanges, head, review.HumanChangeRequestKindApprove, 0},
		{"approval on an older head", askedForChanges, "older1", review.HumanChangeRequestKindApprove, 1},
		{"instruction to change this head", askedForChanges, head, review.HumanChangeRequestKindChanges, 1},
		{"approval does not clear a GitHub review in the contributor lane", reworkReasonLaneChanges, head, review.HumanChangeRequestKindApprove, 1},
		{"approval does not clear a maintainer's GitHub review", stagelabels.LaneReasonHumanChangesRequested, head, review.HumanChangeRequestKindApprove, 1},
		{"approval does not fix a conflict", "conflicting", head, review.HumanChangeRequestKindApprove, 1},
	} {
		hub, _, store := reworkHub(t)
		hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
		requests := review.NewHumanChangeRequests("")
		hub.directionRequests = func() review.HumanChangeRequestStore { return requests }
		key := stagelabels.Key("org/r", 1)
		store.Observe(key, stagelabels.ReturnedToContributor, tc.reason)
		store.NoteAuthor(key, "alice")
		store.MarkNudged(key, head, 1, true, time.Now().Add(-time.Hour))
		if err := requests.Record(review.HumanChangeRequest{
			Repo: "org/r", Number: 1, HeadSHA: tc.decidedHead,
			Source: review.HumanChangeRequestSourceDecision, SourceID: 1,
			Actor: "owner", Kind: tc.kind, RecordedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}

		if got := hub.requeueLostRework("", hub.fixQueue()); got != tc.want {
			t.Errorf("%s: requeued %d pull requests, want %d", tc.name, got, tc.want)
		}
	}
}
