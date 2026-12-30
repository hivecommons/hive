package dashboard

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Review-swarm hold reason codes (hivecommons/hive#12377). A PR the review
// pipeline places in human_hold for a review-swarm reason is your turn for
// any author; review_requires_human (#12329) covers requires_human verdicts.
const (
	// OwnershipReasonReviewRejected: a review verdict rejects the PR.
	OwnershipReasonReviewRejected = "review_rejected"
	// OwnershipReasonReviewDispatchHold: the review dispatcher parked the
	// current head for a person (reviews exhausted their retries, the fix cap
	// was reached, or no fixer agent is available).
	OwnershipReasonReviewDispatchHold = "review_dispatch_hold"
	// OwnershipReasonReviewLoopCap: the review/fix loop reached its cap.
	OwnershipReasonReviewLoopCap = "review_loop_cap"
	// OwnershipReasonReviewAnsweredCheckMissing: a requires_human question a
	// person already answered on this head (a trusted approval, a recorded
	// `/hive decision approve`), but a required check has not reported, so
	// the row names the missing check instead of the answered question
	// (hivecommons/hive#23468).
	OwnershipReasonReviewAnsweredCheckMissing = "review_answered_required_check_missing"
	// OwnershipReasonReviewSecondApprover: a requires_human hold on a PR the
	// author cannot release themselves. GitHub refuses an author's Approve
	// review on their own pull request, and on a PR the owner authored the
	// owner is the author: the recorded approval
	// stands, and what is left is another trusted account's Approve review or
	// `/hive approve` reply. It is its own wait, never a person decision the
	// board can count and never a pin bump in the Needs human list. No lane
	// comments, notifies or assigns that second account, so the wait is
	// bounded by reviewSecondApproverWaitWindow and returns to a person's
	// turn after it: on a deployment with one operator the row would
	// otherwise leave the Needs human list with nobody asked and never come
	// back (hivecommons/hive#25460 review).
	OwnershipReasonReviewSecondApprover = "review_second_approver"
)

func init() {
	ownershipReasonVerbs[OwnershipReasonReviewRejected] = OwnershipVerbReview
	ownershipReasonVerbs[OwnershipReasonReviewDispatchHold] = OwnershipVerbReview
	ownershipReasonVerbs[OwnershipReasonReviewLoopCap] = OwnershipVerbReview
	ownershipReasonVerbs[OwnershipReasonReviewAnsweredCheckMissing] = OwnershipVerbReview
}

// reviewSwarmState is what the review pipeline reads besides the verdicts:
// the dispatch state (its human holds and fix attempts) and the review-links
// ledger. Ownership reads the same records so the two surfaces agree.
type reviewSwarmState struct {
	org      string // qualifies bare repository names from the actionable snapshot
	dispatch review.DispatchState
	// dispatchLoaded is true once the dispatch state was read, or found
	// missing (nothing was ever dispatched). An unreadable file leaves it
	// false, and the rules that need to know no fix is pending
	// (ownership_hive_fix_stalled.go) then decide nothing.
	dispatchLoaded bool
	links          map[string]github.ReviewLink
	// releases are the persons' releases of verdict holds the self-merge
	// sweep recorded (#12962).
	releases map[string]github.ReviewHoldRelease
	// answer returns the trusted human's recorded answer standing against a
	// PR head (review.DecisionAnswerFor over the decision ledger the
	// un-park sweep writes); nil reads as no answer.
	answer func(repo string, number int, head string) (review.HumanChangeRequest, bool)
	// selfLogins are the hive's own App bot logins and ownerLogins the
	// dashboard owners (dashboard.authorized_users), both from
	// configuration. reviewDeciderOwnership reads them to tell who a
	// review's decision question names; display only.
	selfLogins  []string
	ownerLogins []string
}

// ownershipDecisionAnswers is the decision ledger ownership reads; tests swap
// it.
var ownershipDecisionAnswers = func() review.HumanChangeRequestStore { return review.DefaultHumanChangeRequests() }

// decisionAnswerLookup reads the ledger by the PR's full name: snapshot rows
// may carry the bare repository name, the ledger records owner/repo.
func decisionAnswerLookup(org string) func(repo string, number int, head string) (review.HumanChangeRequest, bool) {
	return func(repo string, number int, head string) (review.HumanChangeRequest, bool) {
		full := strings.TrimSpace(repo)
		if !strings.Contains(full, "/") && strings.TrimSpace(org) != "" {
			full = strings.TrimSpace(org) + "/" + full
		}
		return review.DecisionAnswerFor(ownershipDecisionAnswers(), full, number, head)
	}
}

// answeredChangeRequest is the person's instruction that answered the review
// verdict holds on pr's current head: recorded on that head, after every
// verdict hold began, and an instruction rather than a bare approval (an
// approval leaves the merge to the release rules, #12962). A verdict drawn
// after the answer is a new question, so it stands.
func (e ownershipEnv) answeredChangeRequest(pr github.PullRequest, holds []pipeline.ReviewHold) (review.HumanChangeRequest, bool) {
	if e.reviewSwarm.answer == nil || strings.TrimSpace(pr.HeadSHA) == "" {
		return review.HumanChangeRequest{}, false
	}
	req, ok := e.reviewSwarm.answer(pr.Repo, pr.Number, pr.HeadSHA)
	if !ok || req.IsApproval() {
		return review.HumanChangeRequest{}, false
	}
	verdictHeld := false
	for _, h := range holds {
		if !answerableReviewHold(h) {
			continue
		}
		verdictHeld = true
		if !h.Since.IsZero() && !req.RecordedAt.After(h.Since) {
			return review.HumanChangeRequest{}, false
		}
	}
	return req, verdictHeld
}

// answeredApproval is the person's `/hive decision approve` recorded on
// pr's current head after every requires_human hold on the PR began. It
// does not release the hold: the board lifts a verdict hold by the release
// rules the self-merge sweep and the merge-request relay apply (an Approve
// review or a `/hive approve` reply, #12962), and those do not read the
// comment. It only keeps the row from saying nobody answered.
func (e ownershipEnv) answeredApproval(pr github.PullRequest, holds []pipeline.ReviewHold) (review.HumanChangeRequest, bool) {
	if e.reviewSwarm.answer == nil || strings.TrimSpace(pr.HeadSHA) == "" {
		return review.HumanChangeRequest{}, false
	}
	req, ok := e.reviewSwarm.answer(pr.Repo, pr.Number, pr.HeadSHA)
	if !ok || !req.IsApproval() || req.Source != review.HumanChangeRequestSourceDecision {
		return review.HumanChangeRequest{}, false
	}
	for _, h := range holds {
		if h.Kind == pipeline.ReviewHoldRequiresHuman && !decisionAnswersSince(req, h.Since) {
			return review.HumanChangeRequest{}, false
		}
	}
	return req, true
}

// githubApprovalAnswered is the login whose GitHub Approve review on pr's
// current head answered every requires_human hold on it: the newest trusted
// human review, an approval, by the approver the stage pass accepted for the
// head, after each hold began (githubApprovalAnswers). Any other hold kind,
// or no accepted approver, answers nothing.
func (e ownershipEnv) githubApprovalAnswered(pr github.PullRequest, holds []pipeline.ReviewHold) (string, bool) {
	if e.stageApprover == nil || len(holds) == 0 {
		return "", false
	}
	accepted := e.stageApprover(pr)
	if accepted == "" {
		return "", false
	}
	by := ""
	for _, h := range holds {
		if h.Kind != pipeline.ReviewHoldRequiresHuman {
			return "", false
		}
		login, ok := githubApprovalAnswers(pr.Protection, pr.HeadSHA, h.Since, accepted)
		if !ok {
			return "", false
		}
		by = login
	}
	return by, true
}

// decisionAnswersSince reports whether a recorded decision was given after
// the question asked at since. It is the one time rule for the ownership
// pass (answeredApproval), the tracker row and the delegate
// (recordedReviewAnswer). A typed decision counts from when it was posted
// (CommentedAt), not when the un-park sweep recorded it: a comment older
// than the question cannot answer it, however late it was recorded. An
// untimed question is answered by any recorded decision; an untimed decision
// answers no timed question.
func decisionAnswersSince(req review.HumanChangeRequest, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	at := req.CommentedAt
	if at.IsZero() {
		at = req.RecordedAt
	}
	return at.After(since)
}

// answeredApprovalReason is the your-turn reason for a requires_human hold
// whose question a recorded `/hive decision approve` answered on the head,
// unless the owner answered on their own PR: the answer is kept, and the row
// names what lifts the hold — the GitHub Approve review the person who
// answered can still leave on another author's pull request.
func answeredApprovalReason(req review.HumanChangeRequest) string {
	who := "Your"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a + "'s"
	}
	return "Hive's review needs a human decision: " + who + " /hive decision approve on this head is recorded; the review hold lifts on a GitHub Approve review or a /hive approve reply"
}

// answeredSecondApproverReason is the wait once the author's own decision is
// recorded on the head: the answer stands, and only the second account's
// approval is outstanding.
func answeredSecondApproverReason(req review.HumanChangeRequest) string {
	who := "Your"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a + "'s"
	}
	return "Waiting on a second trusted account: " + who + " decision is recorded on this head; the review hold lifts on another trusted account's GitHub Approve review or `/hive approve` reply, since GitHub refuses the author's own approval."
}

// secondApproverLapsedReason is the person's turn once the second-approver
// wait outlived reviewSecondApproverWaitWindow: the answer still stands, no
// account was named or notified, so the operator is asked to bring one to the
// head. It keeps the review reason code so the row is back in Needs human.
func secondApproverLapsedReason(req review.HumanChangeRequest) string {
	who := "Your"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a + "'s"
	}
	return "Hive's review needs a human decision: " + who + " decision is recorded on this head, but no second trusted account has approved it yet; ask one to leave a GitHub Approve review or `/hive approve` reply, since GitHub refuses the author's own approval"
}

// secondApproverWaitLapsed reports that the answered, owner-authored wait has
// outlived reviewSecondApproverWaitWindow with no releasing approval. The
// recorded answer starts the clock: it is the moment the wait began. A
// missing clock or time never lapses, so the row keeps waiting rather than
// claiming a turn nobody asked for.
func (e ownershipEnv) secondApproverWaitLapsed(answer review.HumanChangeRequest) bool {
	if e.now.IsZero() {
		return false
	}
	since := answer.RecordedAt
	if since.IsZero() {
		since = answer.CommentedAt
	}
	if since.IsZero() {
		return false
	}
	return e.now.Sub(since) >= reviewSecondApproverWaitWindow
}

// authorIsOwner reports a PR the hive owner authored. GitHub refuses that
// login's own Approve review, so once the decision is recorded another
// trusted account must release the hold. Nil is nobody (fail closed).
func (e ownershipEnv) authorIsOwner(pr github.PullRequest) bool {
	return e.isOwner != nil && e.isOwner(pr.Author)
}

// answeredByAnother reports a recorded answer from a known person who is not
// the PR's author: GitHub accepts their Approve review, so no further account
// is needed. An unknown login on either side reads as false.
func answeredByAnother(req review.HumanChangeRequest, author string) bool {
	by, author := answerLogin(req.Actor), answerLogin(author)
	return by != "" && author != "" && by != author
}

// reviewAnsweredMissingCheckOwnership is the decision for a requires_human
// hold whose question a person already answered on this head while a
// required check has not reported: your turn for the missing check, naming
// the renamed check when the head reports one under a caller prefix
// (hivecommons/hive#23468). An answer is a recorded `/hive decision approve`
// (answeredApproval) or a trusted human's APPROVED review on this head
// after the hold began (ProtectionFacts.LatestHumanReview*); the release
// ledger the sweep writes is not read here because the sweep may never
// reach its review gate while the classifier skips the PR at
// required-check-missing. Display only: no gate or verdict reads it.
func (e ownershipEnv) reviewAnsweredMissingCheckOwnership(pr github.PullRequest, holds []pipeline.ReviewHold, since time.Time) (Ownership, bool) {
	f := pr.Protection
	if f == nil || !f.RequiredChecksKnown || len(f.MissingRequiredChecks) == 0 {
		return Ownership{}, false
	}
	who, answered, decision := "", false, false
	if req, ok := e.answeredApproval(pr, holds); ok {
		who, answered, decision = strings.TrimSpace(req.Actor), true, true
	} else if f.LatestHumanReviewState == github.ReviewDecisionApproved && len(f.ChangesRequestedBy) == 0 {
		// An approval of unknown commit is not an approval on this head:
		// LatestHumanReviewCommit is "" exactly when GitHub did not report
		// it, and the hold may guard commits pushed after the approval
		// (the prHeldApprovedAtHead rule in bands.go). A zero SubmittedAt
		// likewise does not prove the approval after the hold began, and
		// a standing change request from another reviewer is not settled
		// by this approval.
		commit := strings.TrimSpace(f.LatestHumanReviewCommit)
		head := strings.TrimSpace(pr.HeadSHA)
		if commit != "" && head != "" && strings.EqualFold(commit, head) {
			if since.IsZero() || f.LatestHumanReviewSubmittedAt.After(since) {
				who, answered = strings.TrimSpace(f.LatestHumanReviewBy), true
			}
		}
	}
	if !answered {
		return Ownership{}, false
	}
	missing := append([]string(nil), f.MissingRequiredChecks...)
	sort.Strings(missing)
	return yourTurn(OwnershipReasonReviewAnsweredCheckMissing,
		reviewAnsweredMissingCheckReason(who, missing, renamedRequiredChecks(pr, missing), decision)), true
}

// renamedRequiredCheck is a missing required context the head reports under
// a reusable-workflow caller prefix instead: required "actionlint" reported
// as "actionlint / actionlint" (hivecommons/hive#23468).
type renamedRequiredCheck struct {
	required string
	reported string
}

// renamedRequiredChecks pairs each missing required context with a check
// name reported on the head that ends "/ <ctx>", when one is reported.
func renamedRequiredChecks(pr github.PullRequest, missing []string) []renamedRequiredCheck {
	names := reportedCheckNames(pr)
	var out []renamedRequiredCheck
	for _, ctx := range missing {
		suffix := "/ " + ctx
		for _, name := range names {
			if name != ctx && len(name) > len(suffix) && strings.HasSuffix(name, suffix) {
				out = append(out, renamedRequiredCheck{required: ctx, reported: name})
				break
			}
		}
	}
	return out
}

// reportedCheckNames is every check name observed on pr's head: the CI
// activity checks plus the failing check names (a renamed required check
// that failed reports only there). Order is observation order, for a
// deterministic pick.
func reportedCheckNames(pr github.PullRequest) []string {
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	if a := pr.CIActivity; a != nil {
		if a.Head == "" || pr.HeadSHA == "" || strings.EqualFold(a.Head, pr.HeadSHA) {
			for _, c := range a.Checks {
				if c.Head == "" || pr.HeadSHA == "" || strings.EqualFold(c.Head, pr.HeadSHA) {
					add(c.Name)
				}
			}
		}
	}
	for _, name := range pr.FailingChecks {
		add(name)
	}
	return out
}

// reviewAnsweredMissingCheckReason says the approval answered the review
// and names what still blocks: the unreported required checks, and for a
// renamed one both reporting events — caller-prefixed names on pull
// requests, and (if the repo uses a merge queue) possibly bare names
// there — so no single required-context set may match both and a repo
// admin must reconcile protection with the caller triggers
// (hivecommons/hive#23468). A recorded `/hive decision approve` does not
// itself lift the hold, so its reason keeps the hold-lifting instruction
// answeredApprovalReason names.
func reviewAnsweredMissingCheckReason(who string, missing []string, renamed []renamedRequiredCheck, decision bool) string {
	actor := "A person"
	if strings.TrimSpace(who) != "" {
		actor = "@" + strings.TrimSpace(who)
	}
	lead := actor + "'s approval answered Hive's review on this head; it now waits on required check "
	if decision {
		lead = actor + "'s /hive decision approve answered Hive's review on this head; the review hold lifts on a GitHub Approve review or a /hive approve reply; it now waits on required check "
	}
	list := strings.Join(missing, ", ")
	if len(renamed) == 0 {
		return lead + list + " not reported on this head. A repo admin must find out why it has not run: branch protection may require a name this head does not report."
	}
	pairs := make([]string, 0, len(renamed))
	for _, r := range renamed {
		pairs = append(pairs, "`"+r.required+"` as `"+r.reported+"`")
	}
	return lead + list + " not reported: this PR renames required check " + strings.Join(pairs, ", ") +
		". On pull requests these checks report under the caller-prefixed names; if this repo uses a merge queue, they may report the bare names there instead, so no single set of required contexts may match both events. A repo admin must reconcile branch protection and the caller workflow triggers before this can merge."
}

// answerableReviewHold reports whether a person's answer settles h: a
// requires_human or reject verdict does; the dispatcher's hold and the
// fix-loop cap stay with the owner whatever was answered.
func answerableReviewHold(h pipeline.ReviewHold) bool {
	return h.Kind == pipeline.ReviewHoldRequiresHuman || h.Kind == pipeline.ReviewHoldReject
}

// answeredWaitReason says who has the ball after a person answered the
// review: the author agent is fixing the head.
func answeredWaitReason(req review.HumanChangeRequest) string {
	who := "You"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a
	}
	when := ""
	if !req.RecordedAt.IsZero() {
		when = " at " + req.RecordedAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s answered Hive's review on this head%s"+reviewAnsweredWaitTail, who, when)
}

// reviewAnsweredWaitTail ends every answeredWaitReason; reviewAnsweredWaiting
// reads it back for the overview's waiting breakdown.
const reviewAnsweredWaitTail = "; the hive is fixing it, and the review comes back to you if the new head needs you"

// reviewAnsweredWaiting reports a waiting decision reviewHoldOwnership made
// because a person answered the review on the head (answeredWaitReason).
func reviewAnsweredWaiting(o *Ownership) bool {
	return o != nil && o.WaitingElsewhere && !o.YourTurn && strings.HasSuffix(o.Reason, reviewAnsweredWaitTail)
}

// answeredFixCapReason says the answer is recorded but no fix kick will
// carry it out: the fix cycle cap is spent on this head.
func answeredFixCapReason(req review.HumanChangeRequest) string {
	who := "You"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a
	}
	return who + " answered Hive's review on this head, but the fix cycle cap is reached on this head and no fix kick will be sent. Push the fix yourself, /hive decision approve, or close it"
}

// headFixCapReached reports whether the verdict on pr's current head is a
// requires_human hold the fix cycle cap placed (review.FixCycleCapReached):
// the fix dispatcher sends no further kick for this head, answered or not.
func (e ownershipEnv) headFixCapReached(pr github.PullRequest) bool {
	current, _ := pipeline.HeadVerdict(e.reviewVerdicts, github.ReviewQueueEntry{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA})
	return pipeline.RequiresHuman(current) && review.FixCycleCapReached(*current)
}

// answeredPushRefusedReason says the answer is recorded but cannot be
// carried out: the hive cannot push the branch.
func answeredPushRefusedReason(req review.HumanChangeRequest, why string) string {
	who := "You"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a
	}
	return fmt.Sprintf("%s answered Hive's review on this head, but the hive cannot push this branch: %s. Push the fix yourself, ask the author, or close it", who, why)
}

// loadReviewSwarm loads the verdict artifact, the dispatch state, the
// review-links ledger and the review hold releases /api/review/pipeline
// reads. A missing file reads as
// empty; an unreadable one is logged and treated as empty.
func (e *ownershipEnv) loadReviewSwarm() {
	if artifact, err := review.LoadArtifact(""); err == nil {
		e.reviewVerdicts = artifact.Items
	} else if !errors.Is(err, os.ErrNotExist) {
		slog.Warn("ownership: review verdicts unreadable", "error", err)
	}
	if dispatch, err := review.LoadDispatchState(""); err == nil {
		e.reviewSwarm.dispatch = dispatch
		e.reviewSwarm.dispatchLoaded = true
	} else if errors.Is(err, os.ErrNotExist) {
		e.reviewSwarm.dispatchLoaded = true
	} else {
		slog.Warn("ownership: review dispatch state unreadable", "error", err)
	}
	if links, err := github.LoadReviewLinks(""); err == nil {
		e.reviewSwarm.links = links
	} else {
		slog.Warn("ownership: review links unreadable", "error", err)
	}
	if releases, err := github.LoadReviewHoldReleases(""); err == nil {
		e.reviewSwarm.releases = releases
	} else {
		slog.Warn("ownership: review hold releases unreadable", "error", err)
	}
}

// reviewHolds returns the review-swarm reasons /api/review/pipeline would put
// the PR in human_hold for, read through pipeline.ReviewHolds so the two
// surfaces cannot disagree.
func (e ownershipEnv) reviewHolds(pr github.PullRequest) []pipeline.ReviewHold {
	if len(e.reviewVerdicts) == 0 && len(e.reviewSwarm.dispatch.Human) == 0 && len(e.reviewSwarm.dispatch.Fixes) == 0 && len(e.reviewSwarm.dispatch.FixAttempts) == 0 {
		return nil
	}
	// Use the same identity as the pipeline queue and the sweep's release
	// ledger. A bare name alone cannot identify a release across owners.
	repo := github.ReviewQueueFullRepo(pr.Repo, e.reviewSwarm.org)
	in := pipeline.Inputs{
		PR:       github.ReviewQueueEntry{Repo: repo, Number: pr.Number, HeadSHA: pr.HeadSHA, HiveAuthored: prAgentRole(pr) != ""},
		Verdicts: e.reviewVerdicts,
		Dispatch: e.reviewSwarm.dispatch,
	}
	if link, ok := lookupReviewLink(e.reviewSwarm.links, repo, reviewPipelineBareRepo(repo), pr.Number); ok {
		in.ReviewLink = &link
	}
	if release, ok := github.ReviewHoldReleaseFor(e.reviewSwarm.releases, repo, pr.Number); ok {
		in.HoldRelease = &release
	}
	return pipeline.ReviewHolds(in)
}

// reviewHoldOwnership is the your-turn decision for a PR the review swarm
// holds for a person, for any author (#12377). A Hive PR still inside the
// adjudicator's needs-human wait waits for the adjudicator first; the wait is
// bounded by ownershipAdjudicatorWait.
func (e ownershipEnv) reviewHoldOwnership(pr github.PullRequest, withinAdjudicatorWait bool) (Ownership, bool) {
	if withinAdjudicatorWait {
		return Ownership{}, false
	}
	holds := e.reviewHolds(pr)
	if len(holds) == 0 {
		return Ownership{}, false
	}
	// A person already answered the verdict on this head with an
	// instruction (`/hive decision <text>`, a changes-requested review):
	// the ball is with the author agent until it pushes a new head or the
	// swarm asks again. Danathar/dns-failover#155 stayed "Hive's review needs
	// a human decision" for over an hour after the hive moved it to
	// 070-fixing on the owner's answer. A dispatcher hold (fix cap, no
	// fixer), the loop cap, or a requires_human verdict the fix cycle cap
	// placed on this head is still the owner's.
	if req, ok := e.answeredChangeRequest(pr, holds); ok {
		// An answer only the hive's fixer could carry out, on a branch the
		// hive cannot push, leaves the PR with the person who answered
		// (projectbluefin/utah#919, projectbluefin/testsuite#1037).
		if e.adoptedPushRefused != nil {
			if why := e.adoptedPushRefused(pr); why != "" {
				return yourTurn(OwnershipReasonAdoptedPushRefused, answeredPushRefusedReason(req, why)), true
			}
		}
		// The fix cycle cap made the head's verdict requires_human: no fix
		// kick follows the answer, so nobody else has the ball
		// (projectbluefin/common#1855).
		if e.headFixCapReached(pr) {
			return yourTurn(OwnershipReasonReviewLoopCap, answeredFixCapReason(req)), true
		}
		var rest []pipeline.ReviewHold
		for _, h := range holds {
			if !answerableReviewHold(h) {
				rest = append(rest, h)
			}
		}
		if len(rest) == 0 {
			return waitingElsewhereFor(answeredWaitReason(req)), true
		}
		holds = rest
	}
	pick := func(kind string) (pipeline.ReviewHold, bool) {
		for _, h := range holds {
			if h.Kind == kind {
				return h, true
			}
		}
		return pipeline.ReviewHold{}, false
	}
	if _, ok := pick(pipeline.ReviewHoldReject); ok {
		return yourTurn(OwnershipReasonReviewRejected, "Hive's review rejected this pull request"), true
	}
	if h, ok := pick(pipeline.ReviewHoldRequiresHuman); ok {
		// The question was already answered on this head but a required
		// check the tracker also waits on has not reported: name the
		// missing check, not the decision that has been made. The release
		// the sweep records is never reached while the merge classifier
		// skips the PR at required-check-missing first (hivecommons/hive#23468).
		if o, ok := e.reviewAnsweredMissingCheckOwnership(pr, holds, h.Since); ok {
			return o, true
		}
		// The accepted approver's GitHub Approve review on this head, given
		// after every hold began, answered the question: the hive carries
		// the pull request on, and it is nobody's turn to answer again
		// (hivecommons/hive#28611). Only when every hold is a requires_human
		// one: a dispatch park or the loop cap keeps its own ask.
		if by, ok := e.githubApprovalAnswered(pr, holds); ok {
			return waitingElsewhereFor(githubApprovedWaitReason(by)), true
		}
		// The second-approver wait is the owner's own answer on their own
		// PR only: anywhere else the person who recorded the answer can
		// leave the approval that lifts the hold, so the row keeps asking
		// for it (#25370's author-is-owner scope).
		if answer, answered := e.answeredApproval(pr, holds); answered {
			if e.authorIsOwner(pr) && !answeredByAnother(answer, pr.Author) {
				// The wait names no account and no lane asks one, so it is
				// bounded: after reviewSecondApproverWaitWindow the row comes
				// back to a person's turn instead of parking off the Needs
				// human list for good.
				if e.secondApproverWaitLapsed(answer) {
					return yourTurn(OwnershipReasonReviewRequiresHuman, secondApproverLapsedReason(answer)), true
				}
				return waitingElsewhereCode(OwnershipReasonReviewSecondApprover, answeredSecondApproverReason(answer)), true
			}
			return yourTurn(OwnershipReasonReviewRequiresHuman, answeredApprovalReason(answer)), true
		}
		// An unanswered question still needs a decision, even on the
		// owner's PR. Preserve the named-decider and fix-cap rules.
		if o, ok := e.reviewDeciderOwnership(pr, holds); ok {
			return o, true
		}
		return yourTurn(OwnershipReasonReviewRequiresHuman, "Hive's review needs a human decision"), true
	}
	if h, ok := pick(pipeline.ReviewHoldDispatch); ok {
		o := yourTurn(OwnershipReasonReviewDispatchHold, "Hive's review is parked for a person: "+strings.TrimPrefix(h.Reason, "review dispatch parked for a human: "))
		// A PR the stage tracker parked at stage/085-needs-decision (a
		// fixer-exhausted PR) asks the person for a decision, not a review:
		// same reason code, the DECIDE verb (hivecommons/hive#23668).
		if labelSet(pr.Labels)[config.PRNeedsDecisionStageLabel] {
			o.Verb = OwnershipVerbDecide
		}
		return o, true
	}
	h := holds[0]
	return yourTurn(OwnershipReasonReviewLoopCap, "Hive's review/fix loop stopped: "+h.Reason), true
}

// Display-only reading of who a requires_human question waits on. The hive's
// review usually names the person who should decide in its
// `<!-- hive-decision-question: ... -->` marker, which the verdict relay
// stores as the verdict's DecisionQuestion. A question addressed to someone
// other than the dashboard owner is theirs to answer for a while, then comes
// back to the owner. Nothing here changes the hold, the review or the merge:
// the PR stays held for a human decision exactly as before.
const (
	// reviewDeciderAnswerWindow is how long a question that names its
	// decider waits on that person before it is the owner's turn again.
	reviewDeciderAnswerWindow = 3 * 24 * time.Hour
	// reviewSecondApproverWaitWindow bounds the owner-authored
	// second-approver wait. The wait names no particular account and no lane
	// asks one, so without a bound a deployment with one operator would park
	// the row off the Needs human list forever. Three days matches
	// reviewDeciderAnswerWindow: long enough for a co-maintainer to review,
	// short enough that the row returns to the operator.
	reviewSecondApproverWaitWindow = reviewDeciderAnswerWindow
	// reviewDeciderAskedPhrase is in every waiting reason
	// reviewDeciderOwnership returns; reviewDeciderWaiting reads it back so
	// every surface places the row by the same rule.
	reviewDeciderAskedPhrase = ": Hive's review asked on "
)

// reviewDeciderNotPeople are logins that are bots or apps even without a
// "[bot]" suffix; github.IsDependencyBotAuthor covers the dependency bots.
var reviewDeciderNotPeople = map[string]bool{"copilot": true, "github-actions": true, "codex": true, "coderabbitai": true}

// reviewDeciderMaintainerWordRE finds a question that asks a role rather than
// the person it mentions: "a maintainer", "the owners", "an approver".
var reviewDeciderMaintainerWordRE = regexp.MustCompile(`(?i)\b(?:(?:a|an|the)\s+)?(?:maintainers?|owners?|approvers?)\b`)

// reviewDeciderCodeRE matches fenced code blocks and inline code spans; a
// login quoted there is not a mention.
var reviewDeciderCodeRE = regexp.MustCompile("(?s)```.*?```|`[^`\n]*`")

// reviewDeciderLoginsFor returns the hive's own logins (the App bot, the
// additional bot logins and the AI author) and the dashboard owners from
// configuration, for reviewSwarmState. The device-flow operator that
// FleetReportOwners also counts is not read: resolving it validates a token
// against GitHub, which the ownership pass does not do.
func reviewDeciderLoginsFor(cfg *config.Config) (self, owners []string) {
	if cfg == nil {
		return nil, nil
	}
	for _, l := range append([]string{cfg.GitHub.BotLogin(), cfg.EffectiveAIAuthor()}, cfg.GitHub.AdditionalBotLogins...) {
		if l = strings.TrimSpace(l); l != "" {
			self = append(self, l)
		}
	}
	return self, fleetreport.NormalizeLogins(cfg.Dashboard.OwnerLogins())
}

// reviewDeciderDate renders the day the question was asked (UTC), with the
// year when it is not now's year.
func reviewDeciderDate(since, now time.Time) string {
	since, now = since.UTC(), now.UTC()
	if since.Year() != now.Year() {
		return since.Format("Jan 2, 2006")
	}
	return since.Format("Jan 2")
}

// reviewDeciderWaitReason is the waiting reason while the named decider has
// the question.
func reviewDeciderWaitReason(decider string, since, now time.Time) string {
	return "Waits on " + decider + reviewDeciderAskedPhrase + reviewDeciderDate(since, now)
}

// reviewDeciderLapsedPhrase is in every reviewDeciderLapsedReason;
// stageTrackerAskedLogin reads it back.
const reviewDeciderLapsedPhrase = " has not answered since "

// reviewDeciderLapsedReason is the your-turn reason once the decider has had
// the question for reviewDeciderAnswerWindow.
func reviewDeciderLapsedReason(decider string, since, now time.Time) string {
	return "Hive's review needs a human decision: " + decider + reviewDeciderLapsedPhrase + reviewDeciderDate(since, now)
}

// reviewDeciderWaiting reports a waiting decision reviewDeciderOwnership
// made: a requires_human question waiting on the person it names.
func reviewDeciderWaiting(o *Ownership) bool {
	return o != nil && o.WaitingElsewhere && !o.YourTurn &&
		strings.HasPrefix(o.Reason, "Waits on ") && strings.Contains(o.Reason, reviewDeciderAskedPhrase)
}

// ignoredDeciderMention reports a mentioned login that cannot be the
// decider: a bot or app account, the policy's `@maintainer` placeholder
// (stagelabels.DecisionQuestionPlaceholderMention, the rule the 085 comment
// applies), or one of the hive's own logins.
func (s reviewSwarmState) ignoredDeciderMention(login string) bool {
	l := strings.ToLower(strings.TrimSpace(login))
	if l == "" || strings.HasSuffix(l, "[bot]") || reviewDeciderNotPeople[l] || github.IsDependencyBotAuthor(l+"[bot]") ||
		stagelabels.DecisionQuestionPlaceholderMention("@"+l) {
		return true
	}
	for _, self := range s.selfLogins {
		if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(self), "[bot]"), strings.TrimSuffix(l, "[bot]")) {
			return true
		}
	}
	return false
}

// reviewQuestionDecider names the person a review's decision question asks,
// from its @-mentions outside code (github.MentionLogins) less bots,
// placeholders and the hive's own logins:
//   - exactly one mentioned login other than the PR's author decides;
//   - with no other login, the author decides when named, unless the
//     question asks a role ("a maintainer", "the owners", "an approver");
//   - anything else (two or more other logins, a team, nobody) names no
//     one, and "" is returned.
func reviewQuestionDecider(question, author string, ignored func(string) bool) string {
	text := reviewDeciderCodeRE.ReplaceAllString(question, " ")
	author = strings.TrimSpace(author)
	var others []string
	authorNamed := false
	for _, login := range github.MentionLogins(text) {
		if ignored != nil && ignored(login) {
			continue
		}
		if strings.Contains(login, "/") {
			// A team is not one person.
			return ""
		}
		if author != "" && strings.EqualFold(login, author) {
			authorNamed = true
			continue
		}
		others = append(others, login)
	}
	switch {
	case len(others) == 1:
		return others[0]
	case len(others) == 0 && authorNamed && !reviewDeciderMaintainerWordRE.MatchString(text):
		return author
	}
	return ""
}

// reviewDeciderQuestion is the verdict's own question when it may name a
// decider: the verdict is a requires_human decision request (not a reject, not
// the fix loop's cap, which keeps its question but is the owner's). Otherwise
// "". Ownership and the Simple row's waits_for both read it.
func reviewDeciderQuestion(a *review.Aggregate) string {
	if a == nil || a.Verdict == review.VerdictReject || !pipeline.RequiresHuman(a) || !a.DecisionRequested || review.FixCycleCapReached(*a) {
		return ""
	}
	return strings.TrimSpace(a.DecisionQuestion)
}

// reviewDeciderAsks returns the person a verdict's question
// (reviewDeciderQuestion) names, or "".
func (e ownershipEnv) reviewDeciderAsks(pr github.PullRequest, a *review.Aggregate) string {
	q := reviewDeciderQuestion(a)
	if q == "" {
		return ""
	}
	return reviewQuestionDecider(q, pr.Author, e.reviewSwarm.ignoredDeciderMention)
}

// reviewDeciderOwnership is the display decision for a requires_human hold
// whose question names one person other than the dashboard owner: waiting on
// that person within reviewDeciderAnswerWindow of the question, then your
// turn with the same reason code as any requires_human hold. It applies only
// when the requires_human verdict on the current head is the whole hold (the
// dispatcher's hold that same verdict placed is part of it); a reject, a
// fix-cap verdict or dispatcher hold, a no-fixer hold, the loop cap, a hold
// carried from an earlier head or an unnamed question keep today's decision
// (ok false). A person's recorded answer is read before this
// (answeredChangeRequest) and wins as before.
func (e ownershipEnv) reviewDeciderOwnership(pr github.PullRequest, holds []pipeline.ReviewHold) (Ownership, bool) {
	if e.now.IsZero() {
		return Ownership{}, false
	}
	entry := github.ReviewQueueEntry{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA}
	current, _ := pipeline.HeadVerdict(e.reviewVerdicts, entry)
	decider := e.reviewDeciderAsks(pr, current)
	if decider == "" {
		return Ownership{}, false
	}
	var holdSince time.Time
	for _, h := range holds {
		switch h.Kind {
		case pipeline.ReviewHoldRequiresHuman:
			holdSince = h.Since
		case pipeline.ReviewHoldDispatch:
			if !e.dispatchHoldPlacedBy(pr, *current) {
				return Ownership{}, false
			}
		default:
			return Ownership{}, false
		}
	}
	for _, owner := range e.reviewSwarm.ownerLogins {
		if strings.EqualFold(owner, decider) {
			// The question asks the owner: it is the owner's turn as before.
			return Ownership{}, false
		}
	}
	since := e.reviewDeciderSince(pr, decider, holdSince, current.FirstRecorded())
	if since.IsZero() {
		return Ownership{}, false
	}
	if e.now.Sub(since) < reviewDeciderAnswerWindow {
		return waitingElsewhereFor(reviewDeciderWaitReason(decider, since, e.now)), true
	}
	return yourTurn(OwnershipReasonReviewRequiresHuman, reviewDeciderLapsedReason(decider, since, e.now)), true
}

// reviewDeciderSince is when the decider was first asked: the oldest verdict
// of the unbroken run, at the end of the PR's blocking chain
// (review.LatestVerdictHold, oldest first), whose question names the same
// person. A new head or a re-collected verdict that asks the same person
// again does not restart the window; a verdict that cleared the hold, or one
// that asked someone else, ends the run. Without a chain it is the hold's
// start, then the verdict's.
func (e ownershipEnv) reviewDeciderSince(pr github.PullRequest, decider string, holdSince, verdictSince time.Time) time.Time {
	since := holdSince
	if since.IsZero() {
		since = verdictSince
	}
	var mine []review.Aggregate
	for _, a := range e.reviewVerdicts {
		if a.Number == pr.Number && pipeline.SameRepo(a.Repo, pr.Repo) {
			mine = append(mine, a)
		}
	}
	chain, ok := review.LatestVerdictHold(mine)
	if !ok {
		return since
	}
	for i := len(chain.Verdicts) - 1; i >= 0; i-- {
		held := chain.Verdicts[i]
		var asked *review.Aggregate
		for j := range mine {
			if strings.TrimSpace(mine[j].HeadSHA) == strings.TrimSpace(held.HeadSHA) && mine[j].FirstRecorded().Equal(held.RecordedAt) {
				asked = &mine[j]
				break
			}
		}
		if who := e.reviewDeciderAsks(pr, asked); who == "" || !strings.EqualFold(who, decider) {
			break
		}
		if !held.RecordedAt.IsZero() && (since.IsZero() || held.RecordedAt.Before(since)) {
			since = held.RecordedAt
		}
	}
	return since
}

// dispatchHoldPlacedBy reports whether the dispatcher's hold on pr's head is
// the one it parks for agg's own requires_human verdict, read the way
// pipeline.ReviewHolds finds that hold.
func (e ownershipEnv) dispatchHoldPlacedBy(pr github.PullRequest, agg review.Aggregate) bool {
	head := strings.TrimSpace(pr.HeadSHA)
	for _, h := range e.reviewSwarm.dispatch.Human {
		if h.Number != pr.Number || !pipeline.SameRepo(h.Repo, pr.Repo) {
			continue
		}
		if held := strings.TrimSpace(h.HeadSHA); held != "" && head != "" && held != head {
			continue
		}
		return h.PlacedByVerdict(agg)
	}
	return false
}
