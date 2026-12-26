package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/forager#391: a worker reported the issue blocked on #390 at 11:04,
// #390 closed at 13:01 and the hive lifted `blocked`, and at 13:14 it asked the
// owner with the 11:04 report. Only a blocked report older than the closing ends.
func TestABlockedReportEndsWhenItsBlockerCloses(t *testing.T) {
	const key = "myorg/repo1#7"
	now := time.Now()
	closed := now.Add(-12 * time.Minute)
	before, after := now.Add(-2*time.Hour), now.Add(-5*time.Minute)
	for _, tc := range []struct {
		name   string
		rec    noWorkVerdictRecord
		closed time.Time
		asks   bool
	}{
		{"blocked, then the blocker closed", noWorkVerdictRecord{RecordedAt: before, Blocked: true}, closed, false},
		{"blocked again after the blocker closed", noWorkVerdictRecord{RecordedAt: after, Blocked: true}, closed, true},
		{"blocked and nothing closed", noWorkVerdictRecord{RecordedAt: before, Blocked: true}, time.Time{}, true},
		{"a question for a person, then a blocker closed", noWorkVerdictRecord{RecordedAt: before, NeedsDecision: true}, closed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &stallFallbackGH{}
			s, hub, it := issueFindingServer(t, fake)
			tc.rec.SuppressHours, tc.rec.Reason = 168, "waiting for myorg/repo1#6 to be merged"
			hub.completedMu.Lock()
			hub.noWorkVerdicts[key] = tc.rec
			hub.completedMu.Unlock()
			s.stageStore.NoteBlockerClosed(stagelabels.Key(it.Repo, it.Number), tc.closed)

			if spent := hub.simpleIssueSpent(key, now); spent != tc.asks {
				t.Errorf("withheld from workers = %v, want %v", spent, tc.asks)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
			if asked := len(fake.record()) > 0; asked != tc.asks {
				t.Errorf("asked the owner = %v (writes %v), want %v", asked, fake.record(), tc.asks)
			}
			if _, kept := hub.noWorkVerdictRecordKey(key); kept != tc.asks {
				t.Errorf("report kept = %v, want %v", kept, tc.asks)
			}
		})
	}
}
