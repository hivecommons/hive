package main

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// onlyQualityFleet is the hive of cncf/techdocs#335: quality is the only
// agent that may open pull requests in the repository.
func onlyQualityFleet() *config.Config {
	cfg := handoffFleet()
	delete(cfg.Agents, "ci-maintainer")
	return cfg
}

// endedTurn is a turn that ended five minutes after the kick, showing tail.
func endedTurn(at time.Time, tail string) func(string) (workflowAgentTurn, bool) {
	return func(string) (workflowAgentTurn, bool) {
		return workflowAgentTurn{LastKick: at, Outcome: crux.KickOutcome{Kind: crux.KickOutcomeEnded, At: at.Add(5 * time.Minute), KickAt: at, Tail: tail}}, true
	}
}

// A fake GitHub token built at run time, so no scanner sees one in the source.
func fakeToken() string { return "ghp_" + strings.Repeat("A1b2", 9) }

// cncf/techdocs#335: the only agent that qualifies ended its turn without
// the pull request. The item goes back to it once the cooldown has passed,
// not before; never while it is paused or the item carries a hold or
// needs-human label; and the record and the log say what the agent last
// showed, scrubbed (hivecommons/hive#20877).
func TestWorkflowDispatchSameAgentRetryAfterCooldown(t *testing.T) {
	cfg := onlyQualityFleet()
	dlog, _ := scheduler.OpenWorkflowDispatchLog("")
	rt := handoffRuntime(dlog)
	ledger := handoffLedger(t)
	d := handoffDrafterItem()
	items := []github.WorkflowDispatch{d}
	key := scheduler.WorkflowDispatchKey(d, nil)
	at := time.Date(2026, 11, 30, 21, 56, 0, 0, time.UTC)

	kicks := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, at, nil)
	if len(kicks) != 1 || kicks[0].Message.Agent != "quality" || kicks[0].Entry.Attempts != 1 {
		t.Fatalf("first hand-off = %+v", kicks)
	}
	deliver(t, rt, dlog, kicks[0], at)

	// The turn ends without a stand-down line; 26 minutes on it is found
	// not started, with what the agent last showed and no credential.
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	tail := "Drafted the assessment locally.\nexport GH_TOKEN=" + fakeToken() + "\nI will open the PR next time."
	decided := at.Add(26 * time.Minute)
	rt.noteSeen(reviewWorkflowHandoffs(cfg, dlog, items, nil, endedTurn(at, tail), ledger, true, nil, decided, logger))
	e, _ := dlog.Get(key)
	if e.Status != scheduler.WorkflowHandoffNotStarted || e.Reason != "quality ended its turn without opening the pull request" || e.Attempts != 1 {
		t.Fatalf("not started = %+v", e)
	}
	if !strings.Contains(e.LastOutput, "Drafted the assessment locally.") || !strings.Contains(e.LastOutput, "I will open the PR next time.") || strings.Contains(e.LastOutput, fakeToken()) {
		t.Fatalf("last output not kept or not scrubbed: %q", e.LastOutput)
	}
	if l := logs.String(); !strings.Contains(l, "last_output=") || strings.Contains(l, fakeToken()) || !strings.Contains(l, "else back to quality after 30m 0s (attempt 2 of 3)") {
		t.Fatalf("hand-off not started log:\n%s", l)
	}

	// Before the cooldown: no hand-off, and the log says when it is due.
	logs.Reset()
	cooldown := config.DefaultWorkflowHandoffCooldown
	if early := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, decided.Add(cooldown-time.Minute), logger); len(early) != 0 {
		t.Fatalf("retried before the cooldown: %+v", early)
	}
	if l := logs.String(); !strings.Contains(l, "same_agent_retry=") || !strings.Contains(l, decided.Add(cooldown).UTC().Format(time.RFC3339)) {
		t.Fatalf("the skip does not say when the retry is due:\n%s", l)
	}
	listed := rt.notStarted(cfg, nil)
	if len(listed) != 1 || !listed[0].Retrying || listed[0].MaxAttempts != 3 || listed[0].SameAgentRetryAt == nil || !listed[0].SameAgentRetryAt.Equal(decided.Add(cooldown)) || listed[0].LastOutput != e.LastOutput {
		t.Fatalf("not-started list = %+v", listed)
	}

	due := decided.Add(cooldown)
	// A paused agent is not handed it back, and neither is an item that
	// carries a hold or needs-human label.
	paused := func(agent string) bool { return agent != "quality" }
	if none := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, paused, due, nil); len(none) != 0 {
		t.Fatalf("a paused agent was handed it back: %+v", none)
	}
	for _, label := range []string{"hold", escalation.NeedsHumanLabel} {
		held := d
		held.Labels = []string{label}
		if none := buildWorkflowDispatchKicks(cfg, rt, dlog, []github.WorkflowDispatch{held}, nil, ledger, nil, due, nil); len(none) != 0 {
			t.Fatalf("an item labeled %s was handed back: %+v", label, none)
		}
	}

	// After the cooldown: back to quality, attempt 2, with a prompt that
	// says so.
	kicks = buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, due, nil)
	if len(kicks) != 1 || kicks[0].Message.Agent != "quality" || kicks[0].Entry.Attempts != 2 || strings.Join(kicks[0].Entry.Tried, ",") != "quality" {
		t.Fatalf("same-agent retry = %+v", kicks)
	}
	if !strings.Contains(kicks[0].Message.Message, "You were handed this item before and the hand-off was not started") {
		t.Fatalf("the retry prompt does not say what happened:\n%s", kicks[0].Message.Message)
	}
	if c, ok := ledger.Lookup("cncf/techdocs", 395); !ok || c.Holder != "quality" {
		t.Fatalf("retry claim = %+v %v", c, ok)
	}
	deliver(t, rt, dlog, kicks[0], due)

	// The second failure doubles the wait.
	second := due.Add(26 * time.Minute)
	rt.noteSeen(reviewWorkflowHandoffs(cfg, dlog, items, nil, endedTurn(due, "nothing"), ledger, true, nil, second, nil))
	if again := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, second.Add(2*cooldown-time.Minute), nil); len(again) != 0 {
		t.Fatalf("the second wait did not double: %+v", again)
	}
	if third := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, second.Add(2*cooldown), nil); len(third) != 1 || third[0].Entry.Attempts != 3 {
		t.Fatalf("third attempt = %+v", third)
	}
}

// At the cap the retries stop and the item is parked for a person once: the
// needs-human label and one comment, not one per pass. A park that failed
// is tried again; an item that left the state is not parked.
func TestWorkflowDispatchStopsAtCapAndParksOnce(t *testing.T) {
	cfg := onlyQualityFleet()
	cfg.Workflow.Dispatch.HandoffRetry = &config.WorkflowHandoffRetryConfig{MaxAttempts: 2, CooldownS: 60}
	dlog, _ := scheduler.OpenWorkflowDispatchLog("")
	rt := handoffRuntime(dlog)
	ledger := handoffLedger(t)
	d := handoffDrafterItem()
	items := []github.WorkflowDispatch{d}
	key := scheduler.WorkflowDispatchKey(d, nil)
	at := time.Date(2026, 11, 30, 21, 56, 0, 0, time.UTC)

	now := at
	for attempt := 1; attempt <= 2; attempt++ {
		kicks := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, now, nil)
		if len(kicks) != 1 || kicks[0].Entry.Attempts != attempt {
			t.Fatalf("attempt %d = %+v", attempt, kicks)
		}
		deliver(t, rt, dlog, kicks[0], now)
		delivered := now
		now = now.Add(30 * time.Minute)
		rt.noteSeen(reviewWorkflowHandoffs(cfg, dlog, items, nil, declinedTurn(delivered, "STAND DOWN: no"), ledger, true, nil, now, nil))
		now = now.Add(2 * time.Hour)
	}
	e, _ := dlog.Get(key)
	if e.Status != scheduler.WorkflowHandoffNotStarted || e.Attempts != 2 || !e.Exhausted(workflowHandoffPolicy(cfg)) {
		t.Fatalf("after two attempts = %+v", e)
	}
	if more := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, now.Add(24*time.Hour), nil); len(more) != 0 {
		t.Fatalf("handed off past the cap: %+v", more)
	}

	seen := map[string]bool{workflowHandoffSeenKey(d.Ref(), d.Target.Profile, d.State): true}
	var parked []scheduler.WorkflowDispatchEntry
	fail := true
	park := func(e scheduler.WorkflowDispatchEntry) error {
		if fail {
			fail = false
			return errors.New("github is down")
		}
		parked = append(parked, e)
		return nil
	}
	// Not in the state any more: nothing is parked.
	parkExhaustedWorkflowHandoffs(cfg, dlog, map[string]bool{}, park, now, nil)
	if len(parked) != 0 || !fail {
		t.Fatalf("an item that left the state was parked: %+v", parked)
	}
	// The first park fails and is not recorded; the next pass parks it.
	parkExhaustedWorkflowHandoffs(cfg, dlog, seen, park, now, nil)
	if e, _ = dlog.Get(key); e.ParkedAt != nil || len(parked) != 0 {
		t.Fatalf("a failed park was recorded: %+v", e)
	}
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	parkExhaustedWorkflowHandoffs(cfg, dlog, seen, park, now, logger)
	parkExhaustedWorkflowHandoffs(cfg, dlog, seen, park, now.Add(time.Hour), logger)
	if len(parked) != 1 {
		t.Fatalf("parked %d times, want once", len(parked))
	}
	if e, _ = dlog.Get(key); e.ParkedAt == nil || !e.ParkedAt.Equal(now) {
		t.Fatalf("park not recorded: %+v", e)
	}
	if c := scheduler.WorkflowHandoffParkComment(parked[0]); !strings.Contains(c, "2 times") || !strings.Contains(c, "Send to techdocs-drafter") || !strings.Contains(c, "quality declined the hand-off: no") {
		t.Fatalf("park comment:\n%s", c)
	}
	if strings.Count(logs.String(), "item parked for a person") != 1 {
		t.Fatalf("park log:\n%s", logs.String())
	}
	listed := rt.notStarted(cfg, nil)
	if len(listed) != 1 || listed[0].Retrying || listed[0].ParkedAt == nil || listed[0].SameAgentRetryAt != nil || !strings.Contains(listed[0].Next, "labeled needs-human") {
		t.Fatalf("not-started list after the park = %+v", listed)
	}
	if scheduler.WorkflowHandoffParkLabel != escalation.NeedsHumanLabel {
		t.Fatalf("park label %q is not the hive's needs-human label %q", scheduler.WorkflowHandoffParkLabel, escalation.NeedsHumanLabel)
	}
}

// The owner's "Send to <profile>" writes its record under the key the
// governor's pass reads (hivecommons/hive#18902) and starts the attempt
// count over, so a parked item gets a fresh run of automatic retries.
func TestWorkflowDispatchManualSendResetsAttempts(t *testing.T) {
	cfg := onlyQualityFleet()
	dlog, _ := scheduler.OpenWorkflowDispatchLog("")
	rt := handoffRuntime(dlog)
	ledger := handoffLedger(t)
	d := handoffDrafterItem()
	items := []github.WorkflowDispatch{d}
	key := scheduler.WorkflowDispatchKey(d, nil)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	parkedAt := at.Add(-time.Hour)
	if err := dlog.Record(scheduler.WorkflowDispatchEntry{Key: key, Ref: d.Ref(), Profile: d.Target.Profile, State: d.State, Agent: "quality", By: "governor",
		At: at.Add(-3 * time.Hour), Status: scheduler.WorkflowHandoffNotStarted, Reason: "quality ended its turn without opening the pull request",
		Attempts: 3, Tried: []string{"quality"}, CheckedAt: &parkedAt, ReasonAt: &parkedAt, ParkedAt: &parkedAt, LastOutput: "old"}); err != nil {
		t.Fatal(err)
	}
	if !dlog.DoneUnder(key, workflowHandoffPolicy(cfg)) {
		t.Fatal("an exhausted hand-off is not done")
	}

	entry, prior := workflowManualHandoffRecord(dlog, d, "quality", "owner")
	if prior == nil || prior.ParkedAt == nil || prior.Attempts != 3 {
		t.Fatalf("prior = %+v", prior)
	}
	if entry.Key != key || entry.Attempts != 1 || strings.Join(entry.Tried, ",") != "quality" || entry.ParkedAt != nil || entry.LastOutput != "" ||
		entry.Status != scheduler.WorkflowHandoffPending || entry.By != "owner" {
		t.Fatalf("manual record = %+v", entry)
	}
	deliver(t, rt, dlog, workflowDispatchKick{Entry: entry}, at)

	// The governor's pass sees the manual hand-off under its own key: it is
	// pending, so nothing is kicked again.
	if again := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, at.Add(time.Minute), nil); len(again) != 0 {
		t.Fatalf("the governor repeated a manual send: %+v", again)
	}
	// The send is not started either: the count started over, so the hive
	// retries it automatically after the cooldown.
	decided := at.Add(30 * time.Minute)
	rt.noteSeen(reviewWorkflowHandoffs(cfg, dlog, items, nil, endedTurn(at, "no"), ledger, true, nil, decided, nil))
	if e, _ := dlog.Get(key); e.Status != scheduler.WorkflowHandoffNotStarted || e.Attempts != 1 || !e.RetryableUnder(workflowHandoffPolicy(cfg)) {
		t.Fatalf("after the manual send = %+v", e)
	}
	kicks := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, decided.Add(config.DefaultWorkflowHandoffCooldown), nil)
	if len(kicks) != 1 || kicks[0].Entry.Key != key || kicks[0].Entry.Attempts != 2 {
		t.Fatalf("automatic retry after a manual send = %+v", kicks)
	}
}
