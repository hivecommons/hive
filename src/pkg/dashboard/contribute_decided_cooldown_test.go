package dashboard

import (
	"testing"
	"time"
)

// The hivecommons/hive#25097 incident: a needs_decision completion, answered
// by a maintainer 30h16m40s later, must not hold the issue for 168 hours.
func TestClearDecidedIssueCooldown_AnsweredNeedsDecisionIsOfferable(t *testing.T) {
	for _, spelling := range []string{"myorg/repo1", "repo1"} {
		t.Run(spelling, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			const repo = "myorg/repo1"
			const issue = 25097
			hub.markTaskCompletedVerdict(repo, issue, "", completionVerdictNeedsDecision, "ct-decision", "which branch")
			decidedAt := time.Now()
			hub.completedMu.Lock()
			hub.completedTasks[noPRKey(repo, issue)] = decidedAt.Add(-(30*time.Hour + 16*time.Minute + 40*time.Second))
			hub.completedMu.Unlock()
			if !hub.isTaskInCooldown(repo, issue) {
				t.Fatal("setup: the parked issue must be in its completion cooldown")
			}
			if !hub.ClearDecidedIssueCooldown(spelling, issue, decidedAt) {
				t.Fatal("ClearDecidedIssueCooldown must report cleared=true")
			}
			if hub.isTaskInCooldown(repo, issue) {
				t.Fatal("an answered issue must not stay in the completion cooldown")
			}
		})
	}
}

func TestClearDecidedIssueCooldown_KeepsPRAndLaterCompletions(t *testing.T) {
	hub, _ := covK2Hub(t)
	const repo = "myorg/repo1"
	hub.markTaskCompleted(repo, 1, "https://github.com/myorg/repo1/pull/9")
	hub.markTaskCompletedVerdict(repo, 2, "", completionVerdictNeedsDecision, "ct-decision", "asked again")
	hub.markTaskCompletedVerdict(repo, 3, "", completionVerdictNeedsDecision, "ct-decision", "other issue")

	if hub.ClearDecidedIssueCooldown(repo, 1, time.Now().Add(time.Minute)) {
		t.Fatal("a completion that shipped a PR must keep its cooldown")
	}
	if hub.ClearDecidedIssueCooldown(repo, 2, time.Now().Add(-time.Hour)) {
		t.Fatal("a completion recorded after the decision must keep its cooldown")
	}
	for _, issue := range []int{1, 2, 3} {
		if !hub.isTaskInCooldown(repo, issue) {
			t.Fatalf("issue %d must still be in cooldown", issue)
		}
	}
}
