package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardFormFactors runs the browser-side form-factor detection,
// spatial navigation and tv ticker node suites (RFC #22969 S-18, S-21) the
// same way TestDashboardSkinEngine runs the skin engine suite.
func TestDashboardFormFactors(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — form-factor boot behavior not executed")
	}
	files := []string{
		"form_factors.test.js",
		"spatial_nav.test.js",
	}
	if out, err := exec.Command(node, append([]string{"--test"}, files...)...).CombinedOutput(); err != nil {
		t.Fatalf("form-factor node suites failed: %v\n%s", err, out)
	}
}
