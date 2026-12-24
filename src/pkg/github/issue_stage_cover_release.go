package github

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

// Release of ended covers from stage/040-covered-by-pr
// (hivecommons/hive#25910).
//
// The claimed_by_pr bucket is cover evidence the duplicate-PR guard records
// once, while an open pull request claims the issue. A row that reaches the
// issue stage sweep still carrying it — an enumeration served from the
// snapshot cache, a work-detail row rebuilt from the bucket alone — derives
// 040 from the bucket alone (stageengine's BucketCoveredByPR case) with no
// live PR behind it, so an issue whose covering PRs had all merged parked at
// 040 forever: the board kept rendering "PR in progress" for work that had
// finished (quorum-companion#153, #160, #185), exactly the shape the
// contribute ladder was simultaneously withholding as issue churn or a
// merged claim.
//
// This rule recomputes the cover from the pull requests that are open NOW:
// the claim ledger's churn history, the same per-PR record the ladder's
// churn guard reads. When every pull request remembered against the issue
// has ended (merged, or closed without merging) and none is open, the stale
// bucket comes off and the ordinary derivation stages the remaining ask —
// 045-needs-decision where a person owes the decision, 018-open-for-
// discussion for a proposal's remainder, 010-actionable for agent work (a
// hive/partially-addressed fall the Store books as progress, not a
// regression). The rule only restages; it never closes an issue.

// issueChurnLookupFor reports the churn history the ledger holds for one
// issue, tried under the bare and the owner-qualified repo spelling like
// ledgerClaim. ok is false when no churn lookup is installed or the ledger
// remembers no pull request for the issue.
func (c *Client) issueChurnLookupFor(repo string, number int) (IssueChurn, bool) {
	if c == nil || c.issueChurnLookup == nil || number <= 0 {
		return IssueChurn{}, false
	}
	if churn, ok := c.issueChurnLookup(repo, number); ok {
		return churn, true
	}
	if owner, name, found := strings.Cut(strings.TrimSpace(repo), "/"); found && owner != "" && name != "" {
		return c.issueChurnLookup(name, number)
	}
	return IssueChurn{}, false
}

// SetIssueChurnLookup installs the duplicate-PR claim ledger's churn read
// (ClaimLedger.Churn). Resolved per call; nil disables the release rule.
func (c *Client) SetIssueChurnLookup(fn func(repo string, number int) (IssueChurn, bool)) {
	if c == nil {
		return
	}
	c.issueChurnLookup = fn
}

// coverReleaseReports is the once-per-issue report ledger for
// releaseEndedCoverStage, so an issue the snapshot cache keeps re-serving in
// the claimed_by_pr bucket logs its release once, not on every cycle.
var coverReleaseReports = struct {
	mu       sync.Mutex
	reported map[string]bool
}{}

// resetCoverReleaseReports clears the once-per-issue ledger; tests call it
// so each case starts from "never reported".
func resetCoverReleaseReports() {
	coverReleaseReports.mu.Lock()
	defer coverReleaseReports.mu.Unlock()
	coverReleaseReports.reported = nil
}

// coverReleaseReportMax bounds the once-per-issue report, like the stale
// claim stage report it mirrors: past it the map is dropped wholesale.
const coverReleaseReportMax = 4096

func reportCoverRelease(logger *slog.Logger, repo string, number int) {
	key := strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
	coverReleaseReports.mu.Lock()
	if coverReleaseReports.reported == nil || len(coverReleaseReports.reported) >= coverReleaseReportMax {
		coverReleaseReports.reported = map[string]bool{}
	}
	first := !coverReleaseReports.reported[key]
	coverReleaseReports.reported[key] = true
	coverReleaseReports.mu.Unlock()
	if !first || logger == nil {
		return
	}
	logger.Info("issue stage labels: every covering PR ended; releasing the claimed_by_pr cover and re-deriving the stage",
		"repo", repo, "issue", number)
}

// releaseEndedCoverStage keeps stage/040-covered-by-pr tied to currently-open
// pull requests. It fires only for a row whose claimed_by_pr bucket no claim
// of its own backs (a live claim's decision governs the row, and the merged
// claim release above already cleared those) and only on positive ledger
// evidence: the churn history remembers pull requests against the issue,
// every one of them ended, and none is open. An issue with one open and one
// merged covering PR therefore keeps its 040. Safety conditions, all
// required (#25910):
//
//   - an issue carrying `hive/keep-open` is never restaged (and never
//     closed) — one hive deliberately keeps RFCs open when all their items
//     complete, and that choice is per issue;
//   - a hive opted into the same behaviour wholesale through
//     governor.labels.stage.covered_keep_open keeps the rest;
//   - standing-meta, umbrella, tracker, decomposed-parent and covered-
//     remainder rows are left to their own rules: they are excluded from the
//     board's work lanes and must not be dragged into a real stage.
//
// Clearing the bucket hands the row to the ordinary derivation; nothing here
// writes, closes or comments.
func (c *Client) releaseEndedCoverStage(in *IssueStageInput, policy IssueStagePolicy, logger *slog.Logger) bool {
	if c == nil || in == nil || in.Bucket != workBucketClaimedByPR || in.Claim != nil {
		return false
	}
	// A row that already carries a claim is that claim's to stage: a live
	// open claim keeps the 040, and a merged one was released above.
	if issueHasLabel(in.Labels, SupersessionKeepOpenLabel) {
		return false
	}
	if policy.CoveredKeepOpen {
		return false
	}
	if in.Held || in.RemainderCovered || in.Children != nil || in.TrackerSignal || in.SpekUmbrella ||
		issueUmbrellaLabel(in.Labels, false) != "" {
		return false
	}
	churn, ok := c.issueChurnLookupFor(in.Repo, in.Number)
	if !ok || len(churn.Open) > 0 || len(churn.Merged)+len(churn.ClosedUnmerged) == 0 {
		return false
	}
	in.Bucket = ""
	reportCoverRelease(logger, in.Repo, in.Number)
	return true
}
