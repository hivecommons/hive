package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// fixLentMergeCheckTTL is how long one answer of readFixLentMerge is reused.
const fixLentMergeCheckTTL = 2 * time.Minute

// readFixLentMerge finds out whether repo#number can only be finished by a
// merge that a lent key cannot push, and saves the answer with the PR's cached
// facts. That is so when the PR conflicts with its base and the base has
// changed files under .github/workflows/ since the branch left it: the relay's
// push command refuses every workflow change, also one a merge brings in
// (hivecommons/hive#28060). When GitHub cannot be read, or its file list
// may be cut short, the PR is lent as before. It may call GitHub.
func (h *ContributeWSHub) readFixLentMerge(repo string, number int) {
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	key := fixqueue.Key(repo, number)
	h.fixPushFactsMu.Lock()
	facts, hit := h.fixPushFacts[key]
	h.fixPushFactsMu.Unlock()
	if !hit || time.Since(facts.mergeCheckedAt) < fixLentMergeCheckTTL {
		return
	}
	needs := false
	pr, err := h.fixPRRead(context.Background(), repo, number)
	if err == nil && strings.EqualFold(pr.GetMergeableState(), "dirty") && h.server != nil && h.server.deps != nil {
		ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
		defer cancel()
		// Head first, base second: this lists what the base changed.
		paths, _ := h.server.deps.GHClient.BranchChangedPaths(ctx, repo, pr.GetHead().GetSHA(), pr.GetBase().GetRef())
		needs = slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(p, ".github/workflows/") })
	}
	h.fixPushFactsMu.Lock()
	defer h.fixPushFactsMu.Unlock()
	if facts, hit = h.fixPushFacts[key]; hit {
		facts.mergeNeedsWorkflows, facts.mergeCheckedAt = needs, time.Now()
		h.fixPushFacts[key] = facts
	}
}
