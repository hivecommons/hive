package mergelane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	ghub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// mergeMethodKey carries the calling path's merge method from Merge to the
// GitHub adapter's Merge, and the method actually used back.
type mergeMethodKey struct{}

type mergeMethod struct {
	requested string
	used      string
	solicited bool
}

// NativeMergeQueueReason is the refusal for a target branch that has GitHub's
// native merge queue (R22): the lane does not run there and Hive makes no
// direct merge into it.
func NativeMergeQueueReason(branch string) string {
	return fmt.Sprintf("target branch %q has GitHub's native merge queue: the serialized lane does not run for it and Hive makes no direct merge into it", branch)
}

// Merge is the ghub.SerializedLaneGate every merge path consults for a
// hive-serialized repository (#10889). The path has already applied all of
// its own gates. A branch with GitHub's native merge queue is refused before
// the lane runs; otherwise the PR records its eligibility and, only when it
// is at the front, runs one lane round that may end in the pinned merge.
func (l *Lane) Merge(ctx context.Context, req ghub.LaneMergeRequest) (ghub.LaneMergeResult, error) {
	if req.ReleaseGoneFronts {
		return l.releaseGoneFronts(ctx, req.Repo)
	}
	if req.ReadFront {
		return l.readFront(req.Repo, req.Branch)
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		p, err := l.opts.GitHub.PullRequest(ctx, req.Repo, req.Number)
		if err != nil {
			return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting, Reason: "reading the pull request failed: " + err.Error()}, nil
		}
		branch = p.Base
	}
	if err := validArgs(req.Repo, branch, req.Number); err != nil {
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeRefused, Reason: err.Error()}, err
	}
	if req.FrontOnly {
		return l.advanceRejectedFront(ctx, req.Repo, branch, req.Number)
	}
	if reason := l.nativeMergeQueue(ctx, req.Repo, branch); reason != "" {
		err := l.Release(req.Repo, branch, req.Number, reason)
		l.emit([]Event{{At: l.opts.Now(), Repo: req.Repo, Branch: branch, PR: req.Number, Action: ActionRefusal, Reason: reason}})
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeRefused, Reason: reason}, err
	}
	method := &mergeMethod{
		requested: req.Method,
		solicited: req.Path == ghub.PRAuditPathQueue || req.Path == ghub.PRAuditPathRelay || req.Path == ghub.PRAuditPathDashboard,
	}
	if !method.solicited {
		if reason := l.pathWriteSuppressed(ctx, req.Repo, branch, req.Number, req.Path); reason != "" {
			return l.refuseSuppressedPath(req.Repo, branch, req.Number, reason)
		}
	}
	dec, err := l.Acquire(req.Repo, branch, req.Number, req.Path)
	if err != nil || dec.Outcome == OutcomeDeferred {
		return ghub.LaneMergeResult{Outcome: string(dec.Outcome), Reason: dec.Reason}, err
	}
	ctx = context.WithValue(ctx, mergeMethodKey{}, method)
	dec, err = l.Advance(ctx, req.Repo, branch, req.Number, Authorizer(req.Authorize))
	res := ghub.LaneMergeResult{Outcome: string(dec.Outcome), Reason: dec.Reason, SHA: dec.MergeSHA, MergeError: dec.MergeError}
	if dec.Outcome == OutcomeMerged {
		res.Method = method.used
	}
	return res, err
}

// readFront reports the pull request at the front of repo/branch, 0 when the
// lane is empty. It reads the durable record only: no GitHub call, no write.
func (l *Lane) readFront(repo, branch string) (ghub.LaneMergeResult, error) {
	rec, _, err := l.Snapshot(repo, branch)
	if err != nil {
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting, Reason: "reading the lane failed: " + err.Error()}, err
	}
	res := ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting}
	if rec.Front != nil {
		res.FrontPR = rec.Front.PR
	}
	return res, nil
}

// PathWriteChecker is an optional GitHub capability: it reports, without
// writing, whether the merge path in ctx may update and merge PR number. It
// returns an error wrapping writeback.ErrSuppressed when writeback
// containment would refuse both (RESTGitHub: the check UpdateBranch and
// Merge apply); any other error means the answer is not known.
type PathWriteChecker interface {
	PathCanWrite(ctx context.Context, repo string, number int) error
}

// pathWriteSuppressed returns a refusal when an unsolicited merge path (the
// automerge sweep lanes) cannot write to pr: writeback containment refuses
// its branch update and merge alike, so as the front it could only hold the
// lane until the front timeout while queued pull requests waited. Such a PR
// takes no lane place. An admitted waiter is not re-checked, so waiting
// costs no extra GitHub call; it is checked again once it is the front.
func (l *Lane) pathWriteSuppressed(ctx context.Context, repo, branch string, pr int, path string) string {
	checker, ok := l.opts.GitHub.(PathWriteChecker)
	if !ok {
		return ""
	}
	rec, _, err := l.Snapshot(repo, branch)
	if err != nil {
		return ""
	}
	if (rec.Front == nil || rec.Front.PR != pr) && rec.waiterIndex(pr) >= 0 {
		return ""
	}
	err = checker.PathCanWrite(ctx, repo, pr)
	if !errors.Is(err, writeback.ErrSuppressed) {
		return ""
	}
	if path == "" {
		path = "calling"
	}
	return fmt.Sprintf("the %s merge path cannot update or merge this pull request, so it takes no lane place: %v", path, err)
}

// refuseSuppressedPath refuses pr with reason. A PR already in the lane
// leaves it (a front ends and the oldest waiter is promoted) and the refusal
// is audited once; a PR outside the lane is not recorded, so asking again on
// every sweep changes nothing.
func (l *Lane) refuseSuppressedPath(repo, branch string, pr int, reason string) (ghub.LaneMergeResult, error) {
	res := ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeRefused, Reason: reason}
	rec, _, err := l.Snapshot(repo, branch)
	if err != nil {
		return res, err
	}
	if (rec.Front == nil || rec.Front.PR != pr) && rec.waiterIndex(pr) < 0 {
		return res, nil
	}
	err = l.Release(repo, branch, pr, reason)
	l.emit([]Event{{At: l.opts.Now(), Repo: repo, Branch: branch, PR: pr, Action: ActionRefusal, Reason: reason}})
	return res, err
}

// advanceRejectedFront serves a merge path that rejected pr before the lane
// gate (#11023). A PR that is not the front is neither recorded nor read on
// GitHub. The front runs one round without the path's authorization, so it
// never merges, but it leaves with the lane's own reason (a failed required
// check, a hold label, a draft, ...) instead of holding the front until the
// front timeout.
func (l *Lane) advanceRejectedFront(ctx context.Context, repo, branch string, pr int) (ghub.LaneMergeResult, error) {
	rec, _, err := l.Snapshot(repo, branch)
	if err != nil {
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting, Reason: "reading the lane failed: " + err.Error()}, err
	}
	if rec.Front == nil || rec.Front.PR != pr {
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeDeferred, Reason: ReasonNotAtFront}, nil
	}
	dec, err := l.Advance(ctx, repo, branch, pr, nil)
	return ghub.LaneMergeResult{Outcome: string(dec.Outcome), Reason: dec.Reason}, err
}

// releaseGoneFronts serves the sweep's once-per-pass front check: every front
// of repo whose PR can no longer merge into its branch leaves at once. The
// outcome is left when any front left, with one "#N: reason" per front.
func (l *Lane) releaseGoneFronts(ctx context.Context, repo string) (ghub.LaneMergeResult, error) {
	if strings.TrimSpace(repo) == "" {
		err := errors.New("mergelane: a repo is required to check its fronts")
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeRefused, Reason: err.Error()}, err
	}
	recs, err := l.opts.Store.Lanes(repo)
	if err != nil {
		return ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting, Reason: "reading the lane failed: " + err.Error()}, err
	}
	res := ghub.LaneMergeResult{Outcome: ghub.LaneOutcomeWaiting}
	var left []string
	var errs []error
	for _, rec := range recs {
		if rec.Front == nil {
			continue
		}
		reason, err := l.releaseGoneFront(ctx, rec.Repo, rec.Branch, rec.Front.PR)
		if err != nil {
			errs = append(errs, err)
		}
		if reason != "" {
			left = append(left, fmt.Sprintf("#%d: %s", rec.Front.PR, reason))
		}
	}
	if len(left) > 0 {
		res.Outcome, res.Reason = ghub.LaneOutcomeLeft, strings.Join(left, "; ")
	}
	return res, errors.Join(errs...)
}

// nativeMergeQueue returns a refusal when branch has GitHub's native merge
// queue or when that cannot be established (fail closed).
func (l *Lane) nativeMergeQueue(ctx context.Context, repo, branch string) string {
	rules := l.opts.GitHub.RequiredChecks(ctx, repo, branch)
	if !rules.MergeQueueKnown {
		reason := rules.Reason
		if reason == "" {
			reason = "branch rules unreadable"
		}
		return fmt.Sprintf("could not establish whether target branch %q has GitHub's native merge queue (%s): no merge", branch, reason)
	}
	if rules.MergeQueue {
		return NativeMergeQueueReason(branch)
	}
	return ""
}

// laneWriteKind is the writeback kind the lane's branch update and merge are
// contained under; PathCanWrite asks the same question before a PR takes a
// lane place.
const laneWriteKind = writeback.KindContributorAdopt

// RESTGitHub is the lane's GitHub over the hive's App client. Client is read
// on every call so a rebuilt client is followed. Reads are live.
type RESTGitHub struct {
	Client func() *ghub.Client
	// ConfigRequiredChecks returns auto_merge.required_checks and whether it
	// is declared.
	ConfigRequiredChecks func() (map[string]bool, bool)
}

func (g *RESTGitHub) rest(repo string) (*ghub.Client, *gh.Client, string, string, error) {
	var c *ghub.Client
	if g != nil && g.Client != nil {
		c = g.Client()
	}
	api := c.GoGitHub()
	if api == nil {
		return nil, nil, "", "", ghub.ErrNoGitHubClient
	}
	owner, name := c.SplitRepo(repo)
	return c, api, owner, name, nil
}

func githubStatus(err error, codes ...int) bool {
	var ge *gh.ErrorResponse
	if !errors.As(err, &ge) || ge.Response == nil {
		return false
	}
	for _, code := range codes {
		if ge.Response.StatusCode == code {
			return true
		}
	}
	return false
}

// PullRequest reads the PR's live state.
func (g *RESTGitHub) PullRequest(ctx context.Context, repo string, number int) (PullRequest, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return PullRequest{}, err
	}
	pr, _, err := api.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return PullRequest{}, err
	}
	return PullRequest{
		Number:         number,
		Head:           pr.GetHead().GetSHA(),
		Base:           pr.GetBase().GetRef(),
		FromFork:       pullRequestFromFork(pr),
		Open:           strings.EqualFold(pr.GetState(), "open"),
		Merged:         pr.GetMerged(),
		Draft:          pr.GetDraft(),
		MergeableState: pr.GetMergeableState(),
		Mergeable:      pr.Mergeable,
		Labels:         ghub.ExtractPRLabels(pr.Labels),
		Title:          pr.GetTitle(),
	}, nil
}

func pullRequestFromFork(pr *gh.PullRequest) bool {
	if pr == nil {
		return false
	}
	base := strings.TrimSpace(pr.GetBase().GetRepo().GetFullName())
	head := strings.TrimSpace(pr.GetHead().GetRepo().GetFullName())
	if head == "" {
		return true
	}
	return base != "" && !strings.EqualFold(base, head)
}

// BranchTip reads the target branch's current tip.
func (g *RESTGitHub) BranchTip(ctx context.Context, repo, branch string) (string, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return "", err
	}
	b, _, err := api.Repositories.GetBranch(ctx, owner, name, branch, 0)
	if err != nil {
		return "", err
	}
	if sha := b.GetCommit().GetSHA(); sha != "" {
		return sha, nil
	}
	return "", fmt.Errorf("branch %q has no tip commit", branch)
}

// HeadContains compares tip...head: head contains tip when behind_by is 0.
func (g *RESTGitHub) HeadContains(ctx context.Context, repo, tip, head string) (bool, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return false, err
	}
	cmp, _, err := api.Repositories.CompareCommits(ctx, owner, name, tip, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return false, err
	}
	return cmp.GetBehindBy() == 0, nil
}

// RequiredChecks is the lane-only branch-rules reader.
func (g *RESTGitHub) RequiredChecks(ctx context.Context, repo, branch string) ghub.BranchRulesResult {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return ghub.BranchRulesResult{Reason: err.Error()}
	}
	var set map[string]bool
	known := false
	if g.ConfigRequiredChecks != nil {
		set, known = g.ConfigRequiredChecks()
	}
	return ghub.ReadBranchRules(ctx, api, owner, name, branch, set, known)
}

// CheckRuns returns one check run per name on head, plus commit statuses for
// contexts no check run reports. GitHub lists one run per check suite, so two
// workflows can report the same name: the first run listed counts, except that
// a run still queued or in progress replaces a passed one.
func (g *RESTGitHub) CheckRuns(ctx context.Context, repo, head string) (map[string]CheckRun, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return nil, err
	}
	out := map[string]CheckRun{}
	opts := &gh.ListCheckRunsOptions{Filter: gh.Ptr("latest"), ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		runs, resp, err := api.Checks.ListCheckRunsForRef(ctx, owner, name, head, opts)
		if err != nil {
			return nil, err
		}
		for _, run := range runs.CheckRuns {
			if run.GetName() == "" {
				continue
			}
			next := CheckRun{Status: run.GetStatus(), Conclusion: run.GetConclusion()}
			if prev, seen := out[run.GetName()]; !seen || unfinishedOutranksPassed(prev, next) {
				out[run.GetName()] = next
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	combined, _, err := api.Repositories.GetCombinedStatus(ctx, owner, name, head, &gh.ListOptions{PerPage: 100})
	if err != nil {
		return nil, err
	}
	for _, st := range combined.Statuses {
		if _, seen := out[st.GetContext()]; seen || st.GetContext() == "" {
			continue
		}
		switch st.GetState() {
		case "success":
			out[st.GetContext()] = CheckRun{Status: "completed", Conclusion: "success"}
		case "failure", "error":
			out[st.GetContext()] = CheckRun{Status: "completed", Conclusion: "failure"}
		default:
			out[st.GetContext()] = CheckRun{Status: st.GetState()}
		}
	}
	return out, nil
}

// unfinishedOutranksPassed reports whether next, another run of the same check
// on the same head, replaces prev: GitHub blocks the merge until every run of a
// required check has finished, so a passed run must not hide one still going.
func unfinishedOutranksPassed(prev, next CheckRun) bool {
	return ghub.ClassifyRequiredCheck(prev.Status, prev.Conclusion) == ghub.CheckPassed && !strings.EqualFold(next.Status, "completed")
}

// UpdateBranch merges the target branch into the PR branch, pinned to
// expectedHead. It never rebases or force-pushes.
//
// The call goes through effects.ExecuteReconciling, like every other
// branch_update site: an earlier attempt journaled Unknown (a timeout or 5xx
// whose outcome GitHub never confirmed) is resolved from the PR's live head on
// the next round instead of refusing every retry of the same pinned update
// forever (hivecommons/hive#18726). A 4xx is GitHub refusing the update
// outright, so it is journaled not-applied and never needs reconciling.
func (g *RESTGitHub) UpdateBranch(ctx context.Context, repo string, number int, expectedHead string) error {
	c, api, owner, name, err := g.rest(repo)
	if err != nil {
		return err
	}
	// Mutations have no comment body: never reserve comment dedupe on a retry.
	if err := g.allowWriteback(ctx, c, repo, number, laneWriteKind, ""); err != nil {
		return err
	}
	provenance := owner + "/" + name + "#" + strconv.Itoa(number)
	observe := func(ctx context.Context) (effects.ExternalState, error) {
		pr, _, getErr := api.PullRequests.Get(ghub.WithRESTCaller(ctx, "hive:mergelane_reconcile_branch_update"), owner, name, number)
		if getErr != nil {
			return effects.ExternalState{}, getErr
		}
		return ghub.BranchUpdateState(pr, expectedHead, provenance), nil
	}
	var apiErr error
	_, err = effects.ExecuteReconciling(ctx, c.MutationBoundary(), effects.Claim{
		Repo:   owner + "/" + name,
		Kind:   effects.KindBranchUpdate,
		Target: strconv.Itoa(number),
		Actor:  "mergelane",
		Inputs: map[string]string{"expected_head_sha": expectedHead, "lane": "serialized"},
	}, observe, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
		_, _, apiErr = api.PullRequests.UpdateBranch(ctx, owner, name, number, &gh.PullRequestBranchUpdateOptions{ExpectedHeadSHA: gh.Ptr(expectedHead)}) // writeback:gated
		var accepted *gh.AcceptedError
		if errors.As(apiErr, &accepted) {
			apiErr = nil
		}
		return effects.Result{Provenance: provenance}, ghub.BranchUpdateAPIErrorNotApplied(apiErr)
	})
	if githubStatus(apiErr, http.StatusUnprocessableEntity, http.StatusConflict) {
		return ErrHeadMoved
	}
	if err != nil {
		return err
	}
	// A clean merge of the base does not change the PR's patch: carry a valid
	// approving verdict onto the new head, like every other update-branch path,
	// instead of making the lane's front wait for a new review
	// (hivecommons/hive#27233). A failed carry only means a new review.
	fullRepo := owner + "/" + name
	if newHead, carried, cerr := ghub.CarryApprovalAfterBranchUpdate(ctx, api, owner, name, number, expectedHead, "hive:mergelane_review_carry", ""); cerr != nil {
		slog.Default().Warn("merge lane: could not carry the approving verdict across the base update", "repo", fullRepo, "pr", number, "from", expectedHead, "to", newHead, "error", cerr)
	} else if carried {
		slog.Default().Info("merge lane: approving verdict carried across a clean base merge", "repo", fullRepo, "pr", number, "from", expectedHead, "to", newHead)
	}
	return nil
}

func (g *RESTGitHub) ViewerCanUpdateBranch(ctx context.Context, repo string, number int) (bool, error) {
	c, _, _, _, err := g.rest(repo)
	if err != nil {
		return false, err
	}
	return c.ViewerCanUpdateBranch(ctx, repo, number)
}

func (g *RESTGitHub) IssueCommentsContain(ctx context.Context, repo string, number int, needle string) (bool, error) {
	c, _, _, _, err := g.rest(repo)
	if err != nil {
		return false, err
	}
	return c.IssueCommentsContain(ctx, repo, number, needle)
}

func (g *RESTGitHub) CreateIssueComment(ctx context.Context, repo string, number int, body string) error {
	c, _, _, _, err := g.rest(repo)
	if err != nil {
		return err
	}
	if err := g.allowWriteback(ctx, c, repo, number, writeback.KindNeedsDecisionComment, body); err != nil {
		return err
	}
	return c.CreateIssueComment(ctx, repo, number, body) // writeback:gated
}

func (g *RESTGitHub) allowWriteback(ctx context.Context, c *ghub.Client, repo string, number int, kind writeback.Kind, preview string) error {
	if method, _ := ctx.Value(mergeMethodKey{}).(*mergeMethod); method != nil && method.solicited {
		// Queue and relay paths carry a per-head explicit merge request, not
		// merely an agent-authored PR. An operator pause still silences them.
		if _, paused := c.WritebackGate().RepoPaused(repo); paused {
			d := c.WritebackAllowed(repo, writeback.Item{Number: number, IsPR: true}, kind, preview)
			return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
		}
		return nil
	}
	item, err := c.WritebackItemForNumber(ctx, repo, number)
	if err != nil {
		return err
	}
	if d := c.WritebackAllowed(repo, item, kind, preview); !d.Allowed {
		return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
	}
	return nil
}

// PathCanWrite applies the containment UpdateBranch and Merge apply, without
// writing: nil when ctx's merge path may update and merge number.
func (g *RESTGitHub) PathCanWrite(ctx context.Context, repo string, number int) error {
	c, _, _, _, err := g.rest(repo)
	if err != nil {
		return err
	}
	return g.allowWriteback(ctx, c, repo, number, laneWriteKind, "")
}

// Merge is the REST merge with head pinned. The method is the calling path's;
// squash is upgraded to a merge commit for forward-merge and upstream-sync
// PRs, as MergePR does.
func (g *RESTGitHub) Merge(ctx context.Context, repo string, number int, head string) (string, error) {
	c, api, owner, name, err := g.rest(repo)
	if err != nil {
		return "", err
	}
	// The mutation journal, not comment-content dedupe, reconciles merge attempts.
	if err := g.allowWriteback(ctx, c, repo, number, laneWriteKind, ""); err != nil {
		return "", err
	}
	method, _ := ctx.Value(mergeMethodKey{}).(*mergeMethod)
	if method == nil {
		method = &mergeMethod{}
	}
	used := strings.TrimSpace(method.requested)
	if used == "" {
		used = "squash"
	}
	// Read for the hold as well: the lane read the labels when it took the front
	// (hivecommons/hive#28402). Labels it cannot read may hold one.
	pr, _, err := api.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return "", effects.NotApplied(fmt.Errorf("reading #%d before its merge: %w", number, err))
	}
	if err := c.MergeHoldRefusal(pr, false); err != nil {
		return "", effects.NotApplied(err)
	}
	if used == "squash" && ghub.IsMergeCommitPR(pr) {
		used = "merge"
	}
	var res *gh.PullRequestMergeResult
	var apiErr error
	out, err := effects.Execute(ctx, c.MutationBoundary(), effects.Claim{
		Repo:   owner + "/" + name,
		Kind:   effects.KindPullRequestMerge,
		Target: strconv.Itoa(number),
		Actor:  "mergelane",
		Inputs: map[string]string{"method": used, "expect_sha": head, "lane": "serialized"},
	}, func(ctx context.Context) (effects.Result, error) {
		res, _, apiErr = api.PullRequests.Merge(ctx, owner, name, number, "", &gh.PullRequestOptions{SHA: head, MergeMethod: used}) // writeback:gated
		if apiErr != nil {
			return effects.Result{}, ghub.MergeAPIErrorNotApplied(apiErr)
		}
		return effects.Result{Provenance: res.GetSHA()}, nil
	})
	if githubStatus(apiErr, http.StatusConflict) {
		return "", ErrHeadMoved
	}
	if err != nil {
		return "", err
	}
	sha := out.Provenance
	if res != nil {
		if !res.GetMerged() {
			return "", fmt.Errorf("merge not applied: %s", res.GetMessage())
		}
		sha = res.GetSHA()
	}
	if sha == "" {
		return "", errors.New("merge returned no merge commit SHA")
	}
	method.used = used
	return sha, nil
}

// CommitParents returns sha's parent SHAs, first parent first.
func (g *RESTGitHub) CommitParents(ctx context.Context, repo, sha string) ([]string, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return nil, err
	}
	commit, _, err := api.Git.GetCommit(ctx, owner, name, sha)
	if err != nil {
		return nil, err
	}
	parents := make([]string, 0, len(commit.Parents))
	for _, p := range commit.Parents {
		parents = append(parents, p.GetSHA())
	}
	return parents, nil
}

// PullRequestsForCommit lists the PRs a commit belongs to.
func (g *RESTGitHub) PullRequestsForCommit(ctx context.Context, repo, sha string) ([]int, error) {
	_, api, owner, name, err := g.rest(repo)
	if err != nil {
		return nil, err
	}
	prs, _, err := api.PullRequests.ListPullRequestsWithCommit(ctx, owner, name, sha, nil)
	if err != nil {
		return nil, err
	}
	numbers := make([]int, 0, len(prs))
	for _, pr := range prs {
		numbers = append(numbers, pr.GetNumber())
	}
	return numbers, nil
}
