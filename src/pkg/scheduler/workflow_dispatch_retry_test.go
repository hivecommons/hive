package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The retry policy (hivecommons/hive#20877): defaults from the config, a
// cooldown that doubles per attempt and stops at the cap.
func TestWorkflowHandoffRetryPolicyBackoff(t *testing.T) {
	def := DefaultWorkflowHandoffRetryPolicy()
	if def.MaxAttempts != config.DefaultWorkflowHandoffMaxAttempts || def.Cooldown != config.DefaultWorkflowHandoffCooldown || def.MaxCooldown != config.DefaultWorkflowHandoffMaxCooldown {
		t.Fatalf("default policy = %+v", def)
	}
	if WorkflowDispatchMaxAttempts != config.DefaultWorkflowHandoffMaxAttempts {
		t.Fatalf("WorkflowDispatchMaxAttempts = %d", WorkflowDispatchMaxAttempts)
	}
	p := WorkflowHandoffRetryPolicy{MaxAttempts: 5, Cooldown: 10 * time.Minute, MaxCooldown: 35 * time.Minute}
	for attempts, want := range map[int]time.Duration{0: 10 * time.Minute, 1: 10 * time.Minute, 2: 20 * time.Minute, 3: 35 * time.Minute, 50: 35 * time.Minute} {
		if got := p.Backoff(attempts); got != want {
			t.Errorf("Backoff(%d) = %s, want %s", attempts, got, want)
		}
	}
	// A zero policy behaves like the default; a cap below the cooldown is
	// raised to it.
	if got := (WorkflowHandoffRetryPolicy{}).Backoff(1); got != config.DefaultWorkflowHandoffCooldown {
		t.Fatalf("zero policy backoff = %s", got)
	}
	if got := (WorkflowHandoffRetryPolicy{Cooldown: time.Hour, MaxCooldown: time.Minute}).Backoff(4); got != time.Hour {
		t.Fatalf("cap below the cooldown = %s", got)
	}
	from := WorkflowHandoffRetryPolicyFrom(config.WorkflowHandoffRetryConfig{MaxAttempts: 4, CooldownS: 60, MaxCooldownS: 600})
	if from.MaxAttempts != 4 || from.Cooldown != time.Minute || from.MaxCooldown != 10*time.Minute {
		t.Fatalf("policy from config = %+v", from)
	}
	decided := time.Date(2026, 11, 30, 22, 22, 0, 0, time.UTC)
	e := WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted, Attempts: 2, ReasonAt: &decided}
	if got := p.SameAgentRetryAt(e); !got.Equal(decided.Add(20 * time.Minute)) {
		t.Fatalf("SameAgentRetryAt = %s", got)
	}
}

// When no other agent qualifies, the retry goes back to the agent the
// profile resolves to, but only when SameAgent says so; the skip carries
// why it waits (cncf/techdocs#335).
func TestPlanWorkflowDispatchSameAgentRetry(t *testing.T) {
	at := time.Date(2026, 11, 30, 21, 56, 0, 0, time.UTC)
	d := drafterDispatch()
	key := WorkflowDispatchKey(d, nil)
	e, _ := ReviewWorkflowHandoff(pendingHandoff("quality", at), WorkflowHandoffEvidence{Now: at.Add(26 * time.Minute), TurnEndedAt: at.Add(5 * time.Minute),
		LastOutput: "I could not find the hive-open-pr tool, so I stopped."})
	if e.Status != WorkflowHandoffNotStarted || e.LastOutput != "I could not find the hive-open-pr tool, so I stopped." {
		t.Fatalf("not started with output = %+v", e)
	}
	l, _ := OpenWorkflowDispatchLog("")
	if err := l.Record(e); err != nil {
		t.Fatal(err)
	}
	wait := "back to the same agent after later"
	allow := false
	var asked []WorkflowDispatchEntry
	deps := WorkflowDispatchPlanDeps{
		Agent:      func(github.WorkflowDispatch) (string, bool) { return "quality", true },
		Done:       l.Done,
		Prior:      func(k string) (WorkflowDispatchEntry, bool) { e, ok := l.Get(k); return e, ok && e.Retryable() },
		RetryAgent: func(github.WorkflowDispatch, []string) (string, bool) { return "", false },
		SameAgent: func(_ github.WorkflowDispatch, prior WorkflowDispatchEntry) (string, bool) {
			asked = append(asked, prior)
			if allow {
				return "", true
			}
			return wait, false
		},
	}
	cands, skips := PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps)
	if len(cands) != 0 || len(skips) != 1 || !strings.HasPrefix(skips[0].Reason, WorkflowSkipNotStarted) || skips[0].Wait != wait {
		t.Fatalf("before the cooldown: %+v %+v", cands, skips)
	}
	if len(asked) != 1 || asked[0].Key != key || asked[0].Attempts != 1 {
		t.Fatalf("SameAgent was asked about %+v", asked)
	}
	allow = true
	cands, _ = PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps)
	if len(cands) != 1 || cands[0].Agent != "quality" || !cands[0].SameAgent || cands[0].Prior == nil {
		t.Fatalf("after the cooldown: %+v", cands)
	}
	prompt := BuildWorkflowDispatchPrompt(cands[0], "")
	if !strings.Contains(prompt, "You were handed this item before and the hand-off was not started (quality ended its turn without opening the pull request)") ||
		strings.Contains(prompt, "An earlier hand-off of this item to quality") {
		t.Fatalf("same-agent retry prompt:\n%s", prompt)
	}
	next := NextWorkflowDispatchEntry(WorkflowDispatchEntry{Key: key, Ref: d.Ref(), Profile: d.Target.Profile, State: d.State, Agent: "quality"}, cands[0].Prior)
	if next.Attempts != 2 || strings.Join(next.Tried, ",") != "quality" || next.LastOutput != "" || next.ParkedAt != nil {
		t.Fatalf("same-agent retry record = %+v", next)
	}
	// A paused (ineligible) agent is never handed it back.
	deps.Eligible = func(string) bool { return false }
	if cands, skips := PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps); len(cands) != 0 || len(skips) != 1 || skips[0].Reason != WorkflowSkipIneligible {
		t.Fatalf("paused agent: %+v %+v", cands, skips)
	}
	// Without a SameAgent decision nothing goes back, and the skip says so.
	deps.Eligible, deps.SameAgent = nil, nil
	if cands, skips := PlanWorkflowDispatch([]github.WorkflowDispatch{d}, deps); len(cands) != 0 || len(skips) != 1 || skips[0].Wait == "" {
		t.Fatalf("no SameAgent: %+v %+v", cands, skips)
	}
}

// What the agent last showed is kept bounded, falls back to the stand-down
// line, and is cleared when a hand-off starts.
func TestReviewWorkflowHandoffKeepsLastOutput(t *testing.T) {
	at := time.Date(2026, 11, 30, 21, 56, 0, 0, time.UTC)
	e := pendingHandoff("quality", at)
	long := strings.Repeat("x", WorkflowHandoffLastOutputMaxRunes) + " the end"
	got, _ := ReviewWorkflowHandoff(e, WorkflowHandoffEvidence{Now: at.Add(time.Hour), TurnEndedAt: at.Add(time.Minute), LastOutput: long})
	if r := []rune(got.LastOutput); len(r) != WorkflowHandoffLastOutputMaxRunes || !strings.HasSuffix(got.LastOutput, "the end") || !strings.HasPrefix(got.LastOutput, "…") {
		t.Fatalf("bounded output = %d runes %q", len(r), got.LastOutput)
	}
	got, _ = ReviewWorkflowHandoff(e, WorkflowHandoffEvidence{Now: at.Add(time.Minute), Declined: "STAND DOWN: advisory"})
	if got.LastOutput != "STAND DOWN: advisory" {
		t.Fatalf("stand-down line as output = %q", got.LastOutput)
	}
	if left := WorkflowHandoffLeftState(got, at.Add(2*time.Hour)); left.LastOutput != "" {
		t.Fatalf("a started hand-off kept the output: %+v", left)
	}
}

// The one park comment says how many hand-offs failed, the last reason,
// what the agent showed, and how to resend; an exhausted hand-off is one
// with attempts left at zero, never a no-attempt record.
func TestWorkflowHandoffParkComment(t *testing.T) {
	p := WorkflowHandoffRetryPolicy{MaxAttempts: 3}
	e := WorkflowDispatchEntry{Ref: "cncf/techdocs#335", Profile: "techdocs-drafter", Status: WorkflowHandoffNotStarted, Attempts: 3, Tried: []string{"quality"},
		Reason: "quality ended its turn without opening the pull request", LastOutput: "Done. ``` nothing to push"}
	if !e.Exhausted(p) || e.RetryableUnder(p) {
		t.Fatalf("three of three = exhausted: %+v", e)
	}
	if (WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted}).Exhausted(p) {
		t.Fatal("a hand-off that counted no attempt is exhausted")
	}
	c := WorkflowHandoffParkComment(e)
	for _, want := range []string{
		"to the `techdocs-drafter` profile 3 times and the hand-off was not started (agents: `quality`)",
		"labels the item `needs-human`",
		"Last reason: `quality ended its turn without opening the pull request`",
		"```text\nDone. ''' nothing to push\n```",
		"**Send to techdocs-drafter**",
		"starts the attempt count over",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("park comment missing %q:\n%s", want, c)
		}
	}
	if strings.Contains(c, "—") || strings.Contains(c, "@") {
		t.Errorf("park comment has an em-dash or a mention:\n%s", c)
	}
	// Agent text that names someone stays inside a code span.
	if m := WorkflowHandoffParkComment(WorkflowDispatchEntry{Profile: "p", Attempts: 1, Reason: "ask @someone `x`"}); !strings.Contains(m, "Last reason: `ask @someone 'x'`") {
		t.Errorf("reason not in a code span:\n%s", m)
	}
	if next := WorkflowHandoffNextUnder(WorkflowDispatchEntry{Status: WorkflowHandoffNotStarted, Attempts: 1, Agent: "quality"}, WorkflowHandoffRetryPolicy{MaxAttempts: 3, Cooldown: 30 * time.Minute}); next != "the hive hands it to another agent that qualifies, else back to quality after 30m 0s (attempt 2 of 3)" {
		t.Fatalf("next = %q", next)
	}
}
