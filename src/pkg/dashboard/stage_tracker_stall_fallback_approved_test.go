package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26560: a person approved the head, needs-human came off,
// and the reason it had stalled on, spent while the label was already there
// and so missing from the stall ledger, must not park the same head again.
func TestStallFallbackDoesNotUndoAnApproval(t *testing.T) {
	const reason = "check-failure"
	stallOn := func(store *stagelabels.Store, it StageTrackerItem) {
		key := stagelabels.Key(it.Repo, it.Number)
		for range 3 { // two re-entries of 070 on one reason spend the default budget
			store.ObserveHead(key, it.Head, stagelabels.Fixing, reason)
			store.ObserveHead(key, it.Head, stagelabels.ReturnedToContributor, reason)
		}
	}
	approve := func(decisions review.HumanChangeRequestStore, it StageTrackerItem, kind string, at time.Time) {
		if err := decisions.Record(review.HumanChangeRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head, Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "owner", Body: "approve", Kind: kind, RecordedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		setup    func(*stagelabels.Store, review.HumanChangeRequestStore, StageTrackerItem)
		wantPark bool
	}{
		{"approved after the stall", func(s *stagelabels.Store, d review.HumanChangeRequestStore, it StageTrackerItem) {
			stallOn(s, it)
			approve(d, it, review.HumanChangeRequestKindApprove, time.Now())
		}, false},
		{"no approval", func(s *stagelabels.Store, _ review.HumanChangeRequestStore, it StageTrackerItem) {
			stallOn(s, it)
		}, true},
		{"an instruction is not an approval", func(s *stagelabels.Store, d review.HumanChangeRequestStore, it StageTrackerItem) {
			stallOn(s, it)
			approve(d, it, review.HumanChangeRequestKindChanges, time.Now())
		}, true},
		{"stalled on a reason first seen after the approval", func(s *stagelabels.Store, d review.HumanChangeRequestStore, it StageTrackerItem) {
			approve(d, it, review.HumanChangeRequestKindApprove, time.Now().Add(-time.Hour))
			stallOn(s, it)
		}, true},
		{"approval of an older head", func(s *stagelabels.Store, d review.HumanChangeRequestStore, it StageTrackerItem) {
			stallOn(s, it)
			older := it
			older.Head = "0ld"
			approve(d, older, review.HumanChangeRequestKindApprove, time.Now())
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &stallFallbackGH{}
			s := stallFallbackServer(t, fake)
			decisions := review.NewHumanChangeRequests("")
			previous := ownershipDecisionAnswers
			ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return decisions }
			t.Cleanup(func() { ownershipDecisionAnswers = previous })
			store := stagelabels.NewStore("", nil)
			it := stallFallbackItem()
			it.Reason = reason
			tc.setup(store, decisions, it)

			acted := s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
			if parked := acted == 1 && len(fake.record()) > 0; parked != tc.wantPark {
				t.Fatalf("parked = %v (acted %d, writes %v), want %v", parked, acted, fake.record(), tc.wantPark)
			}
			if tc.wantPark {
				return
			}
			rec, _ := store.Get(stagelabels.Key(it.Repo, it.Number))
			if action, ok := rec.StallFallbackFor(reason, it.Head); !ok || action != stagelabels.StallActionNeedsHumanLifted {
				t.Fatalf("ledger = %q %v, want the reason kept answered", action, ok)
			}
		})
	}
}
