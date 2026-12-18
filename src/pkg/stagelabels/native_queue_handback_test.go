package stagelabels

import (
	"testing"
	"time"
)

// A record at 100 only because the lane found the PR in GitHub's merge queue
// (LaneReasonNativeQueueAlreadyQueued) hands the PR back when the entry
// leaves: to 090 or 085 no regression is booked. Every other exit from 100
// is booked as before, the hive's own entry's included.
func TestNativeQueueHandBackBooksNoRegression(t *testing.T) {
	const (
		observed = LaneReasonNativeQueueAlreadyQueued + " (position 1, AWAITING_CHECKS)"
		own      = "native-merge-queued: queued (position 1, AWAITING_CHECKS)"
	)
	cases := []struct {
		name, queued string
		to           Stage
		wantFall     bool
	}{
		{name: "observed entry leaves, back to 090", queued: observed, to: ReadyForHumanMerge},
		{name: "observed entry leaves, to 085", queued: observed, to: NeedsDecision},
		{name: "observed entry leaves on a red head (072)", queued: observed, to: ReturnedToContributor, wantFall: true},
		{name: "own entry leaves, to 090", queued: own, to: ReadyForHumanMerge, wantFall: true},
		{name: "own entry leaves, to 085", queued: own, to: NeedsDecision, wantFall: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 28, 17, 0, 0, 0, time.UTC)
			s := NewStore("", func() time.Time { return now })
			key := Key("acme/widget", 7)
			s.ObserveHead(key, "sha7", ReadyForHumanMerge, "contributor-lane:no-linked-issue")
			now = now.Add(time.Hour)
			s.ObserveHead(key, "sha7", MergeQueue, tc.queued)
			now = now.Add(time.Hour)
			tr := s.ObserveHead(key, "sha7", tc.to, "contributor-lane:no-linked-issue")
			rec, _ := s.Get(key)
			if tr.Regressed != tc.wantFall || rec.Regressed() != tc.wantFall {
				t.Fatalf("transition regressed=%v record regressed=%v, want %v (record %+v)", tr.Regressed, rec.Regressed(), tc.wantFall, rec)
			}
			if rec.Stage != tc.to {
				t.Fatalf("stage = %v, want %v", rec.Stage, tc.to)
			}
			if got := NativeQueueHandBack(Record{Stage: MergeQueue, Reason: tc.queued}, tc.to); got == tc.wantFall {
				t.Fatalf("NativeQueueHandBack = %v, want %v", got, !tc.wantFall)
			}
		})
	}
	// The stage-only rule is unchanged: callers that hold the record add
	// the hand-back beside it.
	if !IsRegression(MergeQueue, ReadyForHumanMerge) || !IsRegression(MergeQueue, NeedsDecision) {
		t.Fatal("IsRegression(100, 090/085) must stay true")
	}
}
