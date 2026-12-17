package hub

import (
	"os"
	"os/exec"
	"testing"
)

// TestHubExperienceTiersBrowserBehavior executes the shipped experience
// tier and settings popover sections from assets/dashboard.html under node
// against a fake DOM and localStorage. The Go string tests pin the markup;
// this one proves the CLICK path actually applies the gating classes (the
// view-level bug shipped because no behavioral test existed) and that the
// popover's open / Escape / focus-return / theme-toggle behavior works.
func TestHubExperienceTiersBrowserBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - experience tier behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "hub_experience_tiers.test.js").CombinedOutput(); err != nil {
		t.Fatalf("experience tier behavior failed: %v\n%s", err, out)
	}
}

// TestHubExperienceTiersNodeTestPresent guards the harness itself against
// silent removal: the behavioral coverage is the regression test for the
// view-level bug.
func TestHubExperienceTiersNodeTestPresent(t *testing.T) {
	if _, err := os.Stat("hub_experience_tiers.test.js"); err != nil {
		t.Fatal("hub_experience_tiers.test.js must stay next to this test: it is the behavioral coverage for the tier click path")
	}
}
