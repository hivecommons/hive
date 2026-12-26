package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// When a claim kept for a covering pull request may end (hivecommons/hive#24247).
//
// The sweep that keeps a claim alive while its holder's PR is open used to drop
// the claim the moment the PR stopped being an OPEN one - so ONE covering PR
// merging released the live claim and a claimed issue rendered as unclaimed in
// Activity Detail, with real work still to do:
//
//  - hivecommons/hive#24114: claimed 14:59, released 17:02 with
//     reason=covering_PR_merged_or_closed when #24131 merged, while the issue
//     still wore hive/partially-addressed and the Governor half was missing.
//  - hivecommons/hive#24200: claimed 20:19, released 20:23 with
//     reason=task_completed:_no_work_needed, a guess while the claimer was
//     still working.
//
// The rule is now the owner's: a claim ends on an explicit /unclaim, on the
// issue closing, or when EVERY covering PR has merged and the issue is no
// longer hive/partially-addressed. A single merging PR, a PR that closed
// unmerged, or an unreadable issue state never releases it.
// The one exception is a pull request the hive itself gave up on
// (claimPRReauthored).

// claimReleaseHeldReason names why the sweep kept a claim instead of releasing
// it; it is logged and carried in tests, never posted to the forge.
type claimReleaseHeldReason string

const (
	claimHoldNoCoveringPR       claimReleaseHeldReason = "no covering PR on record"
	claimHoldPRNotMerged        claimReleaseHeldReason = "covering PR has not merged"
	claimHoldPartiallyAddressed claimReleaseHeldReason = "issue is hive/partially-addressed"
	claimHoldIssueStateUnknown  claimReleaseHeldReason = "issue state unknown"
)

// claimReleaseVerdict decides whether a PR-held claim may be released given
// every covering PR the ledger holds for the issue, whether the issue is still
// open and its current labels. It is pure so the two timelines above pin it in
// table tests. Releasing requires the work to have ended: the issue closed, or
// every covering PR merged with the issue no longer partially addressed.
func claimReleaseVerdict(prs []ghpkg.IssueClaim, issueOpen bool, labels []string) (bool, claimReleaseHeldReason) {
	// A closed issue ends every claim on it, partially addressed or not.
	if !issueOpen {
		return true, ""
	}
	// No covering PR on record is not evidence the work ended; the claim runs
	// to its own TTL.
	if len(prs) == 0 {
		return false, claimHoldNoCoveringPR
	}
	// A single OPEN covering PR keeps the claim; so does one that closed
	// unmerged, because the issue it was meant to cover still has work.
	for _, pr := range prs {
		if !issueClaimMerged(pr) {
			return false, claimHoldPRNotMerged
		}
	}
	// Every covering PR merged, but the issue says a remainder is still owed:
	// a later PR (or a person) is the next step, and the claim stays.
	if stageengine.HasLabelFold(labels, stagelabels.PartiallyAddressedLabel) {
		return false, claimHoldPartiallyAddressed
	}
	return true, ""
}

// issueClaimMerged reports whether the duplicate-PR ledger records pr's pull
// request as merged.
func issueClaimMerged(pr ghpkg.IssueClaim) bool {
	return pr.MergedPR || strings.EqualFold(strings.TrimSpace(pr.PRState), ghpkg.PRStateMerged)
}

// coveringClaimsFor reads every covering PR claim the duplicate-PR ledger holds
// for c's issue. The ledger keeps one record per issue, so today this is a
// single claim; the slice keeps the rule true if it ever holds more.
//
// It reads Dependencies.IssueClaimed raw rather than through
// issueClaimedByOpenPR: a merged WEAK claim (a `Refs #N` PR that only did part
// of the work) is exactly the #24114 shape, and the open-PR reader drops it.
func (h *ContributeWSHub) coveringClaimsFor(c claims.Claim) []ghpkg.IssueClaim {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil {
		return nil
	}
	name := c.Repo
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	for _, repo := range []string{c.Repo, name} {
		if repo == "" {
			continue
		}
		if pr, ok := h.server.deps.IssueClaimed(repo, c.Issue); ok && pr.PRNumber > 0 {
			return []ghpkg.IssueClaim{pr}
		}
	}
	return nil
}

// claimReleaseVerdictFor gathers the fact a release decision needs. An issue
// whose state cannot be read is NOT released: unknown is not a verdict
// (hivecommons/hive#24247).
func (h *ContributeWSHub) claimReleaseVerdictFor(c claims.Claim) (bool, claimReleaseHeldReason) {
	prs := h.coveringClaimsFor(c)
	// Only a merged covering PR can release, so the forge read is skipped on
	// every tick where the ledger already says the claim must stay (no PR, or
	// a PR still open / closed unmerged).
	if release, held := claimReleaseVerdict(prs, true, nil); !release {
		return false, held
	}
	labels, open, ok := h.issueStateLabels(c.Repo, c.Issue)
	if !ok {
		return false, claimHoldIssueStateUnknown
	}
	return claimReleaseVerdict(prs, open, labels)
}

// issueStateLabels asks the installed IssueStateLabels seam for one issue's
// current labels and open state. ok=false when no seam is wired or the read
// failed.
func (h *ContributeWSHub) issueStateLabels(repo string, number int) ([]string, bool, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueStateLabels == nil {
		return nil, false, false
	}
	return h.server.deps.IssueStateLabels(repo, number)
}

// claimPRReauthored reports whether the pull request c is held for is one the
// hive itself gave up on and closed, to open a fresh one for the same issue
// (automerge.reauthorExhaustedHivePR). Nobody continues that pull request, and
// the fresh one is the next kick's to open, so the claim must not keep the
// issue from the agents. A pull request that closed for any other reason still
// keeps its claim (hivecommons/hive#24247).
func (h *ContributeWSHub) claimPRReauthored(c claims.Claim) bool {
	if c.PRNumber <= 0 {
		return false
	}
	name := func(repo string) string { return repo[strings.LastIndex(repo, "/")+1:] }
	if c.PRRepo != "" && !strings.EqualFold(name(c.PRRepo), name(c.Repo)) {
		return false // the hive re-authors only for an issue of the same repository
	}
	return h.stageStoreOrShared().ReauthoredFor(c.Repo, c.Issue) == c.PRNumber
}
