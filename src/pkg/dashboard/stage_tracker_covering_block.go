package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An issue blocked on the pull request that covers it is waiting for its own
// work, not stuck (hivecommons/hive#29404).
//
// The `blocked` label with a `<!-- hive:blocked-on pr=... -->` marker is how
// the hive keeps an issue from every worker while its covering pull request
// is in review. The issue's row read "PR in progress · blocked" for all of
// that time, healthy review and autonomous merge included, so an operator
// could not tell a pull request in its normal cycle from one that cannot move.
// Such an issue now rides its covering pull request, as a linked issue does:
// its row says what the pull request says, and "blocked" is left for a pull
// request that is itself in the way, or for an issue that waits on something
// else.

// stageTrackerBlockedOnCoveringPR is the number of the open pull request an
// issue is blocked on when that pull request is the one covering it, and 0
// otherwise: blocked on anything besides it, blocked on a pull request in
// another repository or one that is merged or closed, or blocked on a pull
// request nothing says covers the issue.
func stageTrackerBlockedOnCoveringPR(it StageTrackerItem) int {
	on := it.BlockedOnPR
	if it.Kind != "issue" || on == nil || on.Number <= 0 || !strings.EqualFold(strings.TrimSpace(on.Repo), it.Repo) ||
		on.State == blockedOnPRStateMerged || on.State == blockedOnPRStateClosed ||
		len(it.BlockedOn) > 0 || strings.TrimSpace(it.BlockedOwnerReason) != "" || strings.TrimSpace(it.BlockedOutsideReason) != "" {
		return 0
	}
	if it.Stage == stagelabels.CoveredByPR.Number() || it.LinkedPR == on.Number || stageengine.ReasonCoveringPR(it.Reason) == on.Number {
		return on.Number
	}
	return 0
}
