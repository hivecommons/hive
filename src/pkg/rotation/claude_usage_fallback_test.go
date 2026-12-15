package rotation

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// probeClaudeUsage drives ClaudeProber through the real HTTP parse path with
// body as the /api/oauth/usage response.
func probeClaudeUsage(t *testing.T, body string) Headroom {
	t.Helper()
	srv := claudeUsageServer(t, http.StatusOK, body)
	return ClaudeProber{ThresholdPct: 80, BaseURL: srv.URL, CredentialsPath: claudeCredsFile(t, "test-token")}.Probe(context.Background())
}

// TestClaudeHeadroomFallsBackToTopLevelUtilization pins hivecommons/hive#23923:
// an account whose `limits` array is empty, or whose windows carry no percent,
// still gets a reading from the top-level five_hour / seven_day utilization
// instead of "No reading: Claude changed its usage format".
func TestClaudeHeadroomFallsBackToTopLevelUtilization(t *testing.T) {
	weeklyReset := time.Date(2026, 12, 20, 7, 0, 0, 123456000, time.UTC)
	t.Run("empty limits, weekly utilization only", func(t *testing.T) {
		h := probeClaudeUsage(t, `{"limits":[],
			"five_hour":{"utilization":null,"resets_at":null},
			"seven_day":{"utilization":41.0,"resets_at":"2026-12-20T07:00:00.123456+00:00"}}`)
		if h.ProbeErr != nil {
			t.Fatalf("ProbeErr = %v, want a reading from seven_day.utilization", h.ProbeErr)
		}
		if len(h.Limits) != 1 {
			t.Fatalf("len(Limits) = %d, want 1 (a null five_hour utilization is no reading); Limits=%+v", len(h.Limits), h.Limits)
		}
		w := h.Limits[0]
		if w.ID != "seven_day" || w.Kind != "weekly" || w.DurationMins != 10080 {
			t.Errorf("window = %+v, want ID seven_day, Kind weekly, DurationMins 10080", w)
		}
		if w.PercentUsed != 41 || w.PctRemaining != 59 {
			t.Errorf("window used/remaining = %d/%d, want 41/59", w.PercentUsed, w.PctRemaining)
		}
		if !w.ResetAt.Equal(weeklyReset) {
			t.Errorf("window ResetAt = %v, want %v", w.ResetAt, weeklyReset)
		}
		if h.PctRemaining != 59 || !h.Available {
			t.Errorf("PctRemaining = %d, Available = %v; want 59, true", h.PctRemaining, h.Available)
		}
		if !h.ResetAt.Equal(weeklyReset) {
			t.Errorf("ResetAt = %v, want the binding seven_day reset %v", h.ResetAt, weeklyReset)
		}
	})
	t.Run("percent-less limits windows, both top-level windows", func(t *testing.T) {
		h := probeClaudeUsage(t, `{"limits":[
				{"kind":"weekly_all","percent":null,"group":"weekly","severity":"normal","is_active":true},
				{"kind":"weekly_scoped","percent":null,"scope":null}],
			"five_hour":{"utilization":37.5,"resets_at":"2026-12-15T05:00:00Z"},
			"seven_day":{"utilization":88.0,"resets_at":"2026-12-20T07:00:00.123456+00:00"}}`)
		if h.ProbeErr != nil {
			t.Fatalf("ProbeErr = %v, want a reading from the top-level utilization", h.ProbeErr)
		}
		if len(h.Limits) != 2 {
			t.Fatalf("len(Limits) = %d, want 2 (five_hour, seven_day); Limits=%+v", len(h.Limits), h.Limits)
		}
		if w := h.Limits[0]; w.ID != "five_hour" || w.Kind != "session" || w.DurationMins != 300 || w.PercentUsed != 37 {
			t.Errorf("five_hour window = %+v, want Kind session, DurationMins 300, PercentUsed 37", w)
		}
		// The 88%-used weekly window binds; the 37% session window must not
		// over-report headroom.
		if h.PctRemaining != 12 || h.Available {
			t.Errorf("PctRemaining = %d, Available = %v; want 12, false (88%% used >= 80%% threshold)", h.PctRemaining, h.Available)
		}
		if !h.ResetAt.Equal(weeklyReset) {
			t.Errorf("ResetAt = %v, want the binding seven_day reset %v", h.ResetAt, weeklyReset)
		}
	})
}

// TestClaudeHeadroomPrefersLimitsOverTopLevel pins that the top-level windows
// are a fallback only: when a limits window carries a percent, the same
// windows are not listed twice.
func TestClaudeHeadroomPrefersLimitsOverTopLevel(t *testing.T) {
	h := probeClaudeUsage(t, `{"limits":[{"kind":"weekly_all","percent":40}],
		"five_hour":{"utilization":10.0},"seven_day":{"utilization":40.0}}`)
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v", h.ProbeErr)
	}
	if len(h.Limits) != 1 || h.Limits[0].ID != "weekly_all" {
		t.Errorf("Limits = %+v, want only the weekly_all limits window", h.Limits)
	}
}

// TestClaudeHeadroomUnreadableTopLevelUtilizationIsUnknown pins that a
// top-level window whose utilization is present but not a number may be the
// exhausted one, so the reading is unknown rather than healthy from the other
// window (#6833).
func TestClaudeHeadroomUnreadableTopLevelUtilizationIsUnknown(t *testing.T) {
	h := probeClaudeUsage(t, `{"limits":[],
		"five_hour":{"utilization":10.0},"seven_day":{"utilization":"high"}}`)
	if h.ProbeErr == nil {
		t.Fatalf("ProbeErr = nil, want unknown; got %+v", h)
	}
	if h.ProbeErrCause != ProbeCauseUnrecognizedSchema {
		t.Errorf("ProbeErrCause = %q, want %q", h.ProbeErrCause, ProbeCauseUnrecognizedSchema)
	}
	if msg := h.ProbeErr.Error(); !strings.Contains(msg, "seven_day") || !strings.Contains(msg, "utilization") {
		t.Errorf("ProbeErr = %v, want it to name the seven_day utilization field", h.ProbeErr)
	}
	if len(h.Limits) != 0 {
		t.Errorf("an unreadable window must yield no windows, got %+v", h.Limits)
	}
}

// TestClaudeHeadroomNoReadingReportsShapeNotValues pins that when neither
// `limits` nor the top-level windows carry a reading, the error says what came
// back (key names and JSON types) without any value or a key that is itself
// account data, so the next report is diagnosable (#23923). The windows here
// are all empty, so the cause is usage_unavailable, not a schema change.
func TestClaudeHeadroomNoReadingReportsShapeNotValues(t *testing.T) {
	h := probeClaudeUsage(t, `{"limits":[],
		"five_hour":{"utilization":null,"resets_at":null},
		"seven_day":null,
		"account_email":"someone@example.com",
		"org-3f2a9c":{"utilization":12}}`)
	if h.ProbeErr == nil {
		t.Fatalf("ProbeErr = nil, want no reading; got %+v", h)
	}
	if h.ProbeErrCause != ProbeCauseUsageUnavailable {
		t.Errorf("ProbeErrCause = %q, want %q", h.ProbeErrCause, ProbeCauseUsageUnavailable)
	}
	msg := h.ProbeError()
	for _, want := range []string{"five_hour:{resets_at:null,utilization:null}", "limits:array(0)[]", "seven_day:null", "account_email:string", "?:{utilization:number}"} {
		if !strings.Contains(msg, want) {
			t.Errorf("published error %q lacks shape part %q", msg, want)
		}
	}
	for _, leak := range []string{"someone@example.com", "org-3f2a9c"} {
		if strings.Contains(msg, leak) {
			t.Errorf("published error %q leaks %q", msg, leak)
		}
	}
}

// TestClaudeUsageShapeListsReadKeysFirstAndDedupesWindows pins that windows of
// one shape are described once, and that the keys the parser reads come first
// so the published-error length cap drops the others.
func TestClaudeUsageShapeListsReadKeysFirstAndDedupesWindows(t *testing.T) {
	got := claudeUsageShape([]byte(`{"account_note":"x","limits":[
		{"kind":"session","percent":null},{"kind":"weekly_all","percent":null}]}`))
	want := `{limits:array(2)[{kind:string,percent:null}],account_note:string}`
	if got != want {
		t.Errorf("claudeUsageShape = %s, want %s", got, want)
	}
}

// TestClaudeHeadroomEmptyWindowsAreUsageUnavailable pins the response Knuckle
// logged after #24013 (hivecommons/hive#23923): `limits: []` with null
// `five_hour` and `seven_day` is the known envelope with no figures in it. It
// stays a hold with no windows, but its cause is usage_unavailable so the
// gauge does not claim Claude changed its usage format.
func TestClaudeHeadroomEmptyWindowsAreUsageUnavailable(t *testing.T) {
	h := probeClaudeUsage(t, `{"five_hour":null,"limits":[],"seven_day":null}`)
	if h.ProbeErr == nil {
		t.Fatalf("ProbeErr = nil, want no reading; got %+v", h)
	}
	if h.ProbeErrCause != ProbeCauseUsageUnavailable {
		t.Errorf("ProbeErrCause = %q, want %q", h.ProbeErrCause, ProbeCauseUsageUnavailable)
	}
	if !h.Available || len(h.Limits) != 0 {
		t.Errorf("no reading must fail open with no windows, got %+v", h)
	}
	if msg := h.ProbeError(); !strings.Contains(msg, "limits:array(0)[]") {
		t.Errorf("published error %q lacks the response shape", msg)
	}
}

// TestClaudeHeadroomWindowlessOtherShapesStayUnrecognized pins that only the
// complete empty envelope is usage_unavailable: a missing key, or limits
// windows without a percent, still reads as an unrecognized schema.
func TestClaudeHeadroomWindowlessOtherShapesStayUnrecognized(t *testing.T) {
	for _, body := range []string{
		`{"limits":[]}`,
		`{"limits":[],"five_hour":null}`,
		`{"five_hour":null,"seven_day":null}`,
		`{"limits":[{"kind":"session"}],"five_hour":null,"seven_day":null}`,
		`{"limits":null,"five_hour":null,"seven_day":null}`,
	} {
		h := probeClaudeUsage(t, body)
		if h.ProbeErrCause != ProbeCauseUnrecognizedSchema {
			t.Errorf("body %s: ProbeErrCause = %q, want %q", body, h.ProbeErrCause, ProbeCauseUnrecognizedSchema)
		}
	}
}
