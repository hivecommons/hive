package dashboard

import (
	"os/exec"
	"testing"
)

func TestDashboardSkinTryOnBar(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — skin try-on bar behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "skin_tryon.test.js").CombinedOutput(); err != nil {
		t.Fatalf("skin try-on bar behavior failed: %v\n%s", err, out)
	}
}
