package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Where a blocked row reads what it waits for (hivecommons/hive#27354).
//
// The enumeration's reason names the blocker only when the marker is in the
// issue body, or when the blocked sweep has read it from a comment since the
// hive started: what the sweep read lives in process memory. After a restart
// the reason of a comment-marked issue is the bare `blocked` until the sweep
// reaches it again. On 2026-12-27 that made four quiet rows ask "Blocked, and
// nobody recorded why." eleven minutes after an upgrade, although each row's
// own stage record still said "blocked on issue ..." or "blocked
// outside-event: ...".
//
// So the row reads, in this order: the enumeration's reason when it names
// something; the reason the stage record kept, which survives a restart; and
// when neither says anything and the sweep has not read the issue yet, it
// waits for that read instead of asking.

// simpleBlockedUnreadWhy is the row's line while the hive has not read what a
// blocked issue waits for since it started.
const simpleBlockedUnreadWhy = "Blocked. The hive restarted and is reading again what this waits for."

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
// of) from the best reason at hand. repo is the issue's full name; unread is
// github.Client.BlockedReasonUnread for it. It runs after the row's stage
// reason is set.
func stageTrackerApplyBlockedReason(it *StageTrackerItem, repo, body, bucketReason string, unread bool, baseURL string, prState func(repo string, number int) string) {
	reason := stageTrackerBlockedReasonSource(bucketReason, it.Reason)
	stageTrackerBlockedOnPR(it, body, reason, baseURL, prState)
	if !stageTrackerHasLabel(it.Labels, github.BlockedLabel) {
		return
	}
	it.blockedWait = github.BlockedWaitOf(repo, body, reason)
	w := it.blockedWait
	named := len(w.Refs) > 0 || strings.TrimSpace(w.Event) != "" || !w.Until.IsZero() ||
		it.BlockedOnPR != nil || len(it.BlockedOn) > 0 || it.BlockedOwnerReason != "" || it.BlockedOutsideReason != ""
	it.blockedReasonUnread = unread && !named
}
