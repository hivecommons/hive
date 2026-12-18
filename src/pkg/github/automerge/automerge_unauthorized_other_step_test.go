package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// unauthorizedOtherStepAPI serves one hive:unauthorized note on acme/widget#7
// and counts every write the lane makes.
type unauthorizedOtherStepAPI struct {
	note         string
	labelDeletes atomic.Int32
	labelAdds    atomic.Int32
	commentWrite atomic.Int32
}

func (a *unauthorizedOtherStepAPI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/issues/7/labels/"+unauthorizedLabel):
			a.labelDeletes.Add(1)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/7/labels"):
			a.labelAdds.Add(1)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/7/comments"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":   1,
				"body": a.note,
				"user": map[string]any{"login": testHiveAppBotLogin},
			}})
			return
		case r.Method == http.MethodPost || r.Method == http.MethodPatch:
			a.commentWrite.Add(1)
		}
		_, _ = w.Write([]byte(`[]`))
	}))
}

// TestClearUnauthorizedKeepsAnotherStepsDurableMark is hivecommons/hive#21743:
// each sweep builds a fresh Engine, so the approve-workflow-runs clear saw an
// empty map and stripped the label the rerun-shared-ci step had put on, and
// the next tick added it back. The comment marker naming the current head
// must keep the label on, and alternating ticks must write nothing.
func TestClearUnauthorizedKeepsAnotherStepsDurableMark(t *testing.T) {
	const head = "sha7"
	labelled := func() *gh.PullRequest {
		return &gh.PullRequest{
			Head:   &gh.PullRequestBranch{SHA: gh.Ptr(head)},
			Labels: []*gh.Label{{Name: gh.Ptr(unauthorizedLabel)}},
		}
	}
	ctx := context.Background()

	t.Run("other step marks the current head", func(t *testing.T) {
		api := &unauthorizedOtherStepAPI{note: unauthorizedComment(head, unauthorizedStepRerunSharedCI, unauthorizedPermissionActionsWrite, "Re-run it.", unauthorizedAttempts{Count: 1, Heads: []string{head}})}
		srv := api.serve(t)
		defer srv.Close()
		for range 2 {
			marker := newContributorLaneEngine(srv.URL, ContributorLanePolicy{}, nil, Options{})
			marker.markUnauthorized(ctx, "acme/widget", "acme", "widget", labelled(), 7, head, unauthorizedStepRerunSharedCI, unauthorizedPermissionActionsWrite, "Re-run it.")
			lane := newContributorLaneEngine(srv.URL, ContributorLanePolicy{}, nil, Options{})
			lane.clearUnauthorized(ctx, "acme/widget", "acme", "widget", labelled(), 7, unauthorizedStepApproveWorkflowRuns)
		}
		if d, a, c := api.labelDeletes.Load(), api.labelAdds.Load(), api.commentWrite.Load(); d != 0 || a != 0 || c != 0 {
			t.Fatalf("label deletes = %d, label adds = %d, comment writes = %d; want all 0", d, a, c)
		}
	})

	t.Run("other step marked an earlier head", func(t *testing.T) {
		api := &unauthorizedOtherStepAPI{note: unauthorizedComment("old", unauthorizedStepRerunSharedCI, unauthorizedPermissionActionsWrite, "Re-run it.", unauthorizedAttempts{Count: 1, Heads: []string{"old"}})}
		srv := api.serve(t)
		defer srv.Close()
		lane := newContributorLaneEngine(srv.URL, ContributorLanePolicy{}, nil, Options{})
		lane.clearUnauthorized(ctx, "acme/widget", "acme", "widget", labelled(), 7, unauthorizedStepApproveWorkflowRuns)
		if got := api.labelDeletes.Load(); got != 1 {
			t.Fatalf("label deletes = %d, want 1 once no other step holds the head", got)
		}
	})

	t.Run("same step's own note", func(t *testing.T) {
		api := &unauthorizedOtherStepAPI{note: unauthorizedComment(head, unauthorizedStepApproveWorkflowRuns, unauthorizedPermissionActionsWrite, "Approve it.", unauthorizedAttempts{Count: 1, Heads: []string{head}})}
		srv := api.serve(t)
		defer srv.Close()
		lane := newContributorLaneEngine(srv.URL, ContributorLanePolicy{}, nil, Options{})
		lane.clearUnauthorized(ctx, "acme/widget", "acme", "widget", labelled(), 7, unauthorizedStepApproveWorkflowRuns)
		if got := api.labelDeletes.Load(); got != 1 {
			t.Fatalf("label deletes = %d, want 1 when the clearing step owns the note", got)
		}
	})
}

func TestUnauthorizedCommentStep(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{unauthorizedMarker("rerun-shared-ci") + "\nbody", "rerun-shared-ci"},
		{unauthorizedLegacyMarker("ABC", "approve-workflow-runs") + "\nbody", "approve-workflow-runs"},
		{"<!-- hive:unauthorized-attempts n=2 heads=a -->", ""},
		{"plain comment", ""},
	} {
		if got := unauthorizedCommentStep(tc.body); got != tc.want {
			t.Errorf("unauthorizedCommentStep(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}
