package github

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Stale-red base refresh: a red PR whose base has since fixed the failure.
//
// A PR goes red on a check that is broken on its base branch too (a flaky
// test, a stale baseline). Someone fixes the base. The PR's CI never runs
// again: a re-run reuses the old merge ref, so only a new head picks up the
// fix. On projectbluefin/actions#544 `pytest` was red from a baseline pin
// that main fixed in #734 at 05:00Z on 2026-11-10; the PR sat red and
// behind until a maintainer pressed "Update branch" at 11:33Z, and pytest
// then passed. The automerge lanes have the same repair for PRs the hive
// adopted (automerge_adoption_recovery.go), but nothing ran it for any
// other PR, or for any PR in a repository with auto-merge off.
//
// The signal is deliberately simple: the PR is behind its base, and every
// check that failed on its head has completed green on the current base
// tip. No guess is made about which files a check depends on. The caller
// (cmd/hive) picks the candidates, caps the updates and remembers each
// (head, base tip) it settled, so a PR is updated at most once per base tip.

// StaleRedBaseState is a base branch tip and the latest completed check runs
// on it.
type StaleRedBaseState struct {
	// SHA is the base branch tip the check runs were read for.
	SHA string
	// Completed names every check with a completed latest run on SHA;
	// Red names those whose latest run concluded red.
	Completed map[string]bool
	Red       map[string]bool
	// Reported names every check with a run on SHA in any state (queued,
	// running or completed). The stale-red verdict does not read it; the
	// missing-check refresh takes it as evidence that a check exists today.
	Reported map[string]bool
	// SucceededAt is when each latest run that concluded "success" finished
	// (absent for any other conclusion, skipped and neutral included, or
	// when GitHub gave no time). Only the dependency-bot red-CI issue reads
	// it, to require a real pass on the base no older than the PR's failure;
	// the stale-red and missing-check paths read Completed and Red as before.
	SucceededAt map[string]time.Time
	// SucceededStartedAt is when each of those successful runs started.
	// The dependency-bot red-CI issue's base proof must have started after
	// the PR's failure did: a base run that started before the breakage
	// proves nothing about it, however late it finished.
	SucceededStartedAt map[string]time.Time
}

// StaleRedBaseVerdict is what the base tip says about a PR's failing checks.
type StaleRedBaseVerdict string

const (
	// StaleRedBaseClears: every failing check is green on the base tip.
	StaleRedBaseClears StaleRedBaseVerdict = "clears"
	// StaleRedBaseRed: a failing check is red on the base tip too; a
	// refresh would only pull in the same failure.
	StaleRedBaseRed StaleRedBaseVerdict = "base-red"
	// StaleRedBaseUnknown: a failing check has no completed run on the base
	// tip (still running, or a PR-only check the base never runs). Nothing
	// proves the base fixed it, so no refresh.
	StaleRedBaseUnknown StaleRedBaseVerdict = "base-unknown"
)

// StaleRedBaseVerdictFor judges a PR's failing checks against the base tip.
// It also returns the first check (sorted) that kept the verdict from
// clearing, or "" when it clears.
func StaleRedBaseVerdictFor(failing []string, base StaleRedBaseState) (StaleRedBaseVerdict, string) {
	names := append([]string(nil), failing...)
	sort.Strings(names)
	if len(names) == 0 {
		return StaleRedBaseUnknown, ""
	}
	for _, name := range names {
		if base.Red[name] {
			return StaleRedBaseRed, name
		}
	}
	for _, name := range names {
		if !base.Completed[name] {
			return StaleRedBaseUnknown, name
		}
	}
	return StaleRedBaseClears, ""
}

// StaleRedBaseStateFor reads the tip of baseRef in repo and the latest
// completed check run per name on it (meta checks excluded, as the CI
// rollup excludes them). exists is false when the branch is gone.
func (c *Client) StaleRedBaseStateFor(ctx context.Context, repo, baseRef string) (StaleRedBaseState, bool, error) {
	if c == nil || c.client == nil {
		return StaleRedBaseState{}, false, ErrNoGitHubClient
	}
	ctx = WithRESTCaller(ctx, "hive:stale_red_base_refresh")
	sha, exists, err := c.BranchHead(ctx, repo, baseRef)
	if err != nil || !exists {
		return StaleRedBaseState{}, exists, err
	}
	st, err := c.staleRedBaseStateAt(ctx, repo, sha)
	if err != nil {
		return StaleRedBaseState{}, true, err
	}
	return st, true, nil
}

// staleRedBaseStateAt reads the latest completed check run per name on the
// commit sha (meta checks excluded).
func (c *Client) staleRedBaseStateAt(ctx context.Context, repo, sha string) (StaleRedBaseState, error) {
	owner, name := c.splitRepo(repo)
	var all []*gh.CheckRun
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		runs, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, name, sha, opts)
		if err != nil {
			return StaleRedBaseState{}, fmt.Errorf("listing check runs on %s/%s@%s: %w", owner, name, shortSHA(sha), err)
		}
		if runs != nil {
			all = append(all, runs.CheckRuns...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	st := StaleRedBaseState{SHA: sha, Completed: map[string]bool{}, Red: map[string]bool{}, Reported: map[string]bool{}, SucceededAt: map[string]time.Time{}, SucceededStartedAt: map[string]time.Time{}}
	for _, cr := range latestCheckRunsByNameAndApp(all) {
		n := cr.GetName()
		if n == "" || isMetaCheck(n) {
			continue
		}
		st.Reported[n] = true
		if cr.GetStatus() != "completed" {
			continue
		}
		st.Completed[n] = true
		if at := cr.GetCompletedAt().Time; cr.GetConclusion() == "success" && !at.IsZero() {
			st.SucceededAt[n] = at
			if started := cr.GetStartedAt().Time; !started.IsZero() {
				st.SucceededStartedAt[n] = started
			}
		}
		if checkConclusionIsRed(cr.GetConclusion()) {
			st.Red[n] = true
		}
	}
	return st, nil
}

// StaleRedBehindBy returns how many commits of baseSHA the head headSHA
// lacks. It only reads (one compare): the stale-red pass asks it about a
// dependency bot's branch, which the hive never updates itself; it asks the
// bot to rebase instead (cmd/hive/stale_red_bot_rebase.go).
func (c *Client) StaleRedBehindBy(ctx context.Context, repo, baseSHA, headSHA string) (int, error) {
	if c == nil || c.client == nil {
		return 0, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	cmp, _, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, "hive:stale_red_base_refresh"), owner, name, baseSHA, headSHA, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return 0, fmt.Errorf("comparing %s/%s@%s with head %s: %w", owner, name, shortSHA(baseSHA), shortSHA(headSHA), err)
	}
	return cmp.GetBehindBy(), nil
}

// StaleRedNeedsHumanLabeledByApp reports whether the newest needs-human
// labeled or unlabeled event on PR number in repo is a `labeled` by the
// hive's App bot (latestLabelEventByApp). The stale-red pass reads it right
// before asking a dependency bot to rebase a PR that the dependency-bot
// sweep's own red-CI hand-off labelled, so a person who took the label off
// and put it back is not overruled. A client with no App bot login reports
// false.
func (c *Client) StaleRedNeedsHumanLabeledByApp(ctx context.Context, repo string, number int) (bool, error) {
	if c == nil || c.client == nil {
		return false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	byApp, _, err := c.latestLabelEventByApp(WithRESTCaller(ctx, "hive:stale_red_base_refresh"), owner, name, number, escalation.NeedsHumanLabel)
	return byApp, err
}

// CommitCommittedAt returns the committer date of sha in repo. A commit
// cannot be pushed before it is committed, so a base tip committed after a
// check run completed reached the base after that run.
func (c *Client) CommitCommittedAt(ctx context.Context, repo, sha string) (time.Time, error) {
	if c == nil || c.client == nil {
		return time.Time{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	commit, _, err := c.client.Git.GetCommit(WithRESTCaller(ctx, "hive:stale_red_base_refresh"), owner, name, sha)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading commit %s/%s@%s: %w", owner, name, shortSHA(sha), err)
	}
	at := commit.GetCommitter().GetDate().Time
	if at.IsZero() {
		return time.Time{}, fmt.Errorf("reading commit %s/%s@%s: no committer date", owner, name, shortSHA(sha))
	}
	return at, nil
}

// StaleRedRefreshOutcome is what RefreshStaleRedPR did for one PR.
type StaleRedRefreshOutcome struct {
	// Updated means GitHub accepted the update-branch request.
	Updated bool
	// Settled means this (head, base tip) needs no further attempt: the
	// branch was updated, is already current, or the write-back gate or
	// GitHub refused in a way the same token would meet again. Unsettled
	// means a later pass may try again (the head moved under the request).
	Settled bool
	// BehindBy is how many base commits the head lacked.
	BehindBy int
	// Skipped names why nothing was updated ("" when Updated).
	Skipped string
}

// RefreshStaleRedPR merges the base tip into pr's branch when the head is
// behind base.SHA. The caller has already established that every failing
// check on the head is green on base.SHA (StaleRedBaseVerdictFor). The
// update is pinned to the evaluated head, so a push that landed after
// enumeration is never merged onto unseen. It is an unsolicited write on a
// PR the hive may not own, so the write-back gate (KindBaseRefresh) decides
// first. A repository whose base refresh belongs to the automerge
// preparation front (auto_merge.require_current_base) is left to it.
func (c *Client) RefreshStaleRedPR(ctx context.Context, pr PullRequest, base StaleRedBaseState) (StaleRedRefreshOutcome, error) {
	// Queue-aware base sync (hivecommons/hive#22646): on a queue-gated base
	// the merge queue re-tests on the current base, so this sync would only
	// restart the PR's CI; enforce leaves the branch behind. Like the push
	// relay's guard (#22648) the writer consults the verdict only in
	// enforce, the only mode that refuses a base sync. The missing-check
	// refresh is not gated: a head that never ran a newly required check
	// stays allowed its one refresh.
	if c.QueueAwareBaseSyncEnforced() {
		if d := c.ShouldSkipBaseSync(ctx, BaseSyncCandidate{
			Repo: pr.Repo, Base: pr.BaseRef, Number: pr.Number, MergeState: pr.MergeableState,
		}); d.Skip {
			return StaleRedRefreshOutcome{Settled: true, Skipped: "queue-gated-base"}, nil
		}
	}
	return c.refreshPRBehindBase(ctx, pr, base.SHA, "hive:stale_red_base_refresh", "failing checks green on the base tip")
}

// refreshPRBehindBase is the update shared by the stale-red and the
// missing-check base refresh: it merges baseSHA into pr's branch when the
// head is behind it, pinned to the evaluated head, after the write-back gate
// (KindBaseRefresh) allows it. caller names the REST caller for the compare;
// why ends the gate preview. A repository whose base refresh belongs to the
// automerge preparation front (auto_merge.require_current_base) is left to
// it.
func (c *Client) refreshPRBehindBase(ctx context.Context, pr PullRequest, baseSHA, caller, why string) (StaleRedRefreshOutcome, error) {
	if c == nil || c.client == nil {
		return StaleRedRefreshOutcome{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(pr.Repo)
	repo := owner + "/" + name
	if strings.TrimSpace(pr.HeadSHA) == "" || strings.TrimSpace(baseSHA) == "" {
		return StaleRedRefreshOutcome{Settled: true, Skipped: "head-or-base-unknown"}, nil
	}
	if c.baseRefreshScheduled(repo) {
		return StaleRedRefreshOutcome{Settled: true, Skipped: "automerge-owns-base-refresh"}, nil
	}
	preview := fmt.Sprintf("merge %s@%s into %s#%d at %s (%s)", repo, shortSHA(baseSHA), repo, pr.Number, shortSHA(pr.HeadSHA), why)
	if d := c.WritebackAllowed(repo, c.WritebackItemForPR(pr), writeback.KindBaseRefresh, preview); !d.Allowed {
		return StaleRedRefreshOutcome{Settled: true, Skipped: d.Reason}, nil
	}
	cmp, _, err := c.client.Repositories.CompareCommits(WithRESTCaller(ctx, caller), owner, name, baseSHA, pr.HeadSHA, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return StaleRedRefreshOutcome{}, fmt.Errorf("comparing %s@%s with %s#%d head %s: %w", repo, shortSHA(baseSHA), repo, pr.Number, shortSHA(pr.HeadSHA), err)
	}
	out := StaleRedRefreshOutcome{BehindBy: cmp.GetBehindBy()}
	if out.BehindBy <= 0 {
		out.Settled, out.Skipped = true, "current"
		return out, nil
	}
	if err := c.UpdateBranchExpectedHead(ctx, repo, pr.Number, pr.HeadSHA, baseSHA); err != nil { // writeback:gated — WritebackAllowed(KindBaseRefresh) consulted above
		if IsUpdateBranchStaleHead(err) {
			out.Skipped = "head-moved"
			return out, nil
		}
		switch ClassifyBranchUpdateError(err, pr.FromFork) {
		case BranchUpdateUpToDate:
			out.Settled, out.Skipped = true, "current"
		case BranchUpdateConflict:
			out.Settled, out.Skipped = true, "conflict"
		case BranchUpdateForkNotEditable:
			out.Settled, out.Skipped = true, "fork-not-editable"
		case BranchUpdateForkWorkflowUpdate:
			out.Settled, out.Skipped = true, "fork-workflow-update"
		case BranchUpdateWorkflowPermission:
			out.Settled, out.Skipped = true, "workflow-permission"
		default:
			return out, err
		}
		return out, nil
	}
	out.Updated, out.Settled = true, true
	return out, nil
}
