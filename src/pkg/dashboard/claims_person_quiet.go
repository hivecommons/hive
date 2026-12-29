package dashboard

import (
	"context"
	"net/http"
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
// Left alone: a claim with a pull request behind it (the same evidence that
// keeps a session's claim, and also the claimant's open pull request that only
// refers to the issue or that links an issue this one is blocked on:
// personOpenPullRequest), a claim on a Forgejo repository (the forge signals
// and the release's side effects are read and written through GitHub only),
// and every claim on a hub that cannot read the issue at all, because "no
// answer" is not "no activity".
//
// A draft pull request behind a person's claim is bounded by a window of its
// own, governor.claims.draft_idle_release_s (default 1h; negative turns the
// rule off, and a draft then keeps the claim like any other open pull
// request): a draft is work in progress, not a delivered fix, and a draft
// nobody moved held its issue for as long as it stayed open
// (hivecommons/hive#28005). The window runs from the draft's last move — its
// newest commit, or its opening where that is later — or the claimant's last
// sign of work (personWorkSign) on the issue or one it is blocked on,
// whichever is newer; a push to the draft or a new sign starts it again. When
// it runs out the claim is released with the draft named as the
// starting point, and nobody pushes to the draft: the next worker opens a
// pull request of their own (personDraftHandOver, remembered for the hand-out
// prompt; PersonClaimReleasedDraftComment, posted on the issue).

// claimReleaseReasonPersonQuiet is the ledger release reason for it.
const claimReleaseReasonPersonQuiet = "no activity from the claimant inside the no-evidence window"

// claimReleaseReasonPersonDraftIdle is the ledger release reason for a
// person's claim ended by an open draft that stopped moving.
const claimReleaseReasonPersonDraftIdle = "the claimant's open draft pull request stopped moving inside the draft idle window"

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

// personClaimDraft is the claimant's open draft pull request behind the claim:
// what the release names as the starting point and the row shows.
type personClaimDraft struct {
	// repo is the draft's repository, "owner/name".
	repo string
	// number is the draft's number in that repository.
	number int
	// moved is when the draft last moved: its newest commit, or its opening
	// where that is later. A push to a draft leaves no event on the issue's
	// timeline, so the forge is the only place it can be seen.
	moved time.Time
}

// personDraftIdle is the claim's draft idle clock: the draft's last move, or
// the claimant's last sign of work, whichever is newer. Zero when the
// draft's last move is unknown: the age of anything else (the draft's own
// cross-reference included) does not say the draft rested.
type personDraftIdle struct {
	draft personClaimDraft
	// spoke is the claimant's newest sign of work on the claimed issue or a
	// blocker of it (it keeps a draft-held claim like a push does).
	spoke time.Time
}

// moved is the draft's idle clock. Pure.
func (d personDraftIdle) moved() time.Time {
	if !d.draft.moved.IsZero() && d.spoke.After(d.draft.moved) {
		return d.spoke
	}
	return d.draft.moved
}

// personClaimPRs is what the claimant's open pull requests behind the claim
// say about it.
type personClaimPRs struct {
	// open is true when a pull request that is not a draft is open behind
	// the claim: it keeps the claim for as long as it is open, as before.
	open bool
	// draft is the claimant's open draft with the newest movement behind
	// the claim, nil when none is open. The draft idle window
	// (governor.claims.draft_idle_release_s) bounds how long it keeps the
	// claim.
	draft *personClaimDraft
	// spoke is the claimant's newest sign of work on the claimed issue or a
	// blocker of it.
	spoke time.Time
}

// personDraftIdleRelease is governor.claims.draft_idle_release_s with its
// default, read per tick so a config change applies without a restart. Zero
// means a draft keeps the claim like any other open pull request.
func (h *ContributeWSHub) personDraftIdleRelease() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultClaimDraftIdleRelease
	}
	return h.server.deps.Config.Governor.Claims.EffectiveDraftIdleRelease()
}

// personOpenPullRequest reports what pull requests the claimant has open
// behind the claim that the ledgers do not record as covering the issue: one
// of theirs that only refers to the issue ("Refs #5"), or one of theirs that
// links an issue this one says it is blocked on. Either is the work, whatever
// the claimed issue itself shows. A pull request that is not a draft keeps the
// claim for as long as it is open; a draft is reported separately, because the
// draft idle window bounds it. It reads the whole timeline of the issue and of
// at most personClaimBlockersRead blockers, and one pull request of the
// claimant's for each open reference the timeline names, so it is asked only
// when the claim would otherwise be released. A failed read is an error: no
// answer is not "no pull request", and a pull request that cannot be read
// keeps the claim.
func (h *ContributeWSHub) personOpenPullRequest(ctx context.Context, c claims.Claim) (personClaimPRs, error) {
	read := h.itemActivity
	if read == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
			return personClaimPRs{}, nil
		}
		read = h.server.deps.GHClient.IssueTimelineSince
	}
	out := personClaimPRs{}
	type prRef struct {
		repo   string
		number int
	}
	seen := map[prRef]bool{}
	var refs []prRef
	collect := func(events []ghpkg.IssueEvent) {
		for _, e := range events {
			if personWorkSign(c, e) && e.At.After(out.spoke) {
				out.spoke = e.At
			}
			if e.Event == "cross-referenced" && e.SourcePR > 0 && e.SourceOpen &&
				(strings.EqualFold(e.SourceAuthor, c.Holder) || (e.SourceAuthor == "" && strings.EqualFold(e.Actor, c.Holder))) {
				ref := prRef{repo: e.SourceRepo, number: e.SourcePR}
				if ref.repo == "" {
					ref.repo = c.Repo
				}
				if !seen[ref] {
					seen[ref] = true
					refs = append(refs, ref)
				}
			}
		}
	}
	events, err := read(ctx, c.Repo, c.Issue, time.Time{})
	if err != nil {
		return out, err
	}
	collect(events)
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
	for _, b := range blockers {
		events, err := read(ctx, b.Repo, b.Number, time.Time{})
		if err != nil {
			return out, err
		}
		collect(events)
	}
	for _, ref := range refs {
		pr, err := h.personPullRequest(ctx, ref.repo, ref.number)
		if err != nil {
			return out, err
		}
		if !pr.read || !pr.draft {
			// Not a draft, or a pull request the forge would not describe:
			// kept, exactly as an open pull request always kept the claim.
			out.open = true
			continue
		}
		if out.draft == nil || pr.moved.After(out.draft.moved) {
			d := personClaimDraft{repo: ref.repo, number: ref.number, moved: pr.moved}
			out.draft = &d
		}
	}
	return out, nil
}

// personPRRESTCaller tags the pull request and commit reads of the draft rule.
const personPRRESTCaller = "hive:claims_person_draft"

// personPullRequest is one pull request of a person claimant's as the draft
// rule reads it. read is false, with a nil error, when the hive has nothing to
// read it with: the caller keeps the claim, because a pull request it cannot
// describe is still an open pull request.
type personPullRequest struct {
	read  bool
	draft bool
	// moved is when the pull request last moved; zero when unknown.
	moved time.Time
}

// personPullRequest reads one pull request: whether it is a draft, and when it
// last moved. One pull request read, and one commit read of its head; the
// newer of the head commit and the pull request's opening is the move, because
// a draft opened on a branch of old commits last moved when it was opened. A
// commit that no longer exists is no move anybody saw: the opening stands.
func (h *ContributeWSHub) personPullRequest(ctx context.Context, repo string, number int) (personPullRequest, error) {
	if h.personPRRead != nil {
		return h.personPRRead(ctx, repo, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return personPullRequest{}, nil
	}
	client := h.server.deps.GHClient.GoGitHub()
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if client == nil || !ok || owner == "" || name == "" {
		return personPullRequest{}, nil
	}
	ctx = ghpkg.WithRESTCaller(ctx, personPRRESTCaller)
	pr, _, err := client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return personPullRequest{}, err
	}
	out := personPullRequest{read: true, draft: pr.GetDraft(), moved: pr.GetCreatedAt().Time}
	if head := pr.GetHead().GetSHA(); head != "" {
		commit, resp, err := client.Repositories.GetCommit(ctx, owner, name, head, nil)
		switch {
		case err == nil:
			if at := commit.GetCommit().GetCommitter().GetDate().Time; at.After(out.moved) {
				out.moved = at
			}
		case resp == nil || (resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusUnprocessableEntity):
			return personPullRequest{}, err
		}
	}
	return out, nil
}

// personPRBehind reports a claim personOpenPullRequest kept, for the row.
func (h *ContributeWSHub) personPRBehind(c claims.Claim, now time.Time) bool {
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	return now.Before(h.workPRBehind[workSignKey(c)])
}

// personDraftBehind reports the claimant's open draft a sweep read behind the
// claim, for the row. Nil when no sweep has read one.
func (h *ContributeWSHub) personDraftBehind(c claims.Claim) *personClaimDraft {
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	if d, ok := h.workDraftBehind[workSignKey(c)]; ok {
		return &d
	}
	return nil
}

// rememberDraftBehind keeps the draft a sweep read behind a claim, for the row.
func (h *ContributeWSHub) rememberDraftBehind(c claims.Claim, d personClaimDraft) {
	h.workSignsMu.Lock()
	defer h.workSignsMu.Unlock()
	if h.workDraftBehind == nil {
		h.workDraftBehind = map[string]personClaimDraft{}
	}
	h.workDraftBehind[workSignKey(c)] = d
}

// releaseQuietPersonClaim ends a person's claim once the window has passed
// with no activity by the claimant on the issue, and reports whether it did.
// The clock runs from personClaimClock; each comment, commit or pull request
// of theirs starts the window again, and an open pull request of theirs keeps
// the claim (claimWorkEvidence, personOpenPullRequest) — except a draft, which
// keeps it only while it moves (the draft idle window, personDraftIdleRelease).
func (h *ContributeWSHub) releaseQuietPersonClaim(ledger *claims.Ledger, c claims.Claim, window time.Duration, now time.Time) bool {
	if !h.personClaimRuleApplies(c) {
		return false
	}
	clock := personClaimClock(c, ledger.PersonRuleStart(now))
	if h.claimWorkEvidence(c) {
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
	prs, err := h.personOpenPullRequest(ctx, c)
	cancel()
	if err != nil || prs.open {
		// Kept: for a whole window with a pull request behind it, and until
		// the next try when the read failed. Unknown is not a verdict.
		key, until := workSignKey(c), now.Add(claimEvidenceRetry)
		if err != nil {
			h.logger.Warn("[claims] could not read the issue for the claimant's open pull request, keeping the claim", "issue", c.Key(), "holder", c.Holder, "error", err)
		} else {
			until = now.Add(window)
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
	reason, draft := claimReleaseReasonPersonQuiet, (*personClaimDraft)(nil)
	if d := prs.draft; d != nil {
		idle, moved := h.personDraftIdleRelease(), personDraftIdle{draft: *d, spoke: prs.spoke}.moved()
		switch {
		case idle <= 0:
			// The setting is off: a draft keeps the claim like any other open
			// pull request, for a whole window.
			key := workSignKey(c)
			until := now.Add(window)
			h.workSignsMu.Lock()
			if h.workPRBehind == nil {
				h.workPRBehind = map[string]time.Time{}
			}
			h.workPRBehind[key] = until
			h.workSignsMu.Unlock()
			h.rememberWorkSign(key, until.Add(-window))
			return false
		case moved.IsZero():
			// When the draft last moved is unknown: unknown is not a verdict.
			h.rememberWorkSign(workSignKey(c), now.Add(claimEvidenceRetry-window))
			return false
		case now.Sub(moved) < idle:
			// Kept: the draft is still moving. Asked again when it can first
			// have rested the whole window, not every tick.
			key := workSignKey(c)
			until := moved.Add(idle)
			h.rememberWorkSign(key, until.Add(-window))
			h.rememberDraftBehind(c, *d)
			return false
		default:
			reason, draft = claimReleaseReasonPersonDraftIdle, d
		}
	}
	// A claim the ledger remembers releasing after this claim's own start was
	// recorded again from the same old signal: it goes without a second
	// comment.
	announced := ledger.HandedBackSince(c.Repo, c.Issue, c.Holder, c.ClaimedAt)
	if !ledger.ForceReleaseClaim(c, "", reason) {
		return false
	}
	ledger.NoteHandedBackAt(c, decided)
	h.logger.Info("[claims] person's claim released: no activity from the claimant on the issue",
		"issue", c.Key(), "holder", c.Holder, "claimed_for", now.Sub(c.ClaimedAt).String(), "window", window.String(), "reason", reason, "announced_before", announced)
	if s := h.server; s != nil {
		if s.audit != nil {
			s.AuditLogRecord(personClaimReleaseActor, "claim_release", claimReleaseAuditDetail(c, reason), "", c.Repo, c.Issue)
		}
		if s.deps != nil && s.deps.HookFire != nil {
			s.deps.HookFire(context.Background(), hooks.Payload{Transition: hooks.TransitionIssueReleased, Repo: c.Repo, Actor: personClaimReleaseActor,
				Attrs: map[string]string{"issue": strconv.Itoa(c.Issue), "holder": c.Holder, "kind": string(c.Kind)}})
		}
	}
	h.withdrawPersonClaim(c, draft, !announced && h.personClaimReleaseComments())
	if draft != nil {
		// The next worker is told where the work stands: the draft is the
		// starting point, and nobody pushes to it (contribute_select.go).
		h.rememberDraftHandOver(c, *draft, now)
	}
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
// posted — naming the draft, when the claim ended on one, as the starting
// point. A failure is logged and not retried: the ledger already remembers
// the release, so the old signal claims nothing either way, and a comment
// posted twice is worse than one that is missing.
func (h *ContributeWSHub) withdrawPersonClaim(c claims.Claim, draft *personClaimDraft, comment bool) {
	var forge *ghpkg.PersonClaimDraft
	if draft != nil {
		forge = &ghpkg.PersonClaimDraft{Repo: draft.repo, Number: draft.number, LastMoved: draft.moved}
	}
	run := h.personClaimWithdraw
	if run != nil {
		// A test's stand-in runs in line, so the test reads what it did.
		if err := run(context.Background(), c.Repo, c.Issue, c.Holder, c.ClaimedAt, forge, comment); err != nil {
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
		if err := gh.WithdrawPersonClaim(ctx, c.Repo, c.Issue, c.Holder, c.ClaimedAt, forge, comment); err != nil {
			h.logger.Warn("[claims] released person's claim not finished on the issue", "issue", c.Key(), "holder", c.Holder, "error", err)
		}
	}()
}

// rememberDraftHandOver saves, for the issue's next worker, where the work
// stands: the holder who stopped and the draft they left
// (priorDraftPromptSection). It lives a day, like a released worker's note.
func (h *ContributeWSHub) rememberDraftHandOver(c claims.Claim, d personClaimDraft, now time.Time) {
	st := &h.workQuestions
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.drafts == nil {
		st.drafts = map[string]personDraftHandOver{}
	}
	st.drafts[c.Key()] = personDraftHandOver{Holder: c.Holder, Repo: d.repo, Number: d.number, Moved: d.moved, At: now}
}
