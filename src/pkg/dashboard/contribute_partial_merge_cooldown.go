package dashboard

import (
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// partialPRMergedAfter reports whether the duplicate-PR claim ledger records a
// merged reference-only PR (`Refs #N`, `Part of #N`) on key's GitHub issue that
// merged at or after completedAt (hivecommons/hive#24716).
//
// A contributor whose PR only partly covers an issue books the with-PR
// completion cooldown (default 168h). When that PR merges, the issue never
// closed, so no reopen fires and the cooldown used to outlive the merge: the
// hive moved the issue back to stage/010-actionable and labelled it
// hive/partially-addressed, while the relay queue withheld the remainder for a
// week. The merge is the end of the work the cooldown was guarding, so the
// completion it covered stops holding the issue. A completion recorded AFTER
// the merge (a new PR for the remainder) keeps its cooldown.
//
// Called outside completedMu so ClaimLedger.mu and completedMu never nest.
func (h *ContributeWSHub) partialPRMergedAfter(key string, completedAt time.Time) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil || key == "" {
		return false
	}
	ref, ok := worksource.ParseKey(key)
	if !ok || ref.Number <= 0 || ref.Repo == "" {
		return false
	}
	if c, ok := h.server.deps.IssueClaimed(ref.Repo, ref.Number); ok && partialMergeEndsCompletion(c, completedAt) {
		return true
	}
	if i := strings.LastIndex(ref.Repo, "/"); i >= 0 {
		if bare := ref.Repo[i+1:]; bare != "" {
			if c, ok := h.server.deps.IssueClaimed(bare, ref.Number); ok && partialMergeEndsCompletion(c, completedAt) {
				return true
			}
		}
	}
	return false
}

// partialMergeEndsCompletion reports whether claim is a merged reference-only
// claim whose merge is not earlier than completedAt. The merge instant is
// MergedAt; a ledger record without one falls back to when the merge was
// first observed. With neither, the order is unknown and the cooldown stays.
func partialMergeEndsCompletion(c ghpkg.IssueClaim, completedAt time.Time) bool {
	if !mergedReferenceClaim(c) {
		return false
	}
	mergedAt := c.MergedAt
	if mergedAt.IsZero() {
		mergedAt = c.FirstObservedAt
	}
	if mergedAt.IsZero() {
		mergedAt = c.ObservedAt
	}
	if mergedAt.IsZero() {
		return false
	}
	return !completedAt.After(mergedAt)
}
