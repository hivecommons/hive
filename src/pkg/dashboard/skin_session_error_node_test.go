package dashboard

import (
	"os/exec"
	"testing"
)

// The skins switcher must turn an expired session (the gate's cross-origin
// bounce rejects the fetch) into the dashboard's Sign in affordance, keep the
// server's own text for a real 4xx, and still apply a successful pick.
func TestDashboardSkinSessionErrors(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — skins session-error behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "skin_session_error.test.js").CombinedOutput(); err != nil {
		t.Fatalf("skins session-error behavior failed: %v\n%s", err, out)
	}
}
