package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23328 (exult#573/#577): once the hive opened an adoption
// copy for a PR, the automerge behind-refresh holds the original as behind
// with no update-branch call. Without a copy the same PR is updated.
func TestUpdateBranchAndSkipLeavesSupersededOriginalAlone(t *testing.T) {
	const head = "sha-head"
	for _, tc := range []struct {
		name        string
		copyPR      int
		wantReason  string
		wantUpdates int
	}{
		{name: "no adoption copy", wantReason: "check-pending", wantUpdates: 1},
		{name: "superseded by an open adoption copy", copyPR: 8, wantReason: "behind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			updates := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]string{"sha": head}, "base": map[string]string{"ref": "main", "sha": "base1"}})
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/update-branch":
					updates++
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			store := stagelabels.NewStore("", nil)
			if tc.copyPR > 0 {
				key := stagelabels.Key("acme/widget", 7)
				store.Observe(key, stagelabels.AdoptedByHive, "")
				store.MarkAdopted(key, head, tc.copyPR, time.Now())
			}
			c.stageStore = store
			pr := currentBaseTestPR(false, "feature", "alice", "behind")
			event, reason, err := c.updateBranchAndSkip(context.Background(), "acme/widget", "acme", "widget", 7, head, "sha-base", "behind", pr)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			mu.Lock()
			defer mu.Unlock()
			if updates != tc.wantUpdates || event.BranchUpdated != (tc.wantUpdates > 0) {
				t.Fatalf("update-branch calls = %d (BranchUpdated %v), want %d", updates, event.BranchUpdated, tc.wantUpdates)
			}
		})
	}
}
