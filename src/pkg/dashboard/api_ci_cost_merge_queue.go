package dashboard

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Merge-queue ejections by reason (hivecommons/hive#22734, part of #22642).
//
// Computed from the merge_group runs already in the /api/ci-cost runs
// listing, so it costs no extra API calls. GitHub names a merge group's head
// branch gh-readonly-queue/<base>/pr-<N>-<sha>; the runs of one group share
// its head SHA. A group is unsuccessful when any of its runs concluded
// failure, timed_out, startup_failure, action_required or cancelled; it
// passed when all its runs completed otherwise; it is pending while a run is
// still going and none has failed.
//
// A PR was ejected when its last merge group in the window was
// unsuccessful: it left the queue without merging. An unsuccessful group
// followed by a later group for the same PR is counted as requeued (the
// queue rebuilt the group, for example after a PR ahead was ejected), not as
// an ejection. The reason is the group's most decisive run conclusion, in
// the order of ciEjectReasons; the runs that concluded with it name the
// workflows behind the ejection.

const ciMergeQueueBranchPrefix = "gh-readonly-queue/"

// ciEjectReasons are the unsuccessful run conclusions, most decisive first.
var ciEjectReasons = []string{"failure", "timed_out", "startup_failure", "action_required", "cancelled"}

// CICostMergeQueue is the merge-queue part of the /api/ci-cost report.
type CICostMergeQueue struct {
	// Groups counts distinct merge groups with a run created in the window;
	// PRs the distinct PRs they were built for.
	Groups int `json:"groups"`
	PRs    int `json:"prs"`
	// Ejections counts PRs whose last group in the window was unsuccessful;
	// Requeued counts unsuccessful groups followed by a later group for the
	// same PR. Pending counts PRs whose last group is still running.
	Ejections int `json:"ejections"`
	Requeued  int `json:"requeued"`
	Pending   int `json:"pending"`
	// EjectionShare is Ejections over PRs whose last group finished.
	EjectionShare *float64 `json:"ejection_share,omitempty"`
	// ByReason splits Ejections by reason (a run conclusion).
	ByReason map[string]CICostEjectionReason `json:"by_reason"`
}

// CICostEjectionReason is one reason's share of the ejections.
type CICostEjectionReason struct {
	Ejections int `json:"ejections"`
	// Workflows counts, per workflow name, the ejections in which a run of
	// that workflow concluded with this reason.
	Workflows map[string]int `json:"workflows,omitempty"`
}

// parseMergeQueuePR returns the PR number in a merge-group head branch
// (gh-readonly-queue/<base>/pr-<N>-<sha>); ok is false for other branches.
func parseMergeQueuePR(branch string) (int, bool) {
	rest, found := strings.CutPrefix(branch, ciMergeQueueBranchPrefix)
	if !found {
		return 0, false
	}
	i := strings.LastIndex(rest, "/pr-")
	if i < 0 {
		return 0, false
	}
	num, _, _ := strings.Cut(rest[i+len("/pr-"):], "-")
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

type ciMergeGroup struct {
	key       string
	created   time.Time
	pending   bool
	reason    string
	workflows map[string]bool
}

// buildCICostMergeQueue aggregates the merge_group runs created at or after
// since; nil when there are none (the repo does not use a merge queue, or
// nothing was queued in the window).
func buildCICostMergeQueue(runs []ciCostRun, since time.Time) *CICostMergeQueue {
	rank := map[string]int{}
	for i, r := range ciEjectReasons {
		rank[r] = i
	}
	groups := map[string]*ciMergeGroup{}
	prOf := map[string]string{}
	for _, r := range runs {
		if r.Event != "merge_group" || r.CreatedAt.Before(since) {
			continue
		}
		key := r.HeadSHA
		if key == "" {
			key = r.HeadBranch
		}
		if key == "" {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &ciMergeGroup{key: key, created: r.CreatedAt, workflows: map[string]bool{}}
			groups[key] = g
			pr := "group:" + key
			if n, ok := parseMergeQueuePR(r.HeadBranch); ok {
				pr = "pr:" + strconv.Itoa(n)
			}
			prOf[key] = pr
		}
		if r.CreatedAt.Before(g.created) {
			g.created = r.CreatedAt
		}
		if r.Status != "completed" {
			g.pending = true
			continue
		}
		rk, unsuccessful := rank[r.Conclusion]
		if !unsuccessful {
			continue
		}
		cur, has := rank[g.reason]
		switch {
		case !has || rk < cur:
			g.reason = r.Conclusion
			g.workflows = map[string]bool{ciCostWorkflowLabel(r): true}
		case rk == cur:
			g.workflows[ciCostWorkflowLabel(r)] = true
		}
	}
	if len(groups) == 0 {
		return nil
	}
	byPR := map[string][]*ciMergeGroup{}
	for key, g := range groups {
		byPR[prOf[key]] = append(byPR[prOf[key]], g)
	}
	out := &CICostMergeQueue{Groups: len(groups), PRs: len(byPR), ByReason: map[string]CICostEjectionReason{}}
	finished := 0
	for _, gs := range byPR {
		sort.Slice(gs, func(i, j int) bool {
			if !gs[i].created.Equal(gs[j].created) {
				return gs[i].created.Before(gs[j].created)
			}
			return gs[i].key < gs[j].key
		})
		for _, g := range gs[:len(gs)-1] {
			if g.reason != "" {
				out.Requeued++
			}
		}
		last := gs[len(gs)-1]
		switch {
		case last.reason != "":
			finished++
			out.Ejections++
			e := out.ByReason[last.reason]
			e.Ejections++
			if e.Workflows == nil {
				e.Workflows = map[string]int{}
			}
			for wf := range last.workflows {
				e.Workflows[wf]++
			}
			out.ByReason[last.reason] = e
		case last.pending:
			out.Pending++
		default:
			finished++
		}
	}
	if finished > 0 {
		v := float64(out.Ejections) / float64(finished)
		out.EjectionShare = &v
	}
	return out
}

// ciCostWorkflowLabel names a run's workflow: its name, else its id.
func ciCostWorkflowLabel(r ciCostRun) string {
	if r.WorkflowName != "" {
		return r.WorkflowName
	}
	if r.WorkflowID != 0 {
		return "workflow-" + strconv.FormatInt(r.WorkflowID, 10)
	}
	return "unknown"
}
