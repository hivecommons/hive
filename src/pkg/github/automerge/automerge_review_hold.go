package automerge

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Skip reasons reported by the review-verdict gate (#12374).
const (
	// autoMergeReasonReviewRequiresHuman: the review swarm's latest decisive
	// verdict on the PR asks for a person, and no person has released it.
	autoMergeReasonReviewRequiresHuman = "review-verdict-requires-human"
	// autoMergeReasonReviewRejected: the latest decisive verdict rejects the
	// PR, and no person has released it.
	autoMergeReasonReviewRejected = "review-verdict-reject"
	// autoMergeReasonReviewHoldEvidence: a verdict holds the PR but its
	// reviews or comments could not be listed to look for a person's
	// release. Fails CLOSED.
	autoMergeReasonReviewHoldEvidence = "review-verdict-hold-evidence"
)

// ReviewVerdictHold is the review swarm's hold on one pull request; see
// hgithub.ReviewVerdictHold. The merge-request relay reads the same hold.
type ReviewVerdictHold = hgithub.ReviewVerdictHold

// ReviewVerdictHoldFunc resolves the review verdict hold for repo#number.
// repo is owner/repo. It is consulted regardless of review.require_approval.
type ReviewVerdictHoldFunc = hgithub.ReviewVerdictHoldFunc

// ReviewHoldReleaseFunc records the person's release the gate found for
// repo#number, so the review pipeline and the dashboard's your-turn decision
// see the hold as released too (#12962). repo is owner/repo.
type ReviewHoldReleaseFunc func(repo string, number int, release hgithub.ReviewHoldRelease)

// reviewVerdictGate refuses an App or trusted-author self-merge while the
// review swarm's verdict holds the PR for a person (#12374). The hold is not
// keyed to the current head: a requires_human verdict followed by a CI fix
// push still holds the new head until a fresh merge-eligible approve is
// recorded (the hook stops reporting it) or a person releases it on GitHub
// with an approving review or a `/hive approve` reply posted after the
// verdict.
//
// It returns ("", nil) when the merge may proceed. No hook or no hold costs
// no API call.
func (c *Engine) reviewVerdictGate(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest) (string, error) {
	if c == nil || c.reviewVerdictHold == nil {
		return "", nil
	}
	number := pr.GetNumber()
	hold := c.reviewVerdictHold(owner+"/"+repo, number)
	if !hold.Held {
		return "", nil
	}
	reason := autoMergeReasonReviewRequiresHuman
	if strings.EqualFold(hold.Verdict, "reject") {
		reason = autoMergeReasonReviewRejected
	}
	if hold.RecordedAt.IsZero() {
		// A hold without a recording time (unreadable ledger) fails closed: no approval can postdate it.
		return reason, nil
	}
	release, released, err := c.personReleasedReviewHold(ctx, owner, repo, number, hold)
	if err != nil {
		return autoMergeReasonReviewHoldEvidence, err
	}
	if !released {
		// A `/hive decision approve` the un-park sweep recorded for the
		// current head is the same person's release in durable form
		// (hivecommons/hive#22430, the maintainer decision, option A): the
		// decision reply promised the merge path, so the recorded approval
		// lifts the reject / requires_human hold the way a `/hive approve`
		// reply does. Only an approval counts, only for the current head,
		// and only when the person gave it after the holding verdict was
		// recorded; the sweep records the release so the review pipeline
		// and the dashboard's your-turn row drop the hold with it (#12962).
		//
		// The release carries the `/hive approve` command as its body, not
		// the decision's text ("approve" or the person's words): the
		// release ledger and pipeline.ReviewHolds accept a comment release
		// only by that command, so the decision's own text left nothing
		// recorded and the your-turn card stayed in Decide
		// (hivecommons/hive#23266).
		if req, ok := c.recordedDecisionFor(ctx, owner, repo, number, "", pr.GetHead().GetSHA()); ok && req.IsApproval() && decisionAnswersHold(req, hold) {
			release = hgithub.ReviewHoldRelease{
				Via: hgithub.ReviewHoldReleaseViaComment, Body: hgithub.ReviewHoldReleaseCommand, By: req.Actor,
				Person: true, At: decisionAnsweredAt(req), ID: req.SourceID,
				HoldHeadSHA: hold.HeadSHA, HeldSince: hold.RecordedAt,
			}
			released = true
		}
	}
	if released {
		c.info("automerge sweep: review verdict hold released by a person", "repo", displayRepo, "pr", number, "verdict", hold.Verdict, "verdict_head", hold.HeadSHA, "by", release.By)
		if c.recordReviewHoldRelease != nil {
			c.recordReviewHoldRelease(owner+"/"+repo, number, release)
		}
		c.recordReviewHoldReleaseDecision(displayRepo, owner, repo, number, pr.GetHead().GetSHA(), hold, release)
		return "", nil
	}
	c.info("automerge sweep held PR for a person: review verdict", "repo", displayRepo, "pr", number, "verdict", hold.Verdict, "verdict_head", hold.HeadSHA, "current_head", pr.GetHead().GetSHA())
	return reason, nil
}

// recordReviewHoldReleaseDecision records a trusted merger's `/hive approve`
// reply that released hold as their approval of headSHA (Source decision,
// Kind approve), the record a `/hive decision approve` leaves, so the review
// gate (mergeReviewGate) and the stage route (foldRecordedDecision) read the
// requires_human question on that head as answered, as they do for an
// APPROVED review (hivecommons/hive#21785). Before, the reply released the
// verdict hold only: the gate still held review-gate:requires-human and the
// stage stayed at 085. Only a reply posted after the holding verdict on
// headSHA itself counts, and an approving review needs no record (the gate
// reads reviews directly). A decision recorded on the head after the reply
// stands.
func (c *Engine) recordReviewHoldReleaseDecision(displayRepo, owner, repo string, number int, headSHA string, hold ReviewVerdictHold, release hgithub.ReviewHoldRelease) {
	head := strings.TrimSpace(headSHA)
	if c == nil || c.humanChangeRequests == nil || head == "" || release.Via != hgithub.ReviewHoldReleaseViaComment {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(hold.HeadSHA), head) || hold.RecordedAt.IsZero() || !release.At.After(hold.RecordedAt) {
		return
	}
	if trusted, configured := c.isTrustedMerger(release.By); !configured || !trusted {
		return
	}
	full := owner + "/" + repo
	if existing, ok := c.humanChangeRequests.For(full, number, head); ok && (existing.IsApproval() || existing.RecordedAt.After(release.At)) {
		return
	}
	req := review.HumanChangeRequest{
		Repo: full, Number: number, HeadSHA: head,
		Source: review.HumanChangeRequestSourceDecision, SourceID: release.ID,
		Actor: release.By, Body: workflowApprovalDecisionBody,
		Kind: review.HumanChangeRequestKindApprove, RecordedAt: release.At,
	}
	if err := c.humanChangeRequests.Record(req); err != nil {
		c.warn("automerge sweep: could not record the /hive approve release as the reviewer decision", "repo", displayRepo, "pr", number, "head", head, "by", release.By, "error", err)
		return
	}
	c.info("automerge sweep: /hive approve recorded as the answer to the reviewer's requires_human question", "repo", displayRepo, "pr", number, "head", head, "by", release.By)
	c.noteStageTrustedHumanApproval(owner, repo, number, head, release.By)
}

// contributorLaneReviewHoldRelease lets a trusted merger release a
// contributor-lane PR the review swarm holds for a person, the same way the
// self-authored sweep's reviewVerdictGate does: an approving review or a
// `/hive approve` reply posted after the holding verdict (#13085). Unlike the
// self-authored lane, the release must come from a trusted merger, because
// the PR author here is a contributor who could otherwise release their own
// PR. A release is recorded in the release ledger so the dashboard's
// your-turn decision drops the PR, and noted on the stage tracker so the
// stage label moves on. It returns the releaser's login.
func (c *Engine) contributorLaneReviewHoldRelease(ctx context.Context, displayRepo, owner, repo string, number int, headSHA string, verdict ContributorLaneVerdict) (string, bool) {
	if c == nil || c.reviewVerdictHold == nil || !verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true}) {
		return "", false
	}
	hold := c.reviewVerdictHold(owner+"/"+repo, number)
	if !hold.Held || hold.RecordedAt.IsZero() {
		return "", false
	}
	trusted := func(login string) bool {
		ok, configured := c.isTrustedMerger(login)
		return configured && ok
	}
	release, released, err := c.findReviewHoldRelease(ctx, owner, repo, number, hold, trusted)
	if err != nil {
		c.warn("contributor-lane could not read the PR's reviews and comments for a person's release", "repo", displayRepo, "pr", number, "error", err)
		return "", false
	}
	if !released {
		return "", false
	}
	c.info("contributor-lane review verdict hold released by a trusted merger", "repo", displayRepo, "pr", number, "verdict", hold.Verdict, "verdict_head", hold.HeadSHA, "by", release.By, "via", release.Via)
	if c.recordReviewHoldRelease != nil {
		c.recordReviewHoldRelease(owner+"/"+repo, number, release)
	}
	c.noteStageTrustedHumanApproval(owner, repo, number, headSHA, release.By)
	return release.By, true
}

// personReleasedReviewHold returns the first review or comment on the PR
// that releases hold, by hgithub.FindReviewHoldRelease: a person's approving
// review or `/hive approve` reply posted after the first blocking verdict on
// the content the hold's verdict judged.
func (c *Engine) personReleasedReviewHold(ctx context.Context, owner, repo string, number int, hold ReviewVerdictHold) (hgithub.ReviewHoldRelease, bool, error) {
	return c.findReviewHoldRelease(ctx, owner, repo, number, hold, nil)
}

func (c *Engine) findReviewHoldRelease(ctx context.Context, owner, repo string, number int, hold ReviewVerdictHold, releaser func(login string) bool) (hgithub.ReviewHoldRelease, bool, error) {
	ctx = hgithub.WithRESTCaller(ctx, "hive:automerge_sweep")
	return hgithub.FindReviewHoldRelease(ctx, c.gh, owner, repo, number, hold, c.isPersonLogin, releaser)
}

// isPersonLogin reports whether u is a person, not the App or another bot.
func (c *Engine) isPersonLogin(u *gh.User) bool {
	appLogin := ""
	if c.transport != nil {
		appLogin = c.transport.AppBotLogin()
	}
	return hgithub.IsPersonLogin(u, appLogin)
}

// decisionAnsweredAt is when the person gave the recorded decision: the
// comment's time when the sweep kept it (CommentedAt), else the sweep's
// recording time.
func decisionAnsweredAt(req review.HumanChangeRequest) time.Time {
	if !req.CommentedAt.IsZero() {
		return req.CommentedAt
	}
	return req.RecordedAt
}

// decisionAnswersHold reports whether the recorded decision releases hold:
// an approval given after the holding verdict was recorded. The hold fails
// closed on an unknown verdict time, and an instruction is a change request,
// not a release.
func decisionAnswersHold(req review.HumanChangeRequest, hold ReviewVerdictHold) bool {
	if !req.IsApproval() || hold.RecordedAt.IsZero() {
		return false
	}
	at := decisionAnsweredAt(req)
	return !at.IsZero() && at.After(hold.RecordedAt)
}
