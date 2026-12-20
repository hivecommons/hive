package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/worksource"
)

// ClearDecidedIssueCooldown ends the completion cooldown on (repo, number)
// when a maintainer answers the issue's park at decidedAt
// (hivecommons/hive#25536). A needs_decision or blocked completion books
// the full with-PR cooldown; once the question is answered it guards nothing.
//
// Only a completion that shipped no PR and was recorded at or before
// decidedAt is cleared. A completion with a PR keeps its cooldown, and the
// failure quarantine, per-contributor holds and verdict ledger are untouched.
//
// Returns true when a cooldown was removed.
func (h *ContributeWSHub) ClearDecidedIssueCooldown(repo string, number int, decidedAt time.Time) bool {
	if h == nil || strings.TrimSpace(repo) == "" || number <= 0 || decidedAt.IsZero() {
		return false
	}
	cleared := false
	h.completedMu.Lock()
	for k, completedAt := range h.completedTasks {
		ref, ok := worksource.ParseKey(k)
		if !ok || ref.Number != number || !sameRepoSpelling(ref.Repo, repo) {
			continue
		}
		if completedAt.After(decidedAt) || strings.TrimSpace(h.completedTaskPRURL[k]) != "" {
			continue
		}
		delete(h.completedTasks, k)
		delete(h.completedTaskCooldown, k)
		delete(h.completedTaskPRURL, k)
		cleared = true
	}
	h.completedMu.Unlock()
	if cleared {
		h.saveCompletedTasks()
	}
	return cleared
}
