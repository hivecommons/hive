package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#19008: a hub restart answers 503 "hive unavailable" to the
// feedback issue refresh. The backoff already retries, so the failure is
// logged below WARN and never feeds the feedback_issue_refresh_failed
// self-report; any other failure still logs at WARN.
func TestFeedbackMineRefreshUpstreamUnavailableLogsBelowWarn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		wantWarn bool
	}{
		{name: "503 hive unavailable", status: http.StatusServiceUnavailable},
		{name: "502 bad gateway", status: http.StatusBadGateway},
		{name: "504 gateway timeout", status: http.StatusGatewayTimeout},
		{name: "500 stays a warning", status: http.StatusInternalServerError, wantWarn: true},
		{name: "404 stays a warning", status: http.StatusNotFound, wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldStore := feedbackSubmissionsPath
			oldBase := feedbackGitHubAPIBase
			t.Cleanup(func() {
				feedbackSubmissionsPath = oldStore
				feedbackGitHubAPIBase = oldBase
			})
			feedbackSubmissionsPath = filepath.Join(t.TempDir(), "feedback-submissions.json")
			if err := saveFeedbackSubmissions([]feedbackSubmissionRecord{{
				Owner: "hivecommons", Repo: "hive", Number: 42, State: "open",
				HTMLURL: "https://github.com/hivecommons/hive/issues/42",
			}}); err != nil {
				t.Fatal(err)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"ok":false,"error":"hive unavailable"}`))
			}))
			defer upstream.Close()
			feedbackGitHubAPIBase = func() string { return upstream.URL }

			var logs bytes.Buffer
			s := NewServer(0, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			s.deps = &Dependencies{Config: &config.Config{}}
			req := httptest.NewRequest(http.MethodGet, "/api/feedback/mine", nil)
			markOwnerRequest(req)
			rec := httptest.NewRecorder()
			s.handleFeedbackMine(rec, req)

			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Could not refresh issue activity") {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			if !s.feedbackRefreshBackoff.blocked(time.Now()) {
				t.Fatal("refresh failure must still arm the backoff")
			}
			out := logs.String()
			gotWarn := strings.Contains(out, "level=WARN") && strings.Contains(out, "feedback: issue refresh failed")
			if gotWarn != tc.wantWarn {
				t.Fatalf("WARN %q logged = %v, want %v:\n%s", "feedback: issue refresh failed", gotWarn, tc.wantWarn, out)
			}
			if !tc.wantWarn && !strings.Contains(out, "level=INFO") {
				t.Fatalf("transient failure not logged at INFO:\n%s", out)
			}
		})
	}
}

func setupFeedbackMineTestStore(t *testing.T) {
	t.Helper()
	oldStore := feedbackSubmissionsPath
	t.Cleanup(func() { feedbackSubmissionsPath = oldStore })
	feedbackSubmissionsPath = filepath.Join(t.TempDir(), "feedback-submissions.json")
	if err := saveFeedbackSubmissions([]feedbackSubmissionRecord{{
		Owner: "hivecommons", Repo: "hive", Number: 42, State: "open",
		HTMLURL: "https://github.com/hivecommons/hive/issues/42",
	}}); err != nil {
		t.Fatal(err)
	}
}

// hivecommons/hive#23268: a hub-linked spoke behind the hosted Ingress receives
// 424 + X-Hive-Status with the hub's own JSON error instead of the Ingress's
// generic "hive unavailable" body, and after sustained consecutive failures
// (count + duration) the spoke escalates from INFO "temporarily unavailable"
// to WARN "feedback: issue refresh failed" carrying the hub's reason.
func TestFeedbackMineRefreshSustainedHubPassthroughLogsWarnWithReason(t *testing.T) {
	for _, tc := range []struct {
		name       string
		origStatus string
		errReason  string
	}{
		{
			name:       "hub missing github token (424 / X-Hive-Status 503)",
			origStatus: "503",
			errReason:  "hub GitHub token is not configured",
		},
		{
			name:       "hub github lookup failed (424 / X-Hive-Status 502)",
			origStatus: "502",
			errReason:  "failed to refresh issue status",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupFeedbackMineTestStore(t)
			t.Setenv("HIVE_HEARTBEAT_KEY", "test-heartbeat-key")

			now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
			oldNow := feedbackRefreshNow
			feedbackRefreshNow = func() time.Time { return now }
			t.Cleanup(func() { feedbackRefreshNow = oldNow })

			var succeed bool
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != feedbackHubIssuesPath {
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				if succeed {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"ok": true,
						"items": []feedbackIssueStatus{{
							Owner: "hivecommons", Repo: "hive", Number: 42,
							Title: "Updated", State: "open", Comments: 1,
						}},
					})
					return
				}
				w.Header().Set(hostedGatewayOriginalStatusHeader, tc.origStatus)
				w.WriteHeader(hostedGatewayPassthroughStatus)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.errReason})
			}))
			defer hub.Close()

			var logs bytes.Buffer
			s := NewServer(0, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			s.deps = &Dependencies{Config: &config.Config{
				HiveID: "h1",
				Hub:    config.HubConfig{Enabled: true, URL: hub.URL},
			}}

			callMine := func() {
				req := httptest.NewRequest(http.MethodGet, "/api/feedback/mine", nil)
				markOwnerRequest(req)
				rec := httptest.NewRecorder()
				s.handleFeedbackMine(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
				}
			}

			// First feedbackRefreshWarnMinFailures-1 attempts stay below WARN even
			// as time advances under 1 hour.
			for i := 0; i < feedbackRefreshWarnMinFailures-1; i++ {
				logs.Reset()
				callMine()
				out := logs.String()
				if strings.Contains(out, "level=WARN") {
					t.Fatalf("attempt %d logged WARN prematurely:\n%s", i+1, out)
				}
				if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "temporarily unavailable") {
					t.Fatalf("attempt %d did not log INFO temporarily unavailable:\n%s", i+1, out)
				}
				if !strings.Contains(out, tc.errReason) {
					t.Fatalf("attempt %d lost hub reason %q:\n%s", i+1, tc.errReason, out)
				}
				now = now.Add(11 * time.Minute)
			}

			// Elapsed is now 55m (< 1h) on the 6th failure: still INFO because
			// the duration threshold has not been reached.
			logs.Reset()
			callMine()
			if out := logs.String(); strings.Contains(out, "level=WARN") {
				t.Fatalf("logged WARN before 1h threshold:\n%s", out)
			}

			// Past 1h and >= feedbackRefreshWarnMinFailures: escalate to WARN with
			// the hub's reason and without "temporarily unavailable".
			now = now.Add(11 * time.Minute)
			logs.Reset()
			callMine()
			out := logs.String()
			if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "feedback: issue refresh failed") {
				t.Fatalf("sustained failure did not log WARN:\n%s", out)
			}
			if !strings.Contains(out, tc.errReason) {
				t.Fatalf("WARN missing hub reason %q:\n%s", tc.errReason, out)
			}
			if strings.Contains(out, "temporarily unavailable") {
				t.Fatalf("WARN still says temporarily unavailable:\n%s", out)
			}

			// A successful refresh resets the streak, so a subsequent failure
			// returns to INFO.
			succeed = true
			now = now.Add(11 * time.Minute)
			callMine()
			succeed = false
			now = now.Add(11 * time.Minute)
			logs.Reset()
			callMine()
			if out := logs.String(); strings.Contains(out, "level=WARN") || !strings.Contains(out, "level=INFO") {
				t.Fatalf("after recovery, next single failure must reset to INFO:\n%s", out)
			}
		})
	}
}

// Isolated 503 blips separated by hours (fewer than feedbackRefreshWarnMinFailures)
// stay INFO, while a sustained 503 outage across the full threshold warns.
func TestFeedbackMineRefreshSustainedDirect503RequiresStreakAndDuration(t *testing.T) {
	setupFeedbackMineTestStore(t)
	oldBase := feedbackGitHubAPIBase
	t.Cleanup(func() { feedbackGitHubAPIBase = oldBase })

	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	oldNow := feedbackRefreshNow
	feedbackRefreshNow = func() time.Time { return now }
	t.Cleanup(func() { feedbackRefreshNow = oldNow })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"error":"hive unavailable"}`))
	}))
	defer upstream.Close()
	feedbackGitHubAPIBase = func() string { return upstream.URL }

	var logs bytes.Buffer
	s := NewServer(0, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s.deps = &Dependencies{Config: &config.Config{}}

	callMine := func() {
		req := httptest.NewRequest(http.MethodGet, "/api/feedback/mine", nil)
		markOwnerRequest(req)
		rec := httptest.NewRecorder()
		s.handleFeedbackMine(rec, req)
	}

	// Failure 1 at t=0, failure 2 at t=2h: elapsed >= 1h, but count < minFailures -> INFO.
	callMine()
	now = now.Add(2 * time.Hour)
	logs.Reset()
	callMine()
	if out := logs.String(); strings.Contains(out, "level=WARN") {
		t.Fatalf("two isolated failures 2h apart should not WARN:\n%s", out)
	}

	// Continue failing past feedbackRefreshWarnMinFailures -> WARN.
	for i := 2; i < feedbackRefreshWarnMinFailures; i++ {
		now = now.Add(11 * time.Minute)
		logs.Reset()
		callMine()
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "feedback: issue refresh failed") {
		t.Fatalf("sustained 503 did not escalate to WARN:\n%s", out)
	}
}

func TestCheckFeedbackJSONResponseGatewayPassthrough(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set(hostedGatewayOriginalStatusHeader, "503")
	rec.WriteHeader(hostedGatewayPassthroughStatus)
	_, _ = rec.Write([]byte(`{"error":"hub GitHub token is not configured"}`))
	err := checkFeedbackJSONResponse("hub", rec.Result(), rec.Body.Bytes())
	if !errors.Is(err, errFeedbackUpstreamUnavailable) {
		t.Fatalf("424 with X-Hive-Status: 503 must match errFeedbackUpstreamUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "hub GitHub token is not configured") || strings.Contains(err.Error(), "temporarily unavailable") {
		t.Fatalf("unexpected error string: %q", err.Error())
	}

	plain424 := httptest.NewRecorder()
	plain424.WriteHeader(hostedGatewayPassthroughStatus)
	_, _ = plain424.Write([]byte(`{"error":"failed dependency"}`))
	err = checkFeedbackJSONResponse("hub", plain424.Result(), plain424.Body.Bytes())
	if err == nil || errors.Is(err, errFeedbackUpstreamUnavailable) {
		t.Fatalf("plain 424 without X-Hive-Status 502/503/504 must not be treated as transient, got %v", err)
	}
}
