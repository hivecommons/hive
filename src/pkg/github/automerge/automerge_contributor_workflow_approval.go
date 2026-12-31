package automerge

// Owner approval releases the workflow-path fence (hivecommons/hive#14664).
//
// The contributor lane's diff fence refuses any PR that edits a fenced file
// (contributorLaneWorkflowPaths: `.github/workflows/**`,
// `.github/actions/**`, the boundary guard's rule files, the pinned golden
// trees — contributorLaneDiffReason), or with workflow_fence_scope:
// human_merge_paths only one whose edited
// fenced file is also a human-merge path
// (automerge_workflow_fence_scope.go).
// Until #14664 that refusal was absolute: an owner's approval only moved the
// PR to stage/090 with a "click Merge" caption and the hive never merged it
// (hive#14568, hive#14498, rationguard#401). The owner's decision is that an
// explicitly approved workflow-path PR is the hive's to merge. "Explicit
// approval" is one of:
//
//   - a GitHub pull-request review in state APPROVED whose commit_id is the
//     current head, by a trusted merger (isTrustedMerger — the same bar
//     `/hive decision` and the requires_human release use);
//   - a dashboard approval (`/hive decision approve`, which posts `/lgtm`
//     and `/approve` attributed to the maintainer — ParsePRApprovalCommandComment)
//     or a person's own `/hive decision approve` comment (a rationale may
//     follow on the same line), by a trusted merger, bound to the current
//     head: the comment's head marker names it, or the comment was posted
//     after the head was first observed
//     (headObservedAt — the pinned server-side updated_at, never the
//     commit's own committer date, which the pusher chooses).
//
// Approval on an older head never counts, so a new push re-arms the fence —
// except a head the hive's own base refresh produced: an App-authored merge
// of the base branch that leaves the PR's three-dot diff file-for-file what
// the person approved carries that approval forward
// (reviewReachesHead for a review; workflowFenceCarriedApproval for the
// hive's own audit marker or a dashboard approval on the earlier head), so
// a strict up-to-date rule does not cost a re-approval every time the base
// moves.
// A released fence is logged once per head and leaves one audit marker per
// head on the PR; the PR then goes through every other gate (CI, soak,
// holds, sentinel, verdict) exactly like any other contributor-lane PR.
//
// Merging a workflow-path PR needs the App's `workflows: write`. When the
// merge is refused for want of it, the lane falls back to the pre-#14664
// behaviour for that head: hive:unauthorized (step merge-workflow-path) and
// the workflow-path reason, which the stage engine already routes to 090
// "click Merge" for an approved head. The in-memory unauthorized mark and
// the durable marker comment keep the lane from retrying every tick.

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const (
	// workflowApprovalMarkerPrefix opens the one-per-head audit comment the
	// lane leaves when owner approval releases the fence.
	workflowApprovalMarkerPrefix = "<!-- hive:workflow-approval"
	// unauthorizedStepMergeWorkflowPath names the blocked merge step.
	unauthorizedStepMergeWorkflowPath = prstage.UnauthorizedStepMergeWorkflowPath
	// unauthorizedPermissionWorkflowsWrite is the App permission the merge
	// of a workflow-path PR needs.
	unauthorizedPermissionWorkflowsWrite = "workflows: write"
	// workflowApprovalDelegateCommand is the first line a delegate-written
	// `/hive decision` comment must carry to release the fence; the
	// delegate's comments are read by this exact rule, a person's by
	// hgithub.ParseTypedDecisionApproval.
	workflowApprovalDelegateCommand = "/hive decision approve"
	// workflowApprovalRESTCaller tags the audit comment write.
	workflowApprovalRESTCaller = "hive:workflow_fence_release"
	// typedDecisionApprovalRESTCaller tags the comment read on a PR no diff
	// fence tripped (typedDecisionApprovalAnswer).
	typedDecisionApprovalRESTCaller = "hive:typed_decision_approval"
	// workflowApprovalDecisionBody is the decision text a typed approval is
	// recorded with when its own text cannot be read back (the dashboard
	// records "approve"; the un-park sweep records the comment's decision
	// text, which recordTypedApprovalDecision writes too).
	workflowApprovalDecisionBody = "approve"
)

// What the fence-release comment says about the reviewer verdict on the
// head: nothing (it does not ask for a person), that the approval answered
// it, or which command still does.
const (
	workflowApprovalVerdictNone = iota
	workflowApprovalVerdictAnswered
	workflowApprovalVerdictOpen
)

// workflowFenceReleased decides whether the diff fence that tripped with
// reason may be released for this head. Only the workflow-path fence is
// releasable, only when the policy toggle is on, and only while the lane has
// not already learnt that the App cannot merge this head (an unauthorized
// mark for merge-workflow-path, in memory or as a marker comment). It
// returns the approval and true when released; the caller then skips the
// fence. Read failures release nothing: the fence stays as it was.
//
// verdict is the reviewer verdict on the head and verdictAnswered whether a
// person already answered it there (an Approve review, a recorded
// decision, a `/hive approve` release). A typed `/hive decision approve`
// that releases the fence while the verdict still asks for a person also
// answers it (recordTypedApprovalDecision): the 085 comment names that
// command as settling both, and on an owner's own PR GitHub refuses the
// Approve review that would (Danathar/zfs-aurora-complex#254 sat at
// contributor-lane:no-verdict for hours after the owner typed it).
func (c *Engine) workflowFenceReleased(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, number int, headSHA, reason string, policy ContributorLanePolicy, verdict ContributorLaneVerdict, verdictAnswered bool) (workflowApproval, bool) {
	if c == nil || c.gh == nil || reason != contributorLaneReasonWorkflowPath || !policy.OwnerApprovalReleasesWorkflowFence || strings.TrimSpace(headSHA) == "" {
		return workflowApproval{}, false
	}
	if c.unauthorizedStep(owner, repo, number, headSHA) == unauthorizedStepMergeWorkflowPath {
		return workflowApproval{}, false
	}
	comments, err := c.listIssueComments(hgithub.WithRESTCaller(ctx, workflowApprovalRESTCaller), owner, repo, number)
	if err != nil {
		c.warn("workflow-path fence: could not read comments", "repo", displayRepo, "pr", number, "head", headSHA, "error", err)
		return workflowApproval{}, false
	}
	approval, ok := c.workflowFenceApproval(ctx, owner, repo, pr, number, headSHA, comments)
	if !ok {
		return workflowApproval{}, false
	}
	approver := approval.Login
	verdictState := workflowApprovalVerdictNone
	if verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true}) {
		verdictState = workflowApprovalVerdictOpen
		if !verdictAnswered && approval.Typed != nil && c.recordTypedApprovalDecision(displayRepo, owner, repo, number, headSHA, approval) {
			approval.AnswersVerdict = true
		}
		if verdictAnswered || approval.AnswersVerdict {
			verdictState = workflowApprovalVerdictAnswered
		}
	}
	if unauthorizedCommentCoversHead(comments, unauthorizedStepMergeWorkflowPath, headSHA) {
		// A previous process already learnt the App cannot merge this head;
		// re-arm the in-memory mark so the reason flips without another
		// merge attempt.
		c.markUnauthorized(ctx, displayRepo, owner, repo, pr, number, headSHA, unauthorizedStepMergeWorkflowPath, unauthorizedPermissionWorkflowsWrite, mergeWorkflowPathHumanAction())
		return workflowApproval{}, false
	}
	if c.observeOnly {
		// An observe-only pass on an auto-merge-off repo refuses every write
		// by design, so the audit comment waits for a pass that may merge;
		// attempting it logged the refusal at WARN on every re-evaluation
		// (hivecommons/hive#17668).
		c.debug("workflow-path fence: observe-only pass skipped audit comment", "repo", displayRepo, "pr", number, "head", headSHA, "login", approver)
		return approval, true
	}
	if !hasCommentWithPrefix(comments, workflowApprovalMarker(headSHA)) {
		if approval.CarriedFrom != "" {
			c.info("workflow-path fence approval carried over hive base refresh", "repo", displayRepo, "pr", number, "login", approver, "approved_head", approval.CarriedFrom, "head", headSHA)
		} else {
			c.info("workflow-path fence released by owner approval", "repo", displayRepo, "pr", number, "login", approver, "head", headSHA)
		}
		// The merge relay's lane gate evaluates on the live engine even for
		// an auto-merge-off repo, so the comment must not promise a hive
		// merge there (projectbluefin/actions#752).
		if err := c.commentWorkflowApproval(ctx, owner, repo, number, headSHA, approval, verdictState, !c.repoAutoMergeAllowed(displayRepo)); err != nil {
			c.warn("workflow-path fence: could not post audit comment", "repo", displayRepo, "pr", number, "head", headSHA, "error", err)
		}
	}
	return approval, true
}

// workflowApproval is the explicit approval that released the fence: who
// gave it and, when they typed `/hive decision approve` themselves, that
// comment. A GitHub Approve review and the dashboard's approval already
// answer the reviewer's requires_human question on the head; a typed
// comment reaches the decision store only through recordTypedApprovalDecision.
type workflowApproval struct {
	Login string
	Typed *gh.IssueComment
	// AnswersVerdict: the typed comment was recorded as the person's
	// answer to the reviewer's requires_human question on the head.
	AnswersVerdict bool
	// CarriedFrom is the earlier head the approval was given on when the
	// hive's own base refresh is all that moved the PR to the current head
	// (the PR's diff unchanged); "" when the approval is bound to the current
	// head itself.
	CarriedFrom string
}

// recordTypedApprovalDecision records a typed `/hive decision approve` as
// the trusted merger's answer on headSHA, the same record the dashboard's
// approval and the un-park sweep write (Source decision, Kind approve,
// SourceID the comment, Body the comment's decision text with any
// rationale, as the sweep records it), so the lanes and the stage engine
// read the reviewer's question as answered (DecisionAnswerFor) on every
// pass and after a restart. When the sweep already recorded this comment
// on the head, that record stands and nothing is written again. A decision
// recorded on the head after the comment stands instead: a later
// instruction is never overwritten by an earlier approval. Reports whether
// the head now carries this approval.
func (c *Engine) recordTypedApprovalDecision(displayRepo, owner, repo string, number int, headSHA string, approval workflowApproval) bool {
	if c == nil || c.humanChangeRequests == nil || approval.Typed == nil || strings.TrimSpace(approval.Login) == "" {
		return false
	}
	full := owner + "/" + repo
	head := strings.TrimSpace(headSHA)
	comment := approval.Typed
	body, ok := hgithub.ParseTypedDecisionApproval(comment.GetBody())
	if !ok {
		body = workflowApprovalDecisionBody
	}
	if existing, ok := c.humanChangeRequests.For(full, number, head); ok {
		if existing.Source == review.HumanChangeRequestSourceDecision && existing.SourceID == comment.GetID() {
			return existing.IsApproval()
		}
		if existing.RecordedAt.After(comment.GetCreatedAt().Time) {
			return false
		}
	}
	req := review.HumanChangeRequest{
		Repo: full, Number: number, HeadSHA: head,
		Source: review.HumanChangeRequestSourceDecision, SourceID: comment.GetID(),
		Actor: approval.Login, Body: body, URL: comment.GetHTMLURL(),
		Kind: review.HumanChangeRequestKindApprove, RecordedAt: comment.GetCreatedAt().Time,
	}
	if err := c.humanChangeRequests.Record(req); err != nil {
		c.warn("typed decision approve: could not record the typed approval as the reviewer decision", "repo", displayRepo, "pr", number, "head", headSHA, "by", approval.Login, "error", err)
		return false
	}
	c.info("typed decision approve: typed approval recorded as the answer to the reviewer's requires_human question", "repo", displayRepo, "pr", number, "head", headSHA, "by", approval.Login)
	return true
}

// typedDecisionApprovalAnswer is recordTypedApprovalDecision for a PR no
// diff fence tripped (hivecommons/hive#16121): the newest typed
// `/hive decision approve` by a trusted merger bound to headSHA — read with
// latestTrustedCommentApproval, the same rule the fence uses — answers a
// verdict that still asks for a person. Without it an owner's own PR that
// touches no workflow file waited on the un-park sweep, which reads only
// stage-labelled PRs. Returns the approver when the head now carries the
// approval; a read failure, a dashboard approval (which records its own
// decision), or a later decision on the head answers nothing.
func (c *Engine) typedDecisionApprovalAnswer(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, number int, headSHA string, verdict ContributorLaneVerdict) (string, bool) {
	if c == nil || c.gh == nil || c.humanChangeRequests == nil || strings.TrimSpace(headSHA) == "" {
		return "", false
	}
	if !verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true}) {
		return "", false
	}
	comments, err := c.listIssueComments(hgithub.WithRESTCaller(ctx, typedDecisionApprovalRESTCaller), owner, repo, number)
	if err != nil {
		c.warn("typed decision approve: could not read comments", "repo", displayRepo, "pr", number, "head", headSHA, "error", err)
		return "", false
	}
	approval, ok := c.latestTrustedCommentApproval(owner, repo, pr, number, headSHA, comments)
	if !ok || approval.Typed == nil {
		return "", false
	}
	if !c.recordTypedApprovalDecision(displayRepo, owner, repo, number, headSHA, approval) {
		return "", false
	}
	// The verdict was noted for the stage engine before the record existed;
	// tell it now so the stage moves on this tick rather than the next.
	c.noteStageTrustedHumanApproval(owner, repo, number, headSHA, approval.Login)
	return approval.Login, true
}

// workflowFenceApproval finds the trusted merger whose explicit approval is
// bound to headSHA: an APPROVED review that reaches the head first (on it,
// or carried over the hive's base merges), then an approval comment
// (dashboard-posted or typed) among comments bound to it, and last an
// approval comment on an earlier head carried over the hive's own base
// refresh.
func (c *Engine) workflowFenceApproval(ctx context.Context, owner, repo string, pr *gh.PullRequest, number int, headSHA string, comments []*gh.IssueComment) (workflowApproval, bool) {
	if login, carriedFrom, ok := c.latestTrustedHumanApprovalReach(ctx, owner, repo, number, headSHA); ok {
		return workflowApproval{Login: login, CarriedFrom: carriedFrom}, true
	}
	approval, ok := c.latestTrustedCommentApproval(owner, repo, pr, number, headSHA, comments)
	if ok {
		c.noteStageTrustedHumanApproval(owner, repo, number, headSHA, approval.Login)
		return approval, true
	}
	appLogin := strings.TrimSpace(c.transport.AppBotLogin())
	return c.workflowFenceCarriedApproval(ctx, owner, repo, pr, number, headSHA, appLogin, c.standingTrustedHumanReviews(ctx, owner, repo, number), comments)
}

// workflowFenceCarriedApproval carries an approval given on an earlier head
// to headSHA when the hive's own base refresh is all that moved the PR there
// (BaseRefreshChecker, hivecommons/hive#15649: GitHub-verified App merges of
// the base branch whose three-dot diff against the base is file-for-file the
// approved head's, at most a few hops back). The workflow change is then
// exactly what the person approved, so under a strict up-to-date branch rule
// the update-branch the lane itself performs no longer re-arms the fence and
// waits for a fresh approval every time the base moves (projectbluefin/utah
// #1111). The approver must still be a trusted merger. Any other head
// change — a contributor commit, even one leaving the workflow files alone;
// a rebase; a base merge by anyone but the App; a base merge that changed
// the PR's own hunks, or changed anything at all in a `.github/` file the PR
// also changes — carries nothing and the fence stays armed. A base merge
// that edited another file the PR changes only where the PR's hunks do not
// reach (the hunks identical, only their line numbers moved) still carries
// (projectbluefin/utah-packages#924).
func (c *Engine) workflowFenceCarriedApproval(ctx context.Context, owner, repo string, pr *gh.PullRequest, number int, headSHA, appLogin string, reviews []*gh.PullRequestReview, comments []*gh.IssueComment) (workflowApproval, bool) {
	baseRef := strings.TrimSpace(pr.GetBase().GetRef())
	if c.gh == nil || appLogin == "" || baseRef == "" {
		return workflowApproval{}, false
	}
	for _, prior := range workflowFencePriorApprovals(headSHA, appLogin, reviews, comments) {
		if trusted, configured := c.isTrustedMerger(prior.Login); !configured || !trusted {
			continue
		}
		if !c.baseRefresh.HeadIsBaseRefreshOf(ctx, c.gh.Repositories, owner, repo, number, baseRef, prior.CarriedFrom, headSHA, appLogin) {
			continue
		}
		c.noteStageTrustedHumanApproval(owner, repo, number, headSHA, prior.Login)
		return prior, true
	}
	return workflowApproval{}, false
}

// workflowFencePriorApprovals lists the explicit approvals bound to heads
// other than headSHA, one per head, newest first: the hive's own audit
// marker for a head it released (which also records a typed or unmarked
// approval the comment itself cannot be bound to later), a dashboard
// `/approve` marked for a head, then each trusted merger's standing APPROVED
// review. Only App-authored, unedited comments are read, so nobody else can
// forge an earlier approval.
func workflowFencePriorApprovals(headSHA, appLogin string, reviews []*gh.PullRequestReview, comments []*gh.IssueComment) []workflowApproval {
	var out []workflowApproval
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(headSHA)): true}
	add := func(head, login string) {
		head, login = strings.ToLower(strings.TrimSpace(head)), strings.TrimSpace(login)
		if head == "" || login == "" || seen[head] {
			return
		}
		seen[head] = true
		out = append(out, workflowApproval{Login: login, CarriedFrom: head})
	}
	for i := len(comments) - 1; i >= 0; i-- {
		comment := comments[i]
		if comment == nil || appLogin == "" || !strings.EqualFold(strings.TrimSpace(hgithub.SafeGetLogin(comment.GetUser())), appLogin) {
			continue
		}
		if comment.GetUpdatedAt().Time.After(comment.GetCreatedAt().Time) {
			continue
		}
		body := comment.GetBody()
		if head, login, ok := parseWorkflowApprovalMarker(body); ok {
			add(head, login)
			continue
		}
		if command, actor, head, ok := hgithub.ParsePRApprovalCommandComment(body); ok && command == "/approve" {
			add(head, actor)
		}
	}
	approvals := make([]*gh.PullRequestReview, 0, len(reviews))
	for _, rv := range reviews {
		if rv != nil && strings.EqualFold(rv.GetState(), "APPROVED") {
			approvals = append(approvals, rv)
		}
	}
	sort.SliceStable(approvals, func(i, j int) bool {
		return approvals[i].GetSubmittedAt().After(approvals[j].GetSubmittedAt().Time)
	})
	for _, rv := range approvals {
		add(rv.GetCommitID(), hgithub.SafeGetLogin(rv.GetUser()))
	}
	return out
}

// parseWorkflowApprovalMarker reads the head and approver off the first line
// of an audit comment (workflowApprovalComment).
func parseWorkflowApprovalMarker(body string) (head, approver string, ok bool) {
	line, _, _ := strings.Cut(body, "\n")
	rest, found := strings.CutPrefix(strings.TrimSpace(line), workflowApprovalMarkerPrefix+" ")
	if !found {
		return "", "", false
	}
	rest, _, _ = strings.Cut(rest, "-->")
	for _, field := range strings.Fields(rest) {
		if v, isHead := strings.CutPrefix(field, "head="); isHead {
			head = v
		} else if v, isBy := strings.CutPrefix(field, "by="); isBy {
			approver = v
		}
	}
	if head == "" || approver == "" {
		return "", "", false
	}
	return head, approver, true
}

// latestTrustedCommentApproval walks comments newest-first for the first
// explicit approval bound to headSHA (workflowApprovalCommentActor) whose
// actor is a configured trusted merger. Typed is set when the merger posted
// the comment themselves (`/hive decision approve`) rather than through the
// dashboard's App-posted `/approve`. The workflow fence and the non-fenced
// verdict answer share this so the rule binding a comment to the head is
// written once.
func (c *Engine) latestTrustedCommentApproval(owner, repo string, pr *gh.PullRequest, number int, headSHA string, comments []*gh.IssueComment) (workflowApproval, bool) {
	headPushedAt := c.headObservedAt(owner, repo, number, headSHA, pr)
	appLogin := strings.TrimSpace(c.transport.AppBotLogin())
	for i := len(comments) - 1; i >= 0; i-- {
		login, ok := workflowApprovalCommentActor(comments[i], headSHA, headPushedAt, appLogin)
		if !ok {
			continue
		}
		if trusted, configured := c.isTrustedMerger(login); !configured || !trusted {
			continue
		}
		approval := workflowApproval{Login: login}
		if strings.EqualFold(strings.TrimSpace(hgithub.SafeGetLogin(comments[i].GetUser())), login) {
			approval.Typed = comments[i]
		}
		return approval, true
	}
	return workflowApproval{}, false
}

// workflowApprovalCommentActor reads one comment as an explicit approval
// bound to headSHA and returns the login it is attributed to. A dashboard
// `/approve` posted by the App counts for the maintainer it names; a
// person's `/hive decision approve` counts for its author, with or without
// a rationale after it (`/hive decision approve <why>`, the form the PR
// reply options teach), read by hgithub.ParseTypedDecisionApproval so it
// accepts only what the un-park sweep records as that approval. Either binds to
// the head through its marker, or — for comments without one — by having
// been posted after the head (headPushedAt, when known). An edited comment
// never counts: collaborators can edit others' comments, and an edit to an
// existing comment is not a new instruction.
func workflowApprovalCommentActor(comment *gh.IssueComment, headSHA string, headPushedAt time.Time, appLogin string) (string, bool) {
	if comment == nil {
		return "", false
	}
	if created, updated := comment.GetCreatedAt().Time, comment.GetUpdatedAt().Time; !created.IsZero() && updated.After(created) {
		return "", false
	}
	body := comment.GetBody()
	author := strings.TrimSpace(hgithub.SafeGetLogin(comment.GetUser()))
	boundToHead := func(markerHead string) bool {
		if markerHead != "" {
			return strings.EqualFold(markerHead, headSHA)
		}
		created := comment.GetCreatedAt().Time
		return !headPushedAt.IsZero() && !created.IsZero() && !created.Before(headPushedAt)
	}
	if command, actor, head, ok := hgithub.ParsePRApprovalCommandComment(body); ok {
		if command != "/approve" || appLogin == "" || !strings.EqualFold(author, appLogin) {
			return "", false
		}
		if !boundToHead(head) {
			return "", false
		}
		return actor, true
	}
	if !hgithub.IsPersonLogin(comment.GetUser(), appLogin) {
		return "", false
	}
	if delegatedecision.IsDelegatedComment(body) {
		// The delegate's own comment keeps the rule it had before a
		// rationale was accepted: the bare command alone on the first line.
		line := strings.ToLower(strings.Join(strings.Fields(firstCommentLine(body)), " "))
		if line != workflowApprovalDelegateCommand || !boundToHead("") {
			return "", false
		}
		return author, true
	}
	if _, ok := hgithub.ParseTypedDecisionApproval(body); !ok || typedApprovalConditional(body) || !boundToHead("") {
		return "", false
	}
	return author, true
}

// workflowApprovalConditionWords open a reason that makes the approval
// conditional ("approve but rename the job first", "approve once CI is
// green"). The un-park sweep still records such a reply as the approval,
// but a gate that lets a person's approval merge a change unattended (the
// workflow fence, the human-merge owner approval) waits for an
// unconditional one.
var workflowApprovalConditionWords = map[string]bool{
	"but": true, "after": true, "once": true, "if": true, "when": true,
	"until": true, "unless": true, "pending": true, "provided": true,
	"only": true, "however": true, "though": true, "although": true,
	"except": true, "contingent": true, "conditional": true, "assuming": true,
	"caveat": true,
}

// typedApprovalConditional reports whether the reason on a typed
// `/hive decision approve` command line carries a condition word anywhere
// ("approve only after the rename", "approve, with the caveat that ..."),
// not only right after the command: the heuristic leans to holding, since a
// wrong hold costs the merger one bare `/hive decision approve` while a
// wrong release merges a workflow change early. Only the command line is
// read: a reason in a later paragraph is commentary, and the bare command
// alone on its line released the fence before a same-line reason was
// accepted.
func typedApprovalConditional(body string) bool {
	words := strings.Fields(firstCommentLine(body))
	if len(words) < 4 {
		return false
	}
	for _, w := range words[3:] {
		if workflowApprovalConditionWords[strings.ToLower(strings.Trim(w, ".,:;!?()[]\"'"))] {
			return true
		}
	}
	return false
}

// firstCommentLine returns the first non-empty line of body, trimmed; a
// quoted or fenced first line yields "" so a quoted command never counts.
func firstCommentLine(body string) string {
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, ">") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			return ""
		}
		return line
	}
	return ""
}

// hasCommentWithPrefix reports whether any comment body starts with prefix.
func hasCommentWithPrefix(comments []*gh.IssueComment, prefix string) bool {
	for _, comment := range comments {
		if comment != nil && strings.HasPrefix(comment.GetBody(), prefix) {
			return true
		}
	}
	return false
}

// workflowApprovalMarker is the first line of the audit comment for a head.
func workflowApprovalMarker(headSHA string) string {
	return workflowApprovalMarkerPrefix + " head=" + strings.ToLower(headSHA)
}

// workflowApprovalComment is the audit comment body. verdictState says what
// the approval did about a reviewer verdict that asks for a person: an
// owner told only "merges once the gates clear" while the verdict still
// held the PR waited hours for a merge that never came
// (Danathar/zfs-aurora-complex#254). A carried approval names the head it
// was given on (from=) and says why it still stands. On a repo whose hive
// auto-merge is off (autoMergeOff) the hive never merges, so the comment
// says a person does (projectbluefin/actions#752 was told "the hive merges
// this PR itself" and sat open).
func workflowApprovalComment(headSHA string, approval workflowApproval, verdictState int, autoMergeOff bool) string {
	approver := approval.Login
	marker := workflowApprovalMarker(headSHA) + " by=" + strings.ToLower(approver)
	merges, offNote := "the hive merges this PR itself", ""
	if autoMergeOff {
		merges, offNote = "a person merges it", " (hive auto-merge does not run for this repository, so the hive never merges it)"
	}
	gates := merges + " once the usual gates (CI, soak, holds, review verdict) are clear" + offNote + "."
	switch verdictState {
	case workflowApprovalVerdictAnswered:
		gates = "the same approval answers the review swarm's `requires_human` question on this head, and " + merges + " once the usual gates (CI, soak, holds) are clear" + offNote + "."
	case workflowApprovalVerdictOpen:
		gates = "the review swarm's `requires_human` verdict on this head still holds the PR. A trusted merger's `/hive decision approve` reply (or the dashboard's approval) answers it, as does a `/hive approve` reply posted after the verdict; then " + merges + " once the usual gates (CI, soak, holds) are clear" + offNote + "."
	}
	if approval.CarriedFrom != "" {
		// The approval was on an earlier head; head only merges the base in
		// (the PR's diff is unchanged), so say so rather than claim this head.
		return marker + " from=" + strings.ToLower(approval.CarriedFrom) + " -->\n" +
			"@" + approver + " approved head `" + shortSHA(approval.CarriedFrom) + "`, which edits " + contributorLaneFencedFileList + ". Head `" + shortSHA(headSHA) + "` is only the hive's own merge of the base branch into it — the PR's diff is unchanged — so that approval still releases the hive's workflow-file fence: " + gates + " Any other push re-arms the fence until the new head is approved again."
	}
	return marker + " -->\n" +
		"@" + approver + " approved head `" + shortSHA(headSHA) + "`, which edits " + contributorLaneFencedFileList + ". That explicit owner approval releases the hive's workflow-file fence: " + gates + " A new push re-arms the fence until the new head is approved again; the hive's own merge of the base branch, which leaves the diff unchanged, does not."
}

// commentWorkflowApproval posts the audit comment once per head: an existing
// marker on the PR, or a prior effects claim, suppresses it.
func (c *Engine) commentWorkflowApproval(ctx context.Context, owner, repo string, number int, headSHA string, approval workflowApproval, verdictState int, autoMergeOff bool) error {
	marker := workflowApprovalMarker(headSHA)
	body := workflowApprovalComment(headSHA, approval, verdictState, autoMergeOff)
	_, err := effects.Execute(hgithub.WithRESTCaller(ctx, workflowApprovalRESTCaller), c.mutation, effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindIssueComment,
		Target: strconv.Itoa(number),
		Actor:  "automerge",
		Inputs: map[string]string{"head_sha": headSHA, "body": effects.StableDigest(marker)},
	}, func(ctx context.Context) (effects.Result, error) {
		comment, _, apiErr := c.gh.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)})
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		c.noteOwnStageComment(owner, repo, number)
		return effects.Result{Provenance: comment.GetHTMLURL()}, nil
	})
	return err
}

// workflowFenceMergeUnauthorized handles a merge failure on a PR whose
// workflow-path fence owner approval released, or whose fenced-file edits
// workflow_fence_scope left outside the fence. When GitHub refused the merge
// for want of the App's `workflows` permission, it marks the PR unauthorized
// for merge-workflow-path and returns the workflow-path reason — the
// pre-#14664 outcome, which the stage engine routes to 090 "click Merge" for
// an approved head. Any other failure, or a PR whose fence did not trip,
// returns "" so the caller's usual handling runs.
func (c *Engine) workflowFenceMergeUnauthorized(ctx context.Context, displayRepo, owner, repo string, eval contributorLaneEval, err error) string {
	if (eval.workflowApprover == "" && !eval.workflowUnfenced) || !isWorkflowsPermissionMergeError(err) {
		return ""
	}
	c.warn("workflow-path merge refused: App lacks workflows permission", "repo", displayRepo, "pr", eval.pr.GetNumber(), "head", eval.headSHA, "approver", eval.workflowApprover, "outside_fence_scope", eval.workflowUnfenced, "error", err)
	c.markUnauthorized(ctx, displayRepo, owner, repo, eval.pr, eval.pr.GetNumber(), eval.headSHA, unauthorizedStepMergeWorkflowPath, unauthorizedPermissionWorkflowsWrite, mergeWorkflowPathHumanAction())
	return contributorLaneReasonWorkflowPath
}

// mergeWorkflowPathHumanAction is the human step named in the
// hive:unauthorized comment for a refused workflow-path merge.
func mergeWorkflowPathHumanAction() string {
	return "A maintainer must click **Merge** on GitHub (the approval already stands), or grant the App `" + unauthorizedPermissionWorkflowsWrite + "` so the hive can merge approved workflow-path PRs itself."
}

// isWorkflowsPermissionMergeError reports whether GitHub refused a merge
// because the App installation lacks the `workflows` permission: the
// generic 403 "Resource not accessible by integration", or a 403 / 422
// whose message names the workflow permission (`refusing to allow a GitHub
// App to create or update workflow … without workflows permission`).
func isWorkflowsPermissionMergeError(err error) bool {
	if err == nil {
		return false
	}
	if isResourceNotAccessible(err) {
		return true
	}
	var ghErr *gh.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	if code := ghErr.Response.StatusCode; code != http.StatusForbidden && code != http.StatusUnprocessableEntity {
		return false
	}
	msg := strings.ToLower(ghErr.Message)
	if msg == "" {
		msg = strings.ToLower(ghErr.Error())
	}
	return strings.Contains(msg, "workflow") && strings.Contains(msg, "permission")
}
