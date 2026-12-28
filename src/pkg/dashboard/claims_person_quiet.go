package dashboard

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
)

// A person's claim falls under the same no-evidence window as a session's.
//
// claims_evidence.go ends a relay's claim that shows no work and
// claims_work_seen.go an agent's and a lane worker's. A person's claim (a
// `/claim` comment, a self-assignment, a hand-applied hive/claimed-by-human,
// the dashboard or hivectl) used to be left out: it was "never overridden
// behind their back", and past the window the row asked the owner "Release
// it?". An owner whose agents claim issues for him was asked that about his own
// claims all day, and a claim nobody worked kept every worker off the issue
// until somebody answered. So the one setting,
// governor.claims.no_evidence_release_s, now bounds every kind of claimant:
// a person's claim is released once the window has passed since the claim was
// taken with no comment by the claimant on the issue and no commit or pull
// request of theirs that names it. The row asks nothing.
//
// What the release does:
//
//   - the claim leaves the ledger, so the OnReleased hook takes the claim's
//     labels off and emits the ClaimReleased stage fact (the issue is
//     Actionable again);
//   - the ledger remembers the release (NoteHandedBack). A person's claim also
//     stands on the forge as the comment, assignment or label it was read
//     from, and without that memory the next claim check would read the same
//     signal and claim the issue straight back, release it a window later and
//     comment again. A signal older than the release is no claim any more
//     (github.Client.SetHumanClaimWithdrawn); a newer `/claim`, assignment or
//     label is a new one;
//   - the claimant's self-assignment comes off and the issue gets ONE plain
//     comment (github.Client.WithdrawPersonClaim). A claim the ledger already
//     remembers releasing, re-recorded from the same old signal, is released
//     again without a second comment;
//   - the release is written to the item's audit history and fires the
//     issue-released hook.
//
// Left alone: a claim with a pull request behind it (the same evidence that
// keeps a session's claim), a claim on a Forgejo repository (the forge signals
// and the release's side effects are read and written through GitHub only),
// and every claim on a hub that cannot read the issue at all, because "no
// answer" is not "no activity".

// claimReleaseReasonPersonQuiet is the ledger release reason for it.
const claimReleaseReasonPersonQuiet = "no activity from the claimant inside the no-evidence window"

// personClaimReleaseActor is who the audit history and the hook name for the
// release: the hive, not a person.
const personClaimReleaseActor = "hive"

// personClaimWithdrawTimeout bounds the forge half of one release.
const personClaimWithdrawTimeout = 30 * time.Second

// hiveCommentMarkerPrefix opens the hidden marker the hive's own comments
// carry. On a hive with no App identity those comments are posted under the
// owner's login, and they are bookkeeping, not the owner's activity.
const hiveCommentMarkerPrefix = "<!-- hive"

// personClaimRuleApplies reports whether the no-evidence rule judges this
// person's claim at all (see "Left alone" above).
func (h *ContributeWSHub) personClaimRuleApplies(c claims.Claim) bool {
	if h == nil || c.Kind != claims.KindHuman || strings.TrimSpace(c.Holder) == "" {
		return false
	}
	var cfg *config.Config
	var gh *ghpkg.Client
	if h.server != nil && h.server.deps != nil {
		cfg, gh = h.server.deps.Config, h.server.deps.GHClient
	}
	if cfg != nil && cfg.ForgeKindForRepo(c.Repo) == config.ForgeForgejo {
		return false
	}
	return h.itemActivity != nil || gh != nil
}

// personWorkSign reports a timeline event that is the claimant's own activity
// on the issue: a comment in their own words, a commit of theirs that names
// the issue, or a pull request of theirs that links it.
func personWorkSign(c claims.Claim, e ghpkg.IssueEvent) bool {
	if e.Event == "commented" && strings.Contains(e.Body, hiveCommentMarkerPrefix) {
		return false
	}
	return isWorkSign(e, c.Holder)
}

// releaseQuietPersonClaim ends a person's claim once the window has passed
// since it was taken with no activity by the claimant on the issue, and
// reports whether it did. The clock runs from ClaimedAt, which for a claim
// read from the forge is when the person made the signal; each comment, commit
// or pull request of theirs starts the window again.
func (h *ContributeWSHub) releaseQuietPersonClaim(ledger *claims.Ledger, c claims.Claim, window time.Duration, now time.Time) bool {
	if !h.personClaimRuleApplies(c) {
		return false
	}
	// For the row only: it releases nothing (stage_tracker_claim_progress.go).
	h.lookForWorkSign(c, now)
	if now.Sub(c.ClaimedAt) < window || h.claimWorkEvidence(c) || h.recentWorkSign(c, now, window) {
		return false
	}
	// A claim the ledger remembers releasing after this claim's own start was
	// recorded again from the same old signal: it goes without a second
	// comment.
	announced := ledger.HandedBackSince(c.Repo, c.Issue, c.Holder, c.ClaimedAt)
	if !ledger.ForceReleaseClaim(c, "", claimReleaseReasonPersonQuiet) {
		return false
	}
	ledger.NoteHandedBack(c)
	h.logger.Info("[claims] person's claim released: no activity from the claimant on the issue",
		"issue", c.Key(), "holder", c.Holder, "claimed_for", now.Sub(c.ClaimedAt).String(), "window", window.String(), "announced_before", announced)
	if s := h.server; s != nil {
		if s.audit != nil {
			s.AuditLogRecord(personClaimReleaseActor, "claim_release", claimReleaseAuditDetail(c, claimReleaseReasonPersonQuiet), "", c.Repo, c.Issue)
		}
		if s.deps != nil && s.deps.HookFire != nil {
			s.deps.HookFire(context.Background(), hooks.Payload{Transition: hooks.TransitionIssueReleased, Repo: c.Repo, Actor: personClaimReleaseActor,
				Attrs: map[string]string{"issue": strconv.Itoa(c.Issue), "holder": c.Holder, "kind": string(c.Kind)}})
		}
	}
	h.withdrawPersonClaim(c, !announced && h.personClaimReleaseComments())
	return true
}

// personClaimReleaseComments reports whether the release posts its own
// comment. `governor.claims.comment: false` posts nothing about claims; with
// the claim ledger comment switched off (GitHubNotificationsConfig.ClaimLedger),
// every claim transition already
// gets a comment of its own, the release included, and a second one would be
// noise.
func (h *ContributeWSHub) personClaimReleaseComments() bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return true
	}
	cfg := h.server.deps.Config
	return cfg.Governor.Claims.CommentEnabled() && cfg.GitHub.Notifications.ClaimLedgerEnabled()
}

// withdrawPersonClaim runs the forge half of the release off the cleanup tick:
// the self-assignment comes off and, when comment is set, the one comment is
// posted. A failure is logged and not retried: the ledger already remembers
// the release, so the old signal claims nothing either way, and a comment
// posted twice is worse than one that is missing.
func (h *ContributeWSHub) withdrawPersonClaim(c claims.Claim, comment bool) {
	run := h.personClaimWithdraw
	if run != nil {
		// A test's stand-in runs in line, so the test reads what it did.
		if err := run(context.Background(), c.Repo, c.Issue, c.Holder, c.ClaimedAt, comment); err != nil {
			h.logger.Warn("[claims] released person's claim not finished on the issue", "issue", c.Key(), "holder", c.Holder, "error", err)
		}
		return
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return
	}
	gh := h.server.deps.GHClient
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), personClaimWithdrawTimeout)
		defer cancel()
		if err := gh.WithdrawPersonClaim(ctx, c.Repo, c.Issue, c.Holder, c.ClaimedAt, comment); err != nil {
			h.logger.Warn("[claims] released person's claim not finished on the issue", "issue", c.Key(), "holder", c.Holder, "error", err)
		}
	}()
}
