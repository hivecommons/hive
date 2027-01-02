package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const (
	// claimLedgerTTL bounds how long a cached claim survives without being
	// re-confirmed by a live API call. It is deliberately much longer than a
	// typical kick cadence (hours) so a multi-hour GitHub outage still keeps
	// suppressing duplicates, but short enough that a claim whose PR vanished
	// without our noticing eventually releases the issue back for work.
	claimLedgerTTL = 72 * time.Hour

	// weakClaimDeferWindow bounds how long a non-closing "Refs #N" reference
	// (#3980) defers agent dispatch of the issue it covers
	// (kubestellar/hive#4929).
	//
	// Weak claims used to be ignored outright on the agent side, on the
	// reasoning that a PR which never claimed to close the issue must not
	// freeze work on the remainder, and that a stranger's PR must never freeze
	// the hive's own pipeline. Both hold. What neither anticipated is an agent
	// that CANNOT SEE the claiming PR: the scanner's hold-gated policy forbids
	// `gh pr list`/`gh issue list` and makes the kick message its only source
	// of truth, so an issue re-offered under a weak claim is not re-examined,
	// it is re-implemented — and the same policy is what tells agents to write
	// `Refs #N` for multi-phase work, so following the rules is what makes the
	// claim invisible.
	//
	// The window is the bounded middle ground: within it a weak claim
	// suppresses like any other, past it the issue releases even while the PR
	// stays open. Nothing is ever frozen — an adversary must keep opening NEW
	// PRs to extend the delay, which PR creation itself rate-limits — and
	// partially-addressed issues still come back for their remainder. 72h
	// matches claimLedgerTTL so the two bounds on a claim's influence agree.
	weakClaimDeferWindow = 72 * time.Hour

	// claimSearchPerPage is the page size used when listing open PRs per repo.
	// 100 is the GitHub API maximum and matches the other paginated listers in
	// this package.
	claimSearchPerPage = 100

	// claimSearchMaxPages caps pagination so a repo with a pathological number
	// of open PRs cannot stall an enumeration cycle indefinitely.
	claimSearchMaxPages = 10

	// mergedClaimScanWindow bounds how far back the merged-PR settle scan
	// looks (kubestellar/hive#6867). A PR that merged without a closing
	// keyword leaves its issue open, and once the PR is no longer open the
	// claim vanished from the ledger entirely — so the issue was re-offered
	// to contributors (and re-dispatched to agents) whose only possible
	// verdict was "already resolved on main", a full task cycle each
	// (measured downstream at ~34% of contributor sessions). Scanning
	// recently-merged PRs keeps those claims visible for this window after
	// merge: strong merged claims still suppress, while weak merged claims are
	// attached to the actionable issue as verification context. Matches
	// claimLedgerTTL so every bound on a claim's influence agrees.
	mergedClaimScanWindow = claimLedgerTTL

	// settledClaimRetention bounds how long a SETTLED claim — a strong claim
	// from a merged PR, or a verified no_work_needed verdict (#7871) — is
	// carried forward by Reconcile after the scan stops re-finding it
	// (hivecommons/hive#8003). Before this the merged-PR settle scan looked
	// back mergedClaimScanWindow and the ledger TTL was the same 72h, so a
	// fix that merged without a closing keyword suppressed its still-open
	// issue for exactly three days and then the CLOCK released it: the issue
	// went back into the offer pool, an agent re-verified "already fixed",
	// and the verdict claim it produced sat on the same clock — one wasted
	// task cycle per 72h for as long as nobody closed the issue. A merged PR
	// does not un-merge, so nothing about that evidence decays at 72h; the
	// only thing that ends it is the issue closing, and the contribute queue
	// only ever consults claims for OPEN issues. Retention is the bound on
	// ledger growth for issues that did close, not on the claim's truth — so
	// it counts from the LAST time the issue was listed open (IssueClaim.
	// IssueOpenAt, hivecommons/hive#11580), not from the merge: a settled
	// claim on a still-open issue is carried indefinitely, and retires only
	// once the issue has been absent from the open set for this long.
	settledClaimRetention = 30 * 24 * time.Hour

	// SettledClaimStaleAfter is how long a settled claim may hold an issue
	// before the hold itself is the problem a human needs to see (#8003): the
	// fix landed, the issue is still open, and the next step — close it, or
	// say what remains — is a maintainer's, not an agent's. The contribute
	// queue withholds such an issue under its own reason past this age.
	SettledClaimStaleAfter = 7 * 24 * time.Hour

	// ClaimLedgerPath is the on-PVC location of the persisted claim ledger.
	// /data is the hive's PersistentVolumeClaim mount, so the ledger survives
	// the pod restarts that caused the incident this guard exists to prevent.
	ClaimLedgerPath = "/data/pr-claims.json"

	// CoveredByPRLabelColor is the shared stage-family colour (hive amber).
	CoveredByPRLabelColor = stagelabels.StageColor
	// CoveredByPRLabelDescription is the label description hive creates it with.
	CoveredByPRLabelDescription = "An open PR covers this issue"
	// LikelyDoneLabel marks an open issue with an API-verified merged PR relation
	// that is not yet a resolved/closed issue.
	LikelyDoneLabel = "hive/likely-done"
	// LikelyDoneLabelColor is the green label colour used for likely-done.
	LikelyDoneLabelColor = "0e8a16"
	// LikelyDoneLabelDescription is the description hive creates LikelyDoneLabel with.
	LikelyDoneLabelDescription = "Hive verified that a merged PR references or claims this issue; pending confirmation"
	// PartiallyAddressedLabel marks an open issue whose merged PR covered only
	// part of it (no closing keyword, a remainder paragraph, or none of the
	// cited paths changed). It suppresses likely-done and keeps the issue
	// actionable (#11931). Spelled in stagelabels so the stage engine can
	// read it without importing this package.
	PartiallyAddressedLabel = stagelabels.PartiallyAddressedLabel
	// PartiallyAddressedLabelColor is the amber label colour used for partially-addressed.
	PartiallyAddressedLabelColor = "fbca04"
	// PartiallyAddressedLabelDescription is the description hive creates PartiallyAddressedLabel with.
	PartiallyAddressedLabelDescription = "A merged PR addressed only part of this issue; remainder still actionable"
	// AlreadyDoneLabel marks an issue that Hive verified is already fixed.
	AlreadyDoneLabel = "hive/already-done"
	// VerifiedOpenLabel records that verification found the issue still open/not
	// done, suppressing renewed likely-done labeling from the same stale claim.
	VerifiedOpenLabel = "hive/verified-open"
	// VerifiedOpenLabelColor and VerifiedOpenLabelDescription define the
	// label wherever hive creates it: SyncIssuePRClaimLabels and the label
	// relay both ensure it with these values.
	VerifiedOpenLabelColor       = "6a737d"
	VerifiedOpenLabelDescription = "Hive verified that a likely/already-done claim did not finish this issue; keep open for more work"

	// claimLedgerFileMode is the permission mode for the ledger file. It holds
	// no secrets (issue and PR numbers only), so it is world-readable like the
	// other operational state files under /data.
	claimLedgerFileMode = 0o644
)

// CoveredByPRLabel marks an open issue with an API-verified open PR
// relation. It is the `stage/040-covered-by-pr` stage label
// (hivecommons/hive#12436; pkg/stagelabels owns the family and the consumer
// contract test pins the derivation), so it is rendered from the table
// rather than spelled here. It replaced `🐝 covered by PR` (#11888) and
// `hive/covered-by-pr` before it; see legacyCoveredByPRLabels. An issue
// whose covering PR has advanced carries the PR's stage instead, so
// readers use HasCoveredByPRLabel rather than comparing this string.
var CoveredByPRLabel = stagelabels.CoveredByPR.Label()

// IssueClaim records that an open pull request authored by this hive already
// claims to address a specific issue.
type IssueClaim struct {
	// Repo is the issue's repository, in the same form used by config
	// (either "repo" or "owner/repo"), so it can be compared to Issue.Repo.
	Repo string `json:"repo"`
	// Issue is the claimed issue number.
	Issue int `json:"issue"`
	// PRNumber is the pull request making the claim.
	PRNumber int `json:"pr_number"`
	// PRRepo is the repository the claiming PR lives in. It may differ from
	// Repo when the PR uses the cross-repo `owner/repo#N` closing form.
	PRRepo string `json:"pr_repo"`
	// PRURL is the claiming pull request's HTML URL, logged on every
	// suppression so an operator can immediately see what claimed the issue.
	PRURL string `json:"pr_url"`
	// PRAuthor is the login that opened the claiming PR.
	PRAuthor string `json:"pr_author"`
	// PRState is the claiming pull request's last observed lifecycle state:
	// "open", "merged", or "closed". It is persisted so one verification of a
	// weak/merged claim can be reused only while the claim's state is unchanged.
	PRState string `json:"pr_state,omitempty"`
	// PRHead is the claiming pull request's last observed head commit SHA. It
	// invalidates stored verification when new work is pushed to the PR.
	PRHead string `json:"pr_head,omitempty"`
	// PROpenedAt is when the claiming pull request was opened, from the
	// listing that produced the claim. It orders the claim against an owner
	// direction on the issue (EvidenceAt, hivecommons/hive#25980). Zero on
	// ledgers written before the field existed and on verdict claims.
	PROpenedAt time.Time `json:"pr_opened_at,omitempty"`
	// ObservedAt is when this claim was last confirmed by a live API call.
	// It is the basis for TTL expiry.
	ObservedAt time.Time `json:"observed_at"`
	// FirstObservedAt is when this PR was FIRST seen claiming this issue. It
	// anchors the weak-claim deferral window (#4929), and is deliberately not
	// refreshed the way ObservedAt is: the window must age across scans, or a
	// claim re-confirmed every enumeration cycle would restart its own deadline
	// forever and the "bounded" window would be a permanent freeze.
	//
	// Carried forward by Reconcile whenever the SAME PR is re-observed for the
	// same issue; a different PR claiming the issue starts a fresh window,
	// because that is genuinely new work to be deferred behind. Zero on ledgers
	// written before this field existed, which readers normalize to ObservedAt.
	FirstObservedAt time.Time `json:"first_observed_at,omitempty"`
	// ExternalAuthor marks a claim whose PR was opened by an account that is
	// NOT this hive (kubestellar/hive#3768). External claims exist so the
	// contribute queue can stop offering an issue that a human contributor's
	// open PR already fixes. On the agent side, FilterClaimedIssues suppresses
	// open external claims unless the PR is red+stale, because dispatching the
	// same issue would duplicate the contributor's open PR.
	// The field is omitempty-false so ledgers written before #3768 — which only
	// ever recorded hive-authored claims — unmarshal as hive-authored (false),
	// keeping their agent-side suppression intact across the upgrade.
	ExternalAuthor bool `json:"external_author,omitempty"`
	// Closing marks a claim recovered from explicit closing evidence rather than
	// a non-closing reference or branch-name heuristic.
	Closing bool `json:"closing,omitempty"`
	// Reference marks a WEAK claim, recovered from a non-closing reference
	// ("Refs #N", "Part of #N") rather than a closing keyword
	// (kubestellar/hive#3980). Such a PR is demonstrably working the issue but
	// deliberately does not claim to close it — the correct convention when a
	// PR only partially addresses an issue, or when the remainder is gated on a
	// maintainer decision. Before this existed, writing `Refs #N` instead of
	// `Fixes #N` made the work invisible to the guard, and the contribute queue
	// re-offered the issue every cooldown window forever.
	//
	// Like ExternalAuthor, the field GRADES the claim rather than deciding for
	// its consumers: the contribute queue honours reference claims (that is the
	// loop being closed), while FilterClaimedIssues defers agent work behind
	// them for a bounded window (kubestellar/hive#4929): long enough that an
	// agent unable to see the claiming PR (the scanner's hold-gated policy
	// forbids `gh pr list`) is not handed an issue its own open PR already
	// covers, but bounded so a PR that never claimed to finish the issue does
	// not permanently strand its remainder. Also omitempty-false, so pre-#3980
	// ledgers unmarshal as strong claims and keep their existing suppression
	// across the upgrade.
	Reference bool `json:"reference,omitempty"`
	// MergedPR marks a claim recovered from a recently-MERGED pull request
	// rather than an open one (kubestellar/hive#6867). The work it claims is
	// already on main; the issue is still open only because the PR carried no
	// closing keyword (or GitHub could not act on one). Such an issue must
	// not be offered to a contributor or dispatched to an agent — the only
	// possible outcome is a wasted "already resolved" cycle — so a merged
	// strong merged claim suppresses like its open counterpart; weak merged
	// claims are final, ambiguous evidence and are released with context rather
	// than parked on a timer.
	// Omitempty-false, so pre-#6867 ledgers unmarshal as open-PR claims and
	// keep their existing semantics across the upgrade.
	MergedPR bool `json:"merged_pr,omitempty"`
	// MergedAt is when the claiming PR merged. Zero unless MergedPR is set.
	MergedAt time.Time `json:"merged_at,omitempty"`
	// Source records how the claim was recovered. Empty for the enumeration
	// scan (every claim before #7871). ClaimSourceVerdict marks a claim
	// recovered from a `no_work_needed` verdict reason and verified against
	// the API: the settling PR carried NO reference to the issue, so the scan
	// cannot re-find it. Reconcile carries a merged/commit one forward as
	// settled evidence, and an open-PR one only while the scan's open
	// listing still shows its PR (see Reconcile and openVerdictClaim).
	Source string `json:"source,omitempty"`
	// SourceReporter is the contributor whose verdict produced a
	// ClaimSourceVerdict claim. Logged on suppression so an operator can see
	// whose research the hub is trusting.
	SourceReporter string `json:"source_reporter,omitempty"`
	// IssueOpenAt is when the enumeration last listed the claimed issue as
	// still OPEN (hivecommons/hive#11580). It restarts the retention clock of
	// a settled claim: a merged fix does not un-merge, so the claim must hold
	// for as long as the issue it covers stays open, and settledClaimRetention
	// counts only from the last time the issue was seen open — i.e. it bounds
	// ledger growth after the issue closes, not the claim's truth while it is
	// open. Zero on pre-#11580 ledgers, which fall back to the merge/verdict
	// instant exactly as before.
	IssueOpenAt time.Time `json:"issue_open_at,omitempty"`
	// CloseOnMergeSettledAt is when the close-on-merge ledger sweep last
	// reached a final verdict for this claim: the issue closed, was already
	// closed, carries Hive's marker, awaits confirmation, or can never be
	// closed for this PR (untrusted author, reopened by a person). While it
	// is within CloseOnMergeOptions.RecheckAfter of now the sweep skips the
	// claim without any API call; before this field existed every merged
	// claim cost a PR read and an issue read on every pass, which starved
	// the core quota on hives with large merge histories. Carried forward by
	// Reconcile with the claim's other anchors while the SAME PR keeps
	// claiming the issue; a different PR starts unsettled. Zero on older
	// ledgers, which the sweep treats as never checked.
	CloseOnMergeSettledAt time.Time `json:"close_on_merge_settled_at,omitempty"`
	// ReopenedAt is when a person reopened the claimed issue AFTER the
	// claiming PR merged. A merged `Fixes #N` closes N; a person reopening it
	// is the reporter saying the fix did not take, so from this instant the
	// claim is VOID as evidence of resolution: Lookup hides it, the issue is
	// plain actionable again (no hive/likely-done, no verify-once gate), the
	// contribute queue offers it, and the close-on-merge sweep never re-closes
	// it for this PR. The record itself is kept — and carried forward by
	// Reconcile with the claim's other anchors while the SAME PR keeps
	// claiming the issue — so the settle scan re-listing the merged PR cannot
	// resurrect the claim. A different PR starts a fresh, un-voided claim.
	// Set by the issues.reopened webhook or by the enumeration reopen check
	// (an open issue whose state_reason is "reopened" has its timeline read
	// once after the merge). Zero on older ledgers.
	ReopenedAt time.Time `json:"reopened_at,omitempty"`
	// ReopenCheckedAt is when the enumeration reopen check last read the
	// issue's timeline and found no reopen after the merge. The check is
	// repeated only once the issue's UpdatedAt moves past it, so a claim
	// costs at most one timeline read per issue activity, not one per pass.
	ReopenCheckedAt time.Time `json:"reopen_checked_at,omitempty"`
	// UpstreamRef is set on a claim recovered from an upstream-watch issue's
	// `upstream-ref` marker matching an upstream PR the open PR names
	// (hivecommons/hive#23070), e.g. "owner/repo#186". Such a claim covers
	// the issue but is not Closing, and no closing link or keyword is ever
	// added for it: the hive marks the issue covered, it does not close it.
	UpstreamRef string `json:"upstream_ref,omitempty"`
	// NeverMerges marks a claim whose PR can never deliver the work: a
	// draft, or one carrying a never-merge marker (a do-not-merge label,
	// hivecommons/hive#25907). However strongly such a PR references the
	// issue, it is not a cover: the issue keeps/stages its unclaimed stage
	// and stays workable. Recorded from the PR listing at scan time, so it
	// clears itself the moment the PR is marked ready or the label comes
	// off and the next scan re-observes it. Omitempty-false, so ledgers
	// written before #25907 unmarshal as ordinary claims and keep their
	// existing semantics until the next scan re-grades them.
	NeverMerges bool `json:"never_merges,omitempty"`
}

// ReopenedAfterMerge reports whether a person reopened the claimed issue
// after the claiming PR merged, which voids the claim as evidence that the
// issue is resolved.
func (c IssueClaim) ReopenedAfterMerge() bool {
	return c.MergedPR && !c.ReopenedAt.IsZero()
}

// ClosesOnNextRunBucket is the work-detail bucket of a self-closing workflow
// issue that waits on its workflow's next run (ClosesOnNextRunWaits,
// hivecommons/hive#21670, or ClosesOnNextRunWaitDecided,
// hivecommons/hive#22381). The duplicate-PR guard takes it off the agent
// queue under this bucket; the dashboard places it as waiting on another
// item.
const ClosesOnNextRunBucket = "closes_on_next_run"

// ClosesOnNextRunReason is the plain-words reason for ClosesOnNextRunBucket.
const ClosesOnNextRunReason = "Its workflow closes it after the next run passes."

// ClosesOnNextRunWaits reports whether a self-closing workflow issue
// (Issue.ClosesOnNextRun) waits on its workflow's next run: claim is a
// merged pull request and the issue's author has not commented since it
// merged. A reference-only claim (`Refs #N`, `Part of #N`) waits too: the
// next run, not the wording, says whether that was the whole fix. An
// author comment after the merge is the workflow saying the run failed
// again, so the issue is work again. The merge instant falls back on
// when the claim was first seen for a claim that does not record it.
func ClosesOnNextRunWaits(closesOnNextRun bool, authorCommentedAt time.Time, claim IssueClaim) bool {
	if !closesOnNextRun || !claim.MergedPR {
		return false
	}
	at := claim.MergedAt
	if at.IsZero() {
		at = claim.FirstObservedAt
	}
	if at.IsZero() {
		at = claim.ObservedAt
	}
	return !authorCommentedAt.After(at)
}

// ClaimDecisionReopenedAfterMerge is the IssueClaimContext.Decision an
// actionable issue carries when its merged closing PR did not stick: a person
// reopened the issue after the merge, so the kick must say "implement the
// remainder", never "verify once".
const ClaimDecisionReopenedAfterMerge = "reopened_after_merge"

// ClaimDecisionCoveredByOpenPR marks a live claim, including non-closing Refs.
// A claim whose PR can never merge (NeverMerges, hivecommons/hive#25907) also
// carries it: the decision records that a PR references the issue, and the
// NeverMerges flag says it is not a cover.
const ClaimDecisionCoveredByOpenPR = "covered_by_open_pr"

// ClaimDecisionReleasedRedStalePR releases coverage for a red, stale PR.
const ClaimDecisionReleasedRedStalePR = "released_red_stale_pr"

// ClaimSourceVerdict is the IssueClaim.Source for claims recovered from a
// verified no_work_needed verdict reason (hivecommons/hive#7871).
const ClaimSourceVerdict = "verdict"

// Settled reports whether the claim describes work that has already LANDED:
// a strong (closing, hive-or-anyone) claim from a merged PR, or a verified
// no_work_needed verdict citing a merged PR or a commit on the default branch
// (verifySettlingCommit records both as MergedPR). Settled claims are the ones
// Reconcile carries forward past the scan window (#8003): the settling PR
// cannot un-merge, so the scan ceasing to list it is not evidence the issue
// reopened for work. A merged WEAK claim is not settled: it never asserted it
// closed the issue, and FilterClaimedIssues releases it with context instead.
// Nor is a verdict citing an OPEN PR: nothing has landed, and treating it as
// settled kept the issue withheld (eventually as merged_claim_stale, "fixed by
// merged PR") long after the PR closed unmerged. It is a weak external claim
// that lives while the PR stays open (openVerdictClaim).
func (c IssueClaim) Settled() bool {
	if c.Source == ClaimSourceVerdict {
		return c.MergedPR
	}
	return c.MergedPR && !c.Reference && !c.ExternalAuthor
}

// CoversOpenIssue reports whether the claim is structurally one that covers an
// issue: an OPEN pull request that either closes the
// issue or was opened by someone other than this hive. A merged claim is a
// verification matter, a hive-authored non-closing reference only annotates.
// The red+stale release valve is not part of this predicate, and neither is
// the never-merge exception: a NeverMerges claim still reports true here, and
// every caller that decides "an open PR holds this issue" must also check
// NeverMerges (hivecommons/hive#25907).
func (c IssueClaim) CoversOpenIssue() bool {
	if c.PRNumber <= 0 || c.MergedPR {
		return false
	}
	return c.ExternalAuthor || !c.Reference
}

// OpenPRClaim reports whether an open pull request claims the issue at all —
// closing keyword or non-closing reference, hive-authored or not. It is the
// fact the contribute admission ladder refuses a candidate under
// (issueClaimedByOpenPR → open_pr_claim): that ladder excludes only a MERGED
// reference, so a hive-authored `Refs #N` claim withholds an issue exactly as
// a `Fixes #N` claim does. The stage side must read the same fact: an issue
// with an open claim is stage/040-covered-by-pr (the partial reason for a
// reference), never stage/010-actionable, or the board advertises work the
// scanner lane will not hand out (hivecommons/pluk#601, #611).
//
// CoversOpenIssue is narrower on purpose: it decides what the agent-side
// duplicate guard suppresses, and a hive-authored reference keeps the
// remainder visible there. This predicate answers the stage/admission
// question, so it includes reference claims. The red+stale release valve is
// not part of either predicate; its decision rides in the claim context.
func (c IssueClaim) OpenPRClaim() bool {
	return c.PRNumber > 0 && !c.MergedPR
}

// EvidenceAt is the instant the claim's evidence dates from, for ordering
// it against an owner direction on the issue (hivecommons/hive#25980): when
// the claiming pull request was opened, or, for a claim recovered from a
// no_work_needed verdict (which cites a pull request that may be much older
// than the verdict) and for a claim that does not record the open instant,
// when the hive first recorded the claim. Evidence older than a direction
// was known when the owner gave it and does not answer it; evidence newer
// than the direction does.
func (c IssueClaim) EvidenceAt() time.Time {
	if c.Source != ClaimSourceVerdict && !c.PROpenedAt.IsZero() {
		return c.PROpenedAt
	}
	if !c.FirstObservedAt.IsZero() {
		return c.FirstObservedAt
	}
	return c.ObservedAt
}

// PredatesDirection reports whether the claim's evidence is older than an
// owner direction recorded at directionAt, so the direction, not the claim,
// says what the issue needs. False when there is no direction or the
// claim's evidence instant is unknown: an undated claim keeps its hold.
func (c IssueClaim) PredatesDirection(directionAt time.Time) bool {
	at := c.EvidenceAt()
	return !directionAt.IsZero() && !at.IsZero() && at.Before(directionAt)
}

// SettledAt is the instant the settled evidence was produced: the merge for
// a merged-PR claim, otherwise the first observation. Zero for an unsettled
// claim.
func (c IssueClaim) SettledAt() time.Time {
	if !c.Settled() {
		return time.Time{}
	}
	if !c.MergedAt.IsZero() {
		return c.MergedAt
	}
	if !c.FirstObservedAt.IsZero() {
		return c.FirstObservedAt
	}
	return c.ObservedAt
}

// SettledStale reports whether a settled claim has held its issue for at
// least SettledClaimStaleAfter as of now (#8003) — the point at which the
// contribute queue stops describing the hold as merged_pr_claim ("waiting for
// the issue to be closed") and starts asking a maintainer to close it.
func (c IssueClaim) SettledStale(now time.Time) bool {
	at := c.SettledAt()
	return !at.IsZero() && !now.Before(at.Add(SettledClaimStaleAfter))
}

// settledRetained reports whether a settled claim is still inside
// settledClaimRetention as of now. Callers must have checked Settled().
//
// The retention clock starts at the settling instant and RESTARTS every time
// the enumeration lists the claimed issue as still open (IssueOpenAt,
// hivecommons/hive#11580): a settled claim on an open issue never lapses on
// the calendar, only once the issue has been gone from the open set for the
// full retention window.
func settledRetained(c IssueClaim, now time.Time) bool {
	anchor := c.SettledAt()
	if c.IssueOpenAt.After(anchor) {
		anchor = c.IssueOpenAt
	}
	return now.Before(anchor.Add(settledClaimRetention))
}

// claimRank orders claims by evidential strength, highest first. It exists so
// insertLocked can resolve key collisions with a single comparison instead of a
// growing pile of pairwise special cases.
//
// A closing keyword outranks a bare reference (an explicit "this closes it" is
// stronger evidence than "this is about it"), and within each tier a
// hive-authored PR outranks an external one — the #3768 precedence rule, which
// exists so the agent-side filter can never be blinded by an external PR racing
// the map. Equal ranks let the later claim win, except between merged
// references, where the latest merge wins (olderMergedReference).
//
// Within each evidential tier an OPEN PR outranks a MERGED one (#6867): an
// open PR means someone is actively on the issue right now — the more current
// signal, and the one whose red+stale release valve must keep functioning —
// while a merged claim only records that past work landed. Across tiers,
// evidence still wins: a merged `Fixes #N` (the work is done) outranks an open
// `Refs #N` (someone is doing related work), so a settled issue is not
// re-offered just because a follow-up references it.
//
// A merged `Refs #N` is the exception: it never claimed the issue was done,
// so it ranks below EVERY open claim. Readers release a merged reference
// claim back to the queue (#7061), and if it outranked a person's open
// `Refs #N` PR, that release would hand the issue to someone else while the
// person is still working it.
func claimRank(c IssueClaim) int {
	var tier int
	switch {
	case !c.Reference && !c.ExternalAuthor:
		tier = 3
	case !c.Reference && c.ExternalAuthor:
		tier = 2
	case c.Reference && !c.ExternalAuthor:
		tier = 1
	default:
		tier = 0
	}
	if c.Reference && c.MergedPR {
		return tier - 2
	}
	rank := tier * 2
	if !c.MergedPR {
		rank++
	}
	return rank
}

// olderMergedReference reports that c and existing are merged `Refs #N` claims
// of one rank and c merged first. Partial work lands one pull request after
// another, and the issue's claim must stand for the latest one. The scan lists
// the newest first, so "the later insert wins" kept the oldest
// (hivecommons/hive#27290).
func olderMergedReference(c, existing IssueClaim) bool {
	return c.MergedPR && c.Reference && claimRank(c) == claimRank(existing) && c.MergedAt.Before(existing.MergedAt)
}

// Key identifies the issue a claim covers.
func (c IssueClaim) Key() string {
	return claimKey(c.Repo, c.Issue)
}

func claimKey(repo string, issue int) string {
	return fmt.Sprintf("%s#%d", repo, issue)
}

// referencesIssueNumber reports whether refs names issue number issue in any
// repository. A branch name carries only the number, so a reference to that
// number anywhere is the author saying which issue the branch is about.
func referencesIssueNumber(refs []ClaimedRef, issue int) bool {
	for _, ref := range refs {
		if ref.Issue == issue {
			return true
		}
	}
	return false
}

// closingKeywords is GitHub's full set of issue-closing keywords. Matching is
// case-insensitive. Source: GitHub docs, "Linking a pull request to an issue".
var closingKeywords = []string{
	"close", "closes", "closed",
	"fix", "fixes", "fixed",
	"resolve", "resolves", "resolved",
}

// claimKeywordGap is what may sit between a closing keyword and the issue
// reference it closes. Two alternatives, in preference order:
//
//	\s*:?\s+             the machine-readable trailer form — "Fixes #12",
//	                     "Fixes: #12", and (because \s spans newlines) a
//	                     keyword and reference split across lines. This is the
//	                     form GitHub itself auto-closes on, and it is matched
//	                     first so its behaviour is bit-for-bit what it always
//	                     was.
//	[ \t][^.\n#]{0,39}?  the bounded prose gap referenceRefPattern already
//	                     allows (hivecommons/hive#7995) — "Resolves architect
//	                     issue #1232", "Fixes the bug in #12".
//
// The prose alternative must begin with a space or tab, which is what keeps a
// Conventional Commits type prefix from reading as a closing keyword: in
// "fix: the thing (closes #60)" and "fix(contribute): … (#1232)" the leading
// `fix` is followed by ':' or '(', so only the real keyword later in the line
// can match. Without that one character the commit type would claim the first
// issue number within 40 characters of the title — which is most of them.
//
// The prose alternative exists because closing keywords are written as prose
// at least as often as they are written as trailers, and until #7995 the
// parser was as strict as GitHub's auto-close. That strictness is what failed:
// projectbluefin/documentation#1232 was claimed by a merged PR whose body read
// "Resolves architect issue #1232 (first incremental step)", the parser
// returned nothing, and the issue went back on the offer path after every
// merge — three merged and four closed PRs deep.
//
// GitHub will not auto-close on the prose form, and hive does not pretend
// otherwise: a claim here is about whether the WORK landed, not about what
// GitHub's linker will do. A merged PR that says it resolves an issue is the
// strongest evidence hive gets, so it is a strong claim rather than a weak one
// released for re-verification every cycle (see FilterClaimedIssues).
//
// The gap is bounded exactly as referenceRefPattern's is — at most 40
// characters, lazily matched, no '.', newline or '#' — and additionally holds
// no '(': a number that opens a parenthetical after prose cites a sibling
// PR/issue rather than naming what this PR closes, as in hotshot#364's "every
// sibling fix in that section (#333, #335)". So it cannot cross a
// sentence boundary, swallow a paragraph, or skip over a nearer reference to
// reach a further one. #7915 kept this parser single-issue for parity with
// GitHub's "one keyword per number" rule, and that is untouched: with '#'
// excluded from the gap a match still contains exactly one reference, and
// referenceListTail remains reference-tier only.
//
// The gap holds no ')' either (hivecommons/hive#26435): a keyword inside a
// parenthetical belongs to it, and what follows its closing parenthesis is
// another clause. hive#26176's "(homebrew-hive#1, closed 2026-09-25); Phase 1
// points at #26172" must not read as closing #26172.
//
// The prose alternative must end on a character that cannot continue a repo
// name, so an ownerless qualifier ("closed utah#1857") is never swallowed as
// prose with its `#N` left to read as a reference in the default repo.
const claimKeywordGap = `(?:\s*:?\s+|[ \t][^.\n#()]{0,39}?[^\w.\n#()/-])`

// claimRefPattern matches a closing keyword followed by an issue reference in
// either the same-repo (`#123`) or cross-repo (`owner/repo#123`) form.
//
//	(?i)                        case-insensitive
//	\b(close|closes|...)\b      a closing keyword as a whole word
//	claimKeywordGap             a trailer separator or bounded prose
//	(?:([\w.-]+/[\w.-]+))?#(\d+) optional owner/repo prefix, then #N
//
// Non-closing mentions ("see #12", "related to #12") deliberately do NOT match:
// only a PR that claims to close an issue should suppress work on it.
var claimRefPattern = regexp.MustCompile(
	`(?i)\b(` + strings.Join(closingKeywords, "|") + `)\b` + claimKeywordGap + `(?:([\w.-]+/[\w.-]+))?#(\d+)`)

// deliversIssueURLPattern matches the "Delivers issue" idiom some agents emit
// where the closing grammar wants a keyword: "Delivers issue:
// https://github.com/owner/repo/issues/161" (hivecommons/hive#29523, vexa#161).
// The idiom asserts the work complete exactly like "Fixes #N", but names the
// issue as a URL — which stripClosingFalsePositiveText blanks before any
// keyword can reach it — so normalizeDeliversIssueClaims rewrites the URL form
// into the cross-repo reference shape a closing keyword takes, while URLs are
// still present. Any forge host is accepted, matching issueOrPRLinkPattern;
// the /issues/ path segment is what makes the link an issue rather than a PR.
var deliversIssueURLPattern = regexp.MustCompile(
	`(?i)\bdeliver(?:s|ed|ing)?\b[ \t]+(?:the[ \t]+|an?[ \t]+)?issues?\b[ \t]*:?[ \t]*https?://[^\s/]+/([\w.-]+)/([\w.-]+)/issues/(\d+)`)

// deliversIssueRefPattern is the same idiom with the issue as a plain
// reference: "Delivers issue #161", "Delivers issue: owner/repo#161". Only the
// trailer separator may sit between the idiom and the reference (same line,
// optional colon): "Delivers issue tracker overhaul (#123)" is a title, not a
// claim, and "Delivers the dashboard for issue #123" has prose in the gap.
var deliversIssueRefPattern = regexp.MustCompile(
	`(?i)\bdeliver(?:s|ed|ing)?\b[ \t]+(?:the[ \t]+|an?[ \t]+)?issues?\b[ \t]*:?[ \t]*((?:[\w.-]+/[\w.-]+)?#\d+)`)

// normalizeDeliversIssueClaims rewrites the "Delivers issue" idiom into the
// closing grammar ("closes owner/repo#N"), so every consumer of
// ParseClaimedIssues and FindClosingKeywordReference — the claim ledger, the
// merged-PR close propagation, the dashboard's linked-PR badge — treats a
// "Delivers issue" PR exactly like a "Fixes #N" one. GitHub does not
// auto-close on the idiom (it is not in GitHub's keyword set), which is why
// vexa#161's merged PR left its issue open; recognising the claim is what lets
// the close-propagation pass verify and close it instead of a human.
func normalizeDeliversIssueClaims(text string) string {
	if !strings.Contains(strings.ToLower(text), "deliver") {
		return text
	}
	text = deliversIssueURLPattern.ReplaceAllString(text, "closes $1/$2#$3")
	return deliversIssueRefPattern.ReplaceAllString(text, "closes $1")
}

// prepareClaimText is the shared pre-processing of both claim readers
// (ParseClaimedIssues and FindClosingKeywordReference), so the two grammars
// cannot disagree. Code spans and fences are blanked first — a quoted
// "Delivers issue" idiom is an example, not a claim — then the idiom is
// rewritten into the closing grammar while issue URLs are still present, and
// finally the remaining false positives and conditional closes are stripped.
func prepareClaimText(text string) string {
	return stripConditionalClose(stripClosingFalsePositiveText(normalizeDeliversIssueClaims(stripMarkdownCode(text))))
}

// ParseClaimedIssues extracts every issue this text claims to close. defaultRepo
// supplies the repository for bare `#N` references. Results are de-duplicated
// and returned in first-seen order. A nil/empty text yields no claims.
func ParseClaimedIssues(text, defaultRepo string) []ClaimedRef {
	return parseRefs(claimRefPattern, prepareClaimText(text), defaultRepo)
}

// FindClosingKeywordReference reports the first explicit closing keyword
// fragment in text that targets issueRepo#issue. It shares ParseClaimedIssues'
// cheap false-positive stripping for code spans/fences and URLs.
func FindClosingKeywordReference(text, defaultRepo, issueRepo string, issue int) (string, bool) {
	if text == "" || issue <= 0 {
		return "", false
	}
	text = prepareClaimText(text)
	for _, m := range claimRefPattern.FindAllString(text, -1) {
		for _, r := range issueRefPattern.FindAllStringSubmatch(m, -1) {
			num, err := strconv.Atoi(r[2])
			if err != nil || num != issue {
				continue
			}
			repo := defaultRepo
			if r[1] != "" {
				repo = r[1]
			}
			if strings.EqualFold(repo, issueRepo) {
				return strings.TrimSpace(m), true
			}
		}
	}
	return "", false
}

var (
	fencedCodeBlockPattern = regexp.MustCompile("(?s)```.*?```")
	inlineCodeSpanPattern  = regexp.MustCompile("`[^`\n]*`")
	closingURLPattern      = regexp.MustCompile(`https?://[^\s)]+`)
	// htmlNumericEntityPattern is a decimal character reference; a hex one
	// (`&#x200b;`) never reads as `#N`. Renovate writes `[#&#8203;628]` and
	// `@&#8203;user` so GitHub links nothing; the `#8203` inside the entity
	// is not an issue reference (projectbluefin/gutenprint-printer-app#170
	// was filed against "#8203").
	htmlNumericEntityPattern = regexp.MustCompile(`&#[0-9]+;`)
	passiveClosePattern      = regexp.MustCompile(`(?i)\b(?:closed|fixed|resolved)\s+by\s+((?:[\w.-]+/[\w.-]+)?#\d+)`)
	// nounFixPattern is "fix" used as a noun and followed by another word:
	// "the fix are", "one fix task", "our fix is".
	nounFixPattern = regexp.MustCompile(`(?i)\b(the|a|an|one|its|their|our|each|every|any|no)([ \t]+)fix([ \t]+)([a-z]\w*)`)
)

// stripNounFix replaces a "fix" that is a noun, so it cannot be read as a
// closing keyword for an issue named later in the sentence. hive#27700's "the
// re-run after the fix are #27711" claimed the open #27711. "a fix for #12"
// says what the pull request does and keeps its claim, and so does "the fix
// #12", which GitHub closes on.
func stripNounFix(text string) string {
	return nounFixPattern.ReplaceAllStringFunc(text, func(m string) string {
		p := nounFixPattern.FindStringSubmatch(m)
		if strings.EqualFold(p[4], "for") {
			return m
		}
		return p[1] + p[2] + "change" + p[3] + p[4]
	})
}

// stripMarkdownCode blanks fenced code blocks and inline code spans, where a
// closing keyword is an example rather than an instruction. Fences go first so
// a backtick inside one cannot pair with one outside it.
func stripMarkdownCode(text string) string {
	text = fencedCodeBlockPattern.ReplaceAllString(text, " ")
	return inlineCodeSpanPattern.ReplaceAllString(text, " ")
}

func stripClosingFalsePositiveText(text string) string {
	text = htmlNumericEntityPattern.ReplaceAllString(text, " ")
	text = stripMarkdownCode(text)
	text = closingURLPattern.ReplaceAllString(text, " ")
	// "closed by #359" names the PR that already did the work, not a claim
	// by this one (hotshot#364).
	text = passiveClosePattern.ReplaceAllString(text, " $1")
	return stripNounFix(text)
}

// parseRefs is the shared body behind ParseClaimedIssues and
// ParseReferencedIssues. Both patterns expose the same three capture groups
// (keyword, optional owner/repo, issue number), so the extraction, repo
// defaulting and de-duplication are identical and live here once.
func parseRefs(pattern *regexp.Regexp, text, defaultRepo string) []ClaimedRef {
	if text == "" {
		return nil
	}
	matches := pattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	var refs []ClaimedRef
	for _, m := range matches {
		// A match is one keyword and at least one reference; with
		// referenceListTail it can be several. Neither pattern lets a '#'
		// into the keyword or the gap, so every `#N` inside the match is a
		// reference, and reading them from the whole match (m[0]) is what
		// makes a list work — a repeated group's capture is only its last
		// element. m[1..3] remain keyword, first owner/repo, first number.
		for _, r := range issueRefPattern.FindAllStringSubmatch(m[0], -1) {
			num, err := strconv.Atoi(r[2])
			if err != nil || num <= 0 {
				continue
			}
			repo := defaultRepo
			if r[1] != "" {
				repo = r[1]
			}
			key := claimKey(repo, num)
			if seen[key] {
				continue
			}
			seen[key] = true
			refs = append(refs, ClaimedRef{Repo: repo, Issue: num})
		}
	}
	return refs
}

// ClaimedRef is a single parsed issue reference.
type ClaimedRef struct {
	Repo  string
	Issue int
}

// referenceKeywords are the idioms a PR uses to say "I am working on this
// issue" WITHOUT claiming to close it (kubestellar/hive#3980). Longest
// alternatives are listed first so the intended word wins the match.
//
// The set is deliberately narrow. "relates to", "related to" and "see" are
// EXCLUDED: they mark a topical cross-reference ("unlike #12", "see #12 for
// background"), not a statement that this PR does work on that issue, and
// treating them as claims would let a passing mention withhold an issue from
// the contribute queue.
var referenceKeywords = []string{
	"references", "referencing", "refs", "ref",
	"addresses", "addressing", "addressed", "address",
	"contributes to", "part of", "towards", "toward",
}

// referenceRefPattern matches a non-closing reference keyword followed by an
// issue reference, allowing a bounded run of prose between the two:
//
//	(?i)                          case-insensitive
//	\b(references|refs|...)\b     a reference keyword as a whole word
//	[^.\n#]{0,40}?                lazy, bounded gap — see below
//	(?:([\w.-]+/[\w.-]+))?#(\d+)  optional owner/repo prefix, then #N
//
// The gap exists because these keywords are written as prose, not as the
// machine-readable trailer a closing keyword conventionally is. The real PR
// that motivated #3980 reads "Addresses a `ci-maintainer` finding from the
// #2364 advisory digest" — keyword and reference separated by six words. A
// strict `keyword\s+#N` would miss it.
//
// The gap is bounded three ways so it cannot swallow a whole paragraph and
// attach a keyword to an unrelated number further down: at most 40 characters,
// lazily matched, and containing no '.', newline, or '#'. Excluding '.' stops
// it crossing a sentence boundary; excluding '#' stops it skipping over a
// nearer reference to reach a further one.
//
// A false positive here costs one issue not being OFFERED to the contribute
// queue while that PR stays open, and is released as soon as the PR closes.
// On the agent side it can defer dispatch for up to weakClaimDeferWindow
// (kubestellar/hive#4929) — never longer, and never while the PR is closed.
var referenceRefPattern = regexp.MustCompile(
	`(?i)\b(` + strings.Join(referenceKeywords, "|") + `)\b[^.\n#]{0,40}?(?:([\w.-]+/[\w.-]+))?#(\d+)` + referenceListTail)

// referenceListTail extends a matched reference with the rest of a same-line
// list (hivecommons/hive#7911): "Refs #72, #74, #87" or "Part of #5 and #6".
// Each element is a separator — optional comma or semicolon, optional "and" or
// "&", spaces or tabs only, so a newline ends the list — followed by one more
// `#N` or `owner/repo#N`. A Go repeated group captures only its last
// iteration, so parseRefs does not read the group: it reads every reference
// inside the whole match instead.
//
// Only the reference tier reads lists. GitHub closes only the first issue of
// "Fixes #1, #2" (it wants a keyword per number), and the closing parser keeps
// parity with that so a strong claim is never asserted for an issue GitHub
// will leave open on merge. The real body that motivated this — a maintainer's
// consolidation PR reading "Closes #159. Refs #72, #74, #87, #193, #196, #197,
// #198, #199." — yielded a reference to #72 alone, and the contribute queue
// offered #197 to an agent while the PR that removes the subsystem it
// describes was open.
const referenceListTail = `(?:[ \t]*[,;]?[ \t]*(?:\band\b|&)?[ \t]*(?:[\w.-]+/[\w.-]+)?#\d+)*`

// issueRefPattern is one `#N` or `owner/repo#N`, used by parseRefs to read
// every reference out of a whole pattern match (see referenceListTail).
var issueRefPattern = regexp.MustCompile(`(?:([\w.-]+/[\w.-]+))?#(\d+)`)

// ParseReferencedIssues extracts every issue this text REFERENCES without
// claiming to close (kubestellar/hive#3980). defaultRepo supplies the
// repository for bare `#N` references. Results are de-duplicated and returned
// in first-seen order; nil/empty text yields no refs.
//
// It is the weak-evidence companion to ParseClaimedIssues: claimsFromPR reads
// both and keeps the closing claim wherever the two name the same issue.
func ParseReferencedIssues(text, defaultRepo string) []ClaimedRef {
	return parseRefs(referenceRefPattern, htmlNumericEntityPattern.ReplaceAllString(text, " "), defaultRepo)
}

// branchIssuePattern matches the branch-naming conventions agents use to encode
// the issue they are working on:
//
//	issue-423, issue/423, fix-issue-423, fix/423, 423-add-retry
//
// The number must be delimited (start of string or a -/_// separator, and end
// of string or a -/_// separator) so a version string like "bump-v2-1" or a
// SHA-ish suffix cannot be mistaken for an issue number.
var branchIssuePattern = regexp.MustCompile(`(?i)(?:^|[/_-])(?:issue[/_-]?|fix[/_-]|gh[/_-])?(\d+)(?:[/_-]|$)`)

// webEditorBranchPattern matches GitHub's default branch name for an edit
// made in its web editor: "<login>-patch-<N>", where N only counts that
// person's edit branches (hivecommons/hive#21973). Such a branch names no
// issue, so a PR on "castrojo-patch-2" must not claim issue #2.
var webEditorBranchPattern = regexp.MustCompile(`(?i)^[^/]+-patch-\d+$`)

// WebEditorBranch reports whether branch is a GitHub web-editor default
// branch name ("<login>-patch-<N>"), whose trailing counter is not an issue.
func WebEditorBranch(branch string) bool {
	return webEditorBranchPattern.MatchString(strings.TrimSpace(branch))
}

var branchDatePattern = regexp.MustCompile(`(?:^|[/_-])(?:19|20)\d{2}(?:\d{4}|[/_-]\d{2}[/_-]\d{2})(?:[/_-]|$)`)

// issueOrPRLinkPattern is a link to an issue or pull request on any forge
// host: https://host/owner/repo/issues/N or https://host/owner/repo/pull/N.
var issueOrPRLinkPattern = regexp.MustCompile(`(?i)https?://[^\s/]+/([\w.-]+)/([\w.-]+)/(?:issues|pull)/(\d+)\b`)

// namesNumberInOtherRepo reports whether text carries an owner/repo#n
// reference or an issue/PR link numbered n whose repository is not repo.
// repo may be bare ("hive") or qualified ("hivecommons/hive").
func namesNumberInOtherRepo(text, repo string, n int) bool {
	if text == "" || n <= 0 {
		return false
	}
	for _, m := range issueRefPattern.FindAllStringSubmatch(text, -1) {
		if num, err := strconv.Atoi(m[2]); err == nil && num == n && m[1] != "" && !sameRepoRef(m[1], repo, "") {
			return true
		}
	}
	for _, m := range issueOrPRLinkPattern.FindAllStringSubmatch(text, -1) {
		if num, err := strconv.Atoi(m[3]); err == nil && num == n && !sameRepoRef(m[1]+"/"+m[2], repo, "") {
			return true
		}
	}
	return false
}

// headRef returns the PR's head branch name, guarding the nested pointers.
func headRef(pr *gh.PullRequest) string {
	if pr == nil || pr.GetHead() == nil {
		return ""
	}
	return pr.GetHead().GetRef()
}

// headSHA returns the PR's head commit SHA, guarding the nested pointers.
func headSHA(pr *gh.PullRequest) string {
	if pr == nil || pr.GetHead() == nil {
		return ""
	}
	return pr.GetHead().GetSHA()
}

func observedPRState(pr *gh.PullRequest) string {
	if pr == nil {
		return ""
	}
	state := strings.ToLower(strings.TrimSpace(pr.GetState()))
	if state != "" {
		return state
	}
	if !pr.GetMergedAt().Time.IsZero() || pr.GetMerged() {
		return PRStateMerged
	}
	if !pr.GetClosedAt().Time.IsZero() {
		return PRStateClosed
	}
	return PRStateOpen
}

// issueFromPRBranch is the branch-name claim for one PR: issueFromBranchName
// on its head ref, except that a dependency bot's branch (DependencyBotBranch:
// a `renovate/` head ref or a dependency-bot author) names no issue. Renovate
// and Dependabot name their branches after the package and version they bump,
// so a trailing number there is a version, never an issue:
// `renovate/registry.fedoraproject.org-fedora-43` claimed utah#43, and the
// supersession sweep then called the digest bump superseded by the unrelated
// PR that had closed utah#43 (projectbluefin/utah#1494). Only the branch guess is
// dropped: a closing keyword or reference in a bot PR's own text still counts.
func issueFromPRBranch(pr *gh.PullRequest) (int, bool) {
	ref := headRef(pr)
	if DependencyBotBranch(ref, safeGetLogin(pr.GetUser())) {
		return 0, false
	}
	return issueFromBranchName(ref)
}

// issueFromBranchName recovers an issue number from a branch name. It is a
// heuristic, not a guarantee: it is only consulted when a PR carries no
// closing-keyword reference at all, and PR callers go through
// issueFromPRBranch so a dependency bot's version-numbered branch is never
// read as an issue.
func issueFromBranchName(branch string) (int, bool) {
	if branch == "" || WebEditorBranch(branch) {
		return 0, false
	}
	m := branchIssuePattern.FindStringSubmatchIndex(branch)
	if len(m) < 4 {
		return 0, false
	}
	if branchIssueMatchOverlapsDate(branch, m[2], m[3]) || branchIssueMatchIsTrackerKey(branch, m[2]) {
		return 0, false
	}
	n, err := strconv.Atoi(branch[m[2]:m[3]])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// trackerKeyPrefixes holds the project keys of the hive's Jira and Linear
// work sources (lower case), installed by SetTrackerKeyPrefixes.
var trackerKeyPrefixes = struct {
	sync.RWMutex
	keys map[string]bool
}{}

// SetTrackerKeyPrefixes installs the project keys of the configured Jira and
// Linear work sources (jira.project_keys, linear.teams[].key). A branch named
// after one of their items ("ceh-12725-...") then claims no GitHub issue.
func SetTrackerKeyPrefixes(keys []string) {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
			m[k] = true
		}
	}
	trackerKeyPrefixes.Lock()
	defer trackerKeyPrefixes.Unlock()
	trackerKeyPrefixes.keys = m
}

// branchIssueMatchIsTrackerKey reports whether the number at start is the
// numeric half of a configured Jira/Linear key, such as "CEH-12725" in
// "ceh-12725-mcp-client". That number is not a GitHub issue in this
// repository. Any other word (hotfix-, bug-, feat-) keeps the claim.
func branchIssueMatchIsTrackerKey(branch string, start int) bool {
	if start < 2 || branch[start-1] != '-' {
		return false
	}
	head := branch[:start-1]
	word := strings.ToLower(head[strings.LastIndexAny(head, "/_-")+1:])
	trackerKeyPrefixes.RLock()
	defer trackerKeyPrefixes.RUnlock()
	return trackerKeyPrefixes.keys[word]
}

func branchIssueMatchOverlapsDate(branch string, start, end int) bool {
	for _, span := range branchDatePattern.FindAllStringIndex(branch, -1) {
		if start < span[1] && end > span[0] {
			return true
		}
	}
	return false
}

// HiveIdentity describes which PR authors count as "this hive". A PR opened by
// a human contributor must never suppress agent work, so the guard only honours
// claims from the hive's own accounts.
type HiveIdentity struct {
	// AIAuthor is the GitHub account agents open PRs as (project.ai_author).
	AIAuthor string
	// AppLogin is the GitHub App bot login, e.g. "kubestellar-hive[bot]".
	// It is set when the hive authenticates as an installation rather than a
	// personal token, in which case PRs are authored by the bot account.
	AppLogin string
}

// Matches reports whether the given PR author login belongs to this hive.
// Comparison is case-insensitive because GitHub logins are.
func (h HiveIdentity) Matches(author string) bool {
	if author == "" {
		return false
	}
	if h.AIAuthor != "" && strings.EqualFold(author, h.AIAuthor) {
		return true
	}
	if h.AppLogin != "" && strings.EqualFold(author, h.AppLogin) {
		return true
	}
	return false
}

// IsZero reports whether no identity is configured at all. With no identity we
// cannot tell our own PRs from anyone else's, so the guard declines to attribute
// live claims (and falls back to the ledger) rather than suppressing work based
// on a stranger's PR.
func (h HiveIdentity) IsZero() bool {
	return h.AIAuthor == "" && h.AppLogin == ""
}

// prNeverMerges reports whether the pull request can never deliver the work
// it claims: it is a draft, or it carries a never-merge marker — a
// `do-not-merge` label or one of its spellings (`do-not-merge/hold`,
// `do-not-merge/work-in-progress`, …), the same vocabulary the ownership and
// band rules read (hivecommons/hive#25907). Such a PR references issues
// without being able to land, so its claims never cover: the issues stay
// workable.
func prNeverMerges(pr *gh.PullRequest) bool {
	if pr == nil {
		return false
	}
	if pr.GetDraft() {
		return true
	}
	for _, l := range pr.Labels {
		if l == nil {
			continue
		}
		if IsNeverMergeLabel(l.GetName()) {
			return true
		}
	}
	return false
}

// IsNeverMergeLabel reports whether a label name is a never-merge marker:
// `do-not-merge` or any `do-not-merge/*` spelling. The forge lane reads the
// same vocabulary as the GitHub claim scan (hivecommons/hive#25907).
func IsNeverMergeLabel(name string) bool {
	return stagelabels.IsDoNotMerge(name)
}

// claimsFromPR parses the issue claims a single PR makes, applying the three
// evidence tiers in strength order: closing keyword in title/body, issue
// number in the branch name, then a non-closing reference in title/body
// (marked Reference). Shared by the open-PR scan and the merged-PR settle
// scan (#6867) so both grade evidence identically.
func claimsFromPR(pr *gh.PullRequest, repo string, identity HiveIdentity, now time.Time) []IssueClaim {
	author := safeGetLogin(pr.GetUser())
	// #3768: claims are no longer restricted to hive-authored PRs.
	// A human contributor's open PR claims its issue too — marked
	// ExternalAuthor below so the agent-side filter can keep
	// ignoring it while the contribute queue honours it.
	external := !identity.Matches(author)
	// Title and body are both scanned: `Fixes #N` conventionally
	// lives in the body, but many agents put it in the title.
	text := pr.GetTitle() + "\n" + pr.GetBody()
	refs := ParseClaimedIssues(text, repo)
	refsAreClosing := len(refs) > 0

	// Secondary heuristic for PRs that reference no issue at all
	// (in the real incident, PR #443's body was literally "test").
	// Body parsing cannot see those, but agents conventionally
	// branch as issue-423 / fix-issue-423 / 423-some-slug, so the
	// head ref recovers the link. Only consulted when the body and
	// title yielded nothing, so an explicit `Fixes #N` always wins.
	//
	// The branch-name claim is itself overruled by an explicit non-closing
	// reference to the same issue (hivecommons/hive#12144): a PR on
	// `feat/12005-push` whose body says `Refs #12005 (partial)` is the
	// author declining to close the issue, and the heuristic must not turn
	// that into a strong claim — which is what let SyncIssuePRClaimLabels
	// give #12025 a GitHub closing link onto #12005 and arm auto-close on
	// merge. The issue falls through to the reference tier below instead.
	//
	// A reference to the same number in another repository overrules it
	// too: `fix/common-dakota-1688` with `Refs projectbluefin/common#1688`
	// is about common#1688, not this repo's #1688. The branch claim had
	// pointed projectbluefin/testsuite#1262 at a testsuite issue that does
	// not exist, and the supersession sweep stopped on the 404.
	//
	// A dependency bot's branch makes no branch-name claim at all
	// (issueFromPRBranch): its trailing number is the version it bumps.
	referencedRefs := ParseReferencedIssues(text, repo)
	if len(refs) == 0 {
		if n, ok := issueFromPRBranch(pr); ok && !referencesIssueNumber(referencedRefs, n) && !namesNumberInOtherRepo(text, repo, n) {
			refs = []ClaimedRef{{Repo: repo, Issue: n}}
			refsAreClosing = false
		}
	}

	// Third and weakest tier (#3980): an issue the PR references without
	// a closing keyword ("Refs #N", "Part of #N"). Such a PR is working
	// the issue but deliberately not claiming to finish it, and before
	// #3980 produced NO claim at all — so the contribute queue kept
	// re-offering an issue whose work was already open in a PR. Marked
	// Reference so FilterClaimedIssues can keep agent work flowing on a
	// partially-addressed issue.
	//
	// This tier used to run only when the two above found nothing, which
	// left a PR that closes one issue and references others claiming only
	// the one it closes (hivecommons/hive#7911): a maintainer's
	// consolidation PR reading "Closes #159. Refs #72, … #197" held #159
	// and let #197 be offered to an agent while the PR that removes the
	// subsystem #197 describes was open. The tiers above still win, per
	// issue: an issue they claim keeps its strong claim and is not
	// re-listed here, so no claim that existed before changes target or
	// strength — this only adds weak ones, each bounded by
	// weakClaimDeferWindow exactly as a lone reference always was.
	// hivecommons/hive#23769: a strong claim the text explicitly leaves
	// open — "#838 stays open", or a partial Refs line — with no
	// GitHub-form closing keyword downgrades to the reference tier, the
	// same override #12144 gives an explicit non-closing reference over a
	// branch-name claim. Without it the prose-gap match in "**Review fix
	// — #838 stays open:** `Refs #838`" graded the PR as closing #838, the
	// link sweep added a Development closing link, and the issue closed
	// on merge. A genuine `Fixes #N` (GitHub form) keeps its strong claim;
	// bodyExplicitlyLeavesIssueOpen returns false for it and the
	// ClosingContradictions merge gate owns that contradiction.
	var strongRefs []ClaimedRef
	var referenced []ClaimedRef
	seenRef := make(map[string]bool, len(refs)+len(referencedRefs))
	for _, ref := range refs {
		k := claimKey(ref.Repo, ref.Issue)
		if seenRef[k] {
			continue
		}
		seenRef[k] = true
		if bodyExplicitlyLeavesIssueOpen(text, ref.Repo, ref.Issue) {
			referenced = append(referenced, ref)
			continue
		}
		strongRefs = append(strongRefs, ref)
	}
	strong := make(map[string]bool, len(strongRefs))
	for _, ref := range strongRefs {
		strong[claimKey(ref.Repo, ref.Issue)] = true
	}
	for _, ref := range referencedRefs {
		k := claimKey(ref.Repo, ref.Issue)
		if !strong[k] && !seenRef[k] {
			referenced = append(referenced, ref)
			seenRef[k] = true
		}
	}

	claims := make([]IssueClaim, 0, len(refs)+len(referenced))
	neverMerges := prNeverMerges(pr)
	add := func(ref ClaimedRef, reference bool, closing bool) {
		claims = append(claims, IssueClaim{
			Repo:            ref.Repo,
			Issue:           ref.Issue,
			PRNumber:        pr.GetNumber(),
			PRRepo:          repo,
			PRURL:           pr.GetHTMLURL(),
			PRAuthor:        author,
			PRState:         observedPRState(pr),
			PRHead:          headSHA(pr),
			PROpenedAt:      pr.GetCreatedAt().Time,
			ObservedAt:      now,
			FirstObservedAt: now,
			ExternalAuthor:  external,
			Closing:         closing,
			Reference:       reference,
			NeverMerges:     neverMerges,
		})
	}
	for _, ref := range strongRefs {
		add(ref, false, refsAreClosing)
	}
	for _, ref := range referenced {
		add(ref, true, false)
	}
	return claims
}

// ClaimsFromPROpened returns the claims a PR the watcher just opened makes,
// exactly as the next FetchClaimScan would parse them (hivecommons/hive#14472).
// The claim ledger the contribute admission gate reads was only refreshed by
// the eval cycle's scan, so an issue whose PR opened seconds after a scan
// stayed admissible for a contributor until the next one; recording the
// claims from the open path closes that window. configRepos lets the claim
// carry the repo in the form the ledger keys by (bare or owner/repo, as
// configured) when the request named it the other way.
func ClaimsFromPROpened(d PROpenedDetail, configRepos []string, identity HiveIdentity, now time.Time) []IssueClaim {
	if d.Number <= 0 || d.Repo == "" {
		return nil
	}
	repo := canonicalConfigRepo(d.Repo, configRepos)
	pr := &gh.PullRequest{
		Number:  gh.Ptr(d.Number),
		Title:   gh.Ptr(d.Title),
		Body:    gh.Ptr(d.Body),
		HTMLURL: gh.Ptr(d.URL),
		State:   gh.Ptr(PRStateOpen),
		User:    &gh.User{Login: gh.Ptr(d.Author)},
		Head:    &gh.PullRequestBranch{Ref: gh.Ptr(d.Head)},
	}
	claims := claimsFromPR(pr, repo, identity, now)
	for i := range claims {
		claims[i].PRState = PRStateOpen
	}
	return claims
}

// canonicalConfigRepo maps repo onto the configured spelling it names, so a
// request that says "owner/repo" for a repo configured as "repo" (or the
// reverse) keys the same ledger entry the scan writes. Unknown repos are
// returned unchanged.
func canonicalConfigRepo(repo string, configRepos []string) string {
	_, bare := splitRepoName(repo)
	for _, cfg := range configRepos {
		if strings.EqualFold(cfg, repo) {
			return cfg
		}
		if _, cfgBare := splitRepoName(cfg); strings.EqualFold(cfgBare, bare) {
			return cfg
		}
	}
	return repo
}

func splitRepoName(repo string) (owner, name string) {
	if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
		return parts[0], parts[1]
	}
	return "", repo
}

// sameClaimPR reports whether two claims for one issue name the same pull
// request. The scan writes PRRepo as the bare repository name and the verdict
// lane as owner/name, so only the name part is compared.
func sameClaimPR(a, b IssueClaim) bool {
	_, nameA := splitRepoName(strings.TrimSpace(a.PRRepo))
	_, nameB := splitRepoName(strings.TrimSpace(b.PRRepo))
	return a.PRNumber > 0 && a.PRNumber == b.PRNumber && strings.EqualFold(nameA, nameB)
}

// RecordOpenedPRClaims is ClaimsFromPROpened wired to this client's repo list
// and written into ledger. It returns the claims recorded.
func (c *Client) RecordOpenedPRClaims(ledger *ClaimLedger, d PROpenedDetail, identity HiveIdentity, now time.Time) []IssueClaim {
	if c == nil || ledger == nil {
		return nil
	}
	claims := ClaimsFromPROpened(d, c.getRepos(), identity, now)
	c.canonicalizeClaimRepos(claims)
	for _, claim := range claims {
		if err := ledger.Record(claim); err != nil && c.logger != nil {
			c.logger.Warn("duplicate-PR guard: could not persist claim from just-opened PR",
				slog.String("repo", claim.Repo), slog.Int("issue", claim.Issue), slog.Int("pr", claim.PRNumber), slog.String("error", err.Error()))
		}
	}
	return claims
}

// FetchClaims lists open PRs across the client's configured repos and returns
// the issue claims parsed from their titles and bodies. Claims from PRs the
// hive did not author are included and marked ExternalAuthor
// (kubestellar/hive#3768): the contribute queue needs them to stop re-offering
// an issue a human contributor's open PR already fixes, while
// FilterClaimedIssues treats them as a WEAK claim that defers (but does not
// permanently suppress) agent work (kubestellar/hive#4929).
//
// It also scans PRs MERGED within mergedClaimScanWindow (#6867): a fix that
// merged without a closing keyword leaves its issue open, and before this scan
// the claim vanished the moment the PR left the open set — so the still-open
// issue went straight back into the offer pool and every taker could only
// rediscover "already resolved on main" at full task cost. Those claims are
// marked MergedPR; strong claims suppress, while weak claims are surfaced as
// context for a resolved/not-resolved decision (#7061).
//
// A per-repo API failure is reported via err but the successfully-scanned repos
// are still returned, so the caller can merge partial results into the ledger
// instead of discarding everything.
//
// It is the claims-only projection of FetchClaimScan, kept because most callers
// want exactly that.
func (c *Client) FetchClaims(ctx context.Context, identity HiveIdentity) ([]IssueClaim, error) {
	scan, err := c.FetchClaimScan(ctx, identity)
	return scan.Claims, err
}

// logClaimScanFailure logs a failed listing of the open-PR ("pr-claim") or
// merged-PR ("merged-pr-claim") claim scan. A deadline or cancellation is a
// transient API/rate condition that recurs every tick until the API recovers,
// so it is logged at Info once per scan and repo until that scan succeeds
// again (hivecommons/hive#16244, #20976). A network-level failure to reach
// GitHub at all (DNS lookup, connection refused, no route to the host,
// transport timeout) is the same kind of condition: the hive's network, not
// the repo, is failing, and it recurs for every repo on every tick until the
// network recovers, so it is handled the same way instead of crossing the
// self-report repeat threshold (hivecommons/hive#22832, #26568). Any other
// error stays a Warn.
func (c *Client) logClaimScanFailure(scan, repo string, err error) {
	if c.logger == nil {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		if _, seen := c.claimScanTransient.LoadOrStore(scan+"/"+repo, true); !seen {
			c.logger.Info(scan+" scan timed out (transient); retrying next tick", "repo", repo, "error", err)
		}
		return
	}
	switch class := ClassifyReachability(err); class {
	case ReachClassDNS, ReachClassConnectionRefused, ReachClassNoRoute, ReachClassTimeout:
		if _, seen := c.claimScanTransient.LoadOrStore(scan+"/"+repo, true); !seen {
			c.logger.Info(scan+" scan could not reach GitHub (transient); retrying next tick",
				"repo", repo, "class", string(class), "error", err)
		}
		return
	}
	c.logger.Warn(scan+" scan failed for repo", "repo", repo, "error", err)
}

// FetchClaimScan is FetchClaims plus the churn history the same two listings
// already contain (hivecommons/hive#7995). See ClaimScan.
func (c *Client) FetchClaimScan(ctx context.Context, identity HiveIdentity) (ClaimScan, error) {
	return c.FetchClaimScanFor(ctx, identity, nil)
}

// FetchClaimScanFor is FetchClaimScan over the active repos scanRepo keeps;
// a nil scanRepo scans every active repo. A mixed hive passes its "repo is on
// GitHub" predicate so a repo served from another forge is never listed on a
// same-named GitHub repo (hivecommons/hive#20690).
func (c *Client) FetchClaimScanFor(ctx context.Context, identity HiveIdentity, scanRepo func(repo string) bool) (ClaimScan, error) {
	if c == nil || c.client == nil {
		return ClaimScan{}, fmt.Errorf("nil github client")
	}
	if identity.IsZero() {
		return ClaimScan{}, fmt.Errorf("no hive identity configured (project.ai_author unset and no GitHub App login)")
	}

	now := time.Now()
	mergedCutoff := now.Add(-mergedClaimScanWindow)
	var claims []IssueClaim
	var history []IssuePRRecord
	var firstErr error
	openPRs := &OpenPRListing{}
	var upstreamMentions []UpstreamPortMention

	// Claims are what dispatch reads to decide who is already working what; a
	// paused repo must contribute none (#6203).
	for _, repo := range c.activeRepos() {
		if scanRepo != nil && !scanRepo(repo) {
			continue
		}
		owner, repoName := c.splitRepo(repo)
		opts := &gh.PullRequestListOptions{
			State:       "open",
			ListOptions: gh.ListOptions{PerPage: claimSearchPerPage},
		}
		for page := 0; page < claimSearchMaxPages; page++ {
			prs, resp, err := c.client.PullRequests.List(ctx, owner, repoName, opts)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("listing open PRs for %s/%s: %w", owner, repoName, err)
				}
				c.logClaimScanFailure("pr-claim", repo, err)
				break
			}
			c.claimScanTransient.Delete("pr-claim/" + repo)
			for _, pr := range prs {
				if pr == nil {
					continue
				}
				openPRs.addPR(owner, repoName, pr.GetNumber())
				if m, ok := upstreamPortMentionFromPR(pr, repo, identity, now); ok {
					upstreamMentions = append(upstreamMentions, m)
				}
				prClaims := claimsFromPR(pr, repo, identity, now)
				c.canonicalizeClaimRepos(prClaims)
				for i := range prClaims {
					prClaims[i].PRState = PRStateOpen
				}
				claims = append(claims, prClaims...)
				history = append(history, prHistoryFromClaims(prClaims, PRStateOpen, now)...)
			}
			if resp == nil || resp.NextPage == 0 {
				// Only a listing that reached its last page can say a PR it
				// did not return is not open; an error or the page cap
				// leaves the repo unknown.
				openPRs.markComplete(owner, repoName)
				break
			}
			opts.Page = resp.NextPage
		}

		// Merged-PR settle scan (#6867). Closed PRs sorted by most recently
		// updated: once a page crosses the cutoff every later PR is older
		// still, so the loop stops — in the steady state this is a single
		// page per repo. A closed-without-merge PR yields no claim (its issue
		// is genuinely released back for work, unchanged), and a PR merged
		// before the cutoff is skipped even when a later comment bumped its
		// updated_at.
		mopts := &gh.PullRequestListOptions{
			State:       "closed",
			Sort:        "updated",
			Direction:   "desc",
			ListOptions: gh.ListOptions{PerPage: claimSearchPerPage},
		}
		trainMergers := map[string]string{}
		for page := 0; page < claimSearchMaxPages; page++ {
			prs, resp, err := c.client.PullRequests.List(ctx, owner, repoName, mopts)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("listing merged PRs for %s/%s: %w", owner, repoName, err)
				}
				c.logClaimScanFailure("merged-pr-claim", repo, err)
				break
			}
			c.claimScanTransient.Delete("merged-pr-claim/" + repo)
			pastWindow := false
			c.noteTrainMergers(ctx, owner, repoName, prs, trainMergers)
			for _, pr := range prs {
				if pr == nil {
					continue
				}
				if pr.GetUpdatedAt().Time.Before(mergedCutoff) {
					pastWindow = true
					break
				}
				mergedAt := pr.GetMergedAt().Time
				if mergedAt.IsZero() {
					// Closed without merging. It still claims nothing — the
					// issue is genuinely released back for work — but it IS
					// one more pull request spent on that issue, and #7995
					// counts those: four closed PRs on one issue is the
					// signal that nobody's next attempt will land either.
					closedAt := pr.GetClosedAt().Time
					if closedAt.IsZero() {
						// The listing sorts and cuts off on updated_at, which
						// this PR has already passed to get here, so an
						// absent closed_at falls back to it rather than
						// dropping the record.
						closedAt = pr.GetUpdatedAt().Time
					}
					if !closedAt.Before(mergedCutoff) {
						c.observeTerminalPR(ctx, terminalEnrichmentTask{
							owner: owner, repoName: repoName, identity: identity,
							updatedAt: pr.GetUpdatedAt().Time,
							observation: PRTerminalObservation{
								Repo:       repo,
								Number:     pr.GetNumber(),
								State:      PRStateClosed,
								ObservedAt: closedAt,
							},
						})
						history = append(history,
							prHistoryFromClaims(claimsFromPR(pr, repo, identity, now), PRStateClosed, now)...)
					}
					continue
				}
				if mergedAt.Before(mergedCutoff) {
					continue
				}
				mergedBy := safeGetLogin(pr.GetMergedBy())
				if mergedBy == "" {
					mergedBy = trainMergers[pr.GetMergeCommitSHA()]
				}
				c.observeTerminalPR(ctx, terminalEnrichmentTask{
					owner: owner, repoName: repoName, identity: identity,
					updatedAt: pr.GetUpdatedAt().Time, mergedBy: mergedBy,
					observation: PRTerminalObservation{
						Repo:       repo,
						Number:     pr.GetNumber(),
						State:      PRStateMerged,
						ObservedAt: mergedAt,
						CreatedAt:  pr.GetCreatedAt().Time,
						URL:        pr.GetHTMLURL(),
						Issues:     mergedPRClosingIssues(pr, repo, owner+"/"+repoName),
					},
				})
				// #16116: other people's reviews reach the throughput card's
				// Reviewed row the way their merges reach Merged·Closed.
				prClaims := claimsFromPR(pr, repo, identity, now)
				c.canonicalizeClaimRepos(prClaims)
				history = append(history, prHistoryFromClaims(prClaims, PRStateMerged, now)...)
				for _, claim := range prClaims {
					claim.MergedPR = true
					claim.MergedAt = mergedAt
					claim.PRState = PRStateMerged
					// Anchor the weak-claim deferral window at the merge, not
					// at first observation: a merged `Refs #N` defers its
					// issue's remainder for weakClaimDeferWindow measured from
					// when the work actually landed, and Reconcile carries an
					// earlier open-scan anchor forward when the same PR was
					// already claiming the issue before it merged.
					claim.FirstObservedAt = mergedAt
					claims = append(claims, claim)
				}
			}
			if pastWindow || resp == nil || resp.NextPage == 0 {
				break
			}
			mopts.Page = resp.NextPage
		}
	}

	return ClaimScan{Claims: claims, History: history, StartedAt: now, OpenPRs: openPRs, UpstreamMentions: upstreamMentions}, firstErr
}

func (c *Client) prTerminalMergedBy(ctx context.Context, owner, repo string, pr *gh.PullRequest) string {
	if pr == nil {
		return ""
	}
	if login := safeGetLogin(pr.GetMergedBy()); login != "" {
		return login
	}
	if c == nil || c.client == nil || pr.GetNumber() <= 0 {
		return ""
	}
	fullRepo := owner + "/" + repo
	// Claim history only annotates who merged an already-terminal PR; bounded
	// staleness is fine and avoids repeating the detail lookup across scans.
	if full, ok := c.cachedPRDetailMergedBy(fullRepo, pr.GetNumber()); ok {
		return safeGetLogin(full.GetMergedBy())
	}
	full, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:pr_terminal_merged_by"), owner, repo, pr.GetNumber())
	if err != nil {
		if c.logger != nil {
			c.logger.Debug("merged PR actor lookup failed", "repo", owner+"/"+repo, "number", pr.GetNumber(), "error", err)
		}
		return ""
	}
	c.storePRDetail(fullRepo, pr.GetNumber(), full)
	return safeGetLogin(full.GetMergedBy())
}

// ClaimLedger is the persisted issue→PR claim mapping. It is the fail-closed
// half of the guard: when GitHub is unreachable (the real incident logged
// `401 Bad credentials`), a live-only check would see zero claims and happily
// duplicate. The ledger keeps the last known claim set instead.
type ClaimLedger struct {
	path   string
	logger *slog.Logger
	// mu guards claims. The ledger was single-goroutine (the eval cycle) until
	// #3768 gave the contribute WS hub a read path into it, so reads now happen
	// concurrently with the eval cycle's Reconcile/Save writes.
	mu sync.RWMutex
	// saveMu serializes Save so concurrent callers cannot interleave their
	// write-temp/rename steps (hivecommons/hive#18975).
	saveMu sync.Mutex
	// claims is keyed by "repo#issue".
	claims map[string]IssueClaim
	// displaced is keyed like claims. It holds the open-PR claims that do
	// not hold an issue's one claims slot because another PR's claim does,
	// so the best of them can take the slot when the holder's claim is
	// dropped (ApplyPRDelivery). In memory only: an authoritative reconcile
	// rebuilds it.
	displaced map[string][]IssueClaim
	// history is the churn record (hivecommons/hive#7995): "repo#issue" → PR
	// number → the last state that PR was observed in. Unlike claims it
	// ACCUMULATES — a merged or closed PR leaves the claim map immediately but
	// stays in the history until churnHistoryTTL retires it, which is what lets
	// the admission guard see "three merged and four closed on this one issue"
	// from scans that each only saw a 72-hour slice.
	history map[string]map[int]IssuePRRecord
	// ttl bounds entry lifetime; overridable for tests.
	ttl time.Duration
	// churnTTL bounds how long a churn history record survives without being
	// re-observed; overridable for tests.
	churnTTL time.Duration
	// weakDefer is how long a weak claim defers agent dispatch (#4929);
	// overridable for tests.
	weakDefer time.Duration
	// now is the clock, overridable for tests.
	now func() time.Time
	// canon maps a repo onto its configured spelling (SetRepoCanonicalizer);
	// nil keys repos exactly as given.
	canon func(string) string
	// seen maps each claim key ("repo#issue", as spelled in the file) to the
	// fingerprint of the claim this process last read from or wrote to the
	// file (hivecommons/hive#26414). Save's merge uses it to tell a record a
	// peer pod changed from one this process already knew and deliberately
	// dropped. Guarded by saveMu (and owned exclusively while loading).
	seen map[string]string
}

// ledgerFile is the on-disk shape of the ledger. History is omitempty so a
// hive that has never recorded churn writes the same file it always did, and
// a ledger written before #7995 loads with an empty history rather than
// failing.
type ledgerFile struct {
	SavedAt time.Time       `json:"saved_at"`
	Claims  []IssueClaim    `json:"claims"`
	History []IssuePRRecord `json:"history,omitempty"`
}

// NewClaimLedger creates an empty ledger backed by path. Use LoadClaimLedger to
// read existing state from disk.
func NewClaimLedger(path string, logger *slog.Logger) *ClaimLedger {
	if path == "" {
		path = ClaimLedgerPath
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return &ClaimLedger{
		path:      path,
		logger:    logger,
		claims:    make(map[string]IssueClaim),
		history:   make(map[string]map[int]IssuePRRecord),
		ttl:       claimLedgerTTL,
		churnTTL:  churnHistoryTTL,
		weakDefer: weakClaimDeferWindow,
		now:       time.Now,
	}
}

// LoadClaimLedger reads the ledger from disk, dropping entries past the TTL.
// A missing file is not an error — it yields an empty ledger, which is the
// correct state on a hive's very first boot.
func LoadClaimLedger(path string, logger *slog.Logger) (*ClaimLedger, error) {
	return loadClaimLedgerAt(path, logger, nil)
}

// loadClaimLedgerAt is LoadClaimLedger with an injectable clock, so the
// retention decisions made while reading the file are testable without
// depending on the wall clock. A nil clock means time.Now.
func loadClaimLedgerAt(path string, logger *slog.Logger, clock func() time.Time) (*ClaimLedger, error) {
	l := NewClaimLedger(path, logger)
	if clock != nil {
		l.now = clock
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return l, nil
		}
		return l, fmt.Errorf("reading claim ledger %s: %w", l.path, err)
	}
	var file ledgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		// A corrupt ledger must not wedge startup. Report it and continue with
		// an empty one; the next successful fetch repopulates it.
		return l, fmt.Errorf("parsing claim ledger %s: %w", l.path, err)
	}
	now := l.now()
	l.seen = seenFingerprints(file.Claims)
	for _, c := range file.Claims {
		if !l.loadableClaim(c, now) {
			continue
		}
		l.insertLocked(normalizeLoadedClaim(c))
	}
	churnCutoff := now.Add(-l.churnTTL)
	for _, r := range file.History {
		if r.ObservedAt.Before(churnCutoff) {
			continue
		}
		l.insertHistoryLocked(r)
	}
	return l, nil
}

// loadableClaim reports whether a claim read from the file is still worth
// holding at now. It mirrors pruneLocked (#8003, #11580): a settled claim's
// evidence does not decay with the TTL, only its retention bound retires it,
// so a restart (or a merge of a peer pod's file) must not drop a claim the
// running hub would have kept.
func (l *ClaimLedger) loadableClaim(c IssueClaim, now time.Time) bool {
	if c.Issue <= 0 || c.Repo == "" {
		return false
	}
	if c.Settled() {
		return settledRetained(c, now)
	}
	return !c.ObservedAt.Before(now.Add(-l.ttl))
}

// normalizeLoadedClaim fills the FirstObservedAt anchor on a claim from a
// ledger written before the field existed. Normalizing to ObservedAt costs
// such a claim at most one extra window and keeps the field's invariant —
// always anchored once stored — true for every reader downstream.
func normalizeLoadedClaim(c IssueClaim) IssueClaim {
	if c.FirstObservedAt.IsZero() {
		c.FirstObservedAt = c.ObservedAt
	}
	return c
}

// anchorFirstObservedLocked stamps c.FirstObservedAt, carrying the anchor
// forward from prev when the SAME pull request was already claiming the SAME
// issue. That carry-forward is the whole mechanism: Reconcile's authoritative
// path REPLACES the claim map every enumeration cycle, so a claim that took its
// anchor from the fresh scan would reset its deferral window on every pass and
// the bound would never be reached.
//
// A different PR claiming the issue, or a first sighting, anchors at this
// observation. Callers must hold l.mu.
func (l *ClaimLedger) anchorFirstObservedLocked(prev map[string]IssueClaim, c IssueClaim) IssueClaim {
	if existing, ok := prev[c.Key()]; ok &&
		existing.PRNumber == c.PRNumber && existing.PRRepo == c.PRRepo {
		// The close-on-merge verdict belongs to this PR/issue pair, so it
		// survives the scan re-listing the same merged PR.
		if c.CloseOnMergeSettledAt.IsZero() {
			c.CloseOnMergeSettledAt = existing.CloseOnMergeSettledAt
		}
		// So does the reopen verdict: a person's reopen after this PR
		// merged stays true however often the scan re-lists the PR.
		if c.ReopenedAt.IsZero() {
			c.ReopenedAt = existing.ReopenedAt
		}
		if c.ReopenCheckedAt.IsZero() {
			c.ReopenCheckedAt = existing.ReopenCheckedAt
		}
		if !existing.FirstObservedAt.IsZero() {
			c.FirstObservedAt = existing.FirstObservedAt
			return c
		}
	}
	if c.FirstObservedAt.IsZero() {
		c.FirstObservedAt = c.ObservedAt
	}
	if c.FirstObservedAt.IsZero() {
		c.FirstObservedAt = l.now()
	}
	return c
}

// weakDeferExpired reports whether a reference claim's deferral window has elapsed,
// i.e. whether the issue should be released back for agent work despite the
// claiming PR still being open. A claim with no usable anchor is treated as
// NOT expired: an unanchored claim is one we just started tracking, and
// defaulting to "expired" would make the very first cycle after an upgrade
// re-offer everything the window exists to hold back.
func (l *ClaimLedger) weakDeferExpired(c IssueClaim) bool {
	if l == nil {
		return true
	}
	l.mu.RLock()
	window, now := l.weakDefer, l.now()
	l.mu.RUnlock()
	if window <= 0 {
		return true
	}
	anchor := c.FirstObservedAt
	if anchor.IsZero() {
		anchor = c.ObservedAt
	}
	if anchor.IsZero() {
		return false
	}
	return now.Sub(anchor) >= window
}

// insertLocked adds a claim to the map, resolving key collisions with
// hive-precedence: when the same issue is claimed by both a hive-authored PR
// and an external one (#3768), the hive-authored claim wins, so the agent-side
// filter — which honours only hive claims — can never be blinded by an
// external PR racing it to the map. Callers must hold l.mu (or own the ledger
// exclusively, as LoadClaimLedger does before publishing it).
func (l *ClaimLedger) insertLocked(c IssueClaim) {
	c.Repo = l.repoLocked(c.Repo)
	key := c.Key()
	existing, ok := l.claims[key]
	if ok {
		// Between two OPEN claims, one from a PR that can never merge (a
		// draft or a never-merge marker, hivecommons/hive#25907) never
		// displaces one from a PR that can: the ready PR is the cover, and
		// listing order must not let an older draft hide it.
		if !c.MergedPR && !existing.MergedPR && c.NeverMerges != existing.NeverMerges {
			if c.NeverMerges {
				return
			}
			l.forgetDisplacedLocked(key, c.PRRepo, c.PRNumber)
			l.claims[key] = c
			return
		}
		if claimRank(c) < claimRank(existing) || olderMergedReference(c, existing) {
			l.rememberDisplacedLocked(key, c, existing)
			return
		}
		l.rememberDisplacedLocked(key, existing, c)
	}
	l.forgetDisplacedLocked(key, c.PRRepo, c.PRNumber)
	l.claims[key] = c
}

// rememberDisplacedLocked records loser, an open PR's claim that does not
// hold key's slot because winner does. A claim whose PR can never merge
// (NeverMerges, hivecommons/hive#25907) is not a cover, so it never waits
// for the slot. Callers must hold l.mu.
func (l *ClaimLedger) rememberDisplacedLocked(key string, loser, winner IssueClaim) {
	if loser.PRNumber <= 0 || loser.MergedPR || loser.NeverMerges || loser.PRState == PRStateClosed || loser.PRState == PRStateMerged {
		return
	}
	if loser.PRNumber == winner.PRNumber && loser.PRRepo == winner.PRRepo {
		return
	}
	l.forgetDisplacedLocked(key, loser.PRRepo, loser.PRNumber)
	if l.displaced == nil {
		l.displaced = map[string][]IssueClaim{}
	}
	l.displaced[key] = append(l.displaced[key], loser)
}

// forgetDisplacedLocked removes the claim that PR (prRepo, prNumber) has
// waiting on key. Callers must hold l.mu.
func (l *ClaimLedger) forgetDisplacedLocked(key, prRepo string, prNumber int) {
	waiting := l.displaced[key]
	if len(waiting) == 0 {
		return
	}
	kept := make([]IssueClaim, 0, len(waiting))
	for _, w := range waiting {
		if w.PRNumber == prNumber && w.PRRepo == prRepo {
			continue
		}
		kept = append(kept, w)
	}
	if len(kept) == 0 {
		delete(l.displaced, key)
		return
	}
	l.displaced[key] = kept
}

// promoteDisplacedLocked gives key's empty slot to the best claim waiting on
// it: the highest claimRank, then the lowest PR number. It reports whether a
// claim was promoted. Callers must hold l.mu.
func (l *ClaimLedger) promoteDisplacedLocked(key string) bool {
	waiting := l.displaced[key]
	if len(waiting) == 0 {
		return false
	}
	if _, held := l.claims[key]; held {
		return false
	}
	best := 0
	for i := 1; i < len(waiting); i++ {
		ri, rb := claimRank(waiting[i]), claimRank(waiting[best])
		if ri > rb || (ri == rb && waiting[i].PRNumber < waiting[best].PRNumber) {
			best = i
		}
	}
	c := waiting[best]
	l.forgetDisplacedLocked(key, c.PRRepo, c.PRNumber)
	l.claims[key] = c
	return true
}

// repoLocked is repo in the configured spelling when a canonicalizer is set.
// Callers must hold l.mu (read or write).
func (l *ClaimLedger) repoLocked(repo string) string {
	if l.canon == nil || repo == "" {
		return repo
	}
	return l.canon(repo)
}

// keyLocked is claimKey with the repo canonicalized, so a lookup spelled
// "owner/repo" and one spelled "repo" find the same entry. Callers must hold
// l.mu (read or write).
func (l *ClaimLedger) keyLocked(repo string, issue int) string {
	return claimKey(l.repoLocked(repo), issue)
}

// SetRepoCanonicalizer keys every claim and churn record by the repo
// spelling canon returns (projectbluefin/actions#748). The writers disagree:
// the scan stores the configured spelling ("actions"), while a verdict claim
// carries the hub task repo ("projectbluefin/actions") and a cross-repo
// "Part of owner/repo#N" carries the owner. The enumeration looks claims up
// with the configured spelling, so an owner-qualified claim was invisible to
// the claimed-by-PR filter and the label sync while BackfillCoveredByLedger,
// which walks the ledger itself, still found it: the issue flipped 010↔040
// every pass and hive/likely-done was stripped minutes after it was added.
// Entries already stored under another spelling are re-keyed here, keeping
// the higher-ranked claim when both spellings hold one. canon must be
// owner-aware (Client.canonicalRepo): a hive can watch two repos with the
// same bare name in different orgs.
func (l *ClaimLedger) SetRepoCanonicalizer(canon func(string) string) {
	if l == nil || canon == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.canon = canon
	claims := l.claims
	l.claims = make(map[string]IssueClaim, len(claims))
	l.displaced = nil
	for _, c := range claims {
		l.insertLocked(c)
	}
	history := l.history
	l.history = make(map[string]map[int]IssuePRRecord, len(history))
	for _, byPR := range history {
		for _, r := range byPR {
			l.insertHistoryLocked(r)
		}
	}
}

// Record inserts one claim outside the enumeration cycle and persists the
// ledger (hivecommons/hive#7871). It is the write path for verdict-recovered
// claims: the contribute hub has just verified, via the API, that a PR or
// commit the agent cited in its no_work_needed reason settles the issue, and
// records it exactly as the scan would have had the PR referenced the issue.
// The rank rule in insertLocked still applies, so a verdict claim never
// displaces stronger live evidence for the same issue. Claims with no repo or
// issue are ignored; a nil ledger is a no-op.
func (l *ClaimLedger) Record(c IssueClaim) error {
	if l == nil || c.Issue <= 0 || c.Repo == "" {
		return nil
	}
	l.mu.Lock()
	if c.ObservedAt.IsZero() {
		c.ObservedAt = l.now()
	}
	c.Repo = l.repoLocked(c.Repo)
	l.insertLocked(l.anchorFirstObservedLocked(l.claims, c))
	l.mu.Unlock()
	return l.Save()
}

// MarkCloseOnMergeSettled stamps CloseOnMergeSettledAt = at on the claim for
// (repo, issue) if it is still the one made by PR pr. It reports whether the
// ledger changed; callers batch a Save after a sweep rather than per claim.
// A claim that a different PR has since taken over is left alone: the new
// PR's verdict has not been reached yet.
func (l *ClaimLedger) MarkCloseOnMergeSettled(repo string, issue, pr int, at time.Time) bool {
	if l == nil || issue <= 0 || repo == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := l.keyLocked(repo, issue)
	c, ok := l.claims[key]
	if !ok || c.PRNumber != pr {
		return false
	}
	c.CloseOnMergeSettledAt = at
	l.claims[key] = c
	return true
}

// SetTTL overrides the entry lifetime. Intended for tests.
func (l *ClaimLedger) SetTTL(d time.Duration) {
	if l == nil || d <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ttl = d
}

// SetWeakDeferWindow overrides how long a weak claim defers agent dispatch.
// Intended for tests. A non-positive duration is ignored rather than treated as
// "defer nothing", so a mis-set value cannot silently reopen #4929.
func (l *ClaimLedger) SetWeakDeferWindow(d time.Duration) {
	if l == nil || d <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.weakDefer = d
}

// SetClock overrides the ledger's time source. Intended for tests.
func (l *ClaimLedger) SetClock(fn func() time.Time) {
	if l == nil || fn == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = fn
}

// Claims returns the current claim set, sorted for stable output.
func (l *ClaimLedger) Claims() []IssueClaim {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	out := make([]IssueClaim, 0, len(l.claims))
	for _, c := range l.claims {
		out = append(out, c)
	}
	l.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Issue < out[j].Issue
	})
	return out
}

// Len reports the number of claims currently held.
func (l *ClaimLedger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.claims)
}

// Lookup returns the claim covering the given issue, if any. A merged claim
// whose issue a person reopened after the merge (ReopenedAfterMerge) is not
// a claim on the issue any more and reports false; LookupAny returns it.
func (l *ClaimLedger) Lookup(repo string, issue int) (IssueClaim, bool) {
	c, ok := l.LookupAny(repo, issue)
	if !ok || c.ReopenedAfterMerge() {
		return IssueClaim{}, false
	}
	return c, true
}

// LookupAny returns the ledger record for the given issue, voided or not.
func (l *ClaimLedger) LookupAny(repo string, issue int) (IssueClaim, bool) {
	if l == nil {
		return IssueClaim{}, false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	c, ok := l.claims[l.keyLocked(repo, issue)]
	return c, ok
}

// MarkIssueReopened voids the merged claim on (repo, issue) because a person
// reopened the issue at `at`, after the claiming PR merged. It reports whether
// the ledger changed: false when there is no claim, the claim is not from a
// merged PR, it is already voided, or the reopen predates the merge (an
// issue reopened BEFORE the fix landed is exactly what the merged claim is
// evidence for). Callers persist with Save.
func (l *ClaimLedger) MarkIssueReopened(repo string, issue int, at time.Time) bool {
	if l == nil || issue <= 0 || repo == "" || at.IsZero() {
		return false
	}
	c, ok := l.markIssueReopenedLocked(repo, issue, at)
	if !ok {
		return false
	}
	// The reopen is also a change-failure signal for the closing PR's
	// evidence record (hivecommons/hive#13241). Called outside the lock: the
	// recorder reads and writes bundles, never this ledger.
	if rec := issueReopenRecorder(); rec != nil {
		rec(c, at)
	}
	notifyIssueReopenCooldown(c, at)
	return true
}

// markIssueReopenedLocked is MarkIssueReopened's ledger update; it returns
// the voided claim when the ledger changed.
func (l *ClaimLedger) markIssueReopenedLocked(repo string, issue int, at time.Time) (IssueClaim, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := l.keyLocked(repo, issue)
	c, ok := l.claims[key]
	if !ok || !c.MergedPR || !c.ReopenedAt.IsZero() {
		return IssueClaim{}, false
	}
	if !c.MergedAt.IsZero() && !at.After(c.MergedAt) {
		return IssueClaim{}, false
	}
	c.ReopenedAt = at
	c.ReopenCheckedAt = at
	l.claims[key] = c
	return c, true
}

// markReopenChecked records that the reopen check read the issue's timeline
// at `at` and found no reopen after the merge.
func (l *ClaimLedger) markReopenChecked(repo string, issue int, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := l.keyLocked(repo, issue)
	if c, ok := l.claims[key]; ok {
		c.ReopenCheckedAt = at
		l.claims[key] = c
	}
}

// reopenedAfterMergeAt returns the instant of the first reopened event in
// events (already limited to after the PR merged) by anyone but the hive
// itself — the /reopen workflow's bot included, since it acts for the person
// who commented.
func reopenedAfterMergeAt(events []IssueEvent, identity HiveIdentity) (time.Time, bool) {
	for _, e := range events {
		if e.Event == "reopened" && !identity.Matches(e.Actor) {
			return e.At, true
		}
	}
	return time.Time{}, false
}

// ReconcileReopenedIssues is the polling half of the reopen rule (the
// issues.reopened webhook is the other). For every actionable issue GitHub
// lists with state_reason "reopened" that a merged PR still claims, it reads
// the issue timeline since the merge once — again only after the issue has
// new activity — and voids the claim when a person reopened the issue after
// the merge, logging `reopened issue re-queued`. A timeline read that fails
// leaves the claim untouched for the next pass: a stale likely-done for one
// cycle is cheaper than a wrong release on a GitHub outage. It returns how
// many claims it voided; the caller saves the ledger.
func (l *ClaimLedger) ReconcileReopenedIssues(ctx context.Context, client *Client, identity HiveIdentity, result *ActionableResult, logger *slog.Logger) int {
	if l == nil || client == nil || result == nil {
		return 0
	}
	voided := 0
	for _, issue := range result.Issues.Items {
		if !issue.Reopened || issue.Number <= 0 {
			continue
		}
		claim, ok := l.LookupAny(issue.Repo, issue.Number)
		if !ok || !claim.MergedPR || claim.ReopenedAfterMerge() {
			continue
		}
		if !claim.ReopenCheckedAt.IsZero() && !issue.UpdatedAt.After(claim.ReopenCheckedAt) {
			continue
		}
		since := claim.MergedAt
		if since.IsZero() {
			since = claim.SettledAt()
		}
		events, err := client.IssueTimelineSince(WithRESTCaller(ctx, "hive:reopen_check"), issue.Repo, issue.Number, since)
		if err != nil {
			if logger != nil {
				logger.Warn("reopen check: could not read issue timeline; keeping the merged claim this pass",
					"repo", issue.Repo, "issue", issue.Number, "claimed_by_pr", claim.PRNumber, "error", err)
			}
			continue
		}
		now := l.now()
		at, reopened := reopenedAfterMergeAt(events, identity)
		if !reopened {
			l.markReopenChecked(issue.Repo, issue.Number, now)
			continue
		}
		if !l.MarkIssueReopened(issue.Repo, issue.Number, at) {
			continue
		}
		voided++
		if logger != nil {
			logger.Info("reopened issue re-queued: merged PR claim voided",
				"repo", issue.Repo, "issue", issue.Number, "issue_title", issue.Title,
				"claimed_by_pr", claim.PRNumber, "pr_repo", claim.PRRepo, "pr_url", claim.PRURL,
				"merged_at", claim.MergedAt, "reopened_at", at, "source", "poll")
		}
	}
	return voided
}

// Delete removes any claim covering (repo, issue) from the ledger and reports
// whether a claim was present. Callers persist with Save.
func (l *ClaimLedger) Delete(repo string, issue int) bool {
	if l == nil || issue <= 0 || repo == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	key := l.keyLocked(repo, issue)
	if _, ok := l.claims[key]; !ok {
		return false
	}
	delete(l.claims, key)
	return true
}

// ReconcileFailingCheckVerdictClaims invalidates a merged ClaimSourceVerdict
// claim (and drops hive/already-done if worn) when an open issue whose body
// references a GitHub Actions run has a later failing run of that workflow
// after the cited fix merged or the label was added (hivecommons/hive#23245).
// Issues with neither a merged verdict claim nor the already-done label — or
// whose body links no Actions run — cost zero API calls.
func (l *ClaimLedger) ReconcileFailingCheckVerdictClaims(ctx context.Context, client *Client, result *ActionableResult, logger *slog.Logger) int {
	if l == nil || client == nil || client.client == nil || result == nil {
		return 0
	}
	voided := 0
	for i := range result.Issues.Items {
		issue := &result.Issues.Items[i]
		if issue.Number <= 0 {
			continue
		}
		claim, ok := l.Lookup(issue.Repo, issue.Number)
		verdictClaim := ok && claim.MergedPR && claim.Source == ClaimSourceVerdict
		alreadyDoneLabel := client.configuredAlreadyDoneLabel()
		hasAlreadyDone := issueHasLabel(issue.Labels, alreadyDoneLabel)
		if !hasAlreadyDone && !strings.EqualFold(alreadyDoneLabel, AlreadyDoneLabel) && issueHasLabel(issue.Labels, AlreadyDoneLabel) {
			alreadyDoneLabel = AlreadyDoneLabel
			hasAlreadyDone = true
		}
		if !verdictClaim && !hasAlreadyDone {
			continue
		}
		owner, name := client.splitRepo(issue.Repo)
		repoFull := issue.Repo
		if owner != "" && name != "" {
			repoFull = owner + "/" + name
		}
		ref, hasRun := ParseIssueCheckRunRef(issue.Body, repoFull)
		if !hasRun {
			continue
		}
		var since time.Time
		if verdictClaim {
			since = claim.MergedAt
			if since.IsZero() {
				since = claim.SettledAt()
			}
		} else if owner != "" && name != "" {
			if labeledAt, _, err := client.latestLabeledAt(ctx, owner, name, issue.Number, alreadyDoneLabel, ""); err == nil && !labeledAt.IsZero() {
				since = labeledAt
			}
		}
		outcome, err := client.CheckWorkflowRunSince(ctx, ref, since)
		if err != nil {
			if logger != nil {
				logger.Warn("failing check reconcile: could not read workflow runs; keeping claim this pass",
					"repo", issue.Repo, "issue", issue.Number, "run", ref.URL, "error", err)
			}
			continue
		}
		if outcome.State != IssueCheckRunFailed {
			continue
		}
		if verdictClaim && l.Delete(issue.Repo, issue.Number) {
			voided++
		}
		dropped := false
		if hasAlreadyDone {
			d, derr := client.DropAlreadyDoneForFailingCheck(ctx, issue.Repo, issue.Number, alreadyDoneLabel, outcome)
			if derr != nil && logger != nil {
				logger.Warn("failing check reconcile: dropping already-done label failed",
					"repo", issue.Repo, "issue", issue.Number, "label", alreadyDoneLabel, "run", outcome.LatestURL, "error", derr)
			}
			if d {
				dropped = true
				issue.Labels = removeIssueLabel(removeIssueLabel(issue.Labels, alreadyDoneLabel), AlreadyDoneLabel)
				issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
			}
		}
		if logger != nil {
			logger.Info("failing check re-queued: verdict claim invalidated",
				"repo", issue.Repo, "issue", issue.Number,
				"claimed_by_pr", claim.PRNumber, "run", outcome.LatestURL,
				"conclusion", outcome.Conclusion, "dropped_already_done", dropped)
		}
	}
	return voided
}

// Reconcile merges a freshly-fetched claim set into the ledger.
//
// When live is authoritative (a complete, successful scan), claims that were
// present before but absent now are dropped: their PR was closed, merged, or
// its body edited, so the issue is released back for work. That is what makes
// a closed-without-merge PR re-open its issue.
//
// When live is NOT authoritative (the API call failed, wholly or partly), the
// previous claims are retained and only refreshed with whatever did come back.
// This is the fail-closed path: suppressing one legitimate kick for a cycle is
// cheap; nine duplicate PRs are not.
//
// Reconcile knows nothing about which issues are open; it is ReconcileOpen
// with no open set, so settled claims retire settledClaimRetention after
// whichever is later: the settling instant or the last IssueOpenAt a previous
// ReconcileOpen recorded.
func (l *ClaimLedger) Reconcile(live []IssueClaim, authoritative bool) {
	l.ReconcileOpen(live, authoritative, nil)
}

// OpenIssueSet is the set of issues the enumeration just listed as open,
// keyed like the ledger (repo#number). Build one with OpenIssuesOf.
type OpenIssueSet map[string]struct{}

// OpenIssuesOf collects the open issues in an enumeration result into an
// OpenIssueSet for ReconcileOpen. A nil result yields an empty set, which
// ReconcileOpen treats as "no issue was seen open this pass" — it never
// retires anything early, because retention only ever counts forward from a
// recorded observation.
func OpenIssuesOf(result *ActionableResult) OpenIssueSet {
	open := OpenIssueSet{}
	if result == nil {
		return open
	}
	for _, issue := range result.Issues.Items {
		if issue.Number <= 0 || issue.Repo == "" {
			continue
		}
		open[claimKey(issue.Repo, issue.Number)] = struct{}{}
	}
	return open
}

// ReconcileOpen is Reconcile plus the set of issues the same enumeration pass
// listed as still open (hivecommons/hive#11580). Every settled claim whose
// issue is in that set has its IssueOpenAt refreshed to now BEFORE the
// retention check, so a merged fix keeps holding its still-open issue for as
// long as the issue stays open: the issue closing — dropping out of the open
// set — is what starts the settledClaimRetention countdown, not the merge.
// Unsettled claims ignore the set; their lifetime is the scan's and the TTL's.
func (l *ClaimLedger) ReconcileOpen(live []IssueClaim, authoritative bool, open OpenIssueSet) {
	l.reconcileOpen(live, authoritative, open, time.Time{}, nil)
}

// ReconcileScan is ReconcileOpen for a complete scan: it additionally carries
// forward every unsettled claim recorded at or after scan.StartedAt that the
// scan did not re-list (hivecommons/hive#15559). The webhook path records a
// PR's claims the moment it opens; a scan whose listing began before that
// moment never saw the PR, so an authoritative map replacement that dropped
// the claim re-offered the issue while its PR was open — the hive then opened
// a second PR for it. The next scan lists the PR itself and confirms or drops
// the carried claim, so the carry-forward is bounded by one scan interval.
//
// The scan's open-PR listing (scan.OpenPRs) also decides the open-PR verdict
// claims: one whose PR the listing still shows open is kept, one whose repo
// was listed completely without it is released (the PR closed or merged).
// Reconcile and ReconcileOpen have no listing, so such a claim there lives
// only on the ordinary TTL from its last confirmation.
func (l *ClaimLedger) ReconcileScan(scan ClaimScan, authoritative bool, open OpenIssueSet) {
	l.reconcileOpen(scan.Claims, authoritative, open, scan.StartedAt, scan.OpenPRs)
}

func (l *ClaimLedger) reconcileOpen(live []IssueClaim, authoritative bool, open OpenIssueSet, listedAt time.Time, openPRs *OpenPRListing) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if authoritative {
		// prev is read for deferral anchors only; the map itself is replaced,
		// which is what drops claims whose PR closed.
		prev := l.claims
		l.claims = make(map[string]IssueClaim, len(live))
		l.displaced = nil
		for _, c := range live {
			if c.Issue <= 0 || c.Repo == "" {
				continue
			}
			c.Repo = l.repoLocked(c.Repo)
			l.insertLocked(l.anchorFirstObservedLocked(prev, c))
		}
		if !listedAt.IsZero() {
			// A claim recorded after the listing began is newer evidence than
			// the listing; insertLocked's rank rule still lets a stronger
			// live claim for the same issue win.
			for _, c := range prev {
				if c.Settled() || c.ObservedAt.Before(listedAt) {
					continue
				}
				l.insertLocked(c)
			}
		}
		// Open-PR verdict claims are not settled, and the scan never re-lists
		// them (their PR does not reference the issue), so replacing the map
		// alone would release the issue on the very next pass while the PR is
		// still open. The open listing the scan just paged through says
		// whether it is: keep the claim while it is, release it once it is
		// not. Already-stored claims of this shape from before they stopped
		// counting as settled take the same path, so one whose PR has since
		// closed is dropped here with no migration step.
		now := l.now()
		for _, c := range prev {
			if !c.openVerdictClaim() {
				continue
			}
			if kept, ok := keepOpenVerdictClaim(c, openPRs, listedAt, now, l.ttl); ok {
				// The scan just read this pull request: its answer to
				// whether it is a draft is newer than the verdict's.
				if live, found := l.claims[l.keyLocked(kept.Repo, kept.Issue)]; found && !live.MergedPR && sameClaimPR(live, kept) {
					kept.NeverMerges = live.NeverMerges
				}
				l.insertLocked(kept)
			}
		}
		// Settled claims are carried forward (#7871, #8003). A verdict-
		// recovered claim describes a settling PR (or commit) that never
		// referenced the issue, so the scan that just ran did not and will not
		// see it; a strong merged claim drops out of the scan the moment its
		// PR is older than mergedClaimScanWindow. Neither absence is evidence
		// the issue reopened for work — the PR is still merged — so replacing
		// the map would forget the one verified fact and re-offer the issue,
		// which is exactly the every-72h cycle #8003 reports. Carry them for
		// settledClaimRetention from the merge/verdict, refreshing ObservedAt
		// so the non-authoritative prune does not retire them either, and let
		// insertLocked's rank rule decide when the scan DID find something.
		// An issue the enumeration still lists as open restarts the retention
		// clock first (#11580), so the carry-forward never lapses while the
		// issue is open.
		for key, c := range prev {
			if c.FirstObservedAt.IsZero() {
				c.FirstObservedAt = c.ObservedAt
			}
			if !c.Settled() {
				continue
			}
			if _, isOpen := open[key]; isOpen {
				c.IssueOpenAt = now
			}
			if !settledRetained(c, now) {
				continue
			}
			c.ObservedAt = now
			if _, live := l.claims[key]; live {
				l.insertLocked(c)
				continue
			}
			l.claims[key] = c
		}
		l.markOpenLocked(open, now)
		return
	}
	for _, c := range live {
		if c.Issue <= 0 || c.Repo == "" {
			continue
		}
		c.Repo = l.repoLocked(c.Repo)
		l.insertLocked(l.anchorFirstObservedLocked(l.claims, c))
	}
	// A partial scan still listed some repos completely; what those listings
	// say about an open-PR verdict claim's PR holds, so apply it before the
	// TTL prune (a repo that failed to list leaves its claims on the TTL).
	now := l.now()
	for key, c := range l.claims {
		if !c.openVerdictClaim() {
			continue
		}
		if kept, ok := keepOpenVerdictClaim(c, openPRs, listedAt, now, l.ttl); ok {
			l.claims[key] = kept
		} else {
			delete(l.claims, key)
		}
	}
	l.markOpenLocked(open, now)
	l.pruneLocked()
}

// markOpenLocked stamps IssueOpenAt on every settled claim whose issue is in
// open, including settled claims the scan itself just produced (a merged PR
// still inside mergedClaimScanWindow), so the retention anchor is recorded
// from the first pass rather than only once the scan stops listing the PR.
// Callers must hold l.mu.
func (l *ClaimLedger) markOpenLocked(open OpenIssueSet, now time.Time) {
	if len(open) == 0 {
		return
	}
	for key, c := range l.claims {
		if !c.Settled() {
			continue
		}
		if _, isOpen := open[key]; isOpen {
			c.IssueOpenAt = now
			l.claims[key] = c
		}
	}
}

// pruneLocked drops entries older than the TTL. It runs on the
// non-authoritative path so a permanently-failing API cannot pin a stale claim
// forever. Callers must hold l.mu.
func (l *ClaimLedger) pruneLocked() {
	now := l.now()
	cutoff := now.Add(-l.ttl)
	for k, c := range l.claims {
		if c.Settled() {
			// #8003: a settled claim's evidence does not decay with the API's
			// reachability; only its retention bound retires it here. A
			// retained claim takes a fresh ObservedAt, as the authoritative
			// carry-forward does, so the on-disk TTL field agrees with the
			// in-memory retention across Save/Load.
			if !settledRetained(c, now) {
				delete(l.claims, k)
				continue
			}
			c.ObservedAt = now
			l.claims[k] = c
			continue
		}
		if c.ObservedAt.Before(cutoff) {
			delete(l.claims, k)
		}
	}
	l.pruneHistoryLocked()
}

// Save writes the ledger to disk. It is the one persistence path every
// writer (the reconcile sweep, Record, the reopen webhook) goes through, so
// all of them get the same cross-process handling (hivecommons/hive#26414):
// a hosted spoke rolls with maxSurge=1 on a ReadWriteMany /data, so two pods
// hold their own ledgers over one file for the length of a rollout. Save
// takes the file's cross-process lock, folds in whatever the peer pod
// persisted since this process last read or wrote the file
// (mergeFromDiskLocked), and replaces the file through pkg/atomicfile
// (unique temp, fsync, rename, directory sync). Without the merge whichever
// pod saved last replaced the file with its own snapshot and dropped the
// other pod's claims, re-offering issues that already had an open PR.
func (l *ClaimLedger) Save() error {
	if l == nil {
		return nil
	}
	// Snapshot under saveMu so an older snapshot cannot rename after a newer one.
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	if unlock := atomicfile.Lock(l.path+".lock", claimLedgerLockWait); unlock != nil {
		defer unlock()
	} else {
		l.logger.Warn("claim ledger lock unavailable; writing merged state unserialized", "path", l.path)
	}
	l.mergeFromDiskLocked()
	claims := l.Claims()
	data, err := json.MarshalIndent(ledgerFile{
		SavedAt: l.now(),
		Claims:  claims,
		History: l.PRHistory(),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling claim ledger: %w", err)
	}
	if err := atomicfile.WriteFile(l.path, data, claimLedgerFileMode); err != nil {
		return fmt.Errorf("writing claim ledger: %w", err)
	}
	l.seen = seenFingerprints(claims)
	return nil
}

// RedStaleFunc reports whether the claiming PR (prRepo, prNumber) is red on a
// required check AND abandoned (its red head SHA unchanged past the staleness
// threshold and the hive's fix loop done with it: escalated, re-engagement
// budget spent, or red for the whole re-engagement window). Fix #3 uses it to
// DECIDE NOT to suppress a claimed issue: a healthy claiming PR (green/pending,
// or a freshly-changed head) or one the reaper is still re-engaging keeps
// suppressing its issue, but an abandoned red one releases the issue so the
// work can be re-taken (hivecommons/hive#16522). It is supplied by the caller so this package stays free of the
// escalation-store dependency; a nil func means "never release" (old behavior).
// GENERIC: the predicate keys only off check state + commit staleness.
type RedStaleFunc func(prRepo string, prNumber int) bool

func claimContext(c IssueClaim, decision string) *IssueClaimContext {
	return &IssueClaimContext{
		PRNumber:       c.PRNumber,
		PRRepo:         c.PRRepo,
		PRURL:          c.PRURL,
		PRAuthor:       c.PRAuthor,
		ExternalAuthor: c.ExternalAuthor,
		Closing:        c.Closing,
		Reference:      c.Reference,
		MergedPR:       c.MergedPR,
		MergedAt:       c.MergedAt,
		EvidenceAt:     c.EvidenceAt(),
		UpstreamRef:    c.UpstreamRef,
		NeverMerges:    c.NeverMerges,
		Decision:       decision,
	}
}

func linkedPRFromClaim(c IssueClaim) IssueLinkedPR {
	state := "open"
	if c.MergedPR {
		state = "merged"
	}
	return IssueLinkedPR{Number: c.PRNumber, Repo: c.PRRepo, State: state, Merged: c.MergedPR, URL: c.PRURL, Closing: c.Closing, Reference: c.Reference}
}

func issueHasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

func addIssueLabel(labels []string, label string) []string {
	label = strings.TrimSpace(label)
	if label == "" || issueHasLabel(labels, label) {
		return labels
	}
	return append(labels, label)
}

func removeIssueLabel(labels []string, label string) []string {
	out := labels[:0]
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			continue
		}
		out = append(out, l)
	}
	return out
}

func annotateIssueWithClaim(issue *Issue, claim IssueClaim) {
	if issue == nil || claim.PRNumber <= 0 {
		return
	}
	link := linkedPRFromClaim(claim)
	seen := false
	for _, existing := range issue.LinkedPRs {
		if existing.Number == link.Number && strings.EqualFold(existing.Repo, link.Repo) {
			seen = true
			break
		}
	}
	if !seen {
		issue.LinkedPRs = append(issue.LinkedPRs, link)
	}
	if claim.MergedPR {
		issue.Labels = removeCoveredByPRLabel(issue.Labels)
		switch {
		case issueHasLabel(issue.Labels, VerifiedOpenLabel):
			issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
		case claim.Reference || issueHasLabel(issue.Labels, PartiallyAddressedLabel):
			// A merged "Refs #N" / "Part of #N" never asserted it finished
			// the issue (Settled() and close-on-merge both exclude it), so
			// it is partially-addressed, not likely-done (#11931 rule: no
			// closing keyword means the remainder is still actionable).
			issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
			issue.Labels = addIssueLabel(issue.Labels, PartiallyAddressedLabel)
		case issueHasOpenChildren(issue):
			// A parent whose sub-issues are still open is not likely
			// done, whatever a merged PR said about it
			// (issue_open_children.go).
			issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
		default:
			issue.Labels = addIssueLabel(issue.Labels, LikelyDoneLabel)
		}
		issue.ClaimContext = claimContext(claim, "merged_pr_needs_verification")
		return
	}
	// The in-memory copy says "covered" for the dashboard and the kick;
	// the forge label itself is the issue stage sweep's to write, so it is
	// told when this is a synthesised label rather than one GitHub returned
	// (hivecommons/hive#13316). The annotation runs twice per cycle
	// (SyncIssuePRClaimLabels, then FilterClaimedIssues on the same
	// payload): the second pass finds the label the first one synthesised
	// and must not re-grade it as GitHub's, or the sweep plans against a
	// payload that already "has" 040 and never writes it — which left
	// hivecommons/hive#14372 and #14371 at 010 under an open `Fixes` PR
	// (hivecommons/hive#14397).
	//
	// A never-merge claim is not a cover (hivecommons/hive#25907): no
	// covered-by-PR label is synthesised, and a stale one a previous cycle
	// wrote comes off, so the payload reads as the workable row the stage
	// sweep is about to derive. The claim itself stays as context, linked
	// above, so the kick and the dashboard can still name the draft PR.
	if claim.NeverMerges {
		issue.Labels = removeCoveredByPRLabel(issue.Labels)
		issue.ClaimContext = claimContext(claim, ClaimDecisionCoveredByOpenPR)
		return
	}
	synthesized := !issueHasLabel(issue.Labels, CoveredByPRLabel) ||
		(issue.ClaimContext != nil && issue.ClaimContext.CoveredLabelSynthesized)
	issue.Labels = addIssueLabel(issue.Labels, CoveredByPRLabel)
	issue.ClaimContext = claimContext(claim, ClaimDecisionCoveredByOpenPR)
	issue.ClaimContext.CoveredLabelSynthesized = synthesized
}

// annotateIssueReopenedAfterMerge records a voided merged claim on the issue:
// the PR is linked as merged, the automatic likely-done/covered-by labels
// come off, and the context decision is ClaimDecisionReopenedAfterMerge with
// MergedPR deliberately false so neither the kick's "verify once" rendering
// nor the verify-once gate treats the issue as likely done.
func annotateIssueReopenedAfterMerge(issue *Issue, claim IssueClaim) {
	if issue == nil || claim.PRNumber <= 0 {
		return
	}
	link := linkedPRFromClaim(claim)
	seen := false
	for _, existing := range issue.LinkedPRs {
		if existing.Number == link.Number && strings.EqualFold(existing.Repo, link.Repo) {
			seen = true
			break
		}
	}
	if !seen {
		issue.LinkedPRs = append(issue.LinkedPRs, link)
	}
	issue.Labels = removeCoveredByPRLabel(issue.Labels)
	issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
	cc := claimContext(claim, ClaimDecisionReopenedAfterMerge)
	cc.MergedPR = false
	cc.ReopenedAt = claim.ReopenedAt
	issue.ClaimContext = cc
}

// pendingReleaseOwnerSteps returns verified-open merged-claim issues whose
// newest Hive owner step is an unanswered typed release proposal and which
// still carry a parking label. Requiring the label keeps manual unpark actions
// authoritative and avoids fetching comments for unparked issues.
func pendingReleaseOwnerSteps(ctx context.Context, client *Client, result *ActionableResult, ledger *ClaimLedger, logger *slog.Logger) map[string]struct{} {
	if client == nil || result == nil || ledger == nil {
		return nil
	}
	var pending map[string]struct{}
	for _, issue := range result.Issues.Items {
		claim, ok := ledger.Lookup(issue.Repo, issue.Number)
		if !ok || !claim.MergedPR || !issueHasLabel(issue.Labels, VerifiedOpenLabel) ||
			!client.hasParkingLabel(issue.Labels) {
			continue
		}
		open, err := client.pendingReleaseOwnerStep(ctx, issue)
		if err != nil {
			if logger != nil {
				level := slog.LevelWarn
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					level = slog.LevelInfo
				}
				logger.Log(ctx, level, "checking release owner step failed; keeping issue actionable",
					"repo", issue.Repo, "issue", issue.Number, "error", err)
			}
			continue
		}
		if !open {
			continue
		}
		if pending == nil {
			pending = make(map[string]struct{})
		}
		pending[claimKey(issue.Repo, issue.Number)] = struct{}{}
	}
	return pending
}

// FilterClaimedIssues applies the duplicate-PR guard to actionable issues.
//
// A strong open claim from this hive still suppresses duplicate agent work while
// the PR is live. Pending evidence that is not safe to treat as resolved — a
// weak reference claim, or any merged PR claim that left the issue open
// — is kept actionable and annotated with linked PR context/labels (#8876),
// unless an unanswered typed release owner step keeps it parked for its owner.
// That lets repo cards and agents see the verified PR without auto-hiding an
// issue on text evidence alone.
//
// redStale (may be nil) remains the release valve for strong open claims whose
// PR is red+stale.
//
// It mutates result in place (Issues.Items, Issues.Count, Issues.SLAViolations)
// and returns the number of issues suppressed. A nil result or nil ledger is a
// no-op, so callers need no extra guards.
func FilterClaimedIssues(result *ActionableResult, ledger *ClaimLedger, redStale RedStaleFunc, logger *slog.Logger) int {
	return filterClaimedIssues(result, ledger, redStale, nil, logger)
}

func filterClaimedIssues(result *ActionableResult, ledger *ClaimLedger, redStale RedStaleFunc, pendingReleases map[string]struct{}, logger *slog.Logger) int {
	// An empty ledger still runs the loop: a decided wait-for-run
	// (hivecommons/hive#22381) needs no claim.
	if result == nil {
		return 0
	}
	kept := make([]Issue, 0, len(result.Issues.Items))
	suppressed := 0
	annotated := false
	for _, issue := range result.Issues.Items {
		// A self-closing workflow issue a maintainer decided to leave for
		// its workflow's next run waits on that run whatever claims it,
		// unless an unanswered release owner step is parked for the owner
		// (the merged-claim path below reports that first).
		if ClosesOnNextRunWaitDecided(issue.ClosesOnNextRun, issue.WaitForRunDecidedAt) {
			if _, parked := pendingReleases[claimKey(issue.Repo, issue.Number)]; !parked {
				suppressed++
				appendRepoWorkIssueDetail(result, issue, ClosesOnNextRunBucket, ClosesOnNextRunReason)
				if logger != nil {
					logger.Info("parking issue: a maintainer left it for its workflow's next run",
						"repo", issue.Repo, "issue", issue.Number, "decided_at", issue.WaitForRunDecidedAt)
				}
				continue
			}
		}
		claim, ok := ledger.Lookup(issue.Repo, issue.Number)
		if !ok {
			// A merged claim a person reopened the issue after is no claim
			// at all, but the agent should still hear that the PR tried and
			// did not stick, so the kick says "implement the remainder".
			if voided, found := ledger.LookupAny(issue.Repo, issue.Number); found && voided.ReopenedAfterMerge() {
				annotateIssueReopenedAfterMerge(&issue, voided)
				annotated = true
			}
			kept = append(kept, issue)
			continue
		}
		annotateIssueWithClaim(&issue, claim)
		// Fix #3: release (do NOT suppress) when the claiming PR is red on a
		// required check AND stale. The claiming PR lives in claim.PRRepo /
		// claim.PRNumber (which may differ from the issue's repo for cross-repo
		// closes). A healthy PR — green, pending, or a recently-moved head —
		// fails this predicate and is still suppressed, exactly as before.
		// A MERGED strong claim (#6867) never takes the valve: its work is on
		// main, so there is no dead PR to release the issue from.
		if !claim.MergedPR && redStale != nil && redStale(claim.PRRepo, claim.PRNumber) {
			issue.ClaimContext.Decision = ClaimDecisionReleasedRedStalePR
			annotated = true
			kept = append(kept, issue)
			if logger != nil {
				logger.Info("releasing issue: claiming PR red+stale",
					"repo", issue.Repo,
					"issue", issue.Number,
					"issue_title", issue.Title,
					"claimed_by_pr", claim.PRNumber,
					"pr_repo", claim.PRRepo,
					"pr_url", claim.PRURL,
				)
			}
			continue
		}
		// hive/verified-open is the agent's recorded outcome: the merged/reference
		// PR did NOT finish this issue. Keep it actionable with the claim context
		// (kickmessage renders "implement the rest" instead of "verify once")
		// unless an unanswered release owner step has parked it for the owner.
		// hive/likely-done and hive/covered-by-pr are applied automatically by
		// SyncIssuePRClaimLabels and are therefore NOT verification outcomes (#9691
		// follow-up: treating them as such froze verified issues indefinitely).
		if claim.MergedPR {
			if _, parked := pendingReleases[claimKey(issue.Repo, issue.Number)]; parked {
				suppressed++
				appendRepoWorkIssueDetail(result, issue, "pending_release_owner_step", "Unanswered release owner step is parked for the owner")
				if logger != nil {
					logger.Info("parking issue: unanswered release owner step",
						"repo", issue.Repo, "issue", issue.Number, "claimed_by_pr", claim.PRNumber)
				}
				continue
			}
			// A self-closing workflow issue whose fix merged waits on the
			// workflow's next run, not on an agent's verification
			// (hivecommons/hive#21670). An unanswered release owner step is
			// checked first: the next run may not pass until the owner acts.
			// An owner direction newer than a reference-only pull request says
			// what is left, so that issue is work now.
			directed := claim.Reference && issue.UnparkDecision != "" && claim.PredatesDirection(issue.UnparkDecisionAt)
			if !directed && ClosesOnNextRunWaits(issue.ClosesOnNextRun, issue.AuthorCommentedAt, claim) {
				suppressed++
				appendRepoWorkIssueDetail(result, issue, ClosesOnNextRunBucket, ClosesOnNextRunReason)
				if logger != nil {
					logger.Info("parking issue: its workflow closes it after the next run passes",
						"repo", issue.Repo, "issue", issue.Number, "claimed_by_pr", claim.PRNumber, "merged_at", claim.MergedAt)
				}
				continue
			}
			annotated = true
			kept = append(kept, issue)
			if logger != nil {
				logger.Info("releasing issue: merged PR claim needs verification",
					"repo", issue.Repo, "issue", issue.Number, "claimed_by_pr", claim.PRNumber,
					"pr_repo", claim.PRRepo, "pr_url", claim.PRURL, "merged_at", claim.MergedAt)
			}
			continue
		}
		// A never-merge claim — a draft PR, or one carrying a never-merge
		// marker — can never deliver the work (hivecommons/hive#25907). It
		// is kept visible with its claim context, exactly like a weak
		// claim, instead of suppressing the issue under a pull request that
		// can never merge: the row stays actionable and the stage sweep
		// derives its unclaimed stage, so a scanner can be offered it.
		if claim.NeverMerges {
			annotated = true
			kept = append(kept, issue)
			if logger != nil {
				logger.Info("keeping never-merge PR claim visible: issue stays actionable",
					"repo", issue.Repo,
					"issue", issue.Number,
					"issue_title", issue.Title,
					"claimed_by_pr", claim.PRNumber,
					"pr_repo", claim.PRRepo,
					"pr_url", claim.PRURL,
				)
			}
			continue
		}
		// A WEAK claim is one that does not assert a trusted closing relationship:
		// an EXTERNAL PR the hive did not author (#3768), or a non-closing
		// "Refs #N" reference (#3980). #8876 makes that evidence visible instead
		// of hiding the issue: the issue stays actionable with linked PR context and
		// a pending label for a human/agent to verify.
		if claim.ExternalAuthor || claim.Reference {
			if claim.ExternalAuthor && !claim.MergedPR {
				suppressed++
				appendRepoWorkIssueDetail(result, issue, "claimed_by_pr", fmt.Sprintf("Open external PR #%d covers this issue", claim.PRNumber))
				if logger != nil {
					logger.Info("suppressing issue: open external PR covers it",
						"repo", issue.Repo,
						"issue", issue.Number,
						"issue_title", issue.Title,
						"claimed_by_pr", claim.PRNumber,
						"pr_repo", claim.PRRepo,
						"pr_url", claim.PRURL,
						"pr_author", claim.PRAuthor,
					)
				}
				continue
			}
			annotated = true
			kept = append(kept, issue)
			if logger != nil {
				logger.Info("keeping weak PR claim visible: issue staged as covered",
					"repo", issue.Repo,
					"issue", issue.Number,
					"issue_title", issue.Title,
					"claimed_by_pr", claim.PRNumber,
					"pr_repo", claim.PRRepo,
					"pr_url", claim.PRURL,
					"pr_author", claim.PRAuthor,
					"external", claim.ExternalAuthor,
					"reference", claim.Reference,
				)
			}
			continue
		}
		suppressed++
		appendRepoWorkIssueDetail(result, issue, "claimed_by_pr", fmt.Sprintf("Open hive-authored PR #%d already claims this issue", claim.PRNumber))
		if logger != nil {
			logger.Info("suppressing issue already claimed by a hive PR",
				"repo", issue.Repo,
				"issue", issue.Number,
				"issue_title", issue.Title,
				"claimed_by_pr", claim.PRNumber,
				"pr_url", claim.PRURL,
				"pr_author", claim.PRAuthor,
				"merged", claim.MergedPR,
			)
		}
	}
	if suppressed == 0 && !annotated {
		return 0
	}

	slaViolations := 0
	for _, issue := range kept {
		if issue.AgeMinutes > slaThresholdMinutes {
			slaViolations++
		}
	}
	result.Issues.Items = kept
	result.Issues.Count = len(kept)
	result.Issues.SLAViolations = slaViolations
	return suppressed
}

// logPRClaimLinkError keeps expected GitHub backoff and interrupted sweeps out of repeated-error
// self-reports, while retaining warnings for defects and permission failures.
// It reports whether the caller should defer all remaining link work this sweep.
func logPRClaimLinkError(logger *slog.Logger, message, repo string, issue, pr int, err error) bool {
	limited := isRateLimitErr(err)
	interrupted := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if logger != nil {
		if limited {
			logger.Info("PR claim links deferred by GitHub rate limit; will retry next sweep", "repo", repo, "issue", issue, "pr", pr, "error", err)
		} else if interrupted {
			logger.Info("PR claim links interrupted; will retry next sweep", "repo", repo, "issue", issue, "pr", pr, "error", err)
		} else {
			logger.Warn(message, "repo", repo, "issue", issue, "pr", pr, "error", err)
		}
	}
	return limited || interrupted
}

// logPRClaimLabelError treats GitHub backoff and context interruption as expected while preserving
// warnings for permission failures and other reconciliation errors.
func logPRClaimLabelError(logger *slog.Logger, message string, err error, args ...any) {
	if logger == nil {
		return
	}
	args = append(args, "error", err)
	if isRateLimitErr(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		logger.Info(message, args...)
	} else {
		logger.Warn(message, args...)
	}
}

// SyncIssuePRClaimLabels mirrors verified PR-claim state onto GitHub labels and
// the in-memory issue payload. It is best-effort: label failures must not hide
// actionable issues or fail the enumeration tick.
func SyncIssuePRClaimLabels(ctx context.Context, client *Client, result *ActionableResult, ledger *ClaimLedger, logger *slog.Logger) {
	if result == nil || ledger == nil {
		return
	}
	// Rate limits and context interruption can affect every subsequent link.
	// Keep annotating claims and reconciling labels, but defer further link
	// lookups/writes until the next sweep instead of repeating the failure.
	linksDeferred := false
	for i := range result.Issues.Items {
		issue := &result.Issues.Items[i]
		originalLabels := append([]string(nil), issue.Labels...)
		claim, ok := ledger.Lookup(issue.Repo, issue.Number)
		if ok && claim.PRNumber > 0 {
			annotateIssueWithClaim(issue, claim)
		}
		if client == nil || client.client == nil {
			continue
		}
		// A never-merge claim earns neither the covered-by-PR label nor its
		// Development-sidebar link (hivecommons/hive#25907): the PR can
		// never deliver the work, so the issue is not covered by it.
		coveredWanted := ok && claim.PRNumber > 0 && !claim.MergedPR && !claim.NeverMerges
		if !linksDeferred && coveredWanted && (claim.PRRepo == "" || strings.EqualFold(claim.PRRepo, issue.Repo)) {
			// Every claim that earns the covered-by-PR label also gets its
			// Development-sidebar link (hivecommons/hive#11888), whether the
			// PR was opened by the hive-open-pr relay or outside it, and
			// whether its claim came from a closing keyword or the branch
			// name. The one exception is a Reference claim ("Refs #N",
			// "Part of #N"): a closing link makes GitHub close the issue
			// when the PR merges, which is exactly what the author declined
			// and what close-on-merge's partially_addressed path exists to
			// prevent, so the label alone is the right signal there. The
			// client memoises each linked pair and never memoises a
			// failure, so this costs one GraphQL query per new claim and
			// retries a failed pair on the next tick.
			//
			// A Reference claim also has any closing link the hive itself
			// made for the pair retracted (hivecommons/hive#12144): the
			// body may have said `Closes #N` when the link was made, or an
			// earlier sweep graded the claim as strong, and either way the
			// link now arms exactly the auto-close the author declined.
			// Links made by anyone else are left alone and logged.
			if claim.Reference {
				if res, err := client.EnsureIssueStagePRLink(ctx, issue.Repo, issue.Number, &IssueClaimContext{
					PRNumber:       claim.PRNumber,
					PRRepo:         claim.PRRepo,
					PRURL:          claim.PRURL,
					PRAuthor:       claim.PRAuthor,
					ExternalAuthor: claim.ExternalAuthor,
					Reference:      true,
				}); err != nil {
					linksDeferred = logPRClaimLinkError(logger, "retrofitting reference-only Hive PR body for issue-list link failed; will retry next sweep", issue.Repo, issue.Number, claim.PRNumber, err)
				} else if res.EditedBody {
					if logger != nil {
						logger.Info("retrofitted reference-only Hive PR body with closing keyword so GitHub shows the issue-list link", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber, "base", res.Base)
					}
					continue
				}
				// Do not follow a deferred lookup with a retraction lookup.
				if !linksDeferred {
					if res, err := client.RetractHiveClosingIssueLink(ctx, issue.Repo, claim.PRNumber, issue.Number); err != nil {
						linksDeferred = logPRClaimLinkError(logger, "retracting hive closing link on reference-only PR failed; will retry next sweep", issue.Repo, issue.Number, claim.PRNumber, err)
					} else if res.Retracted && logger != nil {
						logger.Info("retracted hive closing link: PR only references the issue, so merging it must not close the issue", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber, "linked_by", res.LinkedBy)
					} else if res.Skipped == "not-hive-linked" && logger != nil {
						logger.Warn("reference-only PR carries a closing link the hive did not make; leaving it in place", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber, "linked_by", res.LinkedBy)
					} else if logger != nil {
						logger.Debug("not linking issue to reference-only PR; a closing link would auto-close the issue on merge", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber)
					}
				}
			} else if claim.UpstreamRef != "" {
				// The PR names the upstream change this issue tracks but not
				// the issue itself (hivecommons/hive#23070): a closing link
				// would close it on merge, which nobody asked for. The
				// covered-by-PR stage and its comment are the signal.
				if logger != nil {
					logger.Debug("not linking issue to PR that covers it only by upstream ref", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber, "upstream_ref", claim.UpstreamRef)
				}
			} else if res, err := client.EnsureClosingIssueLink(ctx, issue.Repo, claim.PRNumber, issue.Number); err != nil {
				linksDeferred = logPRClaimLinkError(logger, "linking issue to covering PR failed; will retry next sweep", issue.Repo, issue.Number, claim.PRNumber, err)
			} else if res.Linked && logger != nil {
				logger.Info("linked issue to covering PR so the issue list shows it", "repo", issue.Repo, "issue", issue.Number, "pr", claim.PRNumber, "base", res.Base, "closing_claim", claim.Closing)
			}
		}
		verifiedOpen := issueHasLabel(originalLabels, VerifiedOpenLabel)
		if verifiedOpen {
			if err := client.EnsureIssueLabel(ctx, issue.Repo, VerifiedOpenLabel, VerifiedOpenLabelColor, VerifiedOpenLabelDescription); err != nil && logger != nil {
				logPRClaimLabelError(logger, "ensuring verified-open label failed", err, "repo", issue.Repo, "issue", issue.Number)
			}
		}
		mergedWanted := ok && claim.PRNumber > 0 && claim.MergedPR && !verifiedOpen
		// A merged reference-only claim ("Refs #N", "Part of #N") is
		// partially-addressed, not likely-done: it never asserted it closed
		// the issue, close-on-merge skips it, and the kick still offers the
		// remainder (#11931 rule; hivecommons/hive#12316 sat in "Confirm &
		// close" with half its work in an open PR).
		partialWanted := mergedWanted && claim.Reference
		// A parent with an open sub-issue is never likely-done: the label is
		// not added, and one carried from before comes off through the
		// removal branch below (issue_open_children.go).
		likelyWanted := mergedWanted && !claim.Reference && !issueHasLabel(originalLabels, PartiallyAddressedLabel) && !issueHasOpenChildren(issue)
		// The covered-by-PR stage label itself is written by the issue stage
		// reconciler (SyncIssueStageLabels, hivecommons/hive#12436), which
		// keeps the issue at 040 while the PR is open — planning against the
		// forge labels, not the in-memory annotation
		// (hivecommons/hive#13316); here only the
		// retired spellings are stripped so the migration completes one cycle
		// after upgrade, and the in-memory copy reflects the claim either way.
		for _, name := range legacyCoveredByPRLabels {
			if !issueHasLabel(originalLabels, name) {
				continue
			}
			if err := client.removeLabelObserved(ctx, issue.Repo, issue.Number, name, observedState(issue.UpdatedAt)); err != nil && logger != nil {
				logPRClaimLabelError(logger, "removing retired covered-by-pr label failed", err, "repo", issue.Repo, "issue", issue.Number, "label", name)
			}
			issue.Labels = removeIssueLabel(issue.Labels, name)
		}
		if partialWanted && !issueHasLabel(originalLabels, PartiallyAddressedLabel) {
			if err := client.EnsureIssueLabel(ctx, issue.Repo, PartiallyAddressedLabel, PartiallyAddressedLabelColor, PartiallyAddressedLabelDescription); err != nil && logger != nil {
				logPRClaimLabelError(logger, "ensuring partially-addressed label failed", err, "repo", issue.Repo, "issue", issue.Number)
			} else if err := client.AddLabels(ctx, issue.Repo, issue.Number, []string{PartiallyAddressedLabel}); err != nil && logger != nil {
				logPRClaimLabelError(logger, "adding partially-addressed label failed", err, "repo", issue.Repo, "issue", issue.Number)
			}
		}
		if likelyWanted {
			if err := client.EnsureIssueLabel(ctx, issue.Repo, LikelyDoneLabel, LikelyDoneLabelColor, LikelyDoneLabelDescription); err != nil && logger != nil {
				logPRClaimLabelError(logger, "ensuring likely-done label failed", err, "repo", issue.Repo, "issue", issue.Number)
			} else if issueHasLabel(originalLabels, LikelyDoneLabel) {
				// Already carried; re-adding every tick only spends a write.
			} else if err := client.AddLabels(ctx, issue.Repo, issue.Number, []string{LikelyDoneLabel}); err != nil && logger != nil {
				logPRClaimLabelError(logger, "adding likely-done label failed", err, "repo", issue.Repo, "issue", issue.Number)
			}
		} else if issueHasLabel(originalLabels, LikelyDoneLabel) {
			if err := client.RemoveLabel(ctx, issue.Repo, issue.Number, LikelyDoneLabel); err != nil && logger != nil {
				logPRClaimLabelError(logger, "removing likely-done label failed", err, "repo", issue.Repo, "issue", issue.Number)
			}
			issue.Labels = removeIssueLabel(issue.Labels, LikelyDoneLabel)
		}
		if !coveredWanted && stagelabels.Current(originalLabels) == stagelabels.CoveredByPR {
			// The claim lapsed (PR closed or merged) but the stage label is
			// still on the issue: tell the stage engine now rather than a
			// cycle later. It re-reads the issue — after the likely-done /
			// partially-addressed writes above — so a merged PR's issue
			// leaves the pipeline and a closed-unmerged one goes back to 010.
			prRepo := claim.PRRepo
			if prRepo == "" {
				prRepo = issue.Repo
			}
			if err := client.StageFacts().Uncovered(ctx, client.IssueStageRef(issue.Repo, issue.Number), client.PRStageRef(prRepo, claim.PRNumber)); err != nil && logger != nil {
				logPRClaimLabelError(logger, "removing covered-by-pr label failed", err, "repo", issue.Repo, "issue", issue.Number)
			}
			issue.Labels = removeCoveredByPRLabel(issue.Labels)
		}
	}
}

// ApplyDuplicatePRGuard is the single entry point wired into the enumeration
// cycle. It fetches live claims, reconciles them into the persisted ledger,
// saves the ledger, and filters the actionable set.
//
// On a fetch failure it does NOT clear the ledger — it keeps the last known
// claim set and filters with that (fail closed). It returns the number of
// issues suppressed.
func ApplyDuplicatePRGuard(
	ctx context.Context,
	client *Client,
	ledger *ClaimLedger,
	identity HiveIdentity,
	result *ActionableResult,
	redStale RedStaleFunc,
	logger *slog.Logger,
) int {
	return ApplyDuplicatePRGuardScoped(ctx, client, ledger, identity, result, redStale, nil, logger)
}

// ApplyDuplicatePRGuardScoped is ApplyDuplicatePRGuard with the claim scan
// limited to the repos scanRepo keeps (see FetchClaimScanFor); a nil scanRepo
// is exactly ApplyDuplicatePRGuard.
func ApplyDuplicatePRGuardScoped(
	ctx context.Context,
	client *Client,
	ledger *ClaimLedger,
	identity HiveIdentity,
	result *ActionableResult,
	redStale RedStaleFunc,
	scanRepo func(repo string) bool,
	logger *slog.Logger,
) int {
	if ledger == nil || result == nil {
		return 0
	}
	// Key every claim by the configured repo spelling before the scan and the
	// filter read the ledger. #18839 added the canonicalizer but nothing in
	// production set it, so an owner-qualified verdict claim was invisible to
	// the filter while BackfillCoveredByLedger still found it, and the issue
	// flipped 010 <-> 040 every pass (hivecommons/pluk#601, #25787).
	// Idempotent. A nil client (a forge-only hive) has no configured spelling.
	if client != nil {
		ledger.SetRepoCanonicalizer(client.canonicalRepo)
	}

	scan, err := client.FetchClaimScanFor(ctx, identity, scanRepo)
	authoritative := err == nil
	switch {
	case err == nil || logger == nil:
	case client == nil:
		// A forge-only hive runs the eval cycle with no GitHub client, so
		// the persisted ledger is the only path there, not a degraded one:
		// say so at debug level rather than warning every cycle
		// (hivecommons/hive#20515).
		logger.Debug("duplicate-PR guard: no GitHub client, filtering with the persisted ledger",
			"cached_claims", ledger.Len(),
		)
	default:
		logger.Warn("duplicate-PR guard: claim fetch failed, falling back to persisted ledger (fail closed)",
			"error", err,
			"cached_claims", ledger.Len(),
		)
	}
	ledger.ReconcileScan(withUpstreamPortClaims(scan, result), authoritative, OpenIssuesOf(result))
	// Churn history accumulates from whatever the scan DID return, partial or
	// not (#7995): a record is an observation that a pull request existed in a
	// state, which a later failure cannot falsify.
	ledger.RecordPRHistory(scan.History)
	// A person reopening an issue after its closing PR merged voids that
	// claim before labels are mirrored or the filter runs, so the issue
	// comes out plain actionable this very pass.
	ledger.ReconcileReopenedIssues(ctx, client, identity, result, logger)
	// A later failing run of the issue's referenced check workflow voids a
	// merged no_work_needed verdict claim and drops hive/already-done before
	// labels are mirrored or the filter runs (hivecommons/hive#23245).
	ledger.ReconcileFailingCheckVerdictClaims(ctx, client, result, logger)

	if saveErr := ledger.Save(); saveErr != nil && logger != nil {
		logger.Warn("duplicate-PR guard: failed to persist claim ledger", "error", saveErr)
	}

	SyncIssuePRClaimLabels(ctx, client, result, ledger, logger)
	pendingReleases := pendingReleaseOwnerSteps(ctx, client, result, ledger, logger)
	suppressed := filterClaimedIssues(result, ledger, redStale, pendingReleases, logger)
	if saveErr := ledger.Save(); saveErr != nil && logger != nil {
		logger.Warn("duplicate-PR guard: failed to persist filtered claim ledger", "error", saveErr)
	}
	if logger != nil {
		logger.Info("duplicate-PR guard applied",
			"claims", ledger.Len(),
			"suppressed", suppressed,
			"authoritative", authoritative,
		)
	}
	return suppressed
}
