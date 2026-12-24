package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// quotaReasonSubscription is a real task_failed reason from a muse relay whose
// plan had run out (hivecommons/hive#26778). The hub did not know the
// wording, so the relay kept getting work, and its three-second failures sent
// healthy issues to Needs decision.
const quotaReasonSubscription = "headless CLI exited with error: code 1: agent loop failed: model failed: API error 429 [request_id=3f6bac95-05f6-4ff6-8c35-6722d64d2894]: Subscription quota exhausted. Your usage window resets at 2026-12-28T00:00:00Z. (rate_limit_error)"

func TestProviderQuotaExhaustion_SubscriptionQuota429(t *testing.T) {
	if !isProviderQuotaExhaustion(quotaReasonSubscription) {
		t.Error("the muse subscription quota refusal was not read as quota exhaustion")
	}
	cases := []struct {
		name   string
		reason string
		want   bool
	}{
		{"no request id", "headless CLI exited with error: code 1: agent loop failed: model failed: API error 429: Subscription quota exhausted. (rate_limit_error)", true},
		{"no agent loop framing", "API error 429 [request_id=abc]: Subscription quota exhausted.", true},
		{"a plain rate limit passes in seconds", "headless CLI exited with error: code 1: agent loop failed: model failed: API error 429 [request_id=abc]: Rate limit exceeded. (rate_limit_error)", false},
		{"another status", "headless CLI exited with error: code 1: agent loop failed: model failed: API error 403 [request_id=abc]: Subscription quota exhausted.", false},
		{"agent prose quoting the refusal", "the CLI printed API error 429 [request_id=abc]: Subscription quota exhausted so nothing ran", false},
	}
	for _, tc := range cases {
		if got := isProviderQuotaExhaustion(tc.reason); got != tc.want {
			t.Errorf("%s: isProviderQuotaExhaustion(%q) = %v, want %v", tc.name, tc.reason, got, tc.want)
		}
	}
}

func TestParseProviderQuotaReset_Timestamp(t *testing.T) {
	now := time.Date(2026, time.December, 24, 10, 31, 56, 0, time.UTC)
	reset := time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		reason string
		want   time.Time
		ok     bool
	}{
		{"the real refusal", quotaReasonSubscription, reset, true},
		{"an offset", "Your usage window resets at 2026-12-27T19:00:00-05:00.", reset, true},
		{"already past", "Your usage window resets at 2026-12-24T10:00:00Z.", time.Time{}, false},
		{"more than eight days away", "Your usage window resets at 2027-01-02T00:00:00Z.", time.Time{}, false},
		{"not a date", "Your usage window resets at 2026-13-40T00:00:00Z.", time.Time{}, false},
	}
	for _, tc := range cases {
		got, ok := parseProviderQuotaReset(tc.reason, now)
		if ok != tc.ok || (ok && !got.Equal(tc.want)) {
			t.Errorf("%s: parseProviderQuotaReset(%q) = (%v, %v), want (%v, %v)", tc.name, tc.reason, got, ok, tc.want, tc.ok)
		}
	}
}

// Two relays out of quota on one issue in the simple workflow: both are held
// until the stated reset, and neither uses up one of the issue's worker turns.
func TestQuotaHold_SubscriptionQuotaIsNotAWorkerTurn(t *testing.T) {
	hub, s := covK2Hub(t)
	pushHoldRepos(s, []int{26441}, nil)
	simpleMode(s, true)
	reset := time.Now().UTC().Add(84 * time.Hour).Truncate(time.Second)
	reason := "headless CLI exited with error: code 1: agent loop failed: model failed: API error 429 [request_id=abc]: Subscription quota exhausted. Your usage window resets at " + reset.Format(time.RFC3339) + ". (rate_limit_error)"
	for i := range config.SimpleWorkflowMaxIssueTurns {
		c := streakConn("ct-subscription-" + itoa(i))
		c.currentTask = pushHoldTask("myorg/repo", 26441)
		failAssignedTask(t, hub, c, reason)
		hold, held := hub.contributorQuotaHoldActive(identityOf(c), time.Now())
		if !held || !hold.ResetStated || !hold.Until.Equal(reset) {
			t.Fatalf("relay %d: want a hold until the stated reset %v, got held=%v %+v", i, reset, held, hold)
		}
	}
	if hub.simpleIssueSpent(noPRKey("myorg/repo", 26441), time.Now()) {
		t.Fatal("refusals for lack of quota used up the issue's worker turns")
	}
}
