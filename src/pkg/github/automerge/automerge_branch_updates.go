package automerge

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Branch updates (hivecommons/hive#26219).
//
// Every lane brings a behind pull request up to date through
// updateBranchAndSkip, and every update starts a full CI run on the new
// head. Two rules bound that cost:
//
//   - A budget per repository and sweep
//     (auto_merge.branch_updates.max_per_repo_per_sweep). It used to be one
//     count shared by every repository in a self-authored sweep, and the
//     trusted-author and contributor lanes had none.
//   - On a base GitHub requires up-to-date branches for, the current-base
//     discipline of auto_merge.require_current_base
//     (auto_merge.branch_updates.merge_ready_only_on_strict_base). Only one
//     pull request can merge per tip of such a base, so every update beyond
//     the next one to merge is a CI run paid again after each merge. A
//     behind pull request is therefore updated only once it is green and
//     approved on its current head, and base preparation
//     (automerge_base_preparation.go) lets one of them refresh per base at a
//     time while the others wait as base-refresh:queued-behind#N.
//
// The App cannot read classic branch protection's "strict" flag, so the
// lanes learn it from GitHub's own answer: mergeable_state is "behind" only
// when the base requires up-to-date branches.

// DefaultBranchUpdatesMaxPerRepoPerSweep mirrors
// config.DefaultBranchUpdatesMaxPerRepoPerSweep
// (TestBranchUpdatePolicyDefaults in automerge_branch_updates_test.go pins
// the two equal).
const DefaultBranchUpdatesMaxPerRepoPerSweep = 5

// strictBaseObservationTTL is how long one "behind" answer from GitHub keeps
// a repository under the current-base discipline. While it holds, the lanes
// no longer ask strictBaseBehind (requireCurrentBaseFor answers first), so
// later behind answers do not renew the note: it runs out after an hour and
// the next behind answer a lane reads re-notes the repository within the
// same evaluation. It only stays out once the base stopped requiring
// up-to-date branches or nothing is open against it.
const strictBaseObservationTTL = time.Hour

// BranchUpdatePolicy is the live auto_merge.branch_updates.* policy.
type BranchUpdatePolicy struct {
	// MaxPerRepoPerSweep is the branch updates one lane may make in one
	// repository in one sweep; 0 or less means the default.
	MaxPerRepoPerSweep int
	// MergeReadyOnlyOnStrictBase puts a repository whose base GitHub
	// requires up-to-date branches for under the current-base gate.
	MergeReadyOnlyOnStrictBase bool
}

// DefaultBranchUpdatePolicy is the policy of an engine with no
// Options.BranchUpdates: the default budget, and the strict-base rule off,
// as RequireCurrentBase is off when unset. The hive wires the config, where
// the rule defaults to on.
var DefaultBranchUpdatePolicy = BranchUpdatePolicy{MaxPerRepoPerSweep: DefaultBranchUpdatesMaxPerRepoPerSweep}

// branchUpdatePolicyNow reads the live policy.
func (c *Engine) branchUpdatePolicyNow() BranchUpdatePolicy {
	if c == nil || c.branchUpdatePolicy == nil {
		return DefaultBranchUpdatePolicy
	}
	p := c.branchUpdatePolicy()
	if p.MaxPerRepoPerSweep <= 0 {
		p.MaxPerRepoPerSweep = DefaultBranchUpdatesMaxPerRepoPerSweep
	}
	return p
}

// branchUpdateBudget counts one lane's branch updates in one repository in
// one sweep. A nil budget allows everything: callers outside a sweep loop
// (a single-PR evaluation, the adoption recovery) are not budgeted.
type branchUpdateBudget struct {
	mu    sync.Mutex
	limit int
	used  int
}

type branchUpdateBudgetKey struct{}

// contextWithBranchUpdateBudget starts a repository's budget for the lane
// evaluations made with the returned context.
func (c *Engine) contextWithBranchUpdateBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, branchUpdateBudgetKey{}, &branchUpdateBudget{limit: c.branchUpdatePolicyNow().MaxPerRepoPerSweep})
}

func branchUpdateBudgetFrom(ctx context.Context) *branchUpdateBudget {
	b, _ := ctx.Value(branchUpdateBudgetKey{}).(*branchUpdateBudget)
	return b
}

// allows reports whether another update fits the budget.
func (b *branchUpdateBudget) allows() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used < b.limit
}

// spend counts one update attempt.
func (b *branchUpdateBudget) spend() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.used++
	b.mu.Unlock()
}

func strictBaseKey(repo string) string {
	return strings.ToLower(strings.TrimSpace(repo))
}

// noteStrictBase records that GitHub reported a pull request of repo
// (owner/repo) behind.
func (m *sweepMemory) noteStrictBase(repo string, now time.Time) {
	m.strictBasesMu.Lock()
	defer m.strictBasesMu.Unlock()
	if m.strictBases == nil {
		m.strictBases = make(map[string]time.Time)
	}
	m.strictBases[strictBaseKey(repo)] = now
}

// strictBaseSeen reports whether repo was noted within
// strictBaseObservationTTL, dropping a note that ran out.
func (m *sweepMemory) strictBaseSeen(repo string, now time.Time) bool {
	m.strictBasesMu.Lock()
	defer m.strictBasesMu.Unlock()
	key := strictBaseKey(repo)
	at, ok := m.strictBases[key]
	if !ok {
		return false
	}
	if now.Sub(at) >= strictBaseObservationTTL {
		delete(m.strictBases, key)
		return false
	}
	return true
}

// strictBaseObserved reports whether repo (owner/repo) is under the
// current-base discipline because GitHub requires up-to-date branches on one
// of its bases: the rule is on and a lane saw one of its pull requests
// behind within strictBaseObservationTTL.
func (c *Engine) strictBaseObserved(repo string) bool {
	if c == nil || !c.branchUpdatePolicyNow().MergeReadyOnlyOnStrictBase {
		return false
	}
	return c.memory().strictBaseSeen(repo, c.now())
}

// strictBaseBehind is asked by a lane about to update a pull request only
// because GitHub reports it behind. With the strict-base rule on it notes
// the repository and answers true: the lane then leaves the head alone and
// evaluates it like any other, and the current-base gate, which
// requireCurrentBaseFor now applies to the repository, updates it once it
// is ready to merge and its turn has come. A head that is behind only by a
// native merge queue's rejection is not GitHub's "behind" and answers false.
func (c *Engine) strictBaseBehind(owner, repo string, pr *gh.PullRequest) bool {
	if c == nil || pr == nil || !c.branchUpdatePolicyNow().MergeReadyOnlyOnStrictBase {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(pr.GetMergeableState()), "behind") {
		return false
	}
	c.memory().noteStrictBase(owner+"/"+repo, c.now())
	return true
}

// githubRequiresCurrentBase reports whether GitHub itself will refuse to
// merge pr until its branch contains the base tip, on a repository under the
// strict-base rule. The current-base gate's own leniencies (a base move that
// only touched the changelog) do not apply to such a head.
func (c *Engine) githubRequiresCurrentBase(owner, repo string, pr *gh.PullRequest) bool {
	return pr != nil && strings.EqualFold(strings.TrimSpace(pr.GetMergeableState()), "behind") && c.strictBaseObserved(owner+"/"+repo)
}

// branchUpdateLineReason reports whether a stage reason means the pull
// request waits for the hive to update its branch.
func branchUpdateLineReason(reason string) bool {
	return reason == autoMergeReasonBehindBudgetExhausted || strings.HasPrefix(reason, basePreparationPrefix)
}

// orderBranchUpdateLine returns prs with the pull requests that already
// wait for a branch update first, the longest-open (lowest number) of them
// leading, and every other pull request after them in listing order. GitHub
// lists newest first, so without it the newest pull requests took each
// sweep's updates and the first place in a base's preparation line, and the
// ones that had waited longest stayed at the back
// (hivecommons/hive#26219). A pull request waits for an update when the
// stage store's last record for it sits at the merge queue or carries a
// branch-update reason. With the strict-base rule off, or nothing waiting,
// prs is returned as listed.
func (c *Engine) orderBranchUpdateLine(owner, repo string, prs []*gh.PullRequest) []*gh.PullRequest {
	if c == nil || len(prs) < 2 || !c.branchUpdatePolicyNow().MergeReadyOnlyOnStrictBase {
		return prs
	}
	store := c.stageStoreOrShared()
	if store == nil {
		return prs
	}
	var line, rest []*gh.PullRequest
	for _, pr := range prs {
		if pr != nil {
			if rec, ok := store.Get(stageKey(owner, repo, pr.GetNumber())); ok && (rec.Stage == stagelabels.MergeQueue || branchUpdateLineReason(rec.Reason)) {
				line = append(line, pr)
				continue
			}
		}
		rest = append(rest, pr)
	}
	if len(line) == 0 {
		return prs
	}
	slices.SortStableFunc(line, func(a, b *gh.PullRequest) int { return a.GetNumber() - b.GetNumber() })
	return append(line, rest...)
}
