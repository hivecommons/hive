package dashboard

import (
	"os/exec"
	"testing"
)

func TestDashboardSkinBoot(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — skins pre-paint sheet behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "skin_boot.test.js").CombinedOutput(); err != nil {
		t.Fatalf("skins pre-paint sheet behavior failed: %v\n%s", err, out)
	}
}
