package hub

import "testing"

// The task workflow hooks tree reaches the spoke without a hub session
// (#20642); the owner routes beside it stay gated.
func TestTaskWorkflowHooksPathIsPublic(t *testing.T) {
	for _, uri := range []string{"/api/task-workflows/hooks/regression/runs", "/api/task-workflows/hooks/regression/runs/r-20261130-020000-0a1b2c3d?x=1"} {
		if !isSaaSPublicPath(uri) {
			t.Errorf("%s must be public at the ingress", uri)
		}
	}
	// Only the two hook routes, not the whole tree: a workflow named
	// "hooks" or any other path under the prefix stays gated.
	for _, uri := range []string{"/api/task-workflows", "/api/task-workflows/regression/runs", "/api/task-workflows/hooksx/a",
		"/api/task-workflows/hooks", "/api/task-workflows/hooks/runs", "/api/task-workflows/hooks/runs/r-1",
		"/api/task-workflows/hooks/regression/tokens", "/api/task-workflows/hooks/regression/runs/r-1/cancel",
		"/api/task-workflows/hooks/regression/runs/../../regression",
		"/api/task-workflows/hooks%2Fa%2Fruns/tokens", "/api/task-workflows/hooks/a%2Fb/runs"} {
		if isSaaSPublicPath(uri) {
			t.Errorf("%s must stay behind the hub session", uri)
		}
	}
}
