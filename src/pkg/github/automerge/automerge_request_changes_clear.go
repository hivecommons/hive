package automerge

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// On a repo that set project.repo_policies[].review_event: request_changes
// (hivecommons/hive#20137) the review relay posts a blocking swarm verdict as
// the hive's CHANGES_REQUESTED review: the reviewer App's when a reviewer
// identity is installed (#20562), the author App's otherwise.
// hasOutstandingChangesRequested counts the latest opinionated review of
// every login, and required-review branch protection counts it too. A push
// never dismisses a change request, so without a way to clear it the PR would
// stay held until the swarm itself changed its mind. A trusted person who
// approves the current head after the hive asked for changes has overruled
// it.
//
// clearTrustedApprovedChangeRequests runs at the start of every sweep pass,
// before the lanes read review state, on every opted-in repo. It does not
// depend on auto-merge: a repo with auto_merge off, or a PR whose author no
// lane admits, still needs the hive's block lifted so a person can merge it.
// When no lane runs at all, StartSelfAuthoredAutoMergeSweep runs it on its
// own loop (runChangeRequestClearLoop).

// changeRequestClearRecheck bounds how long a PR whose updated_at has not
// moved is skipped. A new review, a push or a dismissal moves updated_at; a
// change to who counts as a trusted merger does not, so the clear reads the
// PR again after this long regardless.
const changeRequestClearRecheck = 30 * time.Minute

// changeRequestClearMark is what the clear remembers about one PR.
type changeRequestClearMark struct {
	updatedAt time.Time
	checkedAt time.Time
}

// reviewerLoginTransport is the optional Transport hook naming the reviewer
// App the relay posts reviews as ("" when it posts as the author App).
// hgithub.Client implements it.
type reviewerLoginTransport interface {
	ReviewerBotLogin() string
}

// hiveChangeRequestDismisser is the optional Transport hook that dismisses
// one of the hive's own change requests through the identity that posted it
// (the reviewer App's through the reviewer client). hgithub.Client
// implements it; without it the sweep dismisses through its own client.
type hiveChangeRequestDismisser interface {
	DismissHiveChangeRequest(ctx context.Context, owner, repo string, number int, reviewID int64, author, message string) error
}

// prReviewDismissalAuditor is the optional Transport hook that records one
// dismissal of the App's change request in the audit log (hgithub.Client
// implements it).
type prReviewDismissalAuditor interface {
	RecordPRReviewDismissedAudit(repo string, number int, reviewID int64, head, approver string)
}

// clearTrustedApprovedChangeRequests runs clearPRChangeRequestsApprovedByTrustedHuman
// for every open PR on each active repo that set review_event:
// request_changes, narrowed to targets on an event-driven pass. A PR whose
// updated_at has not moved since a read that left nothing to retry is
// skipped (changeRequestClearRecheck), so a pass does not read every open
// PR's reviews again. Errors are logged per repo and per PR; they never stop
// the sweep.
func (c *Engine) clearTrustedApprovedChangeRequests(ctx context.Context, targets SweepTargets) {
	if !c.ready() || c.reviewRequestChanges == nil {
		return
	}
	for _, repo := range c.activeRepos() {
		owner, repoName := c.transport.SplitRepo(repo)
		full := owner + "/" + repoName
		if !c.reviewRequestChanges(full) || !targets.selectsRepo(full) {
			continue
		}
		prs, skipReason, err := c.openPullRequests(ctx, owner, repoName, targets)
		if err != nil {
			c.warn("request-changes clear could not list open PRs", "repo", full, "error", err)
			continue
		}
		if skipReason != "" {
			continue
		}
		open := map[string]bool{}
		for _, pr := range prs {
			if ctx.Err() != nil {
				return
			}
			if pr == nil || pr.GetNumber() <= 0 {
				continue
			}
			key := fmt.Sprintf("%s#%d", full, pr.GetNumber())
			open[key] = true
			updatedAt := pr.GetUpdatedAt().Time
			if c.changeRequestClearUnchanged(key, updatedAt) {
				continue
			}
			refused, err := c.clearPRChangeRequestsApprovedByTrustedHuman(ctx, owner, repoName, pr.GetNumber(), pr.GetHead().GetSHA())
			if err != nil {
				c.warn("request-changes clear could not read reviews", "repo", full, "pr", pr.GetNumber(), "error", err)
				continue
			}
			if refused > 0 {
				// A protected branch that restricts who may dismiss: noted
				// all the same, so it is retried when the PR changes or after
				// changeRequestClearRecheck, not on every pass.
				c.warn("request-changes clear: GitHub refused a dismissal; retrying after the recheck interval",
					"repo", full, "pr", pr.GetNumber(), "refused", refused, "recheck", changeRequestClearRecheck)
			}
			c.noteChangeRequestClearChecked(key, updatedAt)
		}
		if targets == nil {
			c.pruneChangeRequestClearSeen(full, open)
		}
	}
}

// pruneChangeRequestClearSeen forgets the PRs of repo a full pass no longer
// lists as open, so the memory holds open PRs only.
func (c *Engine) pruneChangeRequestClearSeen(repo string, open map[string]bool) {
	prefix := repo + "#"
	c.changeRequestClearMu.Lock()
	defer c.changeRequestClearMu.Unlock()
	for key := range c.changeRequestClearSeen {
		if strings.HasPrefix(key, prefix) && !open[key] {
			delete(c.changeRequestClearSeen, key)
		}
	}
}

// changeRequestClearUnchanged reports whether key was read at updatedAt
// within changeRequestClearRecheck. An unknown updated_at is never skipped.
func (c *Engine) changeRequestClearUnchanged(key string, updatedAt time.Time) bool {
	if updatedAt.IsZero() {
		return false
	}
	c.changeRequestClearMu.Lock()
	defer c.changeRequestClearMu.Unlock()
	mark, ok := c.changeRequestClearSeen[key]
	return ok && mark.updatedAt.Equal(updatedAt) && c.now().Sub(mark.checkedAt) < changeRequestClearRecheck
}

// noteChangeRequestClearChecked remembers a read of key at updatedAt. A
// dismissal the clear made moves updated_at, so the next pass reads the PR
// once more; one GitHub refused waits for the PR to change or for
// changeRequestClearRecheck, so a standing refusal costs one read and one
// attempt per recheck instead of one per pass.
func (c *Engine) noteChangeRequestClearChecked(key string, updatedAt time.Time) {
	if updatedAt.IsZero() {
		return
	}
	c.changeRequestClearMu.Lock()
	defer c.changeRequestClearMu.Unlock()
	if c.changeRequestClearSeen == nil {
		c.changeRequestClearSeen = map[string]changeRequestClearMark{}
	}
	c.changeRequestClearSeen[key] = changeRequestClearMark{updatedAt: updatedAt, checkedAt: c.now()}
}

// clearPRChangeRequestsApprovedByTrustedHuman reads one PR's reviews and
// dismisses the hive's standing change request a trusted approval of head
// overruled. refused counts the dismissals GitHub refused; err is a failed
// review read.
func (c *Engine) clearPRChangeRequestsApprovedByTrustedHuman(ctx context.Context, owner, repo string, number int, head string) (refused int, err error) {
	opts := &gh.ListOptions{PerPage: 100}
	var seen []*gh.PullRequestReview
	for {
		reviews, resp, err := c.gh.PullRequests.ListReviews(ctx, owner, repo, number, opts)
		if err != nil {
			return 0, err
		}
		seen = append(seen, reviews...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return c.clearAppChangeRequestsApprovedByTrustedHuman(ctx, owner, repo, number, head, hgithub.StandingGitHubReviews(seen)), nil
}

// clearAppChangeRequestsApprovedByTrustedHuman dismisses the hive's standing
// CHANGES_REQUESTED review (the author App's or the reviewer App's) when a
// trusted human's standing APPROVED review is on head and was submitted after
// it, and audits each dismissal through the transport. Off unless the repo opted in; a dismissal GitHub refuses is
// logged, counted in refused, and keeps holding until the next pass retries
// it.
func (c *Engine) clearAppChangeRequestsApprovedByTrustedHuman(ctx context.Context, owner, repo string, number int, head string, standing map[string]*gh.PullRequestReview) (refused int) {
	head = strings.TrimSpace(head)
	if c == nil || c.gh == nil || head == "" || c.reviewRequestChanges == nil || !c.reviewRequestChanges(owner+"/"+repo) {
		return 0
	}
	var approval *gh.PullRequestReview
	for login, rv := range standing {
		if c.isHiveChangeRequestAuthor(rv) || strings.HasSuffix(login, "[bot]") {
			continue
		}
		if !strings.EqualFold(rv.GetState(), "APPROVED") || strings.TrimSpace(rv.GetCommitID()) != head {
			continue
		}
		if trusted, configured := c.isTrustedMerger(login); !configured || !trusted {
			continue
		}
		if approval == nil || rv.GetSubmittedAt().After(approval.GetSubmittedAt().Time) {
			approval = rv
		}
	}
	if approval == nil {
		return 0
	}
	for _, rv := range standing {
		if !c.isHiveChangeRequestAuthor(rv) || !strings.EqualFold(rv.GetState(), "CHANGES_REQUESTED") {
			continue
		}
		if !rv.GetSubmittedAt().Before(approval.GetSubmittedAt().Time) {
			// The hive asked for changes after the approval: the person
			// has not seen that finding yet.
			continue
		}
		approver := hgithub.SafeGetLogin(approval.GetUser())
		msg := fmt.Sprintf("Cleared by the hive: `%s` approved head %s after this change request.", approver, shortSHA(head))
		if err := c.dismissHiveChangeRequest(ctx, owner, repo, number, rv, msg); err != nil {
			c.warn("automerge could not dismiss the hive's change request after a trusted approval",
				"owner", owner, "repo", repo, "pr", number, "review_id", rv.GetID(), "error", err)
			refused++
			continue
		}
		if a, ok := c.transport.(prReviewDismissalAuditor); ok {
			a.RecordPRReviewDismissedAudit(owner+"/"+repo, number, rv.GetID(), head, approver)
		}
		c.info("automerge dismissed the hive's change request after a trusted approval",
			"owner", owner, "repo", repo, "pr", number, "review_id", rv.GetID(), "approver", approver, "head", head)
	}
	return refused
}

// isHiveChangeRequestAuthor reports whether review was posted by one of the
// identities the review relay posts change requests as: the author App, or
// the reviewer App when one is installed (#20562).
func (c *Engine) isHiveChangeRequestAuthor(review *gh.PullRequestReview) bool {
	if c.isHiveAppReviewAuthor(review) {
		return true
	}
	if c == nil || review == nil || c.transport == nil {
		return false
	}
	rt, ok := c.transport.(reviewerLoginTransport)
	if !ok {
		return false
	}
	reviewer := normalizeBotLogin(rt.ReviewerBotLogin())
	return reviewer != "" && normalizeBotLogin(hgithub.SafeGetLogin(review.GetUser())) == reviewer
}

// dismissHiveChangeRequest dismisses rv through the identity that posted it
// when the transport can (hiveChangeRequestDismisser), else through the
// sweep's own client.
func (c *Engine) dismissHiveChangeRequest(ctx context.Context, owner, repo string, number int, rv *gh.PullRequestReview, msg string) error {
	if d, ok := c.transport.(hiveChangeRequestDismisser); ok {
		return d.DismissHiveChangeRequest(ctx, owner, repo, number, rv.GetID(), hgithub.SafeGetLogin(rv.GetUser()), msg)
	}
	_, _, err := c.gh.PullRequests.DismissReview(ctx, owner, repo, number, rv.GetID(),
		&gh.PullRequestReviewDismissalRequest{Message: gh.Ptr(msg)})
	return err
}

// runChangeRequestClearLoop runs only the request-changes clear, on the
// sweep's cadence, for a hive where no lane runs (ACMM self-merge, the
// trusted-author lane and the contributor lane all off). A repo that set
// review_event: request_changes still needs a trusted approval to lift the
// hive's change request there. A webhook nudge brings a targeted pass
// forward, as it does for the lanes. It returns when ctx is cancelled.
func (c *Engine) runChangeRequestClearLoop(ctx context.Context, interval time.Duration) {
	if w, ok := c.openPRs.(readyWaiter); ok {
		if err := w.WaitReady(ctx); err != nil {
			return
		}
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	c.clearTrustedApprovedChangeRequests(ctx, nil)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.sweepTrigger.C():
			c.clearTrustedApprovedChangeRequests(ctx, c.sweepTrigger.take())
		case <-t.C:
			if hgithub.ShedLowPriorityTick("automerge:request-changes-clear", selfAuthoredSweepTickBudget) {
				continue
			}
			c.clearTrustedApprovedChangeRequests(ctx, nil)
		}
	}
}
