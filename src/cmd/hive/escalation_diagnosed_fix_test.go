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

// fixDiffDiagnosis is the shape of the quality triage on Danathar/tududi#826
// (hivecommons/hive#23854): a FIX_DIFF verdict naming the lines to change.
const fixDiffDiagnosis = "`hive-baseline-check.sh` returned `FIX_DIFF` for `test-postgres`.\n\n" +
	"1. `backend/tests/undo.test.js:42`: `assigned_to` is an FK to `people.uid`, not `users.id`; insert a people row and use its uid.\n" +
	"2. `backend/tests/undo.test.js:88`: drop the `committed_at` backdating so the parent is not counted as kept.\n\n" +
	"Whoever picks this up after the escalation: apply the two test fixes above and push.\n\n" +
	"---\n🐝 **Hive Agent**: `quality` | **Instance:** `test-hive`\n<!-- hive:origin hive=test-hive -->"

// escalatedPasses runs n full passes on a PR the hive already escalated:
// the escalation sweep, then the reaper with the escalated set it returns.
func escalatedPasses(t *testing.T, cfg *config.Config, client *github.Client, actionable *github.ActionableResult, clock *time.Time, kicker *fakeKicker, n int) {
	t.Helper()
	for range n {
		recordRedStaleness(cfg, actionable)
		escalated := runEscalationSweep(context.Background(), cfg, client, actionable, nil, nil, discardLogger())
		reapStuckRedPRs(cfg, actionable, escalated, kicker, nil, discardLogger())
		*clock = clock.Add(escalation.MaxReEngageCooldown + time.Minute)
	}
}

// escalateAtCap drives a red hive PR through its re-dispatch budget until the
// escalation sweep parks it on needs-human, and returns the labeled PR.
func escalateAtCap(t *testing.T, cfg *config.Config, client *github.Client, fake *escalationSweepServer, clock *time.Time) github.PullRequest {
	t.Helper()
	pr := redPR("widgets", 826, "hive-agent", "7a21d23")
	actionable := actionableWith(pr)
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)
	reapPasses(cfg, actionable, clock, &fakeKicker{}, escalation.MaxReEngagements)
	runEscalationSweep(context.Background(), cfg, client, actionable, nil, nil, discardLogger())
	if len(fake.comments) != 1 {
		t.Fatalf("escalation comments = %d, want 1", len(fake.comments))
	}
	*clock = clock.Add(escalation.LabelUnparkGrace + time.Minute)
	pr.Labels = []string{escalation.NeedsHumanLabel}
	return pr
}

func TestEscalatedPRGetsOneDiagnosedFixDispatch(t *testing.T) {
	t.Run("a FIX_DIFF diagnosis after the cap earns exactly one kick carrying it", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		client, fake := newEscalationSweepClient(t)
		actionable := actionableWith(escalateAtCap(t, cfg, client, fake, clock))

		kicker := &fakeKicker{}
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 2)
		if len(kicker.kicks) != 0 {
			t.Fatalf("escalated PR with no diagnosis got %d kicks, want 0", len(kicker.kicks))
		}

		agentNoteHook(cfg)("widgets", 826, "quality", fixDiffDiagnosis)
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 3)
		if len(kicker.kicks) != 1 {
			t.Fatalf("escalated PR with a FIX_DIFF diagnosis got %d kicks, want exactly 1", len(kicker.kicks))
		}
		msg := kicker.kicks[0].message
		for _, want := range []string{
			"FIX-BEFORE-NEW",
			"ONE more fix pass",
			"`quality`",
			"> 1. `backend/tests/undo.test.js:42`",
			"> Whoever picks this up after the escalation",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("diagnosed fix kick missing %q:\n%s", want, msg)
			}
		}
		if strings.Contains(msg, "hive:origin") {
			t.Errorf("kick quotes the relay footer:\n%s", msg)
		}

		// A second diagnosis earns nothing more, and the PR is never re-parked.
		agentNoteHook(cfg)("widgets", 826, "adjudicator", fixDiffDiagnosis)
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 3)
		if len(kicker.kicks) != 1 {
			t.Errorf("escalated PR got %d kicks in total, want exactly 1", len(kicker.kicks))
		}
		if len(fake.comments) != 1 {
			t.Errorf("escalation comments = %d, want 1 (no re-park)", len(fake.comments))
		}
	})

	t.Run("a diagnosis without FIX_DIFF and named lines earns nothing", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		client, fake := newEscalationSweepClient(t)
		actionable := actionableWith(escalateAtCap(t, cfg, client, fake, clock))

		kicker := &fakeKicker{}
		agentNoteHook(cfg)("widgets", 826, "quality", "The backend suite needs PostgreSQL; I could not pin the failure down.")
		agentNoteHook(cfg)("widgets", 826, "quality", "Verdict FIX_DIFF: the PR's own diff is at fault.")
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 3)
		if len(kicker.kicks) != 0 {
			t.Fatalf("vague diagnosis got %d kicks, want 0", len(kicker.kicks))
		}
	})

	t.Run("a needs-human a person applied is never overridden", func(t *testing.T) {
		_, clock := newTestEscalationStore(t)
		cfg := escalationTestConfig()
		client, fake := newEscalationSweepClient(t)
		pr := redPR("widgets", 826, "hive-agent", "7a21d23")
		pr.Labels = []string{escalation.NeedsHumanLabel}
		actionable := actionableWith(pr)

		kicker := &fakeKicker{}
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 1)
		agentNoteHook(cfg)("widgets", 826, "quality", fixDiffDiagnosis)
		escalatedPasses(t, cfg, client, actionable, clock, kicker, 3)
		if len(kicker.kicks) != 0 {
			t.Fatalf("person-parked PR got %d kicks, want 0", len(kicker.kicks))
		}
		if len(fake.comments) != 0 {
			t.Errorf("person-parked PR got %d hive comments, want 0", len(fake.comments))
		}
	})
}
