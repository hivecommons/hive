package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#21368: a needs-decision verdict whose action is a one-shot
// owner write is held for the nudge interval, not the full with-PR cooldown.
func TestNeedsDecisionOwnerAction_BooksNudgeCadence(t *testing.T) {
	hub, _ := covK2Hub(t)
	const repo = "myorg/repo1"

	hub.markTaskCompletedVerdict(repo, 200, "", completionVerdictNeedsDecision, "ct-oa", "owner-action: add the GitHub topics")
	if got, want := recordedCooldown(t, hub, noPRKey(repo, 200)), config.DefaultOwnerActionNudgeInterval; got != want {
		t.Fatalf("owner-action cooldown = %v, want nudge interval %v", got, want)
	}
	hub.completedMu.Lock()
	rec := hub.noWorkVerdicts[noPRKey(repo, 200)]
	hub.completedMu.Unlock()
	if !rec.OwnerAction || !rec.NeedsDecision {
		t.Fatalf("ledger row must carry owner-action and needs-decision markers: %+v", rec)
	}
	if got := rec.suppressWindow(); got != config.DefaultOwnerActionNudgeInterval {
		t.Fatalf("suppress window = %v, want %v", got, config.DefaultOwnerActionNudgeInterval)
	}

	hub.markTaskCompletedVerdict(repo, 201, "", completionVerdictNeedsDecision, "ct-oa", "pick approach A or B")
	if got, want := recordedCooldown(t, hub, noPRKey(repo, 201)), hub.configuredWithPRCooldown(); got != want {
		t.Fatalf("plain needs-decision cooldown = %v, want full cooldown %v", got, want)
	}
	hub.completedMu.Lock()
	rec = hub.noWorkVerdicts[noPRKey(repo, 201)]
	hub.completedMu.Unlock()
	if rec.OwnerAction {
		t.Fatal("a plain needs-decision row must not carry the owner-action marker")
	}
}

func TestOwnerActionNudgeIntervalDuration(t *testing.T) {
	cases := map[string]time.Duration{
		"":      config.DefaultOwnerActionNudgeInterval,
		"bogus": config.DefaultOwnerActionNudgeInterval,
		"-1h":   config.DefaultOwnerActionNudgeInterval,
		"24h":   24 * time.Hour,
	}
	for in, want := range cases {
		if got := (config.DecisionsConfig{OwnerActionNudgeInterval: in}).OwnerActionNudgeIntervalDuration(); got != want {
			t.Errorf("interval %q = %v, want %v", in, got, want)
		}
	}
}
