package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Newest settled base result (hivecommons/hive#22641, part of #22638).
//
// On a busy base branch every merge cancels the previous post-merge run, so
// the tip's latest run of a check is usually still running or cancelled and
// says nothing about the base's health. Base-red (baseCheckStatesForRef) and
// red-main (SweepRedMain) therefore resolve a check the tip leaves unknown
// to its newest SETTLED result: first another run of it on the tip itself (a
// completed merge_group run of the commit that landed), then the older
// commits among the newest baseSettledLookback of the branch, newest first.
//
// A run is settled when it completed with any conclusion but cancelled. For
// base reads a cancelled run is a superseded run, not a red one
// (baseConclusionIsRed); PR heads keep checkConclusionIsRed unchanged.

// baseSettledLookback bounds the commits of a base branch, the tip included,
// read for a check's newest settled result.
const baseSettledLookback = 20

// baseSettledCacheMax bounds the cached per-commit verdicts.
const baseSettledCacheMax = 500

// baseSettledRun is one check's settled result on a base commit: red when
// any app's newest settled run of it is red. run is the run that decided it
// (a red one when red).
type baseSettledRun struct {
	red bool
	sha string
	run *gh.CheckRun
}

// baseConclusionIsRed is checkConclusionIsRed for a base-branch reading: a
// cancelled run was superseded and is unknown, not red.
func baseConclusionIsRed(conclusion string) bool {
	return conclusion != "cancelled" && checkConclusionIsRed(conclusion)
}

// baseRunSettled reports a run that completed with a conclusion other than
// cancelled.
func baseRunSettled(cr *gh.CheckRun) bool {
	return cr.GetStatus() == "completed" && cr.GetConclusion() != "cancelled"
}

// baseSettledByName folds the check runs of one commit (meta checks
// excluded) into each check's settled result there. Per name and app the
// newest settled run counts, so a completed merge_group run still counts
// when the newer push run was cancelled or is running. A name is settled
// only when every app that ran it has a settled run; it is red when any of
// those is red.
func baseSettledByName(runs []*gh.CheckRun) map[string]baseSettledRun {
	type nameApp struct {
		name string
		app  int64
	}
	newest := map[nameApp]*gh.CheckRun{}
	apps := map[string]map[int64]bool{}
	for _, cr := range runs {
		if cr == nil {
			continue
		}
		name := cr.GetName()
		if name == "" || isMetaCheck(name) {
			continue
		}
		k := nameApp{name, cr.GetApp().GetID()}
		if apps[name] == nil {
			apps[name] = map[int64]bool{}
		}
		apps[name][k.app] = true
		if !baseRunSettled(cr) {
			continue
		}
		if cur, ok := newest[k]; !ok || checkRunIsNewer(cr, cur) {
			newest[k] = cr
		}
	}
	out := map[string]baseSettledRun{}
	for name, ids := range apps {
		var res baseSettledRun
		settled := true
		for app := range ids {
			cr, ok := newest[nameApp{name, app}]
			if !ok {
				settled = false
				break
			}
			red := baseConclusionIsRed(cr.GetConclusion())
			if res.run == nil || (red && !res.red) {
				res = baseSettledRun{red: red, sha: cr.GetHeadSHA(), run: cr}
			}
		}
		if settled && res.run != nil {
			out[name] = res
		}
	}
	return out
}

// listAllCheckRunsForRef lists every check run on ref, all pages.
func (c *Client) listAllCheckRunsForRef(ctx context.Context, owner, repo, ref string) ([]*gh.CheckRun, error) {
	var all []*gh.CheckRun
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		runs, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, ref, opts)
		if err != nil {
			return nil, err
		}
		all = append(all, runs.CheckRuns...)
		if resp == nil || resp.NextPage == 0 {
			return all, nil
		}
		opts.Page = resp.NextPage
	}
}

// checkRunsHeadSHA returns the head SHA the runs were listed for, "" when
// none carries one.
func checkRunsHeadSHA(runs []*gh.CheckRun) string {
	for _, cr := range runs {
		if sha := cr.GetHeadSHA(); sha != "" {
			return sha
		}
	}
	return ""
}

// baseSettledForCommit returns the settled results on one older base
// commit. A commit whose runs have all completed is cached: its verdicts no
// longer change short of a manual re-run.
func (c *Client) baseSettledForCommit(ctx context.Context, owner, repo, sha string) (map[string]baseSettledRun, error) {
	key := strings.ToLower(owner + "/" + repo + "@" + sha)
	c.redMainMu.Lock()
	cached, ok := c.redMain.settled[key]
	c.redMainMu.Unlock()
	if ok {
		return cached, nil
	}
	runs, err := c.listAllCheckRunsForRef(ctx, owner, repo, sha)
	if err != nil {
		return nil, err
	}
	out := baseSettledByName(runs)
	for _, cr := range runs {
		if cr.GetStatus() != "completed" {
			return out, nil
		}
	}
	c.redMainMu.Lock()
	if c.redMain.settled == nil || len(c.redMain.settled) >= baseSettledCacheMax {
		c.redMain.settled = map[string]map[string]baseSettledRun{}
	}
	c.redMain.settled[key] = out
	c.redMainMu.Unlock()
	return out, nil
}

// newestSettledBaseChecks resolves each name in want to its newest settled
// result on ref: the tip's own runs (tipRuns) first, then the older commits
// among the newest baseSettledLookback of ref, newest first, stopping once
// every name is resolved. A name with no settled result in that window is
// left out (still unknown). A failed listing returns what was resolved so
// far with the error, so the caller keeps the tip-only reading.
func (c *Client) newestSettledBaseChecks(ctx context.Context, owner, repo, ref string, tipRuns []*gh.CheckRun, want map[string]bool) (map[string]baseSettledRun, error) {
	out := map[string]baseSettledRun{}
	pending := map[string]bool{}
	for name, w := range want {
		if w {
			pending[name] = true
		}
	}
	take := func(settled map[string]baseSettledRun) {
		for name, res := range settled {
			if pending[name] {
				out[name] = res
				delete(pending, name)
			}
		}
	}
	take(baseSettledByName(tipRuns))
	if len(pending) == 0 {
		return out, nil
	}
	commits, _, err := c.client.Repositories.ListCommits(ctx, owner, repo, &gh.CommitsListOptions{SHA: ref, ListOptions: gh.ListOptions{PerPage: baseSettledLookback}})
	if err != nil {
		return out, err
	}
	tipSHA := checkRunsHeadSHA(tipRuns)
	for i, commit := range commits {
		if i >= baseSettledLookback || len(pending) == 0 {
			break
		}
		sha := commit.GetSHA()
		if sha == "" || sha == tipSHA {
			continue
		}
		settled, err := c.baseSettledForCommit(ctx, owner, repo, sha)
		if err != nil {
			return out, err
		}
		take(settled)
	}
	return out, nil
}
