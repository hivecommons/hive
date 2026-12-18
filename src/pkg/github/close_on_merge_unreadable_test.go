package github

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport/slogfeed"
)

// A merged PR the API cannot return (404/403) is a terminal condition of the
// ledger's data, not a runtime failure: it must not feed the repeated-error
// fleet self-report (#23931). Transient read errors stay reportable.
func TestCloseOnMergeLedgerSweepUnreadablePRDoesNotSelfReport(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		wantMarked   int
		wantObserved int
		wantWarn     bool
	}{
		{name: "not found", status: http.StatusNotFound, wantMarked: 1},
		{name: "forbidden", status: http.StatusForbidden, wantMarked: 1},
		{name: "transient server error", status: http.StatusInternalServerError, wantObserved: 1, wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer resetPRDetailCacheForTest(nil, 0)()
			var pullGets int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"number": 7, "state": "open", "body": "body", "labels": []map[string]string{}},
					})
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/pulls/404":
					pullGets++
					w.WriteHeader(tc.status)
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer srv.Close()

			ledger := NewClaimLedger(filepath.Join(t.TempDir(), "ledger.json"), nil)
			if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 7, PRNumber: 404, PRRepo: "o/r", MergedPR: true}); err != nil {
				t.Fatal(err)
			}
			merged := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
			ledger.SetClock(func() time.Time { return merged })

			var logBuf strings.Builder
			var observed []string
			logger := slog.New(slogfeed.NewWithObserver(slog.NewTextHandler(&logBuf, nil), func(class, key, message, diagnostics string) {
				observed = append(observed, message)
			}))
			c := newTestClient(t, srv, "o", []string{"r"})
			opts := CloseOnMergeOptions{Identity: HiveIdentity{AppLogin: "hive[bot]"}, Logger: logger, Now: func() time.Time { return merged }}

			sweep := c.CloseOnMergeLedgerSweep(context.Background(), ledger, opts)
			if len(sweep.Results) != 0 || sweep.Marked != tc.wantMarked {
				t.Fatalf("sweep = %+v, want no result and %d marked", sweep, tc.wantMarked)
			}
			claim, _ := ledger.Lookup("o/r", 7)
			if settled := !claim.CloseOnMergeSettledAt.IsZero(); settled != (tc.wantMarked == 1) {
				t.Fatalf("settled marker = %v, want %v", settled, tc.wantMarked == 1)
			}
			if gotWarn := strings.Contains(logBuf.String(), "level=WARN"); gotWarn != tc.wantWarn {
				t.Fatalf("WARN logged = %v, want %v:\n%s", gotWarn, tc.wantWarn, logBuf.String())
			}
			if len(observed) != tc.wantObserved {
				t.Fatalf("self-report observations = %v, want %d", observed, tc.wantObserved)
			}
			if tc.wantMarked == 1 && !strings.Contains(logBuf.String(), "merged PR not readable; skipping") {
				t.Fatalf("unreadable PR not logged at info: %s", logBuf.String())
			}

			// Inside the recheck window the settled claim costs no API call
			// and cannot repeat the warning.
			before := pullGets
			second := c.CloseOnMergeLedgerSweep(context.Background(), ledger, opts)
			if tc.wantMarked == 1 {
				if second.SkippedSettled != 1 || pullGets != before {
					t.Fatalf("second sweep = %+v, PR GETs = %d -> %d; want settled skip without a read", second, before, pullGets)
				}
			} else if pullGets != before+1 {
				t.Fatalf("transient failure was not retried: PR GETs = %d -> %d", before, pullGets)
			}
		})
	}
}

func TestCloseOnMergeBackfillUnreadableLinkedPRDoesNotSelfReport(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		wantObserved int
		wantWarn     bool
	}{
		{name: "not found", status: http.StatusNotFound},
		{name: "transient server error", status: http.StatusInternalServerError, wantObserved: 1, wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer resetPRDetailCacheForTest(nil, 0)()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues":
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"number": 10, "state": "open", "labels": []map[string]string{{"name": CoveredByPRLabel}}},
					})
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/10/comments":
					_ = json.NewEncoder(w).Encode([]map[string]string{{"body": "covered by PR #500"}})
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/10/timeline":
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				case r.Method == "GET" && r.URL.Path == "/repos/o/r/pulls/500":
					w.WriteHeader(tc.status)
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer srv.Close()

			var logBuf strings.Builder
			var observed []string
			logger := slog.New(slogfeed.NewWithObserver(slog.NewTextHandler(&logBuf, nil), func(class, key, message, diagnostics string) {
				observed = append(observed, message)
			}))
			c := newTestClient(t, srv, "o", []string{"r"})
			results := c.CloseOnMergeBackfill(context.Background(), CloseOnMergeOptions{
				Identity: HiveIdentity{AppLogin: "hive[bot]"}, Logger: logger,
			})
			if len(results) != 0 {
				t.Fatalf("results = %+v, want none", results)
			}
			if gotWarn := strings.Contains(logBuf.String(), "level=WARN"); gotWarn != tc.wantWarn {
				t.Fatalf("WARN logged = %v, want %v:\n%s", gotWarn, tc.wantWarn, logBuf.String())
			}
			if len(observed) != tc.wantObserved {
				t.Fatalf("self-report observations = %v, want %d", observed, tc.wantObserved)
			}
			if tc.wantObserved == 0 && !strings.Contains(logBuf.String(), "linked PR not readable; skipping") {
				t.Fatalf("unreadable linked PR not logged at info: %s", logBuf.String())
			}
		})
	}
}
