package policies

import (
	"strings"
	"testing"
)

// The hive-doctor policy and its kick template each have a human-editable copy
// under src/policies and a compiled-in copy under pkg/policies/defaults. Both
// pairs must be byte-identical so an operator editing the source does not
// silently diverge from what a stripped binary ships.
func TestHiveDoctorPolicyCopiesMatch(t *testing.T) {
	for _, name := range []string{"hive-doctor.md", "hive-doctor-lane.md"} {
		src, embedded, ok := readPolicyPair(t, name)
		if !ok {
			continue
		}
		if src != embedded {
			t.Errorf("%s differs between src/policies and pkg/policies/defaults", name)
		}
	}
}

// The policy is where a contributor's model learns the role, so the contract
// has to be IN it, not only in the kick. These are the load-bearing clauses.
func TestHiveDoctorPolicyDeclaresTheContract(t *testing.T) {
	src, _, ok := readPolicyPair(t, "hive-doctor.md")
	if !ok {
		return
	}
	for _, want := range []string{
		// declared actions
		"diagnose", "explain", "report", "propose-fix", "file-issue", "comment-issue",
		// refusals
		"merge", "push-other-branch", "change-config", "restart", "upgrade",
		// diagnostics sources
		"GET /api/status", "GET /api/health", "GET /api/version",
		"GET /api/providers/headroom", "GET /api/contribute/fleet",
		"GET /api/contribute/status", "GET /api/canvas/ci",
		// filing and dedupe
		"hive identity", "Version and commit", "failing signal",
		"same signal on the same hive", "duplicate",
		// volume bounds
		"3 writes per run", "10 per UTC day",
		// attribution
		"names the contributor",
		// the only write path
		"hive-doctor-file",
	} {
		if !strings.Contains(strings.ToLower(src), strings.ToLower(want)) {
			t.Errorf("hive-doctor.md is missing %q", want)
		}
	}
}
