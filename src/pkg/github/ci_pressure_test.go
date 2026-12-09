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
