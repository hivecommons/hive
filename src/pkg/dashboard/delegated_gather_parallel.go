package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The delegated decision's forge reads, side by side.
//
// "Let hive decide" read a PR with eight to fourteen GitHub round trips one
// after another: the issue, the PR, the author's activity (commits, comments,
// reviews, review comments), each competing PR, the merged-supersession
// lookup, the head's status and check runs, the reviews again, the changed
// files, the author's permission, and then the comments twice more for the
// orphaned-adoption check and the prior decision. Each trip also takes its
// turn in the shared pacer. On a busy hive the preview dialog sat on its
// skeleton for the sum of them.
//
// None of those reads needs another's answer once the PR itself is known,
// so they now run at once and the wait is the slowest chain, not the sum.
// The facts they produce and the order errors are reported in are unchanged.

// The preview's read bounds. They are variables so a test can shorten them;
// nothing else assigns them.
var (
	// delegatedPlanReadTimeout bounds one branch of the preview's gather
	// (a chain of dependent reads, pacing waits included). A branch the
	// decision cannot do without fails the attempt when it runs out; the
	// preview's retry and its budget answer take it from there.
	delegatedPlanReadTimeout = 15 * time.Second
	// delegatedPlanOptionalReadTimeout bounds a read whose failure the
	// gather already tolerates (the changed files when no reviewer question
	// needs them, the author's repository permission). Past it the preview
	// answers without the signal and says which one it did not read.
	delegatedPlanOptionalReadTimeout = 2 * time.Second
	// delegatedPlanBudgetOverride, when non-zero, replaces the preview
	// budget. A test sets it between requests: writing the config instead
	// would race a gather still reading it.
	delegatedPlanBudgetOverride time.Duration
)

// delegatedPlanSlowRetryAfterS is the Retry-After of the "still reading"
// answer: the gather is already running, so asking again a moment later
// joins it.
const delegatedPlanSlowRetryAfterS = 1

// The signals a preview may leave unread, as the dialog names them.
const (
	delegatedUnreadFiles      = "the changed files"
	delegatedUnreadPermission = "the author's repository permission"
)

// delegatedGatherOpts are the read bounds of one gather. The zero value is
// the decision's own gather: no bound beyond the caller's context.
type delegatedGatherOpts struct {
	// readTimeout bounds each required branch; 0 leaves it to ctx.
	readTimeout time.Duration
	// optionalTimeout bounds each optional read; 0 leaves it to ctx.
	optionalTimeout time.Duration
	// trackerMaxAge is how old the published tracker rows that name the
	// competing PRs may be; 0 builds the tracker afresh.
	trackerMaxAge time.Duration
}

// bound returns ctx limited to d, or ctx itself when d is 0.
func (delegatedGatherOpts) bound(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

// delegatedGatherReport is what a gather could not read inside its optional
// bound. Empty for a gather that read everything.
type delegatedGatherReport struct {
	Unread []string
}

// delegatedPlanBudget is decisions.delegate.preview_budget (default 3s).
func (s *Server) delegatedPlanBudget() time.Duration {
	if delegatedPlanBudgetOverride > 0 {
		return delegatedPlanBudgetOverride
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultDelegateDecisionPreviewBudget
	}
	return s.deps.Config.Decisions.Delegate.PreviewBudgetDuration()
}

// delegatedPlanSlowFailure is the preview's answer when its budget ran out
// with the gather still reading. Like every plan failure it is a 4xx the
// hosted Ingress leaves alone; it is retryable, and asking again joins the
// gather already in flight. A click gets it only for an item the board cannot
// preview meanwhile (serveDelegatedPlanFromBoard). started is when the gather
// began: the hint says until when it goes on.
func delegatedPlanSlowFailure(repoFull string, number int, budget, elapsed time.Duration, hive string, started time.Time) delegatedPlanFailure {
	return delegatedPlanFailure{
		Error:      fmt.Sprintf("still reading %s#%d from GitHub after %s", repoFull, number, budget),
		Reason:     delegatedPlanReasonSlow,
		Retryable:  true,
		ElapsedMS:  elapsed.Milliseconds(),
		Hive:       hive,
		Hint:       delegatedPlanSlowHint(ghpkg.PacingQueueETA(), started.Add(delegatedPlanGatherTimeout)),
		status:     http.StatusFailedDependency,
		retryAfter: delegatedPlanSlowRetryAfterS * time.Second,
	}
}

// delegatedPlanSlowHint says why the preview is not in yet and until when the
// hive goes on reading. It names a rate limit only while the hive really is
// spacing its requests (queue is the wait for the next one): the old text
// offered that as one of two guesses on every slow answer, and sent readers
// looking for an API budget problem when the hive itself was slow.
func delegatedPlanSlowHint(queue time.Duration, until time.Time) string {
	why := "The reads did not finish in time, and the board has no complete state of this item to preview from."
	if queue > 0 {
		why = fmt.Sprintf("The hive is spacing out its GitHub requests after a rate limit: the next one goes out in about %ds.", int(math.Ceil(queue.Seconds())))
	}
	return why + " The hive goes on reading until " + until.UTC().Format("15:04:05Z") + " and keeps the answer: Retry shows it as soon as it is in."
}

// delegatedPlanUncheckedWith appends what the gather left unread to the
// plan's "not checked" caveat, so a preview built without a signal says so.
func delegatedPlanUncheckedWith(unchecked string, unread []string) string {
	if len(unread) == 0 {
		return unchecked
	}
	note := "Not read in time: " + strings.Join(unread, ", ") + ". The preview treats it as unknown; the decision reads it again before acting."
	if unchecked == "" {
		return note
	}
	return unchecked + " " + note
}

// delegatedCommentsFn lists an item's recent comments, at most once however
// many readers ask.
type delegatedCommentsFn func() ([]*gh.IssueComment, error)

// delegatedCommentsOnce returns a lister for repoFull#number's first
// delegatedDecisionGatherLimit comments that reads GitHub on its first call
// only. The blocker ledger, the orphaned-adoption check and the prior
// decision each listed them separately.
func (s *Server) delegatedCommentsOnce(ctx context.Context, repoFull string, number int) delegatedCommentsFn {
	var (
		once     sync.Once
		comments []*gh.IssueComment
		err      error
	)
	return func() ([]*gh.IssueComment, error) {
		once.Do(func() {
			if s == nil || s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
				err = errDelegatedPlanNoGitHub
				return
			}
			owner, repoName, _ := strings.Cut(repoFull, "/")
			comments, _, err = s.deps.GHClient.GoGitHub().Issues.ListComments(ctx, owner, repoName, number, &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: delegatedDecisionGatherLimit}})
		})
		return comments, err
	}
}

// delegatedPull is a PR read that may already be under way.
type delegatedPull struct {
	fetch func() (*gh.PullRequest, error)
	done  chan struct{}
	stop  context.CancelFunc
	pr    *gh.PullRequest
	err   error
}

// delegatedPullAhead prepares the PR read of owner/repo#number. With ahead
// it starts at once, beside the issue read; without, it runs when get asks.
func delegatedPullAhead(ctx context.Context, api *gh.Client, owner, repoName string, number int, ahead bool) *delegatedPull {
	ctx, stop := context.WithCancel(ctx)
	p := &delegatedPull{stop: stop}
	p.fetch = func() (*gh.PullRequest, error) {
		pr, _, err := api.PullRequests.Get(ctx, owner, repoName, number)
		return pr, err
	}
	if ahead {
		p.done = make(chan struct{})
		go func() {
			defer close(p.done)
			p.pr, p.err = p.fetch()
		}()
	}
	return p
}

// get returns the PR, waiting for the read started ahead or running it now.
func (p *delegatedPull) get() (*gh.PullRequest, error) {
	defer p.stop()
	if p.done == nil {
		return p.fetch()
	}
	<-p.done
	return p.pr, p.err
}

// discard abandons a read started ahead and waits for it to return.
func (p *delegatedPull) discard() {
	p.stop()
	if p.done != nil {
		<-p.done
	}
}

// gatherDelegatedPRFacts fills in with everything the decider reads about
// an open PR. The stage engine's record is read first (it is local, and says
// whether a reviewer question makes the changed files required); the forge
// reads then run side by side and are folded in in the order the sequential
// gather used, so a failing read reports the same error it always did.
func (s *Server) gatherDelegatedPRFacts(ctx context.Context, repoFull string, number int, pr *gh.PullRequest, in *delegatedecision.Input, push *adoptedPushFacts, req delegatedDecisionRequest, opts delegatedGatherOpts) (delegatedGatherReport, error) {
	var report delegatedGatherReport
	client := s.deps.GHClient
	api := client.GoGitHub()
	owner, repoName, _ := strings.Cut(repoFull, "/")
	in.HeadSHA = strings.TrimSpace(pr.GetHead().GetSHA())
	in.Title, in.Body = pr.GetTitle(), pr.GetBody()
	headRepo := pr.GetHead().GetRepo().GetFullName()
	push.Fork = headRepo == "" || !strings.EqualFold(headRepo, repoFull)
	push.MaintainerCanModify = pr.GetMaintainerCanModify()
	for _, l := range pr.Labels {
		if name := l.GetName(); name != "" && !slices.Contains(in.Labels, name) {
			in.Labels = append(in.Labels, name)
		}
	}
	author := strings.TrimSpace(pr.GetUser().GetLogin())
	in.Author = author
	in.HiveAuthored = client.IsHiveAuthorLogin(author)
	in.TrustedAuthor = in.HiveAuthored
	// The PR decision paths' registry read (prOpenedByClanker): a login
	// that runs a registered relay which has proved it owns the login
	// carries a direction to the author's own hive.
	in.VerifiedRelayAuthor = client.IsVerifiedRelayContributorLogin(author)
	// Who wrote it is read from labels and config, and both the PR-context
	// and the ladder branches below start from it.
	in.HumanAuthor = s.delegatedHumanAuthor(in.Labels)
	in.OwnerAuthor = s.delegatedOwnerLogin(in.Author)
	s.gatherDelegatedRecordedPark(repoFull, number, pr.GetHead().GetSHA(), in)
	// The confirmation a standing hand-off names may lift only the hive's
	// own needs-human — the one hold a trusted merger's /hive approve
	// lifts — so the live gather attributes the kept hold before the
	// decider acts (hivecommons/hive#28783). The board's fallback plan
	// reads nothing from the forge and leaves the step with the person.
	if in.ReviewerHandoffConfirm && !delegatedHandoffHoldIsHivesOwn(ctx, client, repoFull, number, in.Labels) {
		in.ReviewerHandoffConfirm = false
	}
	// The in-pod adjudicator's hand-off (hivecommons/hive#28783): the kick
	// contract has it post the verdict through the relay and apply the label
	// itself, so no ruling reached the ledger and the read above found
	// nothing. The relayed review is the record instead — the hive's own
	// adjudicator identity, the hand-off prefix opening it, at exactly this
	// head — and it is never confirmable (a comment carries no kept code).
	// The board's plan reads nothing from the forge, so it leaves such a
	// head to this read; the live decision is the one that acts.
	if !in.ReviewerHandoff && stageTrackerHasLabel(in.Labels, ownershipLabelReviewerHandoff) {
		if step, ok := delegatedRelayedReviewerHandoff(ctx, s.logger, client, repoFull, number, in.HeadSHA); ok {
			in.ReviewerHandoff, in.ReviewerHandoffStep, in.ReviewerHandoffConfirm = true, step, false
		}
	}
	state := strings.ToLower(pr.GetMergeableState())

	// Each branch fills its own copy of the input, or its own result, so no
	// two goroutines write the same memory; the copies are folded in below.
	prContext, ladder := *in, *in
	var (
		wg                                      sync.WaitGroup
		contextErr, ladderErr, ciErr, reviewErr error
		filesErr, permErr                       error
		filesLate, permLate                     bool
		ci                                      delegatedHeadCIState
		changesRequestedBy, changesOnOlder      []string
		files                                   []*gh.CommitFile
		permission                              string
	)
	branch := func(limit time.Duration, run func(ctx context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bctx, cancel := opts.bound(ctx, limit)
			defer cancel()
			run(bctx)
		}()
	}
	branch(opts.readTimeout, func(ctx context.Context) {
		contextErr = s.gatherDelegatedPRContext(ctx, repoFull, pr, &prContext, opts.trackerMaxAge)
	})
	branch(opts.readTimeout, func(ctx context.Context) {
		ladderErr = s.gatherDelegatedLadderInput(ctx, repoFull, pr, &ladder)
	})
	branch(opts.readTimeout, func(ctx context.Context) {
		ci, ciErr = delegatedHeadCI(ctx, api, owner, repoName, pr, state)
	})
	branch(opts.readTimeout, func(ctx context.Context) {
		changesRequestedBy, changesOnOlder, reviewErr = s.delegatedChangesRequestedBy(ctx, api, owner, repoName, number, pr.GetHead().GetSHA())
	})
	// A reviewer's question is classified from the changed files, so they
	// are required then; otherwise a failed listing was always tolerated.
	filesRequired := in.Question != ""
	filesLimit := opts.optionalTimeout
	if filesRequired {
		filesLimit = opts.readTimeout
	}
	branch(filesLimit, func(ctx context.Context) {
		files, filesErr = delegatedPRFiles(ctx, api, owner, repoName, number)
		filesLate = filesErr != nil && ctx.Err() != nil
	})
	askPermission := !in.TrustedAuthor && author != ""
	if askPermission {
		branch(opts.optionalTimeout, func(ctx context.Context) {
			var perm *gh.RepositoryPermissionLevel
			if perm, _, permErr = api.Repositories.GetPermissionLevel(ctx, owner, repoName, author); permErr == nil {
				permission = strings.ToLower(perm.GetPermission())
			}
			permLate = permErr != nil && ctx.Err() != nil
		})
	}
	wg.Wait()

	if contextErr != nil {
		return report, contextErr
	}
	in.ContributorOnline, in.Competing = prContext.ContributorOnline, prContext.Competing
	in.IssueClaimHolder, in.IssueClaimIssue = prContext.IssueClaimHolder, prContext.IssueClaimIssue
	in.TrainDuplicateOf, in.TrainDuplicateIssue = prContext.TrainDuplicateOf, prContext.TrainDuplicateIssue
	in.ClaimConflictWith, in.ClaimConflictIssue = prContext.ClaimConflictWith, prContext.ClaimConflictIssue
	if ladderErr != nil {
		return report, ladderErr
	}
	in.RepoPaused, in.AuthorTooling = ladder.RepoPaused, ladder.AuthorTooling
	in.SupersededBy, in.ReworkPickedUp = ladder.SupersededBy, ladder.ReworkPickedUp
	in.DiffEmpty = ghpkg.PRChangedFilesClaimsEmpty(pr)
	in.Conflicting = state == "dirty" || (pr.Mergeable != nil && !pr.GetMergeable())
	if ciErr != nil {
		return report, fmt.Errorf("reading checks for %s#%d: %w", repoFull, number, ciErr)
	}
	in.CIGreen, in.CIPending, in.RedChecks = ci.green, ci.pending, ci.red
	if reviewErr != nil {
		return report, fmt.Errorf("reading reviews for %s#%d: %w", repoFull, number, reviewErr)
	}
	in.ChangesRequestedBy = changesRequestedBy
	in.ReReviewFrom = s.delegatedReReviewFrom(repoFull, number, pr, changesRequestedBy, changesOnOlder)
	in.ForkGuardChecks = s.delegatedForkGuard(repoFull, number, in.HeadSHA, push.Fork, ci.red)
	in.SentinelReason = s.delegatedSentinelReason(repoFull, number, pr.GetHead().GetSHA(), req.SentinelReason)
	if filesErr != nil && filesRequired {
		return report, fmt.Errorf("reading files to classify reviewer question for %s#%d: %w", repoFull, number, filesErr)
	}
	// A read cut short by its own bound, with the gather as a whole (ctx)
	// still going, is a signal left unread rather than a failed gather.
	if filesLate && ctx.Err() == nil {
		report.Unread = append(report.Unread, delegatedUnreadFiles)
	}
	var questionFiles []review.DecisionQuestionFile
	in.LowRiskPaths = len(files) > 0
	for _, f := range files {
		if !delegatedLowRiskPath(f.GetFilename()) {
			in.LowRiskPaths = false
		}
		if delegatedWorkflowPath(f.GetFilename()) {
			in.WorkflowPath = true
		}
		questionFiles = append(questionFiles, review.DecisionQuestionFile{Path: f.GetFilename(), Patch: f.GetPatch()})
		if prev := f.GetPreviousFilename(); prev != "" && prev != f.GetFilename() {
			questionFiles = append(questionFiles, review.DecisionQuestionFile{Path: prev})
		}
	}
	class, _ := review.ClassifyDecisionQuestion(review.DecisionQuestionInput{
		Question: in.Question, HiveAuthored: in.HiveAuthored || in.AdoptedByHive,
		CIGreen: in.CIGreen, Files: questionFiles,
	})
	in.SignOffQuestion = class == review.DecisionQuestionPolicySignOff
	// The read-only workflow permission release (hivecommons/hive#27328):
	// the proof runs only on a security-routed head whose sole holdout the
	// security perspective is, and only when the operator opted in. A
	// failed or bounded read leaves it unset, which fails closed in the
	// policy (the head stays a person's).
	if in.SecurityRequiresPerson && in.SecuritySoleHoldout && s.requiresHumanReadOnlyScopesEnabled() && filesErr == nil {
		proofCtx, cancel := opts.bound(ctx, opts.readTimeout)
		in.SecurityReadOnlyScopes = provedReadOnlyScopes(proofCtx, api, owner, repoName, pr, files)
		cancel()
	}
	if askPermission {
		switch permission {
		case "admin", "write", "maintain":
			in.TrustedAuthor = true
		}
		if permLate && ctx.Err() == nil {
			report.Unread = append(report.Unread, delegatedUnreadPermission)
		}
	}
	return report, nil
}

// delegatedPRFiles lists the PR's changed files, every page. On a failed
// page it returns the pages read so far with the error, as the sequential
// gather kept them.
func delegatedPRFiles(ctx context.Context, api *gh.Client, owner, repoName string, number int) ([]*gh.CommitFile, error) {
	var out []*gh.CommitFile
	opt := &gh.ListOptions{PerPage: delegatedDecisionGatherLimit}
	for {
		files, resp, err := api.PullRequests.ListFiles(ctx, owner, repoName, number, opt)
		if err != nil {
			return out, err
		}
		out = append(out, files...)
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opt.Page = resp.NextPage
	}
}
