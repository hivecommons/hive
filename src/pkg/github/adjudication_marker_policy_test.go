package github

import (
	"os"
	"regexp"
	"testing"
)

// The stall fallback's needs-human lift reads the reviewer lane policy's
// mandatory-audit body as the adjudicator's clearance (AdjudicationClears,
// hivecommons/hive#25831). Rewording the policy template so the marker no
// longer opens the review body would silently stop the lift, so pin it.
func TestReviewerLanePolicyKeepsAdjudicationMarkerFirst(t *testing.T) {
	for _, path := range []string{"../../policies/reviewer-lane.md", "../policies/defaults/reviewer-lane.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		m := regexp.MustCompile(`--body "(Reviewer adjudication: <REPAIR\|DE-ESCALATE>)`).FindSubmatch(raw)
		if m == nil {
			t.Fatalf("%s: the REPAIR/DE-ESCALATE audit body no longer opens with %q; update AdjudicationClears (pr_adjudication_reviews.go) with it", path, "Reviewer adjudication: <REPAIR|DE-ESCALATE>")
		}
		for _, verdict := range []string{"REPAIR", "DE-ESCALATE"} {
			if !AdjudicationClears("Reviewer adjudication: " + verdict + " — evidence: x") {
				t.Errorf("AdjudicationClears rejects the policy's %s body", verdict)
			}
		}
	}
}
