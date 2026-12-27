package dashboard

import (
	"os/exec"
	"testing"
)

// TestAgentDetailSummaryObserverBehaviour runs
// agent_detail_summary_observer.test.js: a long-lived tab keeps a single
// ResizeObserver for the agent detail summary across full redraws of the
// pane (hivecommons/hive#27352).
func TestAgentDetailSummaryObserverBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: summary observer retention was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "agent_detail_summary_observer.test.js").CombinedOutput(); err != nil {
		t.Fatalf("summary observer suite failed: %v\n%s", err, out)
	}
}
