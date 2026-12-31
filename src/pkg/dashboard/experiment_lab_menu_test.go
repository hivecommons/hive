package dashboard

import (
	"os/exec"
	"testing"
)

// TestExperimentLabMenu runs experiment_lab_menu.test.js: the left menu entry
// follows dashboard.experiment_lab, off by default, and a link to the section
// while it is off says so (hivecommons/hive#28946).
func TestExperimentLabMenu(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the Experiment Lab menu entry was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "experiment_lab_menu.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Experiment Lab menu tests failed: %v\n%s", err, out)
	}
}
