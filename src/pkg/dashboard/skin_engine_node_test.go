package dashboard

import (
	"os/exec"
	"testing"
)

func TestDashboardSkinEngine(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — skin engine boot behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "skin_engine.test.js").CombinedOutput(); err != nil {
		t.Fatalf("skin engine boot behavior failed: %v\n%s", err, out)
	}
}
