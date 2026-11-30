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
	for _, uri := range []string{"/api/task-workflows", "/api/task-workflows/regression/runs", "/api/task-workflows/hooksx/a"} {
		if isSaaSPublicPath(uri) {
			t.Errorf("%s must stay behind the hub session", uri)
		}
	}
}
