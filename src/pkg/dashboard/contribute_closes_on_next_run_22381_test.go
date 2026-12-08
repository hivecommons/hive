package dashboard

import (
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#22381: the owner decided to leave a self-closing workflow
// issue for its workflow's next run, with no fix merged (`/hive
// wait-for-run`). It waits on that run exactly like a merged fix does
// (#21670): withheld as closes_on_next_run, under Waiting on another item,
// not the reader's turn, until a maintainer comments again.

// waitDecidedIssue marks #601 the way the enumerator does for a workflow
// issue whose wait-for-run decision stands.
func waitDecidedIssue(decidedAt time.Time) func(map[string]any) {
	return func(issue map[string]any) {
		closesOnNextRunIssue(time.Time{})(issue)
		if !decidedAt.IsZero() {
			issue["wait_for_run_decided_at"] = decidedAt.UTC().Format(time.RFC3339)
		}
	}
}

func TestClosesOnNextRunWaitDecidedWithoutMergedFix(t *testing.T) {
	decided := time.Now().Add(-time.Hour)

	t.Run("decided wait, no merged claim: waiting on another item", func(t *testing.T) {
		hub, s := withheldHub(t, waitDecidedIssue(decided))
		// The churn guard does not take it either.
		s.deps.IssueChurn = churnedIssue(601)
		item := withheldReasonFor601(t, hub)
		if item.Reason != contributorAdmissionReasonClosesOnNextRun {
			t.Fatalf("reason = %q, want %q", item.Reason, contributorAdmissionReasonClosesOnNextRun)
		}
		if item.ClaimURL != "" || !strings.Contains(item.Detail, "maintainer decided") {
			t.Errorf("claim url %q detail %q, want no PR and the maintainer's decision", item.ClaimURL, item.Detail)
		}
		band := decideIssueCard(cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1)}, cardTestInputs(cardTestStash(1, item)))
		if band.Key != cardBandWaitingOnItem || band.Group != cardGroupWaiting || band.ReasonCode != "verdict:"+contributorAdmissionReasonClosesOnNextRun {
			t.Fatalf("card band %q group %q code %q, want %q %q verdict:%s", band.Key, band.Group, band.ReasonCode, cardBandWaitingOnItem, cardGroupWaiting, contributorAdmissionReasonClosesOnNextRun)
		}
		if band.Reason != "Its workflow closes it after the next run passes." {
			t.Errorf("card reason = %q", band.Reason)
		}
		if cardTurnAction(band.Key) {
			t.Error("a decided wait is not the reader's turn")
		}
	})

	t.Run("no standing decision: agent work", func(t *testing.T) {
		hub, _ := withheldHub(t, waitDecidedIssue(time.Time{}))
		assertQueue(t, hub, 601, 700)
	})

	t.Run("an unmarked issue ignores a stray decision time", func(t *testing.T) {
		hub, _ := withheldHub(t, func(issue map[string]any) {
			issue["wait_for_run_decided_at"] = decided.UTC().Format(time.RFC3339)
		})
		assertQueue(t, hub, 601, 700)
	})
}
