package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

type parkCall struct {
	ref, label, comment string
}

func recordingPark(calls *[]parkCall, err *error) workflowHandoffPark {
	return func(d github.WorkflowDispatch, label, comment string) error {
		if err != nil && *err != nil {
			return *err
		}
		*calls = append(*calls, parkCall{ref: d.Ref(), label: label, comment: comment})
		return nil
	}
}

// cncf/techdocs#335 (hivecommons/hive#20877): quality is the only agent that
// may open pull requests. Its hand-off is not started; the item goes back to
// quality after the cooldown, not never; when the attempts run out the item
// is parked for a person once (needs-human and one comment); a manual
// "Send to <profile>" under the governor's key starts the count over.
func TestWorkflowDispatchSingleAgentRetriesThenParksOnce(t *testing.T) {
	cfg := handoffFleet()
	delete(cfg.Agents, "ci-maintainer")
	dlog, _ := scheduler.OpenWorkflowDispatchLog("")
	rt := handoffRuntime(dlog)
	ledger := handoffLedger(t)
	d := handoffDrafterItem()
	items := []github.WorkflowDispatch{d}
	key := scheduler.WorkflowDispatchKey(d, nil)
	at := time.Date(2026, 11, 30, 21, 56, 0, 0, time.UTC)

	kicks := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, at, nil)
	if len(kicks) != 1 || kicks[0].Message.Agent != "quality" || kicks[0].Entry.Key != key {
		t.Fatalf("first hand-off = %+v", kicks)
	}
	deliver(t, rt, dlog, kicks[0], at)
	checked := at.Add(time.Minute)
	reviewWorkflowHandoffs(cfg, dlog, items, nil, declinedTurn(at, "STAND DOWN: no"), ledger, true, nil, checked, nil)
	if e, _ := dlog.Get(key); e.Status != scheduler.WorkflowHandoffNotStarted || e.Attempts != 1 {
		t.Fatalf("after the first hand-off = %+v", e)
	}

	// Inside the default cooldown nothing is kicked; nothing is parked.
	var calls []parkCall
	park := recordingPark(&calls, nil)
	parkExhaustedWorkflowHandoffs(cfg, dlog, items, nil, park, checked.Add(time.Minute), nil)
	if again := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, checked.Add(config.DefaultWorkflowHandoffCooldown-time.Minute), nil); len(again) != 0 || len(calls) != 0 {
		t.Fatalf("inside the cooldown: kicks %+v parks %+v", again, calls)
	}

	// A paused agent, or an item a person holds, is not kicked even past it.
	past := checked.Add(config.DefaultWorkflowHandoffCooldown + time.Minute)
	paused := func(agent string) bool { return agent != "quality" }
	if k := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, paused, past, nil); len(k) != 0 {
		t.Fatalf("a paused agent was kicked: %+v", k)
	}
	held := d
	held.Labels = []string{"needs-human"}
	if k := buildWorkflowDispatchKicks(cfg, rt, dlog, []github.WorkflowDispatch{held}, nil, ledger, nil, past, nil); len(k) != 0 {
		t.Fatalf("a needs-human item was kicked: %+v", k)
	}

	// Past the cooldown: back to quality, as the second attempt.
	kicks = buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, past, nil)
	if len(kicks) != 1 || kicks[0].Message.Agent != "quality" || kicks[0].Entry.Attempts != 2 || !strings.Contains(kicks[0].Message.Message, "comes back to you") {
		t.Fatalf("same-agent retry = %+v", kicks)
	}
	deliver(t, rt, dlog, kicks[0], past)
	reviewWorkflowHandoffs(cfg, dlog, items, nil, declinedTurn(past, "STAND DOWN: still no"), ledger, true, nil, past.Add(time.Minute), nil)

	// The attempts ran out (default 2): no third kick, and one park.
	late := past.Add(24 * time.Hour)
	if k := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, late, nil); len(k) != 0 {
		t.Fatalf("a third hand-off was planned: %+v", k)
	}
	failure := errors.New("github down")
	failing := recordingPark(&calls, &failure)
	parkExhaustedWorkflowHandoffs(cfg, dlog, items, nil, failing, late, nil)
	if e, _ := dlog.Get(key); e.ParkedAt != nil {
		t.Fatalf("a failed park was recorded: %+v", e)
	}
	parkExhaustedWorkflowHandoffs(cfg, dlog, items, nil, park, late, nil)
	parkExhaustedWorkflowHandoffs(cfg, dlog, items, nil, park, late.Add(time.Hour), nil)
	if len(calls) != 1 || calls[0].ref != "cncf/techdocs#395" || calls[0].label != config.DefaultNeedsHumanLabel {
		t.Fatalf("parks = %+v", calls)
	}
	for _, want := range []string{"2 times", "quality declined the hand-off: still no", "Send to techdocs-drafter"} {
		if !strings.Contains(calls[0].comment, want) {
			t.Fatalf("park comment lacks %q:\n%s", want, calls[0].comment)
		}
	}
	if e, _ := dlog.Get(key); e.ParkedAt == nil || !e.ParkedAt.Equal(late) {
		t.Fatalf("the park was not recorded: %+v", e)
	}

	// The owner sends it by hand: the record lands under the governor's
	// key, as a first attempt, with the park cleared.
	manual := manualWorkflowDispatchEntry(d, "quality", "an-owner")
	if manual.Key != key || manual.Attempts != 1 || manual.ParkedAt != nil {
		t.Fatalf("manual record = %+v", manual)
	}
	sent := late.Add(time.Hour)
	manual.At = sent
	if err := dlog.Record(manual); err != nil {
		t.Fatal(err)
	}
	reviewWorkflowHandoffs(cfg, dlog, items, nil, declinedTurn(sent, "STAND DOWN: again"), ledger, true, nil, sent.Add(time.Minute), nil)
	if e, _ := dlog.Get(key); e.Status != scheduler.WorkflowHandoffNotStarted || e.Attempts != 1 || e.By != "an-owner" {
		t.Fatalf("after the manual send = %+v", e)
	}
	// The governor's pass reads that record and retries after the cooldown.
	kicks = buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, sent.Add(time.Minute+config.DefaultWorkflowHandoffCooldown+time.Minute), nil)
	if len(kicks) != 1 || kicks[0].Message.Agent != "quality" || kicks[0].Entry.Attempts != 2 {
		t.Fatalf("retry after the manual send = %+v", kicks)
	}
}

// workflow.dispatch.handoff_retry bounds the retries: with max_attempts 3 the
// same agent is tried a third time, and the second cooldown is twice the
// first.
func TestWorkflowDispatchHandoffRetryConfig(t *testing.T) {
	cfg := handoffFleet()
	delete(cfg.Agents, "ci-maintainer")
	cfg.Workflow.Dispatch.HandoffRetry = config.WorkflowHandoffRetryConfig{MaxAttempts: 3, Cooldown: "10m", MaxCooldown: "1h"}
	pol := workflowHandoffRetryPolicy(cfg)
	if pol.MaxAttempts != 3 || pol.Cooldown != 10*time.Minute || pol.MaxCooldown != time.Hour {
		t.Fatalf("policy = %+v", pol)
	}
	if def := workflowHandoffRetryPolicy(handoffFleet()); def.MaxAttempts != config.DefaultWorkflowHandoffMaxAttempts || def.Cooldown != config.DefaultWorkflowHandoffCooldown || def.MaxCooldown != config.DefaultWorkflowHandoffMaxCooldown {
		t.Fatalf("default policy = %+v", def)
	}

	dlog, _ := scheduler.OpenWorkflowDispatchLog("")
	rt := handoffRuntime(dlog)
	ledger := handoffLedger(t)
	d := handoffDrafterItem()
	items := []github.WorkflowDispatch{d}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for attempt := 1; attempt <= 3; attempt++ {
		kicks := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, now, nil)
		if len(kicks) != 1 || kicks[0].Entry.Attempts != attempt {
			t.Fatalf("attempt %d = %+v", attempt, kicks)
		}
		deliver(t, rt, dlog, kicks[0], now)
		now = now.Add(time.Minute)
		reviewWorkflowHandoffs(cfg, dlog, items, nil, declinedTurn(now.Add(-time.Minute), "STAND DOWN: no"), ledger, true, nil, now, nil)
		wait := 10 * time.Minute << (attempt - 1)
		if k := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, now.Add(wait-time.Second), nil); len(k) != 0 {
			t.Fatalf("attempt %d retried before its %s cooldown: %+v", attempt, wait, k)
		}
		now = now.Add(wait)
	}
	if k := buildWorkflowDispatchKicks(cfg, rt, dlog, items, nil, ledger, nil, now.Add(24*time.Hour), nil); len(k) != 0 {
		t.Fatalf("a fourth hand-off was planned: %+v", k)
	}
}
