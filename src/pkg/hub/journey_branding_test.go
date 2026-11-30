package hub

import (
	"strings"
	"testing"
	"time"
)

// strayBrand is the name of a different project that Hive's user-facing copy
// once carried by mistake (#20612). Hive is a Hive Commons project.
const strayBrand = "kubestellar"

// TestNextNudge_GitHubAppCopyNamesHiveApp locks every stage-1 nudge (gentle,
// firm, de-provision warning) to the Hive GitHub App name (#20612).
func TestNextNudge_GitHubAppCopyNamesHiveApp(t *testing.T) {
	for _, age := range []time.Duration{stage1GentleAfter, stage1FirmAfter, stage1WarnAfter} {
		h := hive(age, func(e *RegistryEntry) { e.PendingGitHubAppInstall = true })
		n := nextNudge(h, baseTime)
		if n.Stage != StageGitHubApp {
			t.Fatalf("age %s: Stage = %v, want the GitHub App stage", age, n.Stage)
		}
		if strings.Contains(strings.ToLower(n.Message), strayBrand) {
			t.Errorf("age %s: nudge carries stray branding: %q", age, n.Message)
		}
		if !strings.Contains(n.Message, "Hive GitHub App") {
			t.Errorf("age %s: nudge = %q, want it to name the Hive GitHub App", age, n.Message)
		}
	}
}
