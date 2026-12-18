package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// #22649: the probe is at most CIPressureProbeCalls list calls per repo.
func TestProbeCIPressure_CallBudgetAndFields(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Query().Get("status") {
		case "queued":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 7, "workflow_runs": []map[string]any{
				{"id": 2, "created_at": now.Add(-2 * time.Minute).Format(time.RFC3339)},
				{"id": 1, "created_at": now.Add(-15 * time.Minute).Format(time.RFC3339)},
			}})
		case "in_progress":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "workflow_runs": []any{}})
		default:
			t.Errorf("unexpected status %q", r.URL.Query().Get("status"))
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "o", []string{"r"})
	got, err := c.ProbeCIPressure(context.Background(), "r", now)
	if err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n > CIPressureProbeCalls {
		t.Fatalf("probe made %d list calls, want <= %d", n, CIPressureProbeCalls)
	}
	if got.Queued != 7 || got.InProgress != 3 || got.OldestQueued != 15*time.Minute {
		t.Fatalf("probe = %+v, want queued 7, in_progress 3, oldest 15m", got)
	}
}

// #22974: a run still queued past 24h is a ghost GitHub will never start, so
// it counts toward neither Queued nor OldestQueued.
func TestProbeCIPressure_IgnoresStaleQueuedRuns(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("status") {
		case "queued":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "workflow_runs": []map[string]any{
				{"id": 2, "created_at": now.Add(-10 * time.Minute).Format(time.RFC3339)},
				{"id": 1, "created_at": now.Add(-81 * time.Hour).Format(time.RFC3339)},
			}})
		case "in_progress":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
		default:
			t.Errorf("unexpected status %q", r.URL.Query().Get("status"))
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "o", []string{"r"})
	got, err := c.ProbeCIPressure(context.Background(), "r", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Queued != 1 || got.OldestQueued != 10*time.Minute {
		t.Fatalf("probe = %+v, want queued 1, oldest 10m (81h ghost run ignored)", got)
	}
}

// #22975 review: a re-run of an old run keeps its original created_at but
// gets a fresh run_started_at; it is real demand and ages from the re-run.
func TestProbeCIPressure_CountsRerunOfOldRun(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("status") {
		case "queued":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{
				{"id": 1, "run_attempt": 2, "created_at": now.Add(-81 * time.Hour).Format(time.RFC3339), "run_started_at": now.Add(-5 * time.Minute).Format(time.RFC3339)},
			}})
		case "in_progress":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
		default:
			t.Errorf("unexpected status %q", r.URL.Query().Get("status"))
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "o", []string{"r"})
	got, err := c.ProbeCIPressure(context.Background(), "r", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Queued != 1 || got.OldestQueued != 5*time.Minute {
		t.Fatalf("probe = %+v, want queued 1, oldest 5m (re-run aged from run_started_at)", got)
	}
}

// #22708: the per-repo level readers, by bare and owner/name key.
func TestCIPressureLevelReaders(t *testing.T) {
	SetCIPressure(map[string]CIPressureStatus{
		"calm":  {Level: CIPressureLevelNormal},
		"busy":  {Level: CIPressureLevelBusy},
		"full":  {Level: CIPressureLevelSaturated},
		"o/own": {Level: CIPressureLevelBusy},
	})
	t.Cleanup(func() { SetCIPressure(nil) })
	for _, tc := range []struct {
		repo                   string
		busyOrWorse, saturated bool
	}{
		{"calm", false, false},
		{"o/calm", false, false},
		{"busy", true, false},
		{"o/busy", true, false},
		{"full", true, true},
		{"o/full", true, true},
		{"o/own", true, false},
		{"unknown", false, false},
		{"o/unknown", false, false},
	} {
		if got := CIPressureBusyOrWorseFor(tc.repo); got != tc.busyOrWorse {
			t.Errorf("CIPressureBusyOrWorseFor(%q) = %v, want %v", tc.repo, got, tc.busyOrWorse)
		}
		if got := CIPressureSaturatedFor(tc.repo); got != tc.saturated {
			t.Errorf("CIPressureSaturatedFor(%q) = %v, want %v", tc.repo, got, tc.saturated)
		}
	}
}
