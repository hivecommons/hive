package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27483: a worker reported the issue blocked on an upstream
// release with the outside-event marker, and the row, which already said it
// waits for that release, asked the owner what to do next.
func TestABlockedReportOnAnIssueThatWaitsForAnOutsideEventAsksNobody(t *testing.T) {
	const key = "myorg/repo1#7"
	const event = "the first stable upstream release"
	for _, tc := range []struct {
		name  string
		since time.Duration
		edit  func(*StageTrackerItem)
		asks  bool
	}{
		{"waits for an outside event", time.Hour, func(it *StageTrackerItem) {
			it.BlockedOutsideReason = stageTrackerBlockedOutsideLine(event)
			it.blockedWait = ghpkg.BlockedWait{Event: event}
			it.Reason = "blocked outside-event: " + event
		}, false},
		{"waited for it past the age limit", blockedOutsideWaitAskAfter + time.Hour, func(it *StageTrackerItem) {
			it.BlockedOutsideReason = stageTrackerBlockedOutsideLine(event)
			it.blockedWait = ghpkg.BlockedWait{Event: event}
			it.Reason = "blocked outside-event: " + event
		}, true},
		{"waits for the owner", time.Hour, func(it *StageTrackerItem) {
			it.BlockedOwnerReason = "needs an owner action: the owner must publish the release"
			it.blockedWait = ghpkg.BlockedWait{Event: "the owner must publish the release", Owner: true}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, it := issueFindingServer(t, &stallFallbackGH{})
			since := time.Now().Add(-tc.since)
			it.Stage, it.Labels, it.Modifiers = stagelabels.Excluded.Number(), []string{ghpkg.BlockedLabel}, []string{modBlocked}
			it.StageSince = &since
			tc.edit(&it)
			hub.completedMu.Lock()
			hub.noWorkVerdicts[key] = noWorkVerdictRecord{RecordedAt: time.Now().Add(-time.Hour), SuppressHours: 168, Blocked: true, Reason: event}
			hub.completedMu.Unlock()
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, time.Now())
			if asked := items[0].workerFinding != ""; asked != tc.asks {
				t.Fatalf("worker finding = %q, want asked %v", items[0].workerFinding, tc.asks)
			}
			if tc.asks {
				return
			}
			resp := StageTrackerResponse{Items: items}
			s.stageTrackerApplyConsistency(&resp)
			if got := resp.Items[0].Simple; got.NeedsDecision {
				t.Fatalf("row = %+v, want no question on a wait that ends by itself", *got)
			}
		})
	}
}
