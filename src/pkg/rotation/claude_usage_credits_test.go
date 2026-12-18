package rotation

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// probeClaudeCreditsUsage drives ClaudeProber through the real HTTP parse path
// with extra as the response's spend/extra_usage objects beside the window-less
// envelope a credits-only login answers with (hivecommons/hive#24360).
func probeClaudeCreditsUsage(t *testing.T, extra string) Headroom {
	t.Helper()
	body := `{"five_hour":null,"limits":[],"seven_day":null,` + extra + `}`
	srv := claudeUsageServer(t, http.StatusOK, body)
	return ClaudeProber{ThresholdPct: 80, BaseURL: srv.URL, CredentialsPath: claudeCredsFile(t, "test-token")}.Probe(context.Background())
}

// creditsUsageJSON is a live-shaped credits-only response: usage credits on,
// $87.50 of a $350.00 monthly cap spent (25%).
const creditsUsageJSON = `"spend":{"enabled":true,"used":{"amount_minor":8750,"currency":"USD","exponent":2},"limit":{"amount_minor":35000,"currency":"USD","exponent":2}},` +
	`"extra_usage":{"is_enabled":true,"monthly_limit":35000,"used_credits":87.5,"currency":"USD","decimal_places":2,"spend_limit_reached":false}`

// TestClaudeCreditsOnlyReading pins hivecommons/hive#24360: a login with no
// plan windows whose usage credits are on with a monthly cap is a reading, not
// "no usage figures". The monthly credit cap is the binding limit, so it is
// the reading's one window and drives availability; the row header carries
// the plan note and the credits line stays.
func TestClaudeCreditsOnlyReading(t *testing.T) {
	h := probeClaudeCreditsUsage(t, creditsUsageJSON)
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v, want a credits reading", h.ProbeErr)
	}
	if h.PlanType != "usage credits (no subscription)" {
		t.Errorf("PlanType = %q, want the credits plan note", h.PlanType)
	}
	if len(h.Limits) != 1 {
		t.Fatalf("len(Limits) = %d, want 1 (the monthly credit cap); Limits=%+v", len(h.Limits), h.Limits)
	}
	w := h.Limits[0]
	if w.ID != "usage_credits" || w.Kind != "monthly" {
		t.Errorf("window = %+v, want ID usage_credits, Kind monthly", w)
	}
	if w.PercentUsed != 25 || w.PctRemaining != 75 {
		t.Errorf("window used/remaining = %d/%d, want 25/75 (8750 of 35000 minor)", w.PercentUsed, w.PctRemaining)
	}
	if h.PctRemaining != 75 || !h.Available {
		t.Errorf("PctRemaining = %d, Available = %v; want 75, true (the credit cap binds)", h.PctRemaining, h.Available)
	}
	if h.ExtraUsage == nil || h.ExtraUsage.UsedMinor == nil || *h.ExtraUsage.UsedMinor != 8750 {
		t.Errorf("ExtraUsage = %+v, want the spend amounts kept for the credits line", h.ExtraUsage)
	}
	if h.PaidCreditsAvailable == nil || !*h.PaidCreditsAvailable {
		t.Errorf("PaidCreditsAvailable = %v, want true from the enabled flag", h.PaidCreditsAvailable)
	}
	// The dashboard reads plan_type and extra_usage from the served JSON.
	out, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"plan_type":"usage credits (no subscription)"`, `"kind":"monthly"`, `"extra_usage":{`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("headroom JSON missing %s:\n%s", want, out)
		}
	}
}

// TestClaudeCreditsOnlySpendLimitReached pins that a reached cap is 0% left
// and not available, even when the used amount lags behind the flag.
func TestClaudeCreditsOnlySpendLimitReached(t *testing.T) {
	h := probeClaudeCreditsUsage(t, `"spend":{"enabled":true,"limit":{"amount_minor":35000,"currency":"USD","exponent":2}},`+
		`"extra_usage":{"is_enabled":true,"monthly_limit":35000,"used_credits":null,"spend_limit_reached":true}`)
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v, want a credits reading", h.ProbeErr)
	}
	if len(h.Limits) != 1 || h.Limits[0].PctRemaining != 0 || h.Limits[0].PercentUsed != 100 {
		t.Fatalf("Limits = %+v, want one window at 0%% left", h.Limits)
	}
	if h.Available || h.PctRemaining != 0 {
		t.Errorf("Available = %v, PctRemaining = %d; want false, 0 (cap spent)", h.Available, h.PctRemaining)
	}
}

// TestClaudeCreditsOnlyRoundsAndClamps pins the percent math: the used share
// rounds to the whole percent and never leaves the 0–100 range.
func TestClaudeCreditsOnlyRoundsAndClamps(t *testing.T) {
	h := probeClaudeCreditsUsage(t, `"spend":{"enabled":true,"used":{"amount_minor":1234,"currency":"USD","exponent":2},"limit":{"amount_minor":35000,"currency":"USD","exponent":2}},`+
		`"extra_usage":{"is_enabled":true,"monthly_limit":35000,"used_credits":12.34,"spend_limit_reached":false}`)
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v, want a credits reading", h.ProbeErr)
	}
	if w := h.Limits[0]; w.PercentUsed != 4 || w.PctRemaining != 96 {
		t.Errorf("window used/remaining = %d/%d, want 4/96 (1234 of 35000 rounds up)", w.PercentUsed, w.PctRemaining)
	}
	over := probeClaudeCreditsUsage(t, `"spend":{"enabled":true,"used":{"amount_minor":40000,"currency":"USD","exponent":2},"limit":{"amount_minor":35000,"currency":"USD","exponent":2}},`+
		`"extra_usage":{"is_enabled":true,"monthly_limit":35000,"used_credits":400.0,"spend_limit_reached":false}`)
	if w := over.Limits[0]; w.PercentUsed != 100 || w.PctRemaining != 0 {
		t.Errorf("window used/remaining = %d/%d, want 100/0 (over the cap clamps)", w.PercentUsed, w.PctRemaining)
	}
}

// TestClaudeCreditsOnlyStaysUnavailable pins the conditions that keep the
// reading usage_unavailable: credits off, no monthly cap, or nothing to derive
// a percent from. None of those may invent a gauge or an availability signal.
func TestClaudeCreditsOnlyStaysUnavailable(t *testing.T) {
	for name, extra := range map[string]string{
		"credits off": `"spend":{"enabled":false,"used":null,"limit":null},"extra_usage":{"is_enabled":false,"monthly_limit":null,"used_credits":null}`,
		"no cap":      `"spend":{"enabled":true,"used":{"amount_minor":1200,"currency":"USD","exponent":2},"limit":null},"extra_usage":{"is_enabled":true,"monthly_limit":null,"used_credits":12.0}`,
		"no amount":   `"spend":{"enabled":true,"used":null,"limit":{"amount_minor":35000,"currency":"USD","exponent":2}},"extra_usage":{"is_enabled":true,"monthly_limit":35000,"used_credits":null,"spend_limit_reached":null}`,
		"absent":      `"spend":null,"extra_usage":null`,
	} {
		t.Run(name, func(t *testing.T) {
			h := probeClaudeCreditsUsage(t, extra)
			if h.ProbeErr == nil {
				t.Fatalf("ProbeErr = nil, want usage_unavailable; got %+v", h)
			}
			if h.ProbeErrCause != ProbeCauseUsageUnavailable {
				t.Errorf("ProbeErrCause = %q, want %q", h.ProbeErrCause, ProbeCauseUsageUnavailable)
			}
			if !h.Available || len(h.Limits) != 0 {
				t.Errorf("no reading must fail open with no windows, got %+v", h)
			}
		})
	}
}

// TestClaudeCreditsOnlyDoesNotRescueOtherShapes pins that credits only turn
// the known empty envelope into a reading: a window-less body that is not
// that envelope (a missing key here) stays an unrecognized schema even with
// credits on.
func TestClaudeCreditsOnlyDoesNotRescueOtherShapes(t *testing.T) {
	body := `{"limits":[],"seven_day":null,` + creditsUsageJSON + `}`
	srv := claudeUsageServer(t, http.StatusOK, body)
	h := ClaudeProber{ThresholdPct: 80, BaseURL: srv.URL, CredentialsPath: claudeCredsFile(t, "test-token")}.Probe(context.Background())
	if h.ProbeErrCause != ProbeCauseUnrecognizedSchema {
		t.Errorf("ProbeErrCause = %q, want %q (credits do not rescue a schema change)", h.ProbeErrCause, ProbeCauseUnrecognizedSchema)
	}
}
