package github

// stage/040-covered-by-pr recomputation (hivecommons/hive#25910).
//
// 040 means "an open PR covers this issue" — the label's own description.
// The cover facts that stage it (the enumeration's claim context, the claim
// ledger withLedgerCover reads) are the ledger's word that the PR is open,
// and the ledger can lag the forge indefinitely: a verdict claim recorded
// from a contributor's report is only reconciled by the claim scan, which
// lists the repos it lists, and a claim whose PR merged between scans — or
// in a repo the scan never covers — stays "open" in the ledger forever. The
// issue then wore stage/040-covered-by-pr with every covering PR merged,
// reading on the board as work in flight when it was work that finished.
//
// The sweep therefore recomputes 040 from the pull requests that are open
// NOW, every pass, before the label is written or kept: a row whose
// derivation says 040 is checked against the issue's own repository's
// open-PR listing (indexed with the claim grammar that staged it, closing
// keyword or non-closing reference — the same cached listing the open-PR
// guard reads, so the steady state costs one listing per repo per sweep),
// with a fresh read of the covering PR itself — a cross-repo cover always,
// a same-repo one before the cover is called stale, so a cached listing
// can never restage a PR that just opened. When the last open covering PR
// has closed or merged, the cover is dropped and the row re-derives its
// stage from its own state — 010-actionable for agent work,
// 045-needs-decision where a person owns the next move — exactly as a cover
// the ledger already knows merged does (the stage engine has always sent a
// merged Refs claim's issue back to 010; this closes the same hole for a
// merge the ledger has not seen). Running on every 040 derivation, not
// only on rows already wearing the label, is what keeps the restage
// settled: a stale ledger claim re-derives 040 on the next pass too, and
// only the per-pass recompute keeps the label at the restaged stage
// instead of flapping 040 ↔ 010 until the ledger catches up.
//
// Safety conditions, all from the issue:
//   - nothing is ever closed by this recompute — it only restages;
//   - an issue carrying hive/keep-open stays exactly where it is (the label
//     is how an operator keeps an issue open on purpose, e.g. an RFC whose
//     items all completed), so the recompute skips it and a keep-open issue
//     wearing 040 is never restaged off it by this pass at all;
//   - held rows, the tracker remainder rest (hivecommons/hive#22571) and
//     umbrella / tracker / standing-meta issues are never dragged into a
//     real stage: their 040 is not a cover, so it is not recomputed either;
//   - the whole sweep already runs behind governor.labels.stage (the
//     issue-stage lane), so the recompute stays per-hive and off where the
//     operator turned the lane off.
//
// A listing or PR read that fails keeps the stage as derived: the recompute
// never restages on a failed read, only on evidence, and retries next pass.

import (
	"context"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reasonCoverKeptOpen is the 040 reason of an issue the operator pinned
// open with hive/keep-open: the pass derived another stage, but the pin
// holds the covered stage until a person removes the label.
const reasonCoverKeptOpen = "kept open by " + SupersessionKeepOpenLabel

// recomputeStaleCover is the sweep's 040 recompute. It takes the row and
// the decision the pass derived and reports whether the cover was stale —
// every covering PR merged or closed — in which case the stale cover is
// stripped from in and the caller re-derives. It does nothing to a row
// that is not deriving 040, whose cover a live open PR still backs, or
// that carries an exemption (hive/keep-open, a hold, the tracker remainder
// rest, an umbrella/tracker signal). A failed read answers false: the
// cover is only ever dropped on evidence.
func (c *Client) recomputeStaleCover(ctx context.Context, in *IssueStageInput, d stageengine.Decision, logger *slog.Logger) bool {
	if c == nil || c.client == nil || in == nil || d.Stage != stagelabels.CoveredByPR {
		return false
	}
	if coverRestageExempt(*in) {
		return false
	}
	live, ok := c.coverLiveNow(ctx, *in)
	if !ok || live {
		// No answer (keep the stage, retry next pass) or an open PR still
		// covers the issue — including when only some covering PRs merged.
		return false
	}
	repo, number, claim := in.Repo, in.Number, in.Claim
	stripStaleCover(in)
	if logger != nil {
		pr := 0
		if claim != nil {
			pr = claim.PRNumber
		}
		logger.Info("issue stage labels: every covering PR closed or merged; restaging the issue off stage/040-covered-by-pr",
			"repo", repo, "issue", number, "covering_pr", pr)
	}
	return true
}

// stripStaleCover removes a cover the pass found stale from the row so the
// re-derivation reads the issue's own state: the claim (and its holder
// fields and PR evidence) was the cover, and a claimed_by_pr bucket asserts
// nothing but the cover, so it returns to the actionable set. A bucket the
// enumeration recorded for its own reasons — a live issue claim, an
// in-progress start mark — survives: those are the row's, not the cover's.
func stripStaleCover(in *IssueStageInput) {
	in.Claim = nil
	in.PRStarted = false
	in.ClaimKind = ""
	in.ClaimedBy = ""
	if in.Bucket == workBucketClaimedByPR {
		in.Bucket = ""
	}
}

// coverRestageExempt reports whether the 040 recompute must not touch the
// row (hivecommons/hive#25910's safety conditions): an issue carrying
// hive/keep-open stays where it is, a hold is the owner's pause, and the
// tracker remainder rest, umbrella/tracker signals and standing-meta rows
// are excluded from the board's real stages — their 040 is not a cover.
func coverRestageExempt(in IssueStageInput) bool {
	return issueHasLabel(in.Labels, SupersessionKeepOpenLabel) ||
		in.Held ||
		issueHoldLabel(in) != "" ||
		in.RemainderCovered ||
		in.TrackerSignal ||
		in.SpekUmbrella
}

// keepOpenPinsCover reports whether hive/keep-open holds a row at 040 for
// this pass: the row wears stage/040-covered-by-pr and the label, but the
// derivation moved it to another real stage (the cover facts are gone).
// The pin keeps the stage where it is — the operator put the label on to
// keep the issue open as-is — until a person removes it. A hold (005) and
// the stageless terminal states outrank the pin: a pause and a finished
// issue are the owner's more recent answers.
func keepOpenPinsCover(labels []string, stage stagelabels.Stage) bool {
	return stage != stagelabels.CoveredByPR &&
		stage != stagelabels.Excluded &&
		stage != stagelabels.None &&
		issueHasLabel(labels, SupersessionKeepOpenLabel) &&
		issueHasLabel(labels, stagelabels.CoveredByPR.Label())
}

// coverLiveNow reports whether a pull request that is open NOW covers the
// issue, reading three pieces of evidence in order:
//
//   - a cover naming a PR in ANOTHER repository is fresh-read directly (the
//     issue's own listing cannot see it); open is live, and a merged or
//     closed one falls through to the listing in case another repository's
//     PR is not the only cover;
//   - the issue's own repository's open-PR listing — the same cached
//     listing the open-PR guard reads, indexed with the claim grammar that
//     staged 040 (closing keyword or non-closing reference) — answers for
//     every same-repo cover at once;
//   - when the listing shows no cover, the named same-repo PR is fresh-read
//     before the cover is called stale: the listing is cached for a minute,
//     and a PR opened inside that window must not restage its issue.
//
// ok is false when the answer could not be read: the caller keeps the stage
// rather than restage on a failure.
func (c *Client) coverLiveNow(ctx context.Context, in IssueStageInput) (live, ok bool) {
	namedRepo, namedNumber := "", 0
	if in.Claim != nil {
		namedRepo, namedNumber = strings.TrimSpace(in.Claim.PRRepo), in.Claim.PRNumber
	}
	if namedRepo == "" && namedNumber > 0 {
		namedRepo = in.Repo
	}
	cross := namedNumber > 0 && !c.sameStageRepo(namedRepo, in.Repo)
	if cross {
		live, ok := c.prOpenNow(ctx, namedRepo, namedNumber)
		if !ok || live {
			return live, ok
		}
		// The cross-repository PR is gone; the issue's own repository may
		// still hold another cover.
	}
	_, covered, err := c.OpenPRCoveringIssue(ctx, in.Repo, in.Number)
	switch {
	case err == nil && covered:
		return true, true
	case err == nil && !cross && namedNumber > 0:
		// No cover in the listing: confirm the named same-repo PR before
		// restaging on a listing that may be a minute stale.
		return c.prOpenNow(ctx, namedRepo, namedNumber)
	case err == nil:
		// No named PR to confirm: the listing is a complete view of the
		// repository's open PRs, so its empty answer stands.
		return false, true
	case !cross && namedNumber > 0:
		// The listing failed: the named same-repo PR still answers for
		// itself.
		return c.prOpenNow(ctx, namedRepo, namedNumber)
	default:
		// Cannot confirm there is no cover; keep 040 this pass.
		return false, false
	}
}

// prOpenNow fresh-reads one pull request and reports whether it is still
// open and unmerged. ok is false when the read failed.
func (c *Client) prOpenNow(ctx context.Context, repo string, number int) (live, ok bool) {
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return false, false
	}
	return !strings.EqualFold(pr.GetState(), "closed") && !pr.GetMerged() && pr.GetMergedAt().IsZero(), true
}

// sameStageRepo reports whether a and b name the same repository under the
// client's spelling rules (a bare name means the client's org), so a cover
// naming its PR by either spelling is recognised as same-repo.
func (c *Client) sameStageRepo(a, b string) bool {
	ao, an := c.splitRepo(strings.TrimSpace(a))
	bo, bn := c.splitRepo(strings.TrimSpace(b))
	return an != "" && bn != "" && strings.EqualFold(ao+"/"+an, bo+"/"+bn)
}
