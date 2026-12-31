package github

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// tryUnparkPullRequest answers the newest eligible `/hive …` command on a PR
// at stage/085-needs-decision or stage/070-fixing, and — since
// hivecommons/hive#29138 — a decision carrying a direction on any open PR
// whatever the stage labels say: a maintainer's `/hive note` is work to hand
// out, so the sweep routes it here instead of dropping it, and the normal
// rework and takeover rules apply. A PR is not
// an issue: there is no "What to reply" notice,
// because GitHub already gives a maintainer the two levers — an Approve
// review merges the head, a changes-requested review sends it back. What
// the sweep adds is the text path:
//
//   - `/hive decision approve <rationale>` records approval for the head;
//   - every recorded decision takes `needs-human` and the 085 label off, as
//     the dashboard's does (liftPRDecisionParkLabels); if `needs-human` will
//     not come off, nothing is recorded and the reply says so;
//   - other `/hive decision <text>` on a hive-authored PR is a changes_requested
//     review in comment form: the decision is recorded against the head and
//     the review planner kicks the author agent with <text> verbatim;
//   - the same holds for a contributor's (author/clanker) PR the hive
//     adopted in place and still owns (hiveOwnsAdoptedBranch): the hive
//     pushes that branch, so its own fixer takes the instruction and the
//     PR stays at 074 adopted-by-hive;
//   - a bare `/hive decision approve` on a PR the hive did not open is
//     recorded for the head the same way: an approval routes nothing to
//     the author, and on an owner's own PR GitHub refuses the Approve
//     review it stands in for;
//   - any other `/hive decision` on a PR the hive did not open gets one
//     reply naming the review-side equivalents, since the hive does not
//     push to it;
//   - `/hive approve` on a hive-authored PR also lifts a `needs-human` the
//     hive itself added and applies the reviewer hand-off transition
//     (`reviewer-passed` on, `reviewer-handoff` off), mirroring the issue
//     rule of hivecommons/hive#13075; a person's `needs-human` stays
//     (hivecommons/hive#13309);
//   - `/hive approve` and `/hive help` otherwise get a pointer.
//
// The row-action commands (hivecommons/hive#27697) round it out: `/hive
// note <text>` is parsed as `/hive decision <text>`, `/hive close [note]`
// closes the pull request on the same merger trust, and `/hive hold [note]`
// applies Hive's hold label before the merger-trust gate — a hold stops the
// lanes, it decides nothing.
//
// Eligibility is eligibleUnparkCommand's (human, repo write+, recent,
// unedited) plus the automerge lane's merger trust, so a text decision is
// never weaker than the review it stands in for. Prose is never acted on;
// on a PR with an open question it gets one reply naming the command form
// the hive reads (replyPRPlainDecisionComment, hivecommons/hive#26482).
//
// asked is set for a PR admitted without the 085 or 070 label because the
// review verdict on a head asks a person to decide (prOpenDecisionQuestion);
// zero for a PR admitted by its label. Such a PR reads only comments posted
// since the question was asked, so an answer to an earlier question never
// answers a later one, and takes the command only while the question's
// head is the live head and still unanswered. A decision given after the
// head moved past the question gets one reply saying so; anything else is
// ignored in silence like any PR the sweep does not read.
//
// A PR admitted by its label binds a recorded decision to the live head only
// when the command was posted at or after the hive first saw that head
// (SetHeadFirstSeen): an older command gets one reply asking for it again,
// and with no sighting on record the sweep records its own clock as the
// sighting, so that command gets the same reply. Only with no record wired
// is nothing recorded or posted. On both paths the PR's timeline is then
// read (prDecisionBranchMoved): a base change at or after the command, or a
// force-push that may have let the head leave and come back after it was
// first seen or asked about, gets the same kind of reply, and an unreadable
// timeline records nothing.
func (c *Client) tryUnparkPullRequest(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, asked prDecisionQuestion, opts IssueUnparkSweepOptions, result *IssueUnparkSweepResult) (bool, error) {
	number := issue.GetNumber()
	comments, err := c.unparkComments(ctx, owner, repo, issue, time.Time{})
	if err != nil {
		return false, err
	}
	if asked.head != "" && asked.at.After(cutoff) {
		cutoff = asked.at
	}
	answered := c.answeredUnparkCommentIDs(comments)
	// `/hive hold` is the row action Hold (hivecommons/hive#27697): it stops
	// the lanes rather than deciding anything, so it is answered whatever
	// the newest command is, and before the merger-trust gate below — a
	// person with write access is the same bar the dashboard's hold toggle
	// sets.
	if acted, err := c.answerPendingHold(ctx, displayRepo, owner, repo, issue, comments, answered, cutoff, false, false, result); acted || err != nil {
		return acted, err
	}
	candidate, command, err := c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, false, nil, false)
	if err != nil {
		return false, err
	}
	if candidate == nil || command.Kind == unparkCommandNone {
		// No command to answer: a plain comment from someone who may answer
		// the open question still gets one reply naming the exact form the
		// hive reads (hivecommons/hive#26482), before the restart reconcile.
		if replied, err := c.replyPRPlainDecisionComment(ctx, owner, repo, issue, comments, answered, cutoff, asked, opts, result); replied || err != nil {
			return replied, err
		}
		return c.reconcileAnsweredPRDecision(ctx, displayRepo, owner, repo, number, comments, opts)
	}
	actor := safeGetLogin(candidate.GetUser())
	if opts.TrustedMerger == nil || !opts.TrustedMerger(actor) {
		return false, nil
	}

	pr, resp, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("fetching pull request %s/%s#%d: %w", owner, repo, number, err)
	}
	if strings.EqualFold(pr.GetState(), "closed") {
		return false, nil
	}
	// `/hive close` is the row action Close (hivecommons/hive#27697): it
	// stands on the same merger trust every other PR command here needs,
	// like the superseded close below.
	if command.Kind == unparkCommandClose {
		return c.closePRByCommand(ctx, displayRepo, owner, repo, issue, candidate, command, opts, result)
	}
	head := ""
	if pr.GetHead() != nil {
		head = strings.TrimSpace(pr.GetHead().GetSHA())
	}
	// A superseded close stands on its own checks, not on the review's
	// question, so it is read before the question's head is.
	if closer, closeRequested := supersessionCloseDecision(command); closeRequested {
		reply, handled, err := c.closeSupersededPRDecision(ctx, displayRepo, owner, repo, pr, actor, closer)
		if err != nil {
			return false, err
		}
		if handled {
			if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
				return false, err
			}
			result.Replies++
			return true, nil
		}
	}
	// A reroute hands the follow-up work to another clanker
	// (hivecommons/hive#23077): it changes no branch and records no
	// decision against the head, so it is answered before the question's
	// head is read, like a superseded close.
	if to, reroute := rerouteDecision(command); reroute && opts.PRReroute != nil {
		reply := opts.PRReroute(ctx, owner+"/"+repo, number, actor, to)
		if c.logger != nil {
			c.logger.Info("pr decision: reroute requested", "repo", displayRepo, "pr", number, "actor", actor, "to", to, "comment_id", candidate.GetID())
		}
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}
	if asked.head != "" && !prDecisionOpenOn(opts, owner, repo, number, asked.head, head) {
		if command.Kind != unparkCommandDecision || head == "" || review.SameHeadSHA(asked.head, head) {
			return false, nil
		}
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderPRDecisionStaleQuestionReply(asked.head, head)); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}
	selfAuthored := c.isHiveAccount(pr.GetUser()) || labelPresent(issueLabelNames(pr.Labels), authorkind.Hive.Label())
	adopted := !selfAuthored && c.commentDecisionAdopted(ctx, owner, repo, number, head, pr)

	reply := ""
	// The author's own hive takes the direction, as with "Send back with a note".
	clanker := !selfAuthored && !adopted && c.prOpenedByClanker(issueLabelNames(pr.Labels), safeGetLogin(pr.GetUser()))
	recordsDecision := command.Kind == unparkCommandDecision && head != "" && (selfAuthored || adopted || clanker || prDecisionModeFor(command) == prDecisionApprove)
	if recordsDecision {
		// since is when the live head is known to have been the PR's head
		// before the command: the hive's first sighting of the head on a PR
		// admitted by its label; on the asked path (its head is the live
		// head, checked above) the earlier of that sighting and the
		// question's time, which is when the verdict was first recorded and
		// may be after the head was force-pushed away.
		since := asked.at
		if asked.head != "" {
			if seen := c.prDecisionHeadFirstSeen(opts, owner, repo, number, head, pr); !seen.IsZero() && (since.IsZero() || seen.Before(since)) {
				since = seen
			}
		}
		if asked.head == "" {
			// A PR admitted by its label reads the whole command window, so
			// the command may predate the head it would be recorded for. It
			// binds only to a head the hive had already seen when the
			// command was posted (SetHeadFirstSeen), never by the head
			// commit's date, which the pusher writes.
			seen := c.prDecisionHeadFirstSeen(opts, owner, repo, number, head, pr)
			if seen.IsZero() {
				// Fail closed: nothing recorded or posted; a later pass retries.
				if c.logger != nil {
					c.logger.Info("pr decision not recorded: no first sighting of the head yet", "repo", displayRepo, "pr", number, "head", head, "actor", actor, "comment_id", candidate.GetID())
				}
				return false, nil
			}
			if candidate.GetCreatedAt().Time.Before(seen) {
				if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderPRDecisionBeforeHeadReply(head)); err != nil {
					return false, err
				}
				result.Replies++
				return true, nil
			}
			since = seen
		}
		// Neither the sighting nor the question can tell a head that left
		// and came back, or a base that changed under it: both paths read
		// the branch's history on the PR's timeline (prDecisionBranchMoved).
		moved, err := c.prDecisionBranchMoved(ctx, opts, owner, repo, number, head, pr, since, candidate.GetCreatedAt().Time)
		if err != nil {
			// Fail closed: nothing recorded or posted; a later pass retries.
			return false, fmt.Errorf("`/hive decision` on %s/%s#%d by %s not recorded: %w", owner, repo, number, actor, err)
		}
		if moved.unknown {
			if c.logger != nil {
				c.logger.Info("pr decision not recorded: no sighting of the head since the latest force-push", "repo", displayRepo, "pr", number, "head", head, "actor", actor, "comment_id", candidate.GetID())
			}
			return false, nil
		}
		if moved.reply != "" {
			if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), moved.reply); err != nil {
				return false, err
			}
			result.Replies++
			return true, nil
		}
	}
	switch {
	case recordsDecision:
		mode := prDecisionModeFor(command)
		req := review.HumanChangeRequest{
			Repo:     owner + "/" + repo,
			Number:   number,
			HeadSHA:  head,
			Source:   review.HumanChangeRequestSourceDecision,
			SourceID: candidate.GetID(),
			Actor:    actor,
			Body:     command.DecisionText(),
			URL:      candidate.GetHTMLURL(),
			Kind:     mode.kind(),
			// When the person typed it, which a hold that started in
			// between compares against (RecordedAt is the sweep's time).
			CommentedAt: candidate.GetCreatedAt().Time,
		}
		if opts.HumanChangeRequests == nil {
			return false, fmt.Errorf("no human change request store; `/hive decision` on %s/%s#%d by @%s cannot be routed", owner, repo, number, actor)
		}
		// Record before replying: a reply without a record would tell the
		// maintainer the fix is coming when nothing is queued.
		if err := opts.HumanChangeRequests.Record(req); err != nil {
			return false, fmt.Errorf("recording `/hive decision` on %s/%s#%d: %w", owner, repo, number, err)
		}
		// The merge lanes skip a PR wearing needs-human whatever is recorded
		// for its head, so the decision counts only once the label is off
		// (hivecommons/hive#26560). Lifted after the record, so a restart in
		// between leaves the command unanswered and the next pass redoes both.
		lifted, failed, liftErr := c.liftPRDecisionParkLabels(ctx, req.Repo, number, head, issueLabelNames(pr.Labels))
		if slices.Contains(failed, issueNeedsHumanLabel) {
			if c.logger != nil {
				c.logger.Error("pr decision not applied: needs-human could not be removed", "repo", displayRepo, "pr", number, "head", head, "mode", string(mode), "actor", actor, "comment_id", candidate.GetID(), "error", liftErr)
			}
			if err := opts.HumanChangeRequests.Forget(req.Repo, number, req.Source, req.SourceID); err != nil {
				return false, fmt.Errorf("withdrawing the unapplied `/hive decision` on %s/%s#%d: %w", owner, repo, number, err)
			}
			if _, deferred := githubDeferral(liftErr); deferred || isRetryableGitHubError(liftErr) {
				// GitHub will take the write later: the command stays
				// unanswered and the next pass applies it.
				return false, fmt.Errorf("applying `/hive decision` on %s/%s#%d: %w", owner, repo, number, liftErr)
			}
			if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderPRDecisionNotAppliedReply(head, mode, liftErr)); err != nil {
				return false, err
			}
			result.Replies++
			return true, nil
		}
		event := PullRequestDecisionEvent{Repo: displayRepo, Number: number, HeadSHA: head, Actor: actor, Decision: req.Body, Mode: string(mode), CommentURL: candidate.GetHTMLURL(), AdoptedInPlace: adopted, ParkLabelsLifted: len(lifted)}
		if clanker && mode == prDecisionChangesRequested {
			event.ToContributor = safeGetLogin(pr.GetUser())
		}
		result.PRDecisions = append(result.PRDecisions, event)
		if opts.PRAudit != nil {
			opts.PRAudit(event)
		}
		stage := c.applyPRDecisionStage(ctx, owner, repo, number, head, actor, mode, selfAuthored, adopted)
		c.logPRDecision(displayRepo, number, head, actor, mode, stage, false)
		reply = renderPRDecisionReply(actor, head, mode)
		if adopted && mode == prDecisionChangesRequested {
			reply = renderPRDecisionAdoptedReply(actor, head, req.Body)
		}
		if clanker && mode == prDecisionChangesRequested {
			reply = renderPRDecisionToContributorHiveReply(actor, head, safeGetLogin(pr.GetUser()), req.Body)
		}
		if mode == prDecisionApprove && prMergeableStateDirty(pr) {
			// The approval overrides the swarm's reject / changes_requested
			// on the head (hivecommons/hive#22430), so the reply's merge
			// path promise is true; a conflicting base is the one thing it
			// still names.
			reply += renderPRDecisionApprovedConflictNote()
		}
	case command.Kind == unparkCommandDecision && selfAuthored:
		reply = renderPRDecisionNoHeadReply()
	case command.Kind == unparkCommandDecision:
		reply = renderPRDecisionNotHiveAuthoredReply(head, strings.EqualFold(actor, safeGetLogin(pr.GetUser())))
	case command.Kind == unparkCommandApprove && selfAuthored:
		release, err := c.releaseHiveNeedsHumanOnPR(ctx, owner, repo, number, issueLabelNames(pr.Labels))
		if err != nil {
			return false, err
		}
		reply = renderPRApproveReply(head, release)
	case command.Kind == unparkCommandApprove:
		reply = renderPRApproveReply(head, prNeedsHumanRelease{present: c.hasNeedsHumanLabel(issueLabelNames(pr.Labels)), notHiveAuthored: true})
	default:
		reply = renderPRHelpReplyFor(selfAuthored, adopted, head)
	}
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	if !recordsDecision {
		result.Replies++
	}
	return true, nil
}

// prDecisionQuestion is the question a review verdict asks a person on a
// PR: the head it was asked on and when the verdict was first recorded.
type prDecisionQuestion struct {
	head string
	at   time.Time
}

// prOpenDecisionQuestion is the question the review verdict asks a person on
// owner/repo#number with no answer recorded for its head yet
// (opts.PRDecisionAsked over the verdicts, review.DecisionAnswerFor over
// the decision store, the reads the stage engine folds into its 085), or a
// zero question when nothing is asked. It reads no GitHub data, so a PR
// whose stage label is not 085 or 070 costs the sweep nothing unless the
// hive is asking about it.
func prOpenDecisionQuestion(opts IssueUnparkSweepOptions, owner, repo string, number int) prDecisionQuestion {
	if opts.PRDecisionAsked == nil {
		return prDecisionQuestion{}
	}
	head, at, ok := opts.PRDecisionAsked(owner+"/"+repo, number)
	head = strings.TrimSpace(head)
	if !ok || head == "" {
		return prDecisionQuestion{}
	}
	if _, answered := review.DecisionAnswerFor(opts.HumanChangeRequests, owner+"/"+repo, number, head); answered {
		return prDecisionQuestion{}
	}
	return prDecisionQuestion{head: head, at: at}
}

// prDecisionOpenOn reports whether the question asked on askedHead is open
// on liveHead, the PR's head now: the verdict is for that head and no
// answer is recorded against it. A verdict for an older head asks nothing
// of the head a person would be approving.
func prDecisionOpenOn(opts IssueUnparkSweepOptions, owner, repo string, number int, askedHead, liveHead string) bool {
	if liveHead == "" || !review.SameHeadSHA(askedHead, liveHead) {
		return false
	}
	_, answered := review.DecisionAnswerFor(opts.HumanChangeRequests, owner+"/"+repo, number, liveHead)
	return !answered
}

// replyPRPlainDecisionComment answers a plain comment left on a PR the sweep
// reads for an open review question (hivecommons/hive#26482): only a
// `/hive decision` reply or a GitHub review is recorded as the answer, and a
// plain comment used to be ignored in silence, so the person who answered in
// prose never learned the question was still open — the tracker showed the
// same question for hours. The newest eligible plain comment posted after
// the question gets ONE marker reply naming the exact form; nothing is
// recorded, and the marker keeps the reply from repeating. Once that newest
// eligible comment has its reply, the sweep stops there: it does not walk
// back through older plain comments one reply per sweep
// (hivecommons/hive#26899), though a plain comment newer than the answered
// one still gets its own reply.
//
// Eligibility is the decision path's own bar: a person other than the hive
// (isHumanAuthor) who is a trusted merger with write access or above, the
// person the question was addressed to. Comments carrying a command shape
// (any first-line slash, quote or fence) are not plain answers and stay
// silent; cutoff already starts at the question's ask time on the asked
// path, so an answer to an earlier question never triggers the reply.
func (c *Client) replyPRPlainDecisionComment(ctx context.Context, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, answered map[int64]bool, cutoff time.Time, asked prDecisionQuestion, opts IssueUnparkSweepOptions, result *IssueUnparkSweepResult) (bool, error) {
	if opts.TrustedMerger == nil {
		return false, nil
	}
	// Only a PR with an open question: the asked path (a review verdict
	// asking a person to decide on the head) or the 085 park label. A PR at
	// 070 (the general fixing stage: red checks, requested changes, a
	// conflict) is admitted only when the verdict still asks a question on
	// it, as on a conflicting head the question was re-staged to; the label
	// alone says nothing about a question, so a plain fixing PR stays silent.
	labels := issueLabelNames(issue.Labels)
	if asked.head == "" && !labelPresent(labels, PRNeedsDecisionStageLabel) && labelPresent(labels, stagelabels.Fixing.Label()) {
		asked = prOpenDecisionQuestion(opts, owner, repo, issue.GetNumber())
		if asked.head != "" && asked.at.After(cutoff) {
			cutoff = asked.at
		}
	}
	if asked.head == "" && !labelPresent(labels, PRNeedsDecisionStageLabel) {
		return false, nil
	}
	selfAuthored := c.isHiveAccount(issue.GetUser()) || labelPresent(labels, authorkind.Hive.Label())
	checked := 0
	for i := len(comments) - 1; i >= 0 && checked < unparkCandidateLimit; i-- {
		cm := comments[i]
		if cm == nil || cm.GetID() <= 0 {
			continue
		}
		created := cm.GetCreatedAt().Time
		if created.Before(cutoff) {
			continue
		}
		if line := firstNonEmptyLine(cm.GetBody()); line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") || strings.HasPrefix(line, "/") {
			// A command shape (parsed or not) is not a plain answer.
			continue
		}
		if _, isCommand := parseUnparkCommand(cm.GetBody()); isCommand {
			continue
		}
		if !c.isHumanAuthor(cm.GetUser()) || isHiveSelfDecisionComment(cm.GetBody()) {
			continue
		}
		if answered[cm.GetID()] {
			// The newest eligible plain comment already has its marker
			// reply: stop, instead of falling through to older comments
			// one sweep at a time (hivecommons/hive#26899). A newer plain
			// comment was replied to above, before this is reached.
			return false, nil
		}
		if cm.GetUpdatedAt().Time.After(created) {
			// An edited comment is not a plain answer.
			continue
		}
		checked++
		actor := safeGetLogin(cm.GetUser())
		if !opts.TrustedMerger(actor) {
			continue
		}
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, actor, false)
		if err != nil {
			return false, err
		}
		if !allowed {
			continue
		}
		if err := c.postUnparkReply(ctx, owner, repo, issue.GetNumber(), cm.GetID(), renderPRPlainDecisionCommentReply(asked.head, selfAuthored)); err != nil {
			return false, err
		}
		result.Replies++
		if c.logger != nil {
			c.logger.Info("pr decision: plain comment answered with the command form", "repo", owner+"/"+repo, "pr", issue.GetNumber(), "actor", actor, "comment_id", cm.GetID())
		}
		return true, nil
	}
	return false, nil
}

// renderPRPlainDecisionCommentReply is replyPRPlainDecisionComment's reply:
// the exact forms the hive reads as the answer to the question a PR is
// parked on. It carries no recorded-decision wording or head marker, so
// reconcileAnsweredPRDecision never re-records it.
func renderPRPlainDecisionCommentReply(askedHead string, selfAuthored bool) string {
	var b strings.Builder
	if strings.TrimSpace(askedHead) != "" {
		fmt.Fprintf(&b, "A plain comment is not read as the answer to the review question this PR is parked on (asked on %s).", prHeadRef(askedHead))
	} else {
		b.WriteString("A plain comment is not read as the answer to the question this PR is parked on.")
	}
	b.WriteString(" To answer, reply `/hive decision approve <why>` to approve the head")
	if selfAuthored {
		b.WriteString(", or `/hive note <your instructions>` to send the work back with your direction")
	}
	b.WriteString(". A GitHub **Approve** or **changes requested** review on the head is read as the answer too. If the park came from something else, its own comment on this PR names the remedy.")
	fmt.Fprintf(&b, " See <%s>.", maintainerCommandsDocURL)
	return b.String()
}

// isHiveSelfDecisionComment reports a `/hive decision` the hive itself
// wrote as the owner's delegate (pkg/delegatedecision.CommentBody stamps
// the marker). Whoever's login it was posted under — the App, a PAT, the
// owner's own token — it is the hive recording its decision, never a
// reviewer asking for changes; reading it as one made the delegate block
// the very PR it meant to advance (hivecommons/hive#14822: every sweep
// `contributor-lane:changes-requested` on the PR carrying the fix).
func isHiveSelfDecisionComment(body string) bool {
	return delegatedecision.IsDelegatedComment(body)
}

// ReconcileSelfDecisionChangeRequests is the reconcile pass behind the
// guard above (run at the start of every un-park sweep; idempotent, so
// after the first pass it finds nothing): a changes_requested recorded from a `/hive decision`
// comment the hive itself posted (the delegate's marker in the body, or
// the hive's own login as actor) predates the guard and still blocks the
// head it was meant to advance. It is dismissed with a log line naming the
// PR and head; a store without Dismiss is left alone. Returns what came
// off.
func (c *Client) ReconcileSelfDecisionChangeRequests(store review.HumanChangeRequestStore) []review.HumanChangeRequest {
	d, ok := store.(review.HumanChangeRequestDismisser)
	if !ok || d == nil {
		return nil
	}
	removed := d.Dismiss(func(r review.HumanChangeRequest) bool {
		if r.Source != review.HumanChangeRequestSourceDecision || r.Kind == review.HumanChangeRequestKindApprove {
			return false
		}
		return isHiveSelfDecisionComment(r.Body) || (c != nil && c.IsHiveAuthorLogin(r.Actor))
	})
	if c != nil && c.logger != nil {
		for _, r := range removed {
			c.logger.Info("dismissed self-inflicted changes_requested: source comment is hive's own /hive decision",
				"repo", r.Repo, "number", r.Number, "head", r.HeadSHA, "actor", r.Actor, "comment_id", r.SourceID)
		}
	}
	return removed
}

// prDecisionMode is what a `/hive decision` on a PR asks for.
type prDecisionMode string

const (
	// prDecisionChangesRequested: the decision carries an instruction; the
	// PR goes to fixing and the author agent follows it verbatim.
	prDecisionChangesRequested prDecisionMode = "changes_requested"
	// prDecisionApprove: `/hive decision approve` with optional rationale; the owner answered
	// the swarm's question with "yes" and the merge path takes over.
	prDecisionApprove prDecisionMode = "approve"
)

func (m prDecisionMode) kind() string {
	if m == prDecisionApprove {
		return review.HumanChangeRequestKindApprove
	}
	return review.HumanChangeRequestKindChanges
}

func prDecisionModeFor(cmd unparkCommand) prDecisionMode {
	if cmd.Approval() {
		return prDecisionApprove
	}
	return prDecisionChangesRequested
}

// ParseTypedDecisionApproval reads body as a person's typed
// `/hive decision approve` of a PR head by the rule this sweep records an
// approval with: parseUnparkCommand reads a `/hive decision` on the
// comment's first line (never a quoted or fenced one), prDecisionModeFor
// classifies it as an approval, and the comment is not one the hive's
// delegate wrote (isHiveSelfDecisionComment). A rationale may follow the
// approval word on the same line or on later lines, as the PR reply options
// teach (`/hive decision approve <why>`). The approval word must be
// `approve` itself, trailing punctuation aside: the sweep's other approving
// words (`approved`, `lgtm`, a bare `yes`) do not count here, so a merge
// gate reading this never accepts a comment the sweep would not record as
// an approval. It returns the decision text the sweep records for the
// comment (unparkCommand.DecisionText), so a gate that records the same
// comment writes the same body.
func ParseTypedDecisionApproval(body string) (string, bool) {
	if isHiveSelfDecisionComment(body) {
		return "", false
	}
	cmd, ok := parseUnparkCommand(body)
	if !ok || cmd.Kind != unparkCommandDecision || prDecisionModeFor(cmd) != prDecisionApprove {
		return "", false
	}
	text := cmd.DecisionText()
	words := strings.Fields(text)
	if len(words) == 0 || !strings.EqualFold(strings.TrimRight(words[0], decisionApprovalWordPunct), string(prDecisionApprove)) {
		return "", false
	}
	return text, true
}

// prDecisionHeadMarker tags the reply with the exact head the decision was
// recorded for, so a restart that lost the store can rebuild the record
// from the comment thread alone (reconcileAnsweredPRDecision).
const prDecisionHeadMarker = "<!-- hive:decision-head "

func prDecisionHeadMarkerLine(head string, mode prDecisionMode) string {
	return fmt.Sprintf("%s%s mode=%s -->", prDecisionHeadMarker, strings.TrimSpace(head), mode)
}

// parsePRDecisionHeadMarker reads the head and mode a recorded-decision reply
// was posted for. Replies from before the marker existed carry only the
// 7-character head in prose ("head `3b4a2b5`"); those are matched by prefix
// against the live head, with the mode read from the prose.
func parsePRDecisionHeadMarker(reply, liveHead string) (prDecisionMode, bool) {
	liveHead = strings.TrimSpace(liveHead)
	if liveHead == "" {
		return "", false
	}
	if idx := strings.Index(reply, prDecisionHeadMarker); idx >= 0 {
		rest := reply[idx+len(prDecisionHeadMarker):]
		if end := strings.Index(rest, "-->"); end >= 0 {
			rest = rest[:end]
		}
		fields := strings.Fields(rest)
		if len(fields) < 1 || !strings.EqualFold(fields[0], liveHead) {
			return "", false
		}
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "mode=") {
				if m := prDecisionMode(strings.TrimPrefix(f, "mode=")); m == prDecisionApprove {
					return prDecisionApprove, true
				}
			}
		}
		return prDecisionChangesRequested, true
	}
	if !strings.Contains(reply, "Decision recorded by @") && !strings.Contains(reply, "Approval recorded by @") {
		return "", false
	}
	short := liveHead
	if len(short) > 7 {
		short = short[:7]
	}
	if !strings.Contains(reply, "head `"+short+"`") {
		return "", false
	}
	if strings.Contains(reply, "Approval recorded by @") {
		return prDecisionApprove, true
	}
	return prDecisionChangesRequested, true
}

// reconcileAnsweredPRDecision is the restart path (hivecommons/hive#14679).
// The reply marker says the newest `/hive decision` on this PR was already
// acknowledged, so it is never answered twice — but the acknowledgement is
// only the promise; the record that moves the PR and kicks the fix lives in
// the change-request store. If that record is missing for the live head
// (lost data dir, a crash between record and persist, an older build that
// recorded a different head) the decision is re-recorded from the thread,
// silently, and the stage re-applied. A clanker's PR the hive did not adopt
// is re-recorded with the same routing the live path gives it
// (tryUnparkPullRequest): the instruction is the contributor's hive's to
// push, so the stage fact carries neither self-authorship nor an adoption.
// Without that, the marker-carrying reply the live path posts
// (renderPRDecisionToContributorHiveReply) kept the command answered while
// the record that routes the fix was never rebuilt, and the maintainer's
// instruction was silently lost with the park labels already lifted. A
// decision answered for an older head is left alone: the author already
// pushed past it.
func (c *Client) reconcileAnsweredPRDecision(ctx context.Context, displayRepo, owner, repo string, number int, comments []*gh.IssueComment, opts IssueUnparkSweepOptions) (bool, error) {
	if opts.HumanChangeRequests == nil || opts.TrustedMerger == nil {
		return false, nil
	}
	replies := c.unparkRepliesByCommentID(comments)
	var decision *gh.IssueComment
	var cmd unparkCommand
	for i := len(comments) - 1; i >= 0; i-- {
		cm := comments[i]
		if cm == nil || replies[cm.GetID()] == nil || !c.isHumanAuthor(cm.GetUser()) || isHiveSelfDecisionComment(cm.GetBody()) {
			continue
		}
		parsed, ok := parseUnparkCommand(cm.GetBody())
		if !ok {
			continue
		}
		if parsed.Kind != unparkCommandDecision {
			if isUnparkWatermarkCommand(cm.GetBody()) {
				return false, nil
			}
			continue
		}
		if !opts.TrustedMerger(safeGetLogin(cm.GetUser())) {
			continue
		}
		decision, cmd = cm, parsed
		break
	}
	if decision == nil {
		return false, nil
	}
	// Already recorded with the text as it reads now: nothing to repair. A
	// record whose body differs (an older build kept only the first line,
	// hivecommons/hive#14628) is re-recorded below so the planner and the
	// lane see the instruction the person actually gave.
	if store, ok := opts.HumanChangeRequests.(interface {
		Lookup(repo string, number int, source string, sourceID int64) (review.HumanChangeRequest, bool)
	}); ok {
		if existing, found := store.Lookup(owner+"/"+repo, number, review.HumanChangeRequestSourceDecision, decision.GetID()); found && existing.Body == cmd.DecisionText() {
			return false, nil
		}
	}
	pr, resp, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("fetching pull request %s/%s#%d: %w", owner, repo, number, err)
	}
	if strings.EqualFold(pr.GetState(), "closed") || pr.GetHead() == nil {
		return false, nil
	}
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	if head == "" {
		return false, nil
	}
	mode, ok := parsePRDecisionHeadMarker(replies[decision.GetID()].GetBody(), head)
	if !ok {
		return false, nil
	}
	if existing, found := opts.HumanChangeRequests.For(owner+"/"+repo, number, head); found && existing.Source == review.HumanChangeRequestSourceDecision && existing.SourceID == decision.GetID() && existing.Body == cmd.DecisionText() && existing.Kind == mode.kind() {
		return false, nil
	}
	selfAuthored := c.isHiveAccount(pr.GetUser()) || labelPresent(issueLabelNames(pr.Labels), authorkind.Hive.Label())
	adopted := !selfAuthored && c.commentDecisionAdopted(ctx, owner, repo, number, head, pr)
	// The author's own hive takes the direction, exactly as the live path
	// records it: a clanker's PR the hive did not adopt is re-recorded too,
	// with the ToContributor semantics (no self-authorship, no adoption in
	// the stage fact), so the instruction reaches the contributor's hive.
	clanker := !selfAuthored && !adopted && c.prOpenedByClanker(issueLabelNames(pr.Labels), safeGetLogin(pr.GetUser()))
	if !selfAuthored && !adopted && !clanker {
		return false, nil
	}
	actor := safeGetLogin(decision.GetUser())
	req := review.HumanChangeRequest{
		Repo:       owner + "/" + repo,
		Number:     number,
		HeadSHA:    head,
		Source:     review.HumanChangeRequestSourceDecision,
		SourceID:   decision.GetID(),
		Actor:      actor,
		Body:       cmd.DecisionText(),
		URL:        decision.GetHTMLURL(),
		Kind:       mode.kind(),
		RecordedAt: replies[decision.GetID()].GetCreatedAt().Time,
	}
	if err := opts.HumanChangeRequests.Record(req); err != nil {
		return false, fmt.Errorf("re-recording `/hive decision` on %s/%s#%d: %w", owner, repo, number, err)
	}
	stage := c.applyPRDecisionStage(ctx, owner, repo, number, head, actor, mode, selfAuthored, adopted)
	c.logPRDecision(displayRepo, number, head, actor, mode, stage, true)
	return true, nil
}

// commentDecisionAdopted is hiveOwnsAdoptedBranch for a `/hive decision`
// comment on a PR the hive did not open: a contributor's (author/clanker)
// PR the hive adopted in place and owns.
func (c *Client) commentDecisionAdopted(ctx context.Context, owner, repo string, number int, head string, pr *gh.PullRequest) bool {
	return c.prAuthorKind(issueLabelNames(pr.Labels)) == authorkind.Clanker && c.hiveOwnsAdoptedBranch(ctx, owner, repo, number, head, pr)
}

// unparkRepliesByCommentID maps each answered command's comment ID to the
// hive's reply that answered it.
func (c *Client) unparkRepliesByCommentID(comments []*gh.IssueComment) map[int64]*gh.IssueComment {
	out := map[int64]*gh.IssueComment{}
	for _, cm := range comments {
		if cm == nil || !c.markerAuthorTrusted(cm.GetUser()) {
			continue
		}
		body := cm.GetBody()
		idx := strings.Index(body, unparkReplyMarkerPrefix)
		if idx < 0 {
			continue
		}
		rest := body[idx+len(unparkReplyMarkerPrefix):]
		end := strings.Index(rest, " ")
		if end < 0 {
			continue
		}
		var id int64
		if _, err := fmt.Sscanf(rest[:end], "%d", &id); err == nil && id > 0 {
			out[id] = cm
		}
	}
	return out
}

// applyPRDecisionStage submits the decision to the stage engine so the park
// lifts now rather than on the next sweep. A failed write is not fatal: the
// record stands in the store, and the lanes derive the same stage from it
// on their next pass. It returns the stage written, or "" when none was.
// adoptedInPlace (hiveOwnsAdoptedBranch) keeps an instruction on a PR the
// hive adopted in place at 074, its fixer's, instead of the author's 072.
func (c *Client) applyPRDecisionStage(ctx context.Context, owner, repo string, number int, head, actor string, mode prDecisionMode, selfAuthored, adoptedInPlace bool) string {
	sink := c.StageFacts()
	if sink == nil {
		return ""
	}
	tr, err := sink.PRDecided(ctx, c.PRStageRef(owner+"/"+repo, number), stageengine.PRDecisionFact{
		Head:           head,
		By:             actor,
		Instruction:    mode == prDecisionChangesRequested,
		SelfAuthored:   selfAuthored,
		AdoptedInPlace: adoptedInPlace,
	})
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("decision: stage write deferred to next sweep", "repo", owner+"/"+repo, "pr", number, "head", head, "error", err)
		}
		return ""
	}
	if tr.To == stagelabels.None {
		return ""
	}
	return tr.To.Label()
}

func (c *Client) logPRDecision(displayRepo string, number int, head, actor string, mode prDecisionMode, stage string, reconciled bool) {
	if c.logger == nil {
		return
	}
	stageText := stage
	if stageText == "" {
		stageText = "next-sweep"
	}
	c.logger.Info(fmt.Sprintf("decision: unpark pr=%d head=%s mode=%s by=%s → stage=%s", number, prShortHead(head), mode, actor, stageText),
		"repo", displayRepo, "pr", number, "head", head, "mode", string(mode), "by", actor, "stage", stage, "reconciled", reconciled)
}

func prShortHead(head string) string {
	head = strings.TrimSpace(head)
	if len(head) > 7 {
		return head[:7]
	}
	return head
}

func prHeadRef(head string) string {
	head = strings.TrimSpace(head)
	if head == "" {
		return "the current head"
	}
	if len(head) > 7 {
		head = head[:7]
	}
	return "head `" + head + "`"
}

func renderPRDecisionReply(actor, head string, mode prDecisionMode) string {
	if mode == prDecisionApprove {
		return renderPRDecisionApprovedReply(actor, head)
	}
	return renderPRDecisionRecordedReply(actor, head)
}

func renderPRDecisionRecordedReply(actor, head string) string {
	return fmt.Sprintf("%s\nDecision recorded by @%s for %s. The hive is treating it as a *changes requested* review: this PR moves to the fixing stage and the author agent pushes a new head following your instruction verbatim. The review swarm then re-reviews that head; if it approves, the PR comes back for your merge approval. If you meant merge it as it is, reply `/hive decision approve <reason>` instead.",
		prDecisionHeadMarkerLine(head, prDecisionChangesRequested), actor, prHeadRef(head))
}

// renderPRDecisionToContributorHiveReply is the reply for a direction
// recorded on a contributor's clanker PR: the fix is the contributor's
// hive's to push, not the hive's own author agent's (hivecommons/hive#15159).
func renderPRDecisionToContributorHiveReply(actor, head, author, decision string) string {
	who := "the contributor's hive"
	if a := strings.TrimPrefix(strings.TrimSpace(author), "@"); a != "" {
		who = "@" + a + "'s hive"
	}
	body := fmt.Sprintf("%s\nDirection recorded by @%s for %s. This PR was opened by %s, so the hive treats it as a *changes requested* review on that head: the PR is returned to the contributor and %s is nudged with the instruction below verbatim. When a new head is pushed the review swarm re-reviews it; if it approves, the PR comes back for your merge approval.",
		prDecisionHeadMarkerLine(head, prDecisionChangesRequested), actor, prHeadRef(head), who, who)
	if d := strings.TrimSpace(decision); d != "" {
		body += "\n\n> " + strings.ReplaceAll(d, "\n", "\n> ")
	}
	return body
}

// renderPRDecisionAdoptedReply is the reply for a direction recorded on a
// contributor's PR the hive adopted in place and still owns
// (hiveOwnsAdoptedBranch): the hive pushes that branch now, so its own
// fixer takes the instruction and the contributor is neither named nor
// asked (projectbluefin/utah-packages#1309).
func renderPRDecisionAdoptedReply(actor, head, decision string) string {
	body := fmt.Sprintf("%s\nDirection recorded by @%s for %s. The hive adopted this PR in place and pushes its branch, so it treats your direction as a *changes requested* review on that head: the PR stays adopted by the hive and the hive's own fixer pushes a new head following the instruction below verbatim. Nothing is asked of the PR's author. The review swarm then re-reviews that head; if it approves, the PR comes back for your merge approval.",
		prDecisionHeadMarkerLine(head, prDecisionChangesRequested), actor, prHeadRef(head))
	if d := strings.TrimSpace(decision); d != "" {
		body += "\n\n> " + strings.ReplaceAll(d, "\n", "\n> ")
	}
	return body
}

// renderPRDecisionUnattendedReply is the reply for a direction the hive
// recorded with nobody asking: a step it may take by itself instead of parking
// the pull request for its owner. It carries the head marker every recorded
// direction carries, names the hive as the one that decided, and mentions
// nobody: the hive's ID is not a login, and the author of a contributor's pull
// request is told by the nudge, not by this reply.
func renderPRDecisionUnattendedReply(head, author, decision string, selfAuthored, adoptedInPlace bool) string {
	who := "the author agent pushes a new head following the instruction below"
	switch {
	case adoptedInPlace:
		who = "the hive adopted this PR in place, so its own fixer pushes a new head following the instruction below, and nothing is asked of the PR's author"
	case !selfAuthored:
		whose := "the contributor's hive"
		if a := strings.TrimPrefix(strings.TrimSpace(author), "@"); a != "" {
			whose = a + "'s hive"
		}
		who = "the PR is returned to the contributor and " + whose + " is nudged with the instruction below"
	}
	body := fmt.Sprintf("%s\nDirection recorded by the hive for %s. Nobody was asked: the hive may take this step by itself, and it is treated as a *changes requested* review on that head: %s. The review swarm then re-reviews the new head. A maintainer who wants something else replies `/hive decision <instruction>`, or `/hive decision approve <reason>` to take the head as it is.",
		prDecisionHeadMarkerLine(head, prDecisionChangesRequested), prHeadRef(head), who)
	if d := strings.TrimSpace(decision); d != "" {
		body += "\n\n> " + strings.ReplaceAll(d, "\n", "\n> ")
	}
	return body + "\n\n_Recorded by the hive itself, not from the dashboard._"
}

func renderPRDecisionApprovedReply(actor, head string) string {
	return fmt.Sprintf("%s\nApproval recorded by @%s for %s. The hive is treating it as your answer to the review swarm's question: nothing is sent back to the author, and the PR follows the merge path on the next pass (merged when the merge gates pass, or handed to you at the ready-for-merge stage where a person has to press the button).",
		prDecisionHeadMarkerLine(head, prDecisionApprove), actor, prHeadRef(head))
}

// renderPRDecisionNotAppliedReply answers a `/hive decision` the hive could
// not carry out because `needs-human` would not come off. It carries no
// recorded-decision wording or head marker, so reconcileAnsweredPRDecision
// never re-records it.
func renderPRDecisionNotAppliedReply(head string, mode prDecisionMode, cause error) string {
	what := "Decision"
	if mode == prDecisionApprove {
		what = "Approval"
	}
	return fmt.Sprintf("%s NOT applied to %s: the hive could not remove the `%s` label (%s), and no lane moves a PR that wears it. Nothing was recorded and the PR stays parked. Remove `%s` by hand, then post the command again.",
		what, prHeadRef(head), issueNeedsHumanLabel, securityAdvisoryErrorText(cause), issueNeedsHumanLabel)
}

// renderPRDecisionApprovedConflictNote ends the approval reply on a PR that
// conflicts with its base branch: the approval is kept for the head, but
// nothing merges a conflicting head, so the person learns why the PR does
// not move instead of waiting on a merge path that cannot start.
func renderPRDecisionApprovedConflictNote() string {
	return "\n\nThis PR conflicts with its base branch, so it cannot merge yet. The approval is kept for this head; resolving the conflict pushes a new head, which is reviewed again and may ask for your decision again."
}

// prDecisionHeadFirstSeen is when the hive first saw head as the PR's head
// (SetHeadFirstSeen), offering as the sighting the later of the sweep's
// clock and the PR's updated_at, both no earlier than the push that made
// the head. Zero when nothing is wired or nothing is on record.
func (c *Client) prDecisionHeadFirstSeen(opts IssueUnparkSweepOptions, owner, repo string, number int, head string, pr *gh.PullRequest) time.Time {
	if c == nil || c.headFirstSeen == nil || strings.TrimSpace(head) == "" {
		return time.Time{}
	}
	candidate := time.Now()
	if opts.Now != nil {
		candidate = opts.Now()
	}
	if updated := pr.GetUpdatedAt().Time; updated.After(candidate) {
		candidate = updated
	}
	return c.headFirstSeen(owner+"/"+repo, number, head, candidate)
}

// renderPRDecisionBeforeHeadReply answers a `/hive decision` posted before
// the hive first saw the PR's current head. It never carries the
// recorded-decision wording or head marker, so reconcileAnsweredPRDecision
// never re-records it.
func renderPRDecisionBeforeHeadReply(liveHead string) string {
	return fmt.Sprintf("Nothing was recorded: this decision was posted before the hive first saw this PR's %s, so it does not apply to it. That includes a decision typed in the minutes between a push and the hive's next look at the PR. If it still stands, post it again and it is recorded for %s.",
		prHeadRef(liveHead), prHeadRef(liveHead))
}

// prDecisionClockSkew is how far apart the hive's clock (a head's first
// sighting) and GitHub's (a timeline event) are allowed to be. A force-push
// within it of the sighting is read as after the sighting, which only ever
// asks for a decision again, never binds one.
const prDecisionClockSkew = 5 * time.Minute

// prBranchEvents is what the PR's timeline says about its branches: the
// newest `head_ref_force_pushed` (its time and the commit it produced) and
// the newest base change (`base_ref_changed` or `base_ref_force_pushed`).
// Times are GitHub's own; commit dates are never read, since the pusher
// writes them.
type prBranchEvents struct {
	forcePushAt     time.Time
	forcePushCommit string
	baseChangedAt   time.Time
}

func (c *Client) readPRBranchEvents(ctx context.Context, owner, repo string, number int) (prBranchEvents, error) {
	ctx = WithRESTCaller(ctx, "hive:issue_unpark_pr_decision")
	opts := &gh.ListOptions{PerPage: labelTimelinePageSize}
	var out prBranchEvents
	for {
		page, resp, err := c.client.Issues.ListIssueTimeline(ctx, owner, repo, number, opts)
		if err != nil {
			return prBranchEvents{}, fmt.Errorf("reading timeline of %s/%s#%d for branch changes: %w", owner, repo, number, err)
		}
		for _, ev := range page {
			if ev == nil {
				continue
			}
			at := ev.GetCreatedAt().Time
			switch strings.ToLower(ev.GetEvent()) {
			case "head_ref_force_pushed":
				if at.After(out.forcePushAt) {
					out.forcePushAt, out.forcePushCommit = at, strings.TrimSpace(ev.GetCommitID())
				}
			case "base_ref_changed", "base_ref_force_pushed":
				if at.After(out.baseChangedAt) {
					out.baseChangedAt = at
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// prDecisionMove is prDecisionBranchMoved's answer: the reply when the
// command does not bind to the live head, or unknown when the head's
// return cannot be dated yet (nothing is recorded or posted).
type prDecisionMove struct {
	reply   string
	unknown bool
}

// prDecisionBranchMoved reports whether a decision posted at commentAt may
// not be about head, the live head, which was the PR's head at since (its
// first sighting, or when the question about it was asked). It reads the
// PR's timeline once:
//
//   - a base change at or after the command can widen the diff without
//     moving the head, so the command does not bind;
//   - the newest force-push F, when it is not clearly older than since
//     (prDecisionClockSkew, fail closed), means the head may have left and
//     come back. If F produced head, the head arrived at F and the command
//     must be newer than F. If F produced another commit, the head came back
//     after F by an ordinary push at a time no event records (a fast-forward
//     onto a commit the hive saw before), so it is treated as unsighted: a
//     fresh sighting of head after F is recorded (SetHeadFirstSeen, keyed by
//     head and F's time so it survives restarts and a repost binds once it
//     is newer), and a command not newer than that sighting does not bind.
//
// A head that left and came back always involves a force-push after it was
// first seen: either it left by one, or it came back by one.
func (c *Client) prDecisionBranchMoved(ctx context.Context, opts IssueUnparkSweepOptions, owner, repo string, number int, head string, pr *gh.PullRequest, since, commentAt time.Time) (prDecisionMove, error) {
	events, err := c.readPRBranchEvents(ctx, owner, repo, number)
	if err != nil {
		return prDecisionMove{}, err
	}
	if !events.baseChangedAt.IsZero() && !commentAt.After(events.baseChangedAt) {
		return prDecisionMove{reply: renderPRDecisionBaseChangedReply(head)}, nil
	}
	if events.forcePushAt.IsZero() || !events.forcePushAt.After(since.Add(-prDecisionClockSkew)) {
		return prDecisionMove{}, nil
	}
	if review.SameHeadSHA(events.forcePushCommit, head) {
		if !commentAt.After(events.forcePushAt) {
			return prDecisionMove{reply: renderPRDecisionBeforeForcePushReply(head)}, nil
		}
		return prDecisionMove{}, nil
	}
	key := head + "\x40" + events.forcePushAt.UTC().Format(time.RFC3339)
	back := c.prDecisionHeadFirstSeen(opts, owner, repo, number, key, pr)
	if back.IsZero() {
		return prDecisionMove{unknown: true}, nil
	}
	if !commentAt.After(back) {
		return prDecisionMove{reply: renderPRDecisionBeforeForcePushReply(head)}, nil
	}
	return prDecisionMove{}, nil
}

// renderPRDecisionBeforeForcePushReply answers a `/hive decision` posted
// before the PR's branch was last force-pushed, or before the head came back
// after it. Like renderPRDecisionBeforeHeadReply it carries no
// recorded-decision wording or head marker, so reconcileAnsweredPRDecision
// never re-records it.
func renderPRDecisionBeforeForcePushReply(liveHead string) string {
	return fmt.Sprintf("Nothing was recorded: this PR's branch was force-pushed after the hive first saw this head, and this decision is not clearly newer than the head's return, so the current %s may not be the head you decided on. If it still stands for %s, post it again and it is recorded for that head.",
		prHeadRef(liveHead), prHeadRef(liveHead))
}

// renderPRDecisionBaseChangedReply answers a `/hive decision` posted before
// the PR's base branch last changed: the head is the same, but the change it
// would merge may not be. No recorded-decision wording or head marker.
func renderPRDecisionBaseChangedReply(liveHead string) string {
	return fmt.Sprintf("Nothing was recorded: this PR's base branch changed after this decision was posted, so the change %s would merge may differ from the one you decided on. If it still stands, post it again and it is recorded for %s.",
		prHeadRef(liveHead), prHeadRef(liveHead))
}

// renderPRDecisionStaleQuestionReply answers a decision given on a PR the
// sweep reads only for its review's question, once the head moved past the
// head that question was asked on: nothing is recorded, and the person
// learns why and when to answer again.
func renderPRDecisionStaleQuestionReply(askedHead, liveHead string) string {
	return fmt.Sprintf("Nothing was recorded: the review question this answers was asked on %s, and this PR's head is now %s. The review swarm reviews the new head; if it still needs a person, the hive asks again and your answer then is recorded for that head.",
		prHeadRef(askedHead), prHeadRef(liveHead))
}

// newestUnansweredPRDecision is the newest `/hive decision` comment (what
// `/hive note` parses as) on a PR the sweep reads no question on, held to
// the decision path's bar: a person other than the hive (isHumanAuthor)
// with write access or above on the repository and the merger trust
// (opts.TrustedMerger), recent and unedited, not already answered and not
// already recorded from this comment (the reply that acknowledged it failed
// to post, or it was routed another way). found is false when there is no
// such command; an error means the comments or the commenter's permission
// could not be read. Only `/hive decision` comments cost a permission
// lookup.
func (c *Client) newestUnansweredPRDecision(ctx context.Context, owner, repo string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions) (*gh.IssueComment, unparkCommand, bool, error) {
	if opts.TrustedMerger == nil {
		return nil, unparkCommand{}, false, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, cutoff)
	if err != nil {
		return nil, unparkCommand{}, false, err
	}
	answered := c.answeredUnparkCommentIDs(comments)
	checked := 0
	for i := len(comments) - 1; i >= 0 && checked < unparkCandidateLimit; i-- {
		cm := comments[i]
		if cm == nil || cm.GetID() <= 0 {
			continue
		}
		if answered[cm.GetID()] {
			if isUnparkWatermarkCommand(cm.GetBody()) {
				return nil, unparkCommand{}, false, nil
			}
			continue
		}
		created := cm.GetCreatedAt().Time
		if created.Before(cutoff) || cm.GetUpdatedAt().Time.After(created) {
			continue
		}
		cmd, ok := parseUnparkCommand(cm.GetBody())
		if !ok || cmd.Kind != unparkCommandDecision || !c.isHumanAuthor(cm.GetUser()) || isHiveSelfDecisionComment(cm.GetBody()) {
			continue
		}
		if prDecisionCommentRecorded(opts.HumanChangeRequests, owner+"/"+repo, issue.GetNumber(), cm.GetID()) {
			// Recorded already (the reply that acknowledged it failed to
			// post, or it was routed another way): "nothing was recorded"
			// would contradict the record, and a direction taken again
			// would repeat work the record already queued.
			continue
		}
		checked++
		actor := safeGetLogin(cm.GetUser())
		if !opts.TrustedMerger(actor) {
			continue
		}
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, actor, false)
		if err != nil {
			return nil, unparkCommand{}, false, err
		}
		if !allowed {
			continue
		}
		return cm, cmd, true, nil
	}
	return nil, unparkCommand{}, false, nil
}

// postPRDecisionNotAskedReply posts the one reply a `/hive decision` gets on
// a PR the hive is not asking about when its text is not a direction for the
// fix lane (an approval, hivecommons/hive#13041): nothing is recorded, and
// the maintainer learns why and what works on the PR as it stands, instead
// of being dropped in silence.
func (c *Client) postPRDecisionNotAskedReply(ctx context.Context, owner, repo string, issue *gh.Issue, cm *gh.IssueComment, opts IssueUnparkSweepOptions) (bool, error) {
	labels := issueLabelNames(issue.Labels)
	stage := ""
	for _, l := range labels {
		if stagelabels.IsStageLabel(strings.TrimSpace(l)) {
			stage = strings.TrimSpace(l)
			break
		}
	}
	selfAuthored := c.isHiveAccount(issue.GetUser()) || labelPresent(labels, authorkind.Hive.Label())
	reply := renderPRDecisionNotAskedReply(stage, selfAuthored, labelPresent(labels, stagelabels.AdoptedByHive.Label()), opts.PRDecisionAsked != nil)
	if err := c.postUnparkReply(ctx, owner, repo, issue.GetNumber(), cm.GetID(), reply); err != nil {
		return false, err
	}
	return true, nil
}

// prDecisionCommentRecorded reports whether store holds a decision recorded
// from the comment with id on repo#number, whatever head it was for. A
// store that cannot look one up answers false.
func prDecisionCommentRecorded(store review.HumanChangeRequestStore, repo string, number int, id int64) bool {
	lookup, ok := store.(interface {
		Lookup(repo string, number int, source string, sourceID int64) (review.HumanChangeRequest, bool)
	})
	if !ok || lookup == nil {
		return false
	}
	_, found := lookup.Lookup(repo, number, review.HumanChangeRequestSourceDecision, id)
	return found
}

// renderPRDecisionNotAskedReply is postPRDecisionNotAskedReply's reply:
// nothing was recorded, when `/hive decision` is read, and the levers that
// work on the PR as it stands, in the help reply's words
// (renderPRHelpReplyFor).
// stage is the PR's stage label, "" when it has none. verdictAsks is
// whether the sweep reads review verdicts at all (a reviewer is configured,
// opts.PRDecisionAsked); without one only the stage labels admit a decision.
func renderPRDecisionNotAskedReply(stage string, selfAuthored, adoptedInPlace, verdictAsks bool) string {
	var b strings.Builder
	b.WriteString("Nothing was recorded: the hive is not asking a decision on this PR's current head")
	if stage = strings.TrimSpace(stage); stage != "" {
		fmt.Fprintf(&b, " (it is at `%s`)", stage)
	}
	fmt.Fprintf(&b, ", so this approval has no question to answer. An approval is read on a PR at `%s` or `%s`", PRNeedsDecisionStageLabel, stagelabels.Fixing.Label())
	if verdictAsks {
		b.WriteString(", or while the review swarm's verdict on the head asks a person to decide")
	}
	b.WriteString("; post it again then. A direction — `/hive note <what to change>` — is work the hive takes on any open pull request. What works now:\n\n")
	b.WriteString(renderPRApproveLever(""))
	switch {
	case selfAuthored:
		b.WriteString("- Leave a **changes requested** review and the hive pushes the fix to this PR.\n")
	case adoptedInPlace:
		b.WriteString("- The hive adopted this PR in place and is working its branch: the review swarm reviews each head it pushes, and if a head needs a person the hive asks here.\n")
	default:
		b.WriteString(prChangesRequestedLeverNotHiveAuthored)
	}
	fmt.Fprintf(&b, "\nSee <%s>.", maintainerCommandsDocURL)
	return b.String()
}

func renderPRDecisionNoHeadReply() string {
	return "I could not read this PR's head commit, so the decision was not routed. Leave a *changes requested* review with the same text and the hive will pick it up on its next pass."
}

// renderPRDecisionNotHiveAuthoredReply answers a direction the hive cannot carry.
// own is a commenter who opened the PR: GitHub lets nobody review their own.
func renderPRDecisionNotHiveAuthoredReply(head string, own bool) string {
	if own {
		return fmt.Sprintf("`/hive decision <text>` routes a fix to the hive's own author agent, and the hive did not open this PR, so it will not push to it. It is your own pull request, which GitHub lets you neither approve nor request changes on: push the change to its branch. To let it merge as-is, reply `/hive decision approve`. See <%s>.", maintainerCommandsDocURL)
	}
	return fmt.Sprintf("`/hive decision <text>` routes a fix to the hive's own author agent, and the hive did not open this PR, so it will not push to it. Leave a **changes requested** review instead and the author is nudged with your text. To let it merge as-is, **Approve** %s or reply `/hive decision approve`. See <%s>.",
		prHeadRef(head), maintainerCommandsDocURL)
}

// prReviewerHandoffLabel mirrors scheduler.ReviewerHandoffLabel (that
// package imports this one): the adjudicator's HAND-OFF verdict label, which
// a maintainer's `/hive approve` answers.
const prReviewerHandoffLabel = "reviewer-handoff"

// prNeedsHumanRelease is what a trusted `/hive approve` did about
// `needs-human` on a pull request (hivecommons/hive#13309).
type prNeedsHumanRelease struct {
	present         bool
	notHiveAuthored bool
	outcome         unparkNeedsHumanOutcome
	added, removed  []string
}

// releaseHiveNeedsHumanOnPR lifts a `needs-human` the hive itself put on a
// hive-authored PR when a trusted merger answers it with `/hive approve`, and
// applies the transition the adjudicator's hand-off prescribes:
// `reviewer-passed` on, `reviewer-handoff` off. It is the PR side of the
// issue rule (stageengine.DecisionLiftsNeedsHuman, hivecommons/hive#13075,
// hivecommons/docs#419): the label lifts whoever applied it, and the reply
// names the applier when a person added it. `hold`-class
// labels, CI, soak and verdict gates are not touched either. reviewer-passed
// is added and reviewer-handoff removed before needs-human goes, so a failed
// write leaves needs-human in place and the next pass retries the whole
// transition.
func (c *Client) releaseHiveNeedsHumanOnPR(ctx context.Context, owner, repo string, number int, labels []string) (prNeedsHumanRelease, error) {
	var out prNeedsHumanRelease
	var needsHuman []string
	for _, label := range labels {
		if c.hasNeedsHumanLabel([]string{label}) {
			needsHuman = append(needsHuman, label)
		}
	}
	if len(needsHuman) == 0 {
		return out, nil
	}
	out.present = true
	out.outcome = c.needsHumanOutcome(ctx, owner, repo, number, nil)
	if !out.outcome.lift {
		return out, nil
	}
	if !labelPresent(labels, escalation.ReviewerPassedLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{escalation.ReviewerPassedLabel}); err != nil { // writeback:solicited trusted merger's /hive approve releases this PR's handoff.
			return out, fmt.Errorf("adding %s to %s/%s#%d: %w", escalation.ReviewerPassedLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", escalation.ReviewerPassedLabel)
		out.added = append(out.added, escalation.ReviewerPassedLabel)
	}
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), prReviewerHandoffLabel) {
			needsHuman = append([]string{label}, needsHuman...)
		}
	}
	for _, label := range needsHuman {
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return out, err
		}
		out.removed = append(out.removed, label)
	}
	return out, nil
}

func renderPRApproveReply(head string, release prNeedsHumanRelease) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Noted. On a pull request a trusted merger's `/hive approve` reply posted after the swarm's `requires_human` verdict releases that hold on %s on the hive's next pass, exactly as a GitHub **Approve** review on that head does (the owner's own PR included, where GitHub refuses the self-review). It does not bypass CI, soak, `hold`-class labels, a `changes_requested` / `reject` verdict or a lane that only merges by hand: if this PR is parked for one of those, the `%s` comment above names what clears it.",
		prHeadRef(head), PRNeedsDecisionStageLabel)
	switch {
	case !release.present:
		fmt.Fprintf(&b, " No `%s` label blocks this PR.", issueNeedsHumanLabel)
	case release.notHiveAuthored:
		fmt.Fprintf(&b, " `%s` still blocks this PR: `/hive approve` lifts it only on a PR the hive opened, so a person must remove it.", issueNeedsHumanLabel)
	case release.outcome.lift && release.outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` cleared (added by @%s): your approval is the human input it waited for", issueNeedsHumanLabel, release.outcome.actor)
		b.WriteString(renderPRApproveReleaseTail(release))
	case release.outcome.lift:
		fmt.Fprintf(&b, " `%s` cleared: Hive added it and your approval is the person's answer it asked for", issueNeedsHumanLabel)
		b.WriteString(renderPRApproveReleaseTail(release))
	case release.outcome.applier == stageengine.NeedsHumanApplierPerson:
		fmt.Fprintf(&b, " `%s` still blocks this PR (added by @%s): a command never lifts a person's hold, so the PR stays parked until a person removes that label.", issueNeedsHumanLabel, release.outcome.actor)
	default:
		fmt.Fprintf(&b, " `%s` still blocks this PR (Hive could not read who added it): it stays parked until a person removes that label.", issueNeedsHumanLabel)
	}
	fmt.Fprintf(&b, " See <%s>.", maintainerCommandsDocURL)
	return b.String()
}

// renderPRApproveReleaseTail names the labels the release wrote and closes
// the sentence; shared by both "cleared" attributions.
func renderPRApproveReleaseTail(release prNeedsHumanRelease) string {
	var b strings.Builder
	if len(release.added) > 0 {
		fmt.Fprintf(&b, "; %s applied", quoteLabelsProse(release.added))
	}
	if len(release.removed) > 0 {
		fmt.Fprintf(&b, "; %s removed", quoteLabelsProse(release.removed))
	}
	b.WriteString(". No `needs-human` label still blocks this PR; the lane re-evaluates it on its next pass and it still waits for green CI and soak.")
	return b.String()
}

func renderPRHelpReply(selfAuthored bool, head string) string {
	return renderPRHelpReplyFor(selfAuthored, false, head)
}

// renderPRHelpReplyFor is renderPRHelpReply that also knows whether the hive
// adopted this contributor's PR in place and still owns its branch
// (hiveOwnsAdoptedBranch): then its fixer takes a `/hive decision`
// direction, and "the hive does not push to it" would be false.
func renderPRHelpReplyFor(selfAuthored, adoptedInPlace bool, head string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "On a pull request parked at `%s`:\n\n", PRNeedsDecisionStageLabel)
	b.WriteString(renderPRApproveLever(head))
	if selfAuthored {
		fmt.Fprintf(&b, "- On this hive-authored PR, `/hive approve` from a trusted merger also lifts a `%s` the hive added (a person's stays), adding `%s` and removing `%s`.\n", issueNeedsHumanLabel, escalation.ReviewerPassedLabel, prReviewerHandoffLabel)
		b.WriteString("- Leave a **changes requested** review, or reply `/hive note <what to change>`, and the hive pushes the fix to this PR.\n")
	} else if adoptedInPlace {
		b.WriteString("- The hive adopted this PR in place and pushes its branch: reply `/hive note <what to change>` and the hive's own fixer pushes the change to this PR; nothing is asked of its author.\n")
	} else {
		b.WriteString(prChangesRequestedLeverNotHiveAuthored)
	}
	b.WriteString("- For a superseded PR, reply `/hive decision reject` or `/hive decision close superseded by #N` to close it; a plain close is `/hive close <note>`. To hold the PR instead, reply `/hive hold <note>`.\n")
	fmt.Fprintf(&b, "\nSee <%s>.", maintainerCommandsDocURL)
	return b.String()
}

// renderPRApproveLever is the help line for releasing a requires_human
// hold on head ("" names the current head).
func renderPRApproveLever(head string) string {
	return fmt.Sprintf("- **Approve** %s (GitHub review), or reply `/hive approve` after the swarm's `requires_human` verdict, to merge it as-is; a trusted merger's release only, and never past CI, `hold`-class labels or a `changes_requested` verdict.\n", prHeadRef(head))
}

// prChangesRequestedLeverNotHiveAuthored is the help line for sending a PR
// the hive did not open back to its author.
const prChangesRequestedLeverNotHiveAuthored = "- Leave a **changes requested** review and the author is nudged with your text; the hive does not push to a PR it did not open. On your own pull request, where GitHub allows no such review, push the change yourself.\n"
