package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Where a blocked row reads what it waits for (hivecommons/hive#27354).
//
// The enumeration reads the marker from GitHub on every pass
// (github.Client.blockedNow). When that read fails its reason is the bare
// `blocked`, and the row takes the reason the stage record kept.

// stageTrackerBlockedReasonSource is the reason a row reads its blocker from:
// the enumeration's, or, when that is the bare label, the blocked reason the
// stage record kept.
func stageTrackerBlockedReasonSource(bucketReason, recorded string) string {
	bucketReason = strings.TrimSpace(bucketReason)
	if bucketReason != "" && !github.IsBareBlockedReason(bucketReason) {
		return bucketReason
	}
	kept, _ := stagelabels.HumanApprovedReason(recorded)
	if kept = strings.TrimSpace(kept); github.IsBlockedIssueReason(kept) && !github.IsBareBlockedReason(kept) {
		return kept
	}
	return bucketReason
}

// stageTrackerApplyBlockedReason fills what a blocked issue row waits for
// (the blocker fields, the caption clause and the wait its sentence is made
// of) from the best reason at hand. repo is the issue's full name. It runs after
// the row's stage reason is set.
func stageTrackerApplyBlockedReason(it *StageTrackerItem, repo, body, bucketReason string, baseURL string, prState func(repo string, number int) string) {
	reason := stageTrackerBlockedReasonSource(bucketReason, it.Reason)
	stageTrackerBlockedOnPR(it, body, reason, baseURL, prState)
	if !stageTrackerHasLabel(it.Labels, github.BlockedLabel) {
		return
	}
	it.blockedWait = github.BlockedWaitOf(repo, body, reason)
}
