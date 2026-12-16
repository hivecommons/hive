package github

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Cannot-act warnings and skip rows for the clanker-requested policy
// (hivecommons/hive#23935). Each warning appears on its trigger, names its
// cause and clears under its own rule.

func clankerCauses(c *Client, eventDelivery bool) []ClankerRequestedCause {
	return c.ClankerRequestedHealth(time.Now())["o/r"].Causes(time.Now(), eventDelivery)
}

func TestClankerHealth_RefusedWritesWarnAfterThreeAndClearOnClose(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(30), clankerStrangerPR(31), clankerStrangerPR(32), clankerStrangerPR(33))
	h.fail["post-comment"] = true
	for i, n := range []int{30, 31} {
		c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(n)), nil, nil)
		if causes := clankerCauses(c, true); len(causes) != 0 {
			t.Fatalf("after %d refused notices: causes = %v, want none", i+1, causes)
		}
	}
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(32)), nil, nil)
	if causes := clankerCauses(c, true); !slices.Equal(causes, []ClankerRequestedCause{ClankerCauseRefusedWrites}) {
		t.Fatalf("after three refused notices: causes = %v, want refused_writes", causes)
	}

	h.fail["post-comment"] = false
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(33)), nil, nil)
	if !h.isClosed(33) {
		t.Fatal("setup: the PR should close once GitHub accepts the notice")
	}
	if causes := clankerCauses(c, true); len(causes) != 0 {
		t.Fatalf("after a successful close: causes = %v, want cleared", causes)
	}
}

func TestClankerHealth_FailedChecksWarnAndSkipCountedOncePerPR(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(34))
	recs := captureAudit(c)
	c.SetClankerApproval(func(string, string, int64, string) (ClankerApproval, error) {
		return ClankerApproval{}, errors.New("registry down")
	})
	pr := ghPR(clankerStrangerPR(34))
	for range 3 {
		c.evaluateClankerRequestedPR(t.Context(), "r", pr, nil, nil)
	}
	if causes := clankerCauses(c, true); !slices.Equal(causes, []ClankerRequestedCause{ClankerCauseFailedChecks}) {
		t.Fatalf("after three failed checks: causes = %v, want failed_checks", causes)
	}
	skips := 0
	for _, r := range *recs {
		if r.Action == AuditActionClankerRequestedSkipped {
			skips++
			if !strings.Contains(r.Detail, "skip_reason=approval_check_failed") || r.Target != 34 {
				t.Errorf("skip row = %+v, want PR 34 with its reason", r)
			}
		}
	}
	if skips != 1 {
		t.Fatalf("skip rows = %d, want one for a PR whose check failed three times", skips)
	}

	c.SetClankerApproval(clankerUnapproved())
	c.evaluateClankerRequestedPR(t.Context(), "r", pr, nil, nil)
	if !h.isClosed(34) {
		t.Fatal("setup: the PR should close once the check completes")
	}
	if causes := clankerCauses(c, true); len(causes) != 0 {
		t.Fatalf("after a completed check: causes = %v, want cleared", causes)
	}
}

func TestClankerHealth_SafetyLimitWarnsUntilTheHourEnds(t *testing.T) {
	_, c, _ := clankerCloseScenario(t, clankerStrangerPR(35))
	oldest := time.Now().Add(-50 * time.Minute)
	seeds := []time.Time{oldest}
	for range ClankerRequestedHourlyCloseLimit - 1 {
		seeds = append(seeds, time.Now().Add(-time.Minute))
	}
	c.SeedClankerRequestedCloses("o/r", seeds)

	health := c.ClankerRequestedHealth(time.Now())["o/r"]
	if causes := health.Causes(time.Now(), true); !slices.Equal(causes, []ClankerRequestedCause{ClankerCauseSafetyLimit}) {
		t.Fatalf("at the limit: causes = %v, want safety_limit", causes)
	}
	if want := oldest.Add(time.Hour); !health.SafetyLimitUntil.Equal(want) {
		t.Errorf("limit lifts at %v, want %v (the oldest close ages out)", health.SafetyLimitUntil, want)
	}
	later := oldest.Add(time.Hour + time.Second)
	if causes := c.ClankerRequestedHealth(later)["o/r"].Causes(later, true); len(causes) != 0 {
		t.Fatalf("after the hour: causes = %v, want cleared", causes)
	}
}

func TestClankerHealth_MissingEventsWarnOnlyWithEventDelivery(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(36), clankerStrangerPR(37), clankerStrangerPR(38))
	// Two PRs the backstop closes without their opening ever arriving.
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(36)), nil, nil)
	if causes := clankerCauses(c, true); len(causes) != 0 {
		t.Fatalf("after one missed event: causes = %v, want none", causes)
	}
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(37)), nil, nil)
	if causes := clankerCauses(c, true); !slices.Equal(causes, []ClankerRequestedCause{ClankerCauseMissingEvents}) {
		t.Fatalf("after two missed events: causes = %v, want missing_events", causes)
	}
	if causes := clankerCauses(c, false); len(causes) != 0 {
		t.Fatalf("a hive without event delivery: causes = %v, want no missing-events warning", causes)
	}

	c.EvaluateClankerRequestedPR(t.Context(), "o/r", 38, ClankerEventOpened, "stranger")
	if !h.isClosed(38) {
		t.Fatal("setup: the delivered PR should close")
	}
	if causes := clankerCauses(c, true); len(causes) != 0 {
		t.Fatalf("after a delivered PR was handled: causes = %v, want cleared", causes)
	}
}

func TestClankerHealth_DeliveredPRClosedByBackstopIsNotMissed(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(39), clankerStrangerPR(40))
	// The delivery fails to read the PR, so the backstop closes it later.
	c.clankerHealth.markSeen(c.clankerPRKey("o/r", 39), time.Now())
	c.clankerHealth.markSeen(c.clankerPRKey("o/r", 40), time.Now())
	for _, n := range []int{39, 40} {
		c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(n)), nil, nil)
		if !h.isClosed(n) {
			t.Fatalf("setup: PR %d not closed", n)
		}
	}
	if causes := clankerCauses(c, true); len(causes) != 0 {
		t.Fatalf("PRs whose opening arrived as an event: causes = %v, want none", causes)
	}
}

func TestClankerHealth_ReleaseRowNamesMaintainerReopen(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(41))
	pr := clankerStrangerPR(41)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	h.reopen(41, "maintainer")
	recs := captureAudit(c)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(41), nil)
	rec, ok := findAudit(*recs, AuditActionClankerRequestedReleased)
	if !ok || !strings.Contains(rec.Detail, "via="+ClankerReleaseViaReopen) {
		t.Fatalf("release row = %+v, want via=reopen for a maintainer's reopen", rec)
	}
}
