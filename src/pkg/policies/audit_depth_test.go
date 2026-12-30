package policies

import (
	"fmt"
	"strings"
	"testing"
)

const (
	auditDepthHeading = "## Audit Depth (MANDATORY)"
	// auditFocusAreas is the length of every role's list. The rotation command
	// in the templates takes the hour modulo this number.
	auditFocusAreas = 6
)

// TestAuditTemplatesRequireDepth pins the kicks of 2026-12-29 in which
// quality, sec-check and operations ended after 8 to 38 seconds and reported
// nothing found. Both copies of the two filing tiers must name the focus areas,
// rotate through all of them, and say what has to be examined before a kick
// may report nothing. The filing bar and private reporting stay in the text.
func TestAuditTemplatesRequireDepth(t *testing.T) {
	for _, role := range []string{"quality", "sec-check", "operations"} {
		for _, tier := range []string{"full", "holdgated"} {
			name := role + "-" + tier + ".md"
			t.Run(name, func(t *testing.T) {
				source, embedded, ok := readPolicyPair(t, name)
				if !ok {
					return
				}
				for tree, body := range map[string]string{"source": source, "embedded": embedded} {
					_, section, found := strings.Cut(body, "\n"+auditDepthHeading+"\n")
					if !found {
						t.Errorf("%s %s has no %q section", tree, name, auditDepthHeading)
						continue
					}
					section, _, _ = strings.Cut(section, "\n## ")
					for _, want := range []string{
						"An empty workdir is normal and is not a reason to stop.",
						"**Minimum before you report nothing found.**",
						"at least three area and repository pairs",
						"**The bar for filing does not move.**",
						"security finding requires private reporting",
						fmt.Sprintf("%% %d ))", auditFocusAreas),
					} {
						if !strings.Contains(section, want) {
							t.Errorf("%s %s depth section is missing %q", tree, name, want)
						}
					}
					areas := 0
					for strings.Contains(section, fmt.Sprintf("\n%d. **", areas)) {
						areas++
					}
					if areas != auditFocusAreas {
						t.Errorf("%s %s lists %d focus areas, the rotation expects %d", tree, name, areas, auditFocusAreas)
					}
				}
			})
		}
	}
}
