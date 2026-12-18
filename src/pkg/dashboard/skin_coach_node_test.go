package dashboard

import (
	"os/exec"
	"testing"
)

func TestDashboardSkinCoach(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — skin coach auto-tune not executed")
	}
	if out, err := exec.Command(node, "--test", "skin_coach.test.js").CombinedOutput(); err != nil {
		t.Fatalf("skin coach auto-tune failed: %v\n%s", err, out)
	}
}
