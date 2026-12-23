package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Wiring tests for runDedupeActionSweepIfDue (hivecommons/hive#26376): the
// scanner.act_on_dedupe_findings switch and the error path. The sweep's own
// decisions live in pkg/github.

func newDedupeActionAPI(t *testing.T, status int, requests *atomic.Int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/search/issues", func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total_count": 0, "items": []}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunDedupeActionSweepIfDue_NilClientIsNoop(t *testing.T) {
	runDedupeActionSweepIfDue(context.Background(), nil, nil, nil, sweepTestLogger(nil))
}

// Off is the default: no config, and an explicitly false setting, must both
// leave the checklist search untouched.
func TestRunDedupeActionSweepIfDue_OffMakesNoCalls(t *testing.T) {
	for name, cfg := range map[string]*config.Config{
		"nil config":     nil,
		"empty config":   {},
		"explicit false": {Scanner: config.ScannerConfig{ActOnDedupeFindings: boolPtr(false)}},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int64
			srv := newDedupeActionAPI(t, http.StatusOK, &requests)
			ghClient := github.NewClientForTest(srv.URL, "testorg", []string{"widget"}, sweepTestLogger(nil))
			runDedupeActionSweepIfDue(context.Background(), ghClient, cfg, nil, sweepTestLogger(nil))
			if requests.Load() != 0 {
				t.Fatalf("sweep must be off without scanner.act_on_dedupe_findings (requests=%d)", requests.Load())
			}
		})
	}
}

func TestRunDedupeActionSweepIfDue_OnSearchesForChecklists(t *testing.T) {
	var requests atomic.Int64
	srv := newDedupeActionAPI(t, http.StatusOK, &requests)
	ghClient := github.NewClientForTest(srv.URL, "testorg", []string{"widget"}, sweepTestLogger(nil))
	cfg := &config.Config{}
	cfg.Scanner.ActOnDedupeFindings = boolPtr(true)
	runDedupeActionSweepIfDue(context.Background(), ghClient, cfg, nil, sweepTestLogger(nil))
	if requests.Load() == 0 {
		t.Fatal("sweep must search for checklists when scanner.act_on_dedupe_findings is on")
	}
}

func TestRunDedupeActionSweepIfDue_ErrorLogged(t *testing.T) {
	var requests atomic.Int64
	srv := newDedupeActionAPI(t, http.StatusInternalServerError, &requests)
	ghClient := github.NewClientForTest(srv.URL, "testorg", []string{"widget"}, sweepTestLogger(nil))
	cfg := &config.Config{}
	cfg.Scanner.ActOnDedupeFindings = boolPtr(true)
	var buf strings.Builder
	runDedupeActionSweepIfDue(context.Background(), ghClient, cfg, nil, sweepTestLogger(&buf))
	if !strings.Contains(buf.String(), "dedupe-action sweep failed") {
		t.Fatalf("sweep failure must be logged, log:\n%s", buf.String())
	}
}
