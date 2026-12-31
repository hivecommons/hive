package dashboard

import (
	"os/exec"
	"testing"
)

// TestConfigReadsBehaviour runs config_reads.test.js: a dialog is drawn before
// its data arrives, a tab's reads start together, and no read is made twice.
func TestConfigReadsBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the Settings reads were NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "config_reads.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Settings reads suite failed: %v\n%s", err, out)
	}
}
