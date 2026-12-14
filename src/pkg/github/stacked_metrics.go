package github

import (
	"sort"
	"strings"
	"sync"
)

// Active-stacking counters (hivecommons/hive#22849, part of #22840).
//
// Two in-process counters per repository, exposed by the dashboard's
// /metrics writer (pkg/dashboard/metrics_stacked.go) with the
// repository's currently configured governor.stacked_prs.mode as a label,
// so a repo running stacking can be compared with one that does not:
//
//   - stacked dispatches: issues the scheduler's kick planner promoted
//     from held to offered as the next native-stack layer — dependent
//     issues (pkg/scheduler/stack_dependent.go, #22846), family siblings
//     (stack_family.go) and new work stacked on a red-main fix PR
//     (stack_redmain.go); relay-opened prerequisites ride the dependent
//     path;
//   - refresh heads: successful hive-initiated update-branch calls (the
//     "Merge main" refresh), counted at the two success paths that issue
//     one (pullrequest.go's updateBranch and the automerge lane's
//     executeUpdateBranchEffect). Refreshes an agent pushes itself are
//     not seen here; the ci-cost report's base_sync head kind counts
//     those.
//
// The counters reset on restart, like the stageengine counters. They are
// planner/offer counts, not unique-PR counts: a kick renders the plan
// more than once per cycle.
//
// Open-to-merge percentiles and CI runs per merged PR for the stacked
// cohort are not built here; those read from GitHub in the ci-cost
// report (pkg/dashboard/api_ci_cost.go), which reports them per
// repository split by stacked cohort.

type StackCounterSample struct {
	Repo         string
	Dispatches   int
	RefreshHeads int
}

type StackCounters struct {
	mu       sync.Mutex
	dispatch map[string]int
	refresh  map[string]int
}

func NewStackCounters() *StackCounters {
	return &StackCounters{dispatch: map[string]int{}, refresh: map[string]int{}}
}

var defaultStackCounters = NewStackCounters()

// DefaultStackCounters is the process-wide counter set the scheduler,
// the update-branch paths and the dashboard /metrics writer share.
func DefaultStackCounters() *StackCounters { return defaultStackCounters }

func stackRepoKey(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

// RecordDispatch adds one stacked dispatch for repo.
func (c *StackCounters) RecordDispatch(repo string) {
	if c == nil {
		return
	}
	key := stackRepoKey(repo)
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dispatch == nil {
		c.dispatch = map[string]int{}
	}
	if c.refresh == nil {
		c.refresh = map[string]int{}
	}
	c.dispatch[key]++
}

// RecordRefreshHead adds one successful update-branch refresh for repo.
func (c *StackCounters) RecordRefreshHead(repo string) {
	if c == nil {
		return
	}
	key := stackRepoKey(repo)
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dispatch == nil {
		c.dispatch = map[string]int{}
	}
	if c.refresh == nil {
		c.refresh = map[string]int{}
	}
	c.refresh[key]++
}

// Snapshot returns every repository's counters, sorted by repository.
func (c *StackCounters) Snapshot() []StackCounterSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	repos := map[string]bool{}
	for repo := range c.dispatch {
		repos[repo] = true
	}
	for repo := range c.refresh {
		repos[repo] = true
	}
	out := make([]StackCounterSample, 0, len(repos))
	for repo := range repos {
		out = append(out, StackCounterSample{
			Repo:         repo,
			Dispatches:   c.dispatch[repo],
			RefreshHeads: c.refresh[repo],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}

// RecordStackDispatch counts one stacked dispatch on the process-wide set.
func RecordStackDispatch(repo string) { DefaultStackCounters().RecordDispatch(repo) }

// RecordStackRefreshHead counts one successful update-branch refresh on
// the process-wide set.
func RecordStackRefreshHead(repo string) { DefaultStackCounters().RecordRefreshHead(repo) }
