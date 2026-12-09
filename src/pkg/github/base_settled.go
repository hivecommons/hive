package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/redmain"
)

// Newest settled base result (hivecommons/hive#22641, part of #22638).
//
// On a busy base branch every merge cancels the previous post-merge run, so
// the tip's latest run of a check is usually still running or cancelled and
// says nothing about the base's health. Base-red (baseCheckStatesForRef) and
// red-main (SweepRedMain) therefore resolve a check the tip leaves unknown
// to its newest SETTLED result: first another run of it on the tip itself (a
// completed merge_group run of the commit that landed), then the older
// commits among the newest baseSettledLookback(repo) of the branch, newest
// first.
//
// A run is settled when it completed with any conclusion but cancelled. For
// base reads a cancelled run is a superseded run, not a red one
// (baseConclusionIsRed); PR heads keep checkConclusionIsRed unchanged. Both
// are configurable per repo (hivecommons/hive#22658):
// red_main_cancelled_is_red makes a cancelled base run settled and red, and
// red_main_settled_lookback sets the lookback depth.

// SetRedMainCancelledIsRedFunc installs the per-repo resolver of whether a
// cancelled base run counts as red (config.RepoRedMainCancelledIsRed). nil
// means false: a cancelled base run is unknown.
func (c *Client) SetRedMainCancelledIsRedFunc(fn func(repo string) bool) {
	if c == nil {
		return
	}
	c.redMainMu.Lock()
	defer c.redMainMu.Unlock()
	c.redMain.cancelledIsRed = fn
}

// SetRedMainSettledLookbackFunc installs the per-repo lookback depth
// resolver (config.RepoRedMainSettledLookback). nil means
// redmain.DefaultSettledLookback.
func (c *Client) SetRedMainSettledLookbackFunc(fn func(repo string) int) {
	if c == nil {
		return
	}
	c.redMainMu.Lock()
	defer c.redMainMu.Unlock()
	c.redMain.settledLookback = fn
}

// baseCancelledIsRed reports whether a cancelled run on owner/repo's base
// branches counts as red.
func (c *Client) baseCancelledIsRed(owner, repo string) bool {
	c.redMainMu.Lock()
	fn := c.redMain.cancelledIsRed
	c.redMainMu.Unlock()
	if fn == nil {
		return false
	}
	return fn(owner + "/" + repo)
}

// baseSettledLookback bounds the commits of owner/repo's base branch, the
// tip included, read for a check's newest settled result.
func (c *Client) baseSettledLookback(owner, repo string) int {
	c.redMainMu.Lock()
	fn := c.redMain.settledLookback
	c.redMainMu.Unlock()
	if fn == nil {
		return redmain.DefaultSettledLookback
	}
	if n := fn(owner + "/" + repo); n >= 1 && n <= redmain.MaxSettledLookback {
		return n
	}
	return redmain.DefaultSettledLookback
}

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
// cancelled run was superseded and is unknown, not red, unless
// cancelledIsRed (red_main_cancelled_is_red) is set.
func baseConclusionIsRed(conclusion string, cancelledIsRed bool) bool {
	return (cancelledIsRed || conclusion != "cancelled") && checkConclusionIsRed(conclusion)
}

// baseRunSettled reports a run that completed with a conclusion other than
// cancelled; with cancelledIsRed a cancelled run is settled too.
func baseRunSettled(cr *gh.CheckRun, cancelledIsRed bool) bool {
	return cr.GetStatus() == "completed" && (cancelledIsRed || cr.GetConclusion() != "cancelled")
}

// baseSettledByName folds the check runs of one commit (meta checks
// excluded) into each check's settled result there. Per name and app the
// newest settled run counts, so a completed merge_group run still counts
// when the newer push run was cancelled or is running. A name is settled
// only when every app that ran it has a settled run; it is red when any of
// those is red. cancelledIsRed is red_main_cancelled_is_red.
func baseSettledByName(runs []*gh.CheckRun, cancelledIsRed bool) map[string]baseSettledRun {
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
		if !baseRunSettled(cr, cancelledIsRed) {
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
			red := baseConclusionIsRed(cr.GetConclusion(), cancelledIsRed)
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
// longer change short of a manual re-run. The cache key carries
// cancelledIsRed, so a config change never reuses the other reading.
func (c *Client) baseSettledForCommit(ctx context.Context, owner, repo, sha string, cancelledIsRed bool) (map[string]baseSettledRun, error) {
	key := strings.ToLower(owner + "/" + repo + "@" + sha)
	if cancelledIsRed {
		key += "#cancelled-red"
	}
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
	out := baseSettledByName(runs, cancelledIsRed)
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
// among the newest baseSettledLookback(repo) of ref, newest first, stopping once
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
	cancelledIsRed := c.baseCancelledIsRed(owner, repo)
	take(baseSettledByName(tipRuns, cancelledIsRed))
	if len(pending) == 0 {
		return out, nil
	}
	lookback := c.baseSettledLookback(owner, repo)
	commits, _, err := c.client.Repositories.ListCommits(ctx, owner, repo, &gh.CommitsListOptions{SHA: ref, ListOptions: gh.ListOptions{PerPage: lookback}})
	if err != nil {
		return out, err
	}
	tipSHA := checkRunsHeadSHA(tipRuns)
	for i, commit := range commits {
		if i >= lookback || len(pending) == 0 {
			break
		}
		sha := commit.GetSHA()
		if sha == "" || sha == tipSHA {
			continue
		}
		settled, err := c.baseSettledForCommit(ctx, owner, repo, sha, cancelledIsRed)
		if err != nil {
			return out, err
		}
		take(settled)
	}
	return out, nil
}
