package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Regression for hivecommons/hive#24084: reopening an issue after a PR merges
// must clear the contributor hub's independent completion cooldown (and persist
// the removal to completed-tasks.json) so the issue is immediately offerable
// again instead of staying withheld for the 7-day completion cooldown.
func TestClearReopenedIssueCooldown_ClearsAndPersists(t *testing.T) {
	hub, _ := covK2Hub(t)

	const repo = "myorg/repo1"
	const issue = 23923
	const other = 23924
	const key = "myorg/repo1#23923"

	hub.markTaskCompleted(repo, issue, "https://github.com/myorg/repo1/pull/24013")
	hub.markTaskCompleted(repo, other, "https://github.com/myorg/repo1/pull/24014")
	if !hub.isTaskInCooldown(repo, issue) {
		t.Fatal("setup: completed task with PR must be in cooldown")
	}

	reopenedAt := time.Now().Add(time.Minute)
	if !hub.ClearReopenedIssueCooldown(repo, issue, reopenedAt) {
		t.Fatal("ClearReopenedIssueCooldown must report cleared=true")
	}
	if hub.isTaskInCooldown(repo, issue) {
		t.Fatal("reopened issue must no longer be in completion cooldown")
	}
	if exp := hub.cooldownExpiryKey(key); !exp.IsZero() {
		t.Fatalf("cooldownExpiryKey = %v, want zero", exp)
	}
	if !hub.isTaskInCooldown(repo, other) {
		t.Fatal("unrelated issue cooldown must remain intact")
	}

	// Reload from disk: clearing must have persisted to completed-tasks.json.
	hub2 := &ContributeWSHub{
		logger:                hub.logger,
		server:                hub.server,
		persistTaskLedgers:    true,
		completedTasks:        make(map[string]time.Time),
		completedTaskCooldown: make(map[string]time.Duration),
		completedTaskPRURL:    make(map[string]string),
	}
	hub2.loadCompletedTasks()
	if hub2.isTaskInCooldown(repo, issue) {
		t.Fatal("reopened issue cooldown must stay cleared after reload from disk")
	}
	if !hub2.isTaskInCooldown(repo, other) {
		t.Fatal("unrelated issue cooldown must survive reload from disk")
	}
}

func TestClearReopenedIssueCooldown_BareRepoAndOrgIsolation(t *testing.T) {
	hub, _ := covK2Hub(t)

	hub.markTaskCompleted("org1/hive", 10, "https://github.com/org1/hive/pull/1")
	hub.markTaskCompleted("org2/hive", 10, "https://github.com/org2/hive/pull/2")

	reopenedAt := time.Now().Add(time.Minute)

	// Owner-qualified reopen only clears the matching org's repo.
	if !hub.ClearReopenedIssueCooldown("org1/hive", 10, reopenedAt) {
		t.Fatal("expected org1/hive#10 cooldown to clear")
	}
	if hub.isTaskInCooldown("org1/hive", 10) {
		t.Fatal("org1/hive#10 must be cleared")
	}
	if !hub.isTaskInCooldown("org2/hive", 10) {
		t.Fatal("org2/hive#10 must not be cleared by org1/hive reopen")
	}

	// Bare repo spelling ("hive") matches remaining "org2/hive#10" via sameRepoSpelling.
	if !hub.ClearReopenedIssueCooldown("hive", 10, reopenedAt) {
		t.Fatal("expected bare repo spelling to match org2/hive#10")
	}
	if hub.isTaskInCooldown("org2/hive", 10) {
		t.Fatal("org2/hive#10 must be cleared by bare repo match")
	}
}

func TestClearReopenedIssueCooldown_PreservesPostReopenCompletionAndNonCompletionHolds(t *testing.T) {
	hub, _ := covK2Hub(t)

	const repo = "myorg/repo1"

	// 1. A completion recorded AFTER reopenedAt (e.g. a new PR shipped after the
	// reopen) must not be clobbered by an older reopen timestamp.
	hub.markTaskCompleted(repo, 100, "https://github.com/myorg/repo1/pull/101")
	staleReopen := time.Now().Add(-time.Hour)
	if hub.ClearReopenedIssueCooldown(repo, 100, staleReopen) {
		t.Fatal("stale reopen predating completion must not clear newer completion")
	}
	if !hub.isTaskInCooldown(repo, 100) {
		t.Fatal("post-reopen completion cooldown must remain active")
	}

	// 2. Genuine failure quarantine must remain untouched.
	hub.recordTaskFailure(repo, 200, true)
	if !hub.isTaskInFailureCooldown(repo, 200) || hub.recentFailureCount(repo, 200) == 0 {
		t.Fatal("setup: permanent failure must quarantine issue")
	}
	hub.ClearReopenedIssueCooldown(repo, 200, time.Now().Add(time.Minute))
	if !hub.isTaskInFailureCooldown(repo, 200) || hub.recentFailureCount(repo, 200) == 0 {
		t.Fatal("reopen must not clear genuine failure quarantine")
	}

	// 3. Blocked / needs_decision / wrong_base verdicts in noWorkVerdicts must
	// remain untouched, while plain no_work_needed verdicts recorded before the
	// reopen are cleared.
	now := time.Now()
	reopenedAt := now.Add(time.Minute)
	hub.completedMu.Lock()
	hub.noWorkVerdicts["myorg/repo1#301"] = noWorkVerdictRecord{RecordedAt: now, SuppressHours: 168, Reason: "already fixed by PR #1"}
	hub.noWorkVerdicts["myorg/repo1#302"] = noWorkVerdictRecord{RecordedAt: now, SuppressHours: 168, Blocked: true, Reason: "waiting on upstream"}
	hub.noWorkVerdicts["myorg/repo1#303"] = noWorkVerdictRecord{RecordedAt: now, SuppressHours: 168, NeedsDecision: true, Reason: "maintainer decision"}
	hub.noWorkVerdicts["myorg/repo1#304"] = noWorkVerdictRecord{RecordedAt: now, SuppressHours: 168, WrongBase: true, TargetBranch: "v6"}
	hub.completedMu.Unlock()

	if !hub.ClearReopenedIssueCooldown(repo, 301, reopenedAt) {
		t.Fatal("plain pre-reopen no_work_needed verdict must be cleared")
	}
	if _, ok := hub.noWorkVerdictRecordKey("myorg/repo1#301"); ok {
		t.Fatal("plain no_work_needed verdict must be deleted")
	}
	for _, n := range []int{302, 303, 304} {
		if hub.ClearReopenedIssueCooldown(repo, n, reopenedAt) {
			t.Fatalf("issue #%d special verdict must not be cleared on reopen", n)
		}
	}
	if _, ok := hub.noWorkVerdictRecordKey("myorg/repo1#302"); !ok {
		t.Fatal("blocked verdict must remain")
	}
	if _, ok := hub.noWorkVerdictRecordKey("myorg/repo1#303"); !ok {
		t.Fatal("needs_decision verdict must remain")
	}
	if _, ok := hub.noWorkVerdictRecordKey("myorg/repo1#304"); !ok {
		t.Fatal("wrong_base verdict must remain")
	}
}

// Simulates a hub restart / crash window where pr-claims.json already recorded
// a post-merge reopen (ClaimLedger.ReopenedAt) while completed-tasks.json still
// holds the pre-reopen completion cooldown. isTaskInCooldownKey must self-heal,
// clear and persist the stale cooldown, and leave post-reopen completions alone.
func TestIsTaskInCooldownKey_SelfHealsFromClaimLedgerReopenedAt(t *testing.T) {
	hub, s := covK2Hub(t)

	ledger := ghpkg.NewClaimLedger("", hub.logger)
	mergedAt := time.Now().Add(-2 * time.Hour)
	reopenedAt := time.Now().Add(-30 * time.Minute)
	ledger.Reconcile([]ghpkg.IssueClaim{{
		Repo: "repo1", Issue: 23923, PRNumber: 24013, PRRepo: "repo1",
		MergedPR: true, MergedAt: mergedAt, ObservedAt: mergedAt, FirstObservedAt: mergedAt,
	}}, true)
	if !ledger.MarkIssueReopened("repo1", 23923, reopenedAt) {
		t.Fatal("setup: MarkIssueReopened failed")
	}
	s.deps.IssueReopenedAt = ledger.ReopenedAt

	// Pre-reopen completion (before reopenedAt) must be cleared on check.
	hub.markTaskCompleted("myorg/repo1", 23923, "https://github.com/myorg/repo1/pull/24013")
	hub.completedMu.Lock()
	hub.completedTasks["myorg/repo1#23923"] = mergedAt.Add(-10 * time.Minute)
	hub.completedMu.Unlock()

	if hub.isTaskInCooldown("myorg/repo1", 23923) {
		t.Fatal("pre-reopen completion cooldown must self-heal via IssueReopenedAt")
	}

	// A new completion recorded AFTER reopenedAt must NOT be cleared.
	hub.markTaskCompleted("myorg/repo1", 23923, "https://github.com/myorg/repo1/pull/24099")
	if !hub.isTaskInCooldown("myorg/repo1", 23923) {
		t.Fatal("post-reopen completion cooldown must remain active")
	}
}
