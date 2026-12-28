package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/effects"
)

// hivecommons/hive#27521: GitHub refusing update-branch outright was journaled
// Unknown, so each retry of the same update was first refused pending
// reconciliation and reported stuck, then reconciled, re-run and refused
// again. A definite refusal is not-applied: the retry runs with no reconciling
// read and no stuck report. An ambiguous 502 still needs the read.
func TestUpdateBranch_DefiniteRefusalIsNotAppliedAndNeverStuck(t *testing.T) {
	for _, tt := range []struct {
		name     string
		status   int
		message  string
		wantGets int32
	}{
		{"conflict", http.StatusUnprocessableEntity, "merge conflict between base and head", 0},
		{"forbidden", http.StatusForbidden, "Resource not accessible by integration", 0},
		{"not found", http.StatusNotFound, "Not Found", 0},
		{"head race", http.StatusConflict, "Conflict", 0},
		{"ambiguous", http.StatusBadGateway, "bad gateway", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var puts, gets atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /repos/o/r/pulls/5", func(w http.ResponseWriter, _ *http.Request) {
				gets.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "head": map[string]any{"sha": "head1"}})
			})
			mux.HandleFunc("PUT /repos/o/r/pulls/5/update-branch", func(w http.ResponseWriter, _ *http.Request) {
				puts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": tt.message})
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
			b := replayTestBoundary(t)
			now := time.Now()
			b.Executor.Now = func() time.Time { return now }
			stuck := 0
			b.OnStuck = func(mutation.Operation, time.Duration) { stuck++ }
			c.SetMutationBoundary(b)

			for i := 0; i < 2; i++ {
				if err := c.UpdateBranchExpectedHead(context.Background(), "o/r", 5, "head1", "base1"); err == nil {
					t.Fatalf("update %d succeeded, want GitHub's refusal", i+1)
				}
				now = now.Add(effects.DefaultUnresolvedTTL - time.Second)
			}
			if puts.Load() != 2 || gets.Load() != tt.wantGets || stuck != 0 {
				t.Fatalf("puts=%d gets=%d stuck=%d, want 2, %d and 0", puts.Load(), gets.Load(), stuck, tt.wantGets)
			}
		})
	}
}
