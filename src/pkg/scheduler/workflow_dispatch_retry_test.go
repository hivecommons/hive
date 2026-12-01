package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The same-agent retry waits a cooldown that doubles with each attempt and
// is capped; the policy's zero value is the defaults (hivecommons/hive#20877).
func TestWorkflowHandoffRetryPolicyCooldownDoubles(t *testing.T) {
	p := WorkflowHandoffRetryPolicy{MaxAttempts: 4, Cooldown: 30 * time.Minute, MaxCooldown: 90 * time.Minute}
	for attempts, want := range map[int]time.Duration{1: 30 * time.Minute, 2: time.Hour, 3: 90 * time.Minute, 9: 90 * time.Minute} {
		if got := p.SameAgentDelay(WorkflowDispatchEntry{Attempts: attempts}); got != want {
			t.Fatalf("delay after %d attempts = %s, want %s", attempts, got, want)
		}
	}
	checked := time.Date(2026, 11, 30, 22, 22, 0, 0, time.UTC)
	e := WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted, Attempts: 2, At: checked.Add(-time.Hour), CheckedAt: &checked}
	if got := p.SameAgentRetryAt(e); !got.Equal(checked.Add(time.Hour)) {
		t.Fatalf("retry at = %s, want an hour after the check", got)
	}
	if !p.Retryable(e) || p.Exhausted(e) {
		t.Fatalf("2 of 4 attempts must be retryable: %+v", e)
	}
	e.Attempts = 4
	if p.Retryable(e) || !p.Exhausted(e) {
		t.Fatalf("4 of 4 attempts must be exhausted: %+v", e)
	}

	var def WorkflowHandoffRetryPolicy
	if got := def.SameAgentDelay(WorkflowDispatchEntry{Attempts: 1}); got != WorkflowHandoffRetryCooldown {
		t.Fatalf("default first delay = %s", got)
	}
	one := WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted, Attempts: 1, Agent: "quality", Profile: "techdocs-drafter"}
	if !def.Retryable(one) || def.Retryable(WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted, Attempts: WorkflowDispatchMaxAttempts}) {
		t.Fatal("the default policy must keep WorkflowDispatchMaxAttempts")
	}
	if next := def.Next(one); !strings.Contains(next, "another agent") || !strings.Contains(next, "back to quality after 30m0s") {
		t.Fatalf("next = %q", next)
	}
}

// When the only agent that qualifies is the one that already tried, the
// retry goes back to it once the cooldown passed, and never while the item
// is held for a person or the agent is paused (hivecommons/hive#20877).
// Before, the item was skipped on every pass with no retry and no person
// told.
func TestPlanWorkflowDispatchRetriesSameAgentAfterCooldown(t *testing.T) {
	checked := time.Date(2026, 11, 30, 22, 22, 0, 0, time.UTC)
	d := drafterDispatch()
	key := WorkflowDispatchKey(d, nil)
	prior := WorkflowDispatchEntry{
		Key: key, Ref: d.Ref(), Profile: "techdocs-drafter", State: "accepted", Agent: "quality", By: "governor",
		At: checked.Add(-26 * time.Minute), CheckedAt: &checked, Status: WorkflowHandoffNotStarted,
		Reason: "quality ended its turn without opening the pull request", Attempts: 1, Tried: []string{"quality"},
	}
	pol := WorkflowHandoffRetryPolicy{MaxAttempts: 3, Cooldown: 30 * time.Minute, MaxCooldown: 6 * time.Hour}
	deps := func(now time.Time) WorkflowDispatchPlanDeps {
		return WorkflowDispatchPlanDeps{
			Agent:          func(github.WorkflowDispatch) (string, bool) { return "quality", true },
			Done:           func(string) bool { return false },
			Prior:          func(k string) (WorkflowDispatchEntry, bool) { return prior, k == key },
			RetryAgent:     func(github.WorkflowDispatch, []string) (string, bool) { return "", false },
			SameAgentRetry: &pol,
			Now:            now,
		}
	}

	// Without the policy the item waits for the owner, as before.
	legacy := deps(checked.Add(time.Hour))
	legacy.SameAgentRetry = nil
	if cands, skips := PlanWorkflowDispatch([]github.WorkflowDispatch{d}, legacy); len(cands) != 0 || len(skips) != 1 || !strings.HasPrefix(skips[0].Reason, WorkflowSkipNotStarted) {
		t.Fatalf("no policy: %+v %+v", cands, skips)
	}

	// Inside the cooldown: skipped, and the reason says when.
	cands, skips := PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps(checked.Add(29*time.Minute)))
	if len(cands) != 0 || len(skips) != 1 || !strings.HasPrefix(skips[0].Reason, WorkflowSkipCooldown) || !strings.Contains(skips[0].Reason, "2026-11-30T22:52:00Z") || skips[0].Replayed == nil {
		t.Fatalf("inside the cooldown: %+v %+v", cands, skips)
	}

	// Past it: the same agent, with the earlier hand-off as Prior, and the
	// prompt tells it the item comes back to it.
	cands, skips = PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps(checked.Add(31*time.Minute)))
	if len(cands) != 1 || len(skips) != 0 || cands[0].Agent != "quality" || cands[0].Prior == nil || cands[0].Key != key {
		t.Fatalf("after the cooldown: %+v %+v", cands, skips)
	}
	if msg := BuildWorkflowDispatchPrompt(cands[0], ""); !strings.Contains(msg, "comes back to you") || !strings.Contains(msg, prior.Reason) {
		t.Fatalf("the same-agent retry prompt does not say what happened:\n%s", msg)
	}
	if next := NextWorkflowDispatchEntry(WorkflowDispatchEntry{Key: key, Agent: "quality"}, cands[0].Prior); next.Attempts != 2 || strings.Join(next.Tried, ",") != "quality" {
		t.Fatalf("the retry's record = %+v", next)
	}

	// The second attempt waits twice as long.
	second := prior
	second.Attempts = 2
	if at := pol.SameAgentRetryAt(second); !at.Equal(checked.Add(time.Hour)) {
		t.Fatalf("second retry at = %s", at)
	}

	// A hold or needs-human label keeps the item for a person.
	for _, label := range []string{"needs-human", "Hold"} {
		held := d
		held.Labels = append(append([]string(nil), d.Labels...), label)
		cands, skips = PlanWorkflowDispatch([]github.WorkflowDispatch{held}, deps(checked.Add(time.Hour)))
		if len(cands) != 0 || len(skips) != 1 || !strings.HasPrefix(skips[0].Reason, WorkflowSkipHeld) {
			t.Fatalf("held by %s: %+v %+v", label, cands, skips)
		}
	}

	// A paused agent is not kicked.
	paused := deps(checked.Add(time.Hour))
	paused.Eligible = func(agent string) bool { return agent != "quality" }
	if cands, skips = PlanWorkflowDispatch([]github.WorkflowDispatch{d}, paused); len(cands) != 0 || len(skips) != 1 || skips[0].Reason != WorkflowSkipIneligible {
		t.Fatalf("paused agent: %+v %+v", cands, skips)
	}

	// An agent that is not the one that tried is not a same-agent retry.
	other := deps(checked.Add(time.Hour))
	other.Agent = func(github.WorkflowDispatch) (string, bool) { return "writer", true }
	if cands, _ = PlanWorkflowDispatch([]github.WorkflowDispatch{d}, other); len(cands) != 0 {
		t.Fatalf("a retry went to an agent that was not tried and was not resolved for the retry: %+v", cands)
	}
}

// The park comment says how many hand-offs failed, the last reason and how
// to send the item again, and carries a marker.
func TestWorkflowHandoffParkComment(t *testing.T) {
	e := WorkflowDispatchEntry{Profile: "techdocs-drafter", State: "accepted", Attempts: 3, Reason: "quality ended its turn without opening the pull request"}
	body := WorkflowHandoffParkComment(e, "needs-human")
	for _, want := range []string{WorkflowHandoffParkMarker, "3 times", "`needs-human`", "Last reason: quality ended its turn without opening the pull request", "**Send to techdocs-drafter**", "starts the attempt count over"} {
		if !strings.Contains(body, want) {
			t.Fatalf("park comment lacks %q:\n%s", want, body)
		}
	}
}
