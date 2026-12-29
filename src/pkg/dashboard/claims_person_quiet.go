package dashboard

import (
	"context"
	"slices"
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
// Not retroactive: a claim the hive already held when the rule first applied
// to people's claims (an upgrade, or the setting switched on) counts its window
// from then, so the first pass releases nothing and posts nothing
// (personClaimClock).
//
// A `/claim` posted while a release is under way is a new claim: the release
// withdraws only signals older than its last read of the issue
// (personClaimReleaseSkew).
//
// An idle draft is not a pull request behind the claim (claims_idle_draft.go).
//
// Left alone: a claim with a pull request behind it (the same evidence that
// keeps a session's claim, and also the claimant's open pull request that only
// refers to the issue or that links an issue this one is blocked on:
// personOpenPullRequest), a claim on a Forgejo repository (the forge signals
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
// the issue, a pull request of theirs that links it, or another issue of
// theirs that names it (a claimant who splits the work into sub-issues before
// any pull request exists is working).
func personWorkSign(c claims.Claim, e ghpkg.IssueEvent) bool {
	if e.Event == "commented" && strings.Contains(e.Body, hiveCommentMarkerPrefix) {
		return false
	}
	if e.Event == "cross-referenced" && e.SourceIssue > 0 && strings.EqualFold(e.Actor, c.Holder) {
		return true
	}
	return isWorkSign(e, c.Holder)
}

// personClaimReleaseSkew is how far before the rule's last read of the issue
// a released claim's signals are withdrawn. The hive's clock and the forge's
// differ by seconds, and a `/claim` posted just before the read may not be in
// it yet: a signal that young is a new claim, never one the release swallows.
// A claim the rule may release is at least a whole window older than this.
const personClaimReleaseSkew = time.Minute

// personClaimBlockersRead bounds how many blockers of one claimed issue are
// read for the claimant's open pull request.
const personClaimBlockersRead = 3

// personClaimRecordGuard is how long after a release a refused contributor's
// verdict is not recorded as that person's claim again
// (recordRefusedHumanClaim): the verdict may have been read before the
// release, and the forge client reuses one for a minute.
const personClaimRecordGuard = personClaimReleaseSkew + 2*time.Minute

// personClaimClock is when the no-evidence window of a person's claim starts
// counting: when the claim was taken, or when this hive first applied the rule
// to a person's claim where that is later (claims.Ledger.PersonRuleStart). A
// claim that was already quiet when the rule arrived, by an upgrade or by the
// setting being switched on, gets one whole window from then.
func personClaimClock(c claims.Claim, ruleSince time.Time) time.Time {
	if ruleSince.After(c.ClaimedAt) {
		return ruleSince
	}
	return c.ClaimedAt
}

// personOpenPullRequest reports whether the claimant has an open pull request
// behind the claim that the ledgers do not record as covering the issue: one
// of theirs that only refers to the issue ("Refs #5"), or one of theirs that
// links an issue this one says it is blocked on. Either is the work, whatever
// the claimed issue itself shows. It reads the whole timeline of the issue and
// of at most personClaimBlockersRead blockers, so it is asked only when the
// claim would otherwise be released. A failed read is an error: no answer is
// not "no pull request".
//
// A draft that has been idle for governor.claims.idle_draft_release_s is not
// work any more, wherever it is and whichever of these issues it links
// (claims_idle_draft.go): it does not count, and is named in idle.
func (h *ContributeWSHub) personOpenPullRequest(ctx context.Context, c claims.Claim, now time.Time) (behind bool, idle idleDrafts, err error) {
	read := h.itemActivity
	if read == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
			return false, idle, nil
		}
		read = h.server.deps.GHClient.IssueTimelineSince
	}
	openPR := func(e ghpkg.IssueEvent) bool {
		return e.Event == "cross-referenced" && e.SourcePR > 0 && e.SourceOpen &&
			(strings.EqualFold(e.SourceAuthor, c.Holder) || (e.SourceAuthor == "" && strings.EqualFold(e.Actor, c.Holder)))
	}
	events, err := read(ctx, c.Repo, c.Issue, time.Time{})
	if err != nil {
		return false, idle, err
	}
	open := map[draftKey]bool{}
	// add collects the claimant's open pull requests that timeline links from an
	// issue of repo.
	add := func(timeline []ghpkg.IssueEvent, repo string, blocker bool) {
		for _, e := range timeline {
			if !openPR(e) {
				continue
			}
			key := draftKey{repo: repo, number: e.SourcePR}
			if e.SourceRepo != "" && !sameRepoSpelling(e.SourceRepo, repo) {
				key.repo = e.SourceRepo
			}
			if sameRepoSpelling(key.repo, c.Repo) {
				key.repo = c.Repo
			}
			if !open[key] {
				key.blocker = blocker
				open[key] = true
			}
		}
	}
	add(events, c.Repo, false)
	if len(open) > 0 && h.claimIdleDraftWindow() <= 0 {
		return true, idle, nil
	}
	if behind, idle, err = h.idleDraftsOf(ctx, c, open, events, now); err != nil || behind {
		return behind, idle, err
	}
	var blockers []ghpkg.BlockerIssue
	for _, e := range events {
		if e.Event != "commented" {
			continue
		}
		for _, b := range ghpkg.BlockerIssuesIn(e.Body) {
			if !slices.Contains(blockers, b) && !(sameRepoSpelling(b.Repo, c.Repo) && b.Number == c.Issue) {
				blockers = append(blockers, b)
			}
		}
	}
	if len(blockers) > personClaimBlockersRead {
		blockers = blockers[:personClaimBlockersRead]
	}
	own := len(open)
	for _, b := range blockers {
		timeline, err := read(ctx, b.Repo, b.Number, time.Time{})
		if err != nil {
			return false, idle, err
		}
		add(timeline, b.Repo, true)
	}
	if len(open) == own {
		return false, idle, nil
	}
	if h.claimIdleDraftWindow() <= 0 {
		return true, idle, nil
	}
	return h.idleDraftsOf(ctx, c, open, events, now)
}

// personPRBehind reports a claim personOpenPullRequest kept, for the row.
func (h *ContributeWSHub) personPRBehind(c claims.Claim, now time.Time) bool {
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	return now.Before(h.workPRBehind[workSignKey(c)])
}

// releaseQuietPersonClaim ends a person's claim once the window has passed
// with no activity by the claimant on the issue, and reports whether it did.
// The clock runs from personClaimClock; each comment, commit or pull request
// of theirs starts the window again, and an open pull request of theirs keeps
// the claim (claimWorkEvidence, personOpenPullRequest).
func (h *ContributeWSHub) releaseQuietPersonClaim(ledger *claims.Ledger, c claims.Claim, window time.Duration, now time.Time) bool {
	if !h.personClaimRuleApplies(c) {
		return false
	}
	clock := personClaimClock(c, ledger.PersonRuleStart(now))
	draft, drafted := h.coveringDraft(c)
	if !drafted && h.claimWorkEvidence(c) {
		// A pull request is recorded for it: nothing to judge, and nothing to
		// read the issue for.
		return false
	}
	// For the row only: it releases nothing (stage_tracker_claim_progress.go).
	h.lookForWorkSign(c, now)
	if now.Sub(clock) < window {
		return false
	}
	// Signals made from here on are not this release's to withdraw: the reads
	// below cannot have seen them.
	decided := time.Now().Add(-personClaimReleaseSkew)
	if h.recentWorkSign(c, now, window) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), claimEvidenceReadTimeout)
	behind, idle, err := h.personOpenPullRequest(ctx, c, now)
	cancel()
	// A recorded draft the issue's timeline did not show was not judged.
	behind = behind || err == nil && drafted && !slices.Contains(idle.Drafts, draft)
	if err != nil || behind {
		// Kept: for a whole window with a pull request behind it, and until
		// the next try when the read failed. Unknown is not a verdict.
		key, until := workSignKey(c), now.Add(claimEvidenceRetry)
		if err != nil {
			h.logger.Warn("[claims] could not read the issue for the claimant's open pull request, keeping the claim", "issue", c.Key(), "holder", c.Holder, "error", err)
		} else {
			until = now.Add(window)
			if idle.Next.After(now) && idle.Next.Before(until) {
				until = idle.Next
			}
			h.workSignsMu.Lock()
			if h.workPRBehind == nil {
				h.workPRBehind = map[string]time.Time{}
			}
			h.workPRBehind[key] = until
			h.workSignsMu.Unlock()
		}
		h.rememberWorkSign(key, until.Add(-window))
		return false
	}
	// A claim the ledger remembers releasing after this claim's own start was
	// recorded again from the same old signal: it goes without a second
	// comment.
	announced := ledger.HandedBackSince(c.Repo, c.Issue, c.Holder, c.ClaimedAt)
	if !ledger.ForceReleaseClaim(c, "", claimReleaseReasonPersonQuiet) {
		return false
	}
	ledger.NoteHandedBackAt(c, decided)
	ledger.NoteIdleDrafts(c, idle.Drafts, h.claimIdleDraftWindow())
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
	h.withdrawPersonClaim(c, idle, !announced && h.personClaimReleaseComments())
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
func (h *ContributeWSHub) withdrawPersonClaim(c claims.Claim, idle idleDrafts, comment bool) {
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
		notice := ""
		switch {
		case comment && len(idle.Drafts)+len(idle.Elsewhere) > 0:
			notice = ghpkg.PersonClaimReleasedForDraftsComment(c.Holder, c.ClaimedAt, idle.Drafts, idle.Elsewhere, h.claimIdleDraftWindow())
		case comment:
			notice = ghpkg.PersonClaimReleasedComment(c.Holder, c.ClaimedAt)
		}
		if err := gh.WithdrawPersonClaimNoting(ctx, c.Repo, c.Issue, c.Holder, notice); err != nil {
			h.logger.Warn("[claims] released person's claim not finished on the issue", "issue", c.Key(), "holder", c.Holder, "error", err)
		}
	}()
}
