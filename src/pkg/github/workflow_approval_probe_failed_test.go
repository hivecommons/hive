package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// The checked probe must tell a failed workflow-run listing apart from a
// listing that found no held runs: both return a nil approval, and only the
// third result says which one it was.
func TestHeadWorkflowRunsProbeCheckedReportsAFailedListing(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, `{"message":"refused"}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []*gh.WorkflowRun{gatedRun(11, "head1", "outsider")}})
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "org", []string{"probe-failed"})
	t.Cleanup(func() { forgetWorkflowApproval("org/probe-failed", "head1") })

	approval, _, ok := c.headWorkflowRunsProbeChecked(context.Background(), "org/probe-failed", "head1")
	if ok {
		t.Fatalf("ok = true after a failed listing, want false (approval %+v)", approval)
	}
	if approval != nil {
		t.Fatalf("approval after a failed listing = %+v, want nil", approval)
	}

	fail.Store(false)
	approval, _, ok = c.headWorkflowRunsProbeChecked(context.Background(), "org/probe-failed", "head1")
	if !ok || approval == nil || approval.Pending != 1 {
		t.Fatalf("after a good listing: ok = %v, approval = %+v, want ok and 1 pending run", ok, approval)
	}
}
