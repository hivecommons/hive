package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#21670: a scheduled-run workflow opens an issue when a run
// fails and closes it itself once a later run passes. After the fix merges
// the issue waits on that run: it is not the owner's to close, not churn to
// triage and not agent work, until the workflow comments again.

// closesOnNextRunIssue marks #601 the way the enumerator does for an issue a
// workflow opened with the marker; commentedAt, when set, is its author's
// newest comment.
func closesOnNextRunIssue(commentedAt time.Time) func(map[string]any) {
	return func(issue map[string]any) {
		issue["author"] = "github-actions[bot]"
		issue["body"] = "Scheduled run failing: Nightly compliance.\n\n" + gfi.ClosesOnNextRunMarker + "\n"
		issue["closes_on_next_run"] = true
		if !commentedAt.IsZero() {
			issue["author_commented_at"] = commentedAt.UTC().Format(time.RFC3339)
		}
	}
}

func TestClosesOnNextRunWaitsAfterMergedFix(t *testing.T) {
	merged := coveringClaim(601, coveringStalledRepo, 133, true)
	claim, _ := merged("", 601)

	t.Run("merged fix, no author comment since: waiting on another item", func(t *testing.T) {
		hub, s := withheldHub(t, closesOnNextRunIssue(claim.MergedAt.Add(-time.Hour)))
		s.deps.IssueClaimed = merged
		// The churn guard does not take it either.
		s.deps.IssueChurn = churnedIssue(601)
		item := withheldReasonFor601(t, hub)
		if item.Reason != contributorAdmissionReasonClosesOnNextRun {
			t.Fatalf("reason = %q, want %q (not Yours to close, not Check if finished)", item.Reason, contributorAdmissionReasonClosesOnNextRun)
		}
		band := decideIssueCard(cardIssueRow{repoFull: cardTestRepo, issue: cardIssue(1)}, cardTestInputs(cardTestStash(1, item)))
		if band.Key != cardBandWaitingOnItem || band.Group != cardGroupWaiting || band.ReasonCode != "verdict:"+contributorAdmissionReasonClosesOnNextRun {
			t.Fatalf("card band %q group %q code %q, want %q %q verdict:%s", band.Key, band.Group, band.ReasonCode, cardBandWaitingOnItem, cardGroupWaiting, contributorAdmissionReasonClosesOnNextRun)
		}
		if band.Reason != "Its workflow closes it after the next run passes." {
			t.Errorf("card reason = %q", band.Reason)
		}
		if cardTurnAction(band.Key) {
			t.Error("a self-closing workflow issue is not the reader's turn")
		}
	})

	t.Run("no merged PR: agent work", func(t *testing.T) {
		hub, _ := withheldHub(t, closesOnNextRunIssue(time.Time{}))
		assertQueue(t, hub, 601, 700)
	})

	t.Run("author commented after the merge: agent work again", func(t *testing.T) {
		hub, s := withheldHub(t, closesOnNextRunIssue(claim.MergedAt.Add(time.Hour)))
		s.deps.IssueClaimed = merged
		assertQueue(t, hub, 601, 700)
	})

	t.Run("a person's issue with the marker keeps the merged claim path", func(t *testing.T) {
		hub, s := withheldHub(t, func(issue map[string]any) {
			issue["body"] = gfi.ClosesOnNextRunMarker
		})
		s.deps.IssueClaimed = merged
		if got := withheldReasonFor601(t, hub).Reason; got != contributorAdmissionReasonMergedClaimStale {
			t.Fatalf("reason = %q, want %q", got, contributorAdmissionReasonMergedClaimStale)
		}
	})
}

// The agent side's parked row (the duplicate-PR guard's
// closes_on_next_run bucket) lands in the same band, and the export the
// admin MCP's issues_by_band reads carries that band and reason code.
func TestClosesOnNextRunCardAndAdminMCPParity(t *testing.T) {
	work := cardWork(41, github.ClosesOnNextRunBucket, github.ClosesOnNextRunReason)
	band := decideIssueCard(cardIssueRow{repoFull: cardTestRepo, work: work, nonActionable: true}, cardTestInputs(nil))
	if band.Key != cardBandWaitingOnItem || band.ReasonCode != "bucket:"+github.ClosesOnNextRunBucket || band.Reason != github.ClosesOnNextRunReason {
		t.Fatalf("parked row band %q code %q reason %q", band.Key, band.ReasonCode, band.Reason)
	}

	s := cardPartitionServer()
	status := cardPartitionStatus()
	status.Repos[0].NonActionableIssues = append(status.Repos[0].NonActionableIssues, work)
	s.statusMu.Lock()
	s.status = status
	s.statusMu.Unlock()
	var export map[string]any
	if err := json.Unmarshal(cardExport(t, s, overviewKindIssues, "json", "").Body.Bytes(), &export); err != nil {
		t.Fatal(err)
	}
	out, err := adminmcp.BandReadResult(adminmcp.ToolIssuesByBand, export, map[string]any{"card_band": cardBandWaitingOnItem})
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := out.(map[string]any)["rows"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if n, _ := row["number"].(float64); n != 41 {
			continue
		}
		if row["card_group"] != cardGroupWaiting || row["card_reason_code"] != "bucket:"+github.ClosesOnNextRunBucket || !strings.Contains(row["card_reason"].(string), "next run passes") {
			t.Fatalf("issues_by_band row = %v", row)
		}
		return
	}
	t.Fatalf("issues_by_band card_band=%s has no row for #41: %v", cardBandWaitingOnItem, rows)
}
