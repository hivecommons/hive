package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The "Let hive decide" preview from the board.
//
// The preview reads the item live from GitHub. When GitHub refuses for quota,
// fails, or the reads do not finish inside decisions.delegate.preview_budget,
// the dialog had nothing to show, and its button stays off without a preview.
// The hive already holds most of what the rules read: the board's row (head,
// labels, mergeability, CI), the stage record, the review verdicts and the
// claims ledger. So a click is then answered from those, with no GitHub read.
// The plan says that it came from the board, why, and what it did not read; it
// offers no merge button, and it is never cached. The decision itself still
// reads the item live before it acts.

const (
	// delegatedPlanSourceBoard is delegatedDecisionPlan.Source for a plan
	// built from the board.
	delegatedPlanSourceBoard = "board"
	// delegatedPlanBoardProbeTimeout bounds the one remote question a
	// board plan can ask: the App installation's permissions, for an item
	// parked on a missing one. Unanswered reads as not granted.
	delegatedPlanBoardProbeTimeout = time.Second
)

// What a board plan did not read, as the dialog names it.
const (
	delegatedUnreadReviews  = "reviews on GitHub"
	delegatedUnreadComments = "comments"
	delegatedUnreadActivity = "the author's recent activity"
	delegatedUnreadMerged   = "whether a merged pull request already did this"
	delegatedUnreadChecks   = "the head's checks"
)

// errDelegatedPlanFromBoard is the comment lister's answer for a board plan:
// the comments were not read.
var errDelegatedPlanFromBoard = errors.New("comments not read: the preview was built from the board")

// delegatedPlanBoardStandsIn reports whether the board may answer for a live
// read that failed with err: GitHub refused for quota or did not answer. A
// real answer (the item is closed, no access to it) stands.
func delegatedPlanBoardStandsIn(err error) bool {
	var notOpen *delegatedItemNotOpenError
	if errors.As(err, &notOpen) || errors.Is(err, errDelegatedPlanNoGitHub) {
		return false
	}
	return delegatedPlanRateLimited(err) || ghpkg.IsRetryableError(err) || errors.Is(err, context.DeadlineExceeded)
}

// delegatedPlanBoardCause is why the live read failed, in a clause for the
// plan's caveat. A quota refusal keeps the failure's own words, which say when
// it lifts.
func delegatedPlanBoardCause(err error, failure delegatedPlanFailure) string {
	if delegatedPlanRateLimited(err) {
		return failure.Error
	}
	return "GitHub did not answer the live read"
}

// serveDelegatedPlanFromBoard answers a click with the board's plan and
// reports whether it did. A prefetch is never answered this way: the
// dashboard would hold the board's plan for the click that follows, when the
// live one may be in by then.
func (s *Server) serveDelegatedPlanFromBoard(ctx context.Context, w http.ResponseWriter, r *http.Request, repoFull string, number int, itemType string, mergerRole bool, req delegatedDecisionRequest, cause string, start time.Time) bool {
	if r.Header.Get(delegatedPlanPrefetchHeader) == "1" {
		return false
	}
	plan, ok := s.delegatedPlanFromBoard(ctx, repoFull, number, itemType, mergerRole, req, cause)
	if !ok {
		return false
	}
	plan.itemProvenance = s.itemProvenanceFor(repoFull, number, time.Now())
	dur := time.Since(start)
	w.Header().Add("Server-Timing", delegatedPlanServerTiming(delegatedPlanCacheBoard, dur))
	if s.logger != nil {
		s.logger.Info("decide-delegated plan: answered from the board", "repo", repoFull, "number", number, "type", itemType, "cause", cause, "duration_ms", dur.Milliseconds())
	}
	out := plan.plain()
	jsonResponse(w, &out)
	return true
}

// delegatedPlanFromBoard is the preview built from what the hive already
// holds, false when the board does not list the item (or lists a PR without
// its head). It makes no GitHub read of the item.
func (s *Server) delegatedPlanFromBoard(ctx context.Context, repoFull string, number int, itemType string, mergerRole bool, req delegatedDecisionRequest, cause string) (*delegatedDecisionPlan, bool) {
	ctx, cancel := context.WithTimeout(ctx, delegatedPlanBoardProbeTimeout)
	defer cancel()
	in := delegatedecision.Input{Repo: repoFull, Number: number, ContributorOnline: true, OwnerConfirmed: true}
	in.Reasons = delegatedRequestReasons(req)
	var push adoptedPushFacts
	var unread []string
	if pr, ok := s.delegatedSnapshotPR(repoFull, number); ok {
		if strings.TrimSpace(pr.HeadSHA) == "" || !delegatedBoardOpen(pr.State) {
			return nil, false
		}
		itemType = "pr"
		unread = s.delegatedBoardPRInput(repoFull, pr, req, &in, &push)
		s.finishDelegatedInput(ctx, req, &in, &push)
		// The board keeps the number a PR supersedes, not the body that
		// finishDelegatedInput reads it from.
		if in.HiveAuthored && s.hiveSupersedingAutoMerge() {
			in.HiveSuperseding = pr.Supersedes > 0
		}
	} else if issue, ok := s.delegatedSnapshotIssue(repoFull, number); ok && itemType != "pr" {
		if !delegatedBoardOpen(issue.State) {
			return nil, false
		}
		client := s.deps.GHClient
		in.Kind = delegatedecision.KindIssue
		// The row's own question travels with the request, as in the live
		// gather (hivecommons/hive#27810).
		in.Question = delegatedIssueQuestion(req)
		in.Title, in.Body, in.Author = issue.Title, issue.Body, strings.TrimSpace(issue.Author)
		in.Labels = append([]string(nil), issue.Labels...)
		in.HiveAuthored = client.IsHiveAuthorLogin(in.Author)
		in.TrustedAuthor = in.HiveAuthored
		in.HumanOnly = issueHumanOnlyAsk(s.deps.Config, repoFull, in.Labels, in.Body)
		in.Options, in.RecommendedOption = client.IssueDecisionOptions(in.Body, &gh.User{Login: gh.Ptr(in.Author)}, nil)
		unread = []string{delegatedUnreadComments}
		s.finishDelegatedInput(ctx, req, &in, &push)
	} else {
		return nil, false
	}

	noComments := func() ([]*gh.IssueComment, error) { return nil, errDelegatedPlanFromBoard }
	// The rules alone: a decider turn reads the thread and calls a model.
	rules := func(_ context.Context, in delegatedecision.Input) (delegatedecision.Decision, []string) {
		return delegatedecision.Run(in), nil
	}
	plan := s.delegatedPlanFromInput(ctx, in, unread, noComments, rules, itemType, mergerRole, req)
	plan.Source = delegatedPlanSourceBoard
	plan.Unchecked = delegatedPlanBoardUnchecked(cause, unread)
	// A merge is only offered on facts read live.
	plan.MergeableAsIs = false
	kept := make([]StageTrackerDecisionOption, 0, len(plan.Alternatives))
	for _, alt := range plan.Alternatives {
		if alt.Action != decisionActionMergeNow && alt.Action != decisionActionQueueMerge {
			kept = append(kept, alt)
		}
	}
	plan.Alternatives = kept
	return plan, true
}

// delegatedBoardOpen reports whether a board row's state is open; the board
// lists open items and leaves the state empty on most of them.
func delegatedBoardOpen(state string) bool {
	return state == "" || strings.EqualFold(state, "open")
}

// delegatedPlanBoardUnchecked is a board plan's caveat: where it came from,
// why, and what it could not take into account.
func delegatedPlanBoardUnchecked(cause string, unread []string) string {
	return "Built from the hive's board, because " + strings.TrimSuffix(cause, ".") + ". Not read: " + strings.Join(unread, ", ") + ". The decision reads the item from GitHub before it acts, and may differ."
}

// delegatedBoardPRInput fills in with what the board's row and the hive's own
// records say about an open PR, the counterpart of gatherDelegatedPRFacts. It
// returns the signals only GitHub has. An unknown signal takes the value that
// asks least of the hive: the author counts as reachable, so the plan never
// proposes to take a PR over on missing evidence.
func (s *Server) delegatedBoardPRInput(repoFull string, row ghpkg.PullRequest, req delegatedDecisionRequest, in *delegatedecision.Input, push *adoptedPushFacts) []string {
	pr := delegatedBoardPull(row)
	client := s.deps.GHClient
	now := time.Now().UTC()
	in.Kind = delegatedecision.KindPR
	in.Title, in.HeadSHA, in.Author = row.Title, strings.TrimSpace(row.HeadSHA), strings.TrimSpace(row.Author)
	in.Labels = append([]string(nil), row.Labels...)
	in.HiveAuthored = row.AppAuthored || client.IsHiveAuthorLogin(in.Author)
	in.HumanAuthor = s.delegatedHumanAuthor(in.Labels)
	in.OwnerAuthor = s.delegatedOwnerLogin(in.Author)
	in.TrustedAuthor = in.HiveAuthored || in.OwnerAuthor || strings.EqualFold(row.AuthorAssociation, "OWNER")
	// The same registry read the GitHub path makes (gatherDelegatedPRFacts):
	// a login that runs a registered relay which has proved it owns the
	// login carries a direction to the author's own hive.
	in.VerifiedRelayAuthor = client.IsVerifiedRelayContributorLogin(in.Author)
	push.Fork, push.MaintainerCanModify = row.FromFork, row.MaintainerCanModify
	s.gatherDelegatedRecordedPark(repoFull, row.Number, in.HeadSHA, in)
	// The board reads nothing from the forge, so it cannot attribute the
	// hold a confirmation would lift: the plan leaves the step with the
	// person the verdict named, and the live decision — which the plan's
	// caveat says may differ — carries the confirmation out only when the
	// hold is the hive's own (hivecommons/hive#28783).
	in.ReviewerHandoffConfirm = false

	in.RepoPaused = client.RepoIsPaused(repoFull)
	in.AuthorTooling = s.delegatedAuthorTooling(in.Labels, in.OwnerAuthor)
	if !in.HiveAuthored && !in.PersonAuthored() {
		in.ReworkPickedUp = s.delegatedReworkPickedUp(repoFull, pr, in.Author, now)
	}
	in.Competing = s.delegatedBoardCompeting(repoFull, pr, now)
	in.IssueClaimHolder, in.IssueClaimIssue = s.delegatedIssueClaimHolder(repoFull, pr)
	in.TrainDuplicateOf, in.TrainDuplicateIssue = delegatedTrainDuplicate(s.stageStoreOrShared(), repoFull, row.Number)
	in.ClaimConflictWith, in.ClaimConflictIssue = delegatedClaimConflict(s.stageStoreOrShared(), repoFull, row.Number)

	in.DiffEmpty = row.DiffSizeKnown && row.DiffChangedFiles == 0 && row.DiffAdditions == 0 && row.DiffDeletions == 0
	in.Conflicting = strings.EqualFold(row.MergeableState, "dirty") || row.Mergeable == ghpkg.MergeableNo
	ci, checksKnown := delegatedBoardCI(row)
	in.CIGreen, in.CIPending, in.RedChecks = ci.green, ci.pending, ci.red
	in.ForkGuardChecks = s.delegatedForkGuard(repoFull, row.Number, in.HeadSHA, push.Fork, in.RedChecks)
	in.SentinelReason = s.delegatedSentinelReason(repoFull, row.Number, in.HeadSHA, req.SentinelReason)
	if in.Question != "" {
		// Without the changed files the question cannot be shown to be a
		// plain scope question, so it stays a person's sign-off unless the
		// classifier needs no files to rule that out.
		class, _ := review.ClassifyDecisionQuestion(review.DecisionQuestionInput{
			Question: in.Question, HiveAuthored: in.HiveAuthored || in.AdoptedByHive, CIGreen: in.CIGreen,
		})
		in.SignOffQuestion = class != review.DecisionQuestionIneligible
	}

	unread := []string{delegatedUnreadReviews, delegatedUnreadComments, delegatedUnreadFiles}
	if !checksKnown {
		unread = append(unread, delegatedUnreadChecks)
	}
	if !in.HiveAuthored {
		unread = append(unread, delegatedUnreadActivity, delegatedUnreadMerged)
		if !in.TrustedAuthor {
			unread = append(unread, delegatedUnreadPermission)
		}
	}
	return unread
}

// delegatedBoardCI is delegatedHeadCIOf from the board's row, and whether the
// row knows its checks at all. A row whose every failing check is one
// needs-human alone keeps red has no CI failure: its status reads "failure"
// only because of that check, so it is pending while checks run and green
// otherwise.
func delegatedBoardCI(row ghpkg.PullRequest) (delegatedHeadCIState, bool) {
	red := ghpkg.WithoutHeldPolicyChecks(row.Labels, row.FailingChecks)
	heldOnly := len(row.FailingChecks) > 0 && len(red) == 0
	switch {
	case len(red) > 0:
		return delegatedHeadCIState{red: append([]string(nil), red...)}, true
	case row.CIStatus == "success":
		return delegatedHeadCIState{green: true}, true
	case row.CIStatus == "pending" || row.CIChecksRunning:
		return delegatedHeadCIState{pending: true}, true
	case heldOnly:
		return delegatedHeadCIState{green: true}, true
	case row.CIStatus == "failure":
		// Red, with no check named.
		return delegatedHeadCIState{}, true
	}
	return delegatedHeadCIState{}, false
}

// delegatedBoardCompeting is delegatedCompeting from the board: the open PRs
// its pairing names for the same issue, as their own rows describe them.
func (s *Server) delegatedBoardCompeting(repoFull string, pr *gh.PullRequest, now time.Time) []delegatedecision.CompetingPR {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil
	}
	var out []delegatedecision.CompetingPR
	for _, number := range delegatedCompetingNumbers(s.delegatedTrackerItems(status, now, delegatedPlanBoardTTL), repoFull, pr) {
		row, ok := s.delegatedSnapshotPR(repoFull, number)
		if !ok || !delegatedBoardOpen(row.State) || row.BaseRef != pr.GetBase().GetRef() {
			continue
		}
		other := delegatedBoardPull(row)
		state := strings.ToLower(row.MergeableState)
		winner, _ := delegatedTrainDuplicate(s.stageStoreOrShared(), repoFull, number)
		out = append(out, delegatedecision.CompetingPR{
			Number:         number,
			HiveAuthored:   row.AppAuthored || s.deps.GHClient.IsHiveAuthorLogin(row.Author),
			PersonAuthored: s.delegatedPersonAuthoredCompetitor(other),
			Mergeable:      row.Mergeable == ghpkg.MergeableYes && !row.Draft && row.CIStatus == "success",
			Current:        state != "behind" && state != "unknown" && state != "" && !row.Draft,
			HeldDuplicate:  winner == pr.GetNumber(),
		})
	}
	return out
}

// delegatedBoardPull is a board row in the shape the gather's local helpers
// take. The board keeps no body, so what they parse from one is not found.
func delegatedBoardPull(row ghpkg.PullRequest) *gh.PullRequest {
	pr := &gh.PullRequest{
		Number:              gh.Ptr(row.Number),
		Title:               gh.Ptr(row.Title),
		State:               gh.Ptr("open"),
		Draft:               gh.Ptr(row.Draft),
		User:                &gh.User{Login: gh.Ptr(row.Author)},
		AuthorAssociation:   gh.Ptr(row.AuthorAssociation),
		MergeableState:      gh.Ptr(row.MergeableState),
		MaintainerCanModify: gh.Ptr(row.MaintainerCanModify),
		Head:                &gh.PullRequestBranch{SHA: gh.Ptr(row.HeadSHA), Ref: gh.Ptr(row.HeadRef)},
		Base:                &gh.PullRequestBranch{Ref: gh.Ptr(row.BaseRef)},
	}
	for _, name := range row.Labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(name)})
	}
	if !row.UpdatedAt.IsZero() {
		pr.UpdatedAt = &gh.Timestamp{Time: row.UpdatedAt}
	}
	return pr
}
