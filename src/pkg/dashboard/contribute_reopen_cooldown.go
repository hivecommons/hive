package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/worksource"
)

// ClearReopenedIssueCooldown clears the contributor completion cooldown (and
// any plain pre-reopen no_work_needed verdict) for (repo, number) when a
// post-merge issue reopen at reopenedAt voids the merged PR claim
// (hivecommons/hive#24084).
//
// Only completion state recorded at or before reopenedAt is cleared:
//   - completions recorded AFTER reopenedAt (e.g. a new PR shipped after the
//     reopen) are preserved;
//   - genuine failure quarantine (failedTasks / consecutiveFailures),
//     operator holds, blocked / needs_decision / wrong_base verdicts,
//     per-contributor holds, and unrelated work history are untouched.
//
// Returns true when any completion cooldown or verdict entry was removed.
func (h *ContributeWSHub) ClearReopenedIssueCooldown(repo string, number int, reopenedAt time.Time) bool {
	if h == nil || strings.TrimSpace(repo) == "" || number <= 0 || reopenedAt.IsZero() {
		return false
	}
	exactKey := worksource.Ref{Repo: strings.TrimSpace(repo), Number: number}.Key()
	h.completedMu.Lock()
	completedCleared := h.clearReopenedCompletedLocked(exactKey, repo, number, reopenedAt)
	verdictCleared := h.clearReopenedNoWorkVerdictLocked(exactKey, repo, number, reopenedAt)
	h.completedMu.Unlock()
	if completedCleared {
		h.saveCompletedTasks()
	}
	if verdictCleared {
		h.saveNoWorkVerdicts()
	}
	return completedCleared || verdictCleared
}

func (h *ContributeWSHub) clearReopenedCompletedLocked(exactKey, repo string, number int, reopenedAt time.Time) bool {
	if t, ok := h.completedTasks[exactKey]; ok {
		if t.After(reopenedAt) {
			return false
		}
		delete(h.completedTasks, exactKey)
		delete(h.completedTaskCooldown, exactKey)
		delete(h.completedTaskPRURL, exactKey)
		return true
	}
	cleared := false
	for k, t := range h.completedTasks {
		ref, ok := worksource.ParseKey(k)
		if !ok || ref.Number != number || !sameRepoSpelling(ref.Repo, repo) {
			continue
		}
		if t.After(reopenedAt) {
			continue
		}
		delete(h.completedTasks, k)
		delete(h.completedTaskCooldown, k)
		delete(h.completedTaskPRURL, k)
		cleared = true
	}
	return cleared
}

func (h *ContributeWSHub) clearReopenedNoWorkVerdictLocked(exactKey, repo string, number int, reopenedAt time.Time) bool {
	if rec, ok := h.noWorkVerdicts[exactKey]; ok {
		if !clearableNoWorkVerdictOnReopen(rec, reopenedAt) {
			return false
		}
		delete(h.noWorkVerdicts, exactKey)
		return true
	}
	cleared := false
	for k, rec := range h.noWorkVerdicts {
		ref, ok := worksource.ParseKey(k)
		if !ok || ref.Number != number || !sameRepoSpelling(ref.Repo, repo) {
			continue
		}
		if !clearableNoWorkVerdictOnReopen(rec, reopenedAt) {
			continue
		}
		delete(h.noWorkVerdicts, k)
		cleared = true
	}
	return cleared
}

func clearableNoWorkVerdictOnReopen(rec noWorkVerdictRecord, reopenedAt time.Time) bool {
	return !rec.Blocked && !rec.NeedsDecision && !rec.WrongBase && !rec.RecordedAt.After(reopenedAt)
}

// issueReopenedAfter reports whether the duplicate-PR claim ledger records a
// post-merge reopen at or after completedAt for key's GitHub issue. Called
// outside completedMu so ClaimLedger.mu and completedMu never nest.
func (h *ContributeWSHub) issueReopenedAfter(key string, completedAt time.Time) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueReopenedAt == nil || key == "" {
		return false
	}
	ref, ok := worksource.ParseKey(key)
	if !ok || ref.Number <= 0 || ref.Repo == "" {
		return false
	}
	if reopenedAt, ok := h.server.deps.IssueReopenedAt(ref.Repo, ref.Number); ok && !completedAt.After(reopenedAt) {
		return true
	}
	if i := strings.LastIndex(ref.Repo, "/"); i >= 0 {
		if bare := ref.Repo[i+1:]; bare != "" {
			if reopenedAt, ok := h.server.deps.IssueReopenedAt(bare, ref.Number); ok && !completedAt.After(reopenedAt) {
				return true
			}
		}
	}
	return false
}
