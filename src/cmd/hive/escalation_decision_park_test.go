package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// decisionBlockedNote is the scanner's note on Danathar/goodreads-mcp#513
// (hivecommons/hive#22265), with the relay's identity footer.
const decisionBlockedNote = "The red `test` check counts the rows of the docs table you asked me to edit. Fixing it needs a test change, and your decision says no code or test changes, so I pushed nothing.\n\n" +
	"Reply `/hive decision allow the test edit in tests/test_check_live_endpoints_skill.py` to unblock it.\n\n" +
	"---\n🐝 **Hive Agent**: `scanner` | **Instance:** `test-hive` | **SHA:** `unknown`\n<!-- hive:origin hive=test-hive at=2026-12-07T12:56:00Z -->\n\n-- hive: agent=scanner backend=claude"

// parkedRedPR is a red hive PR parked at stage/085-needs-decision.
func parkedRedPR(head string) github.PullRequest {
	pr := redPR("widgets", 513, "hive-agent", head)
	pr.Labels = []string{github.PRNeedsDecisionStageLabel}
	return pr
}

// reapPasses runs n reaper passes on actionable, each spaced past the longest
// re-engagement cooldown so only the gates under test can refuse a kick.
func reapPasses(cfg *config.Config, actionable *github.ActionableResult, clock *time.Time, kicker *fakeKicker, n int) {
	for range n {
		recordRedStaleness(cfg, actionable)
		reapStuckRedPRs(cfg, actionable, map[string]bool{}, kicker, nil, discardLogger())
		*clock = clock.Add(escalation.MaxReEngageCooldown + time.Minute)
	}
}

func TestReapStuckRedPRs_DecisionParkedHeadBlockedByFixerGetsNoKick(t *testing.T) {
	t.Run("085 plus the fixer's blocked note: zero dispatches", func(t *testing.T) {
		store, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(parkedRedPR("7a21d23"))
		recordRedStaleness(cfg, actionable)
		agentNoteHook(cfg)("acme/widgets", 513, "scanner", decisionBlockedNote)
		*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)

		kicker := &fakeKicker{}
		reapPasses(cfg, actionable, clock, kicker, escalation.MaxReEngagements+2)

		if len(kicker.kicks) != 0 {
			t.Fatalf("PR parked for a decision the fixer is blocked on got %d fix kicks, want 0:\n%s", len(kicker.kicks), kicker.kicks[0].message)
		}
		if got := store.ReEngagements("acme/widgets", 513); got != 0 {
			t.Errorf("re-engagements = %d, want 0", got)
		}
		if hook := mergeReEngageHook(cfg, kicker, nil, discardLogger()); hook("widgets", 513) || len(kicker.kicks) != 0 {
			t.Error("the merge watcher's re-engagement must honour the same hold")
		}
	})

	t.Run("a person's reply lifts the park and the fixer is kicked again", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(parkedRedPR("7a21d23"))
		recordRedStaleness(cfg, actionable)
		agentNoteHook(cfg)("acme/widgets", 513, "scanner", decisionBlockedNote)
		*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
		kicker := &fakeKicker{}
		reapPasses(cfg, actionable, clock, kicker, 2)

		answered := parkedRedPR("7a21d23")
		answered.Labels = nil
		reapPasses(cfg, actionableWith(answered), clock, kicker, 1)
		if len(kicker.kicks) != 1 {
			t.Fatalf("after the park lifted got %d kicks, want 1", len(kicker.kicks))
		}

		// A later re-park on the same head is a new question: the earlier
		// note answered the old one, so it no longer holds the fixer back.
		reapPasses(cfg, actionable, clock, kicker, 1)
		if len(kicker.kicks) != 2 {
			t.Errorf("re-parked head got %d kicks in total, want 2", len(kicker.kicks))
		}
	})

	t.Run("a new head is dispatched even while still parked", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		recordRedStaleness(cfg, actionableWith(parkedRedPR("7a21d23")))
		agentNoteHook(cfg)("acme/widgets", 513, "scanner", decisionBlockedNote)

		moved := actionableWith(parkedRedPR("b0c1d2e"))
		recordRedStaleness(cfg, moved)
		*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
		kicker := &fakeKicker{}
		reapPasses(cfg, moved, clock, kicker, 1)
		if len(kicker.kicks) != 1 {
			t.Fatalf("new head under the park got %d kicks, want 1", len(kicker.kicks))
		}
	})

	t.Run("085 alone still repairs: a parked red PR is its fixer's", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		actionable := actionableWith(parkedRedPR("7a21d23"))
		recordRedStaleness(cfg, actionable)
		agentNoteHook(cfg)("acme/widgets", 513, "scanner", "Rebased onto main; the `test` failure is a flaky shard, retriggering.")
		*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
		kicker := &fakeKicker{}
		reapPasses(cfg, actionable, clock, kicker, 1)
		if len(kicker.kicks) != 1 {
			t.Fatalf("parked red PR without a blocked note got %d kicks, want 1", len(kicker.kicks))
		}
	})
}

// When the loop does escalate, the comment quotes the fixer's latest note on
// the head, not only the check annotations (hivecommons/hive#22265).
func TestRunEscalationSweepQuotesFixerNote(t *testing.T) {
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	client, fake := newEscalationSweepClient(t)
	actionable := actionableWith(redPR("widgets", 513, "hive-agent", "7a21d23"))
	recordRedStaleness(cfg, actionable)
	agentNoteHook(cfg)("widgets", 513, "scanner", decisionBlockedNote)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)

	kicker := &fakeKicker{}
	reapPasses(cfg, actionable, clock, kicker, escalation.MaxReEngagements)
	if len(kicker.kicks) != escalation.MaxReEngagements {
		t.Fatalf("an unparked PR must still be re-dispatched: got %d kicks, want %d", len(kicker.kicks), escalation.MaxReEngagements)
	}
	runEscalationSweep(context.Background(), cfg, client, actionable, nil, nil, discardLogger())

	if len(fake.comments) != 1 {
		t.Fatalf("escalation comments = %d, want 1", len(fake.comments))
	}
	body := fake.comments[0]
	for _, want := range []string{
		"The fixer is waiting on a person's decision.",
		"Latest note from `scanner` on head `7a21d23`",
		"> Reply `/hive decision allow the test edit in tests/test_check_live_endpoints_skill.py` to unblock it.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("escalation comment missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "hive:origin") || strings.Contains(body, "🐝") {
		t.Errorf("escalation comment quotes the relay footer:\n%s", body)
	}
}
