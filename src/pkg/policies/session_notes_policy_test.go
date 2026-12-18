package policies

import (
	"strings"
	"testing"
)

// hivecommons/hive#20678: PR-capable policies whose kicks carry no ${GH_AUTH}
// block state the session-notes rule themselves, in both copies.
func TestPRCapablePoliciesWithoutGHAuthCarrySessionNotesRule(t *testing.T) {
	fragments := []string{
		"do NOT append this PR's session notes to a file other PRs also edit",
		"`.claude/sessions/<branch-name>.md`",
		"never delete another session's notes",
	}
	for _, name := range []string{"operations-full.md", "operations-holdgated.md", "telemetry-full.md", "telemetry-holdgated.md"} {
		t.Run(name, func(t *testing.T) {
			source, embedded, ok := readPolicyPair(t, name)
			if !ok {
				return
			}
			if strings.Contains(source, "${GH_AUTH}") {
				t.Fatalf("%s now carries ${GH_AUTH}; the rule there covers it and this copy can go", name)
			}
			for _, f := range fragments {
				if !strings.Contains(source, f) || !strings.Contains(embedded, f) {
					t.Errorf("%s is missing session-notes fragment %q", name, f)
				}
			}
		})
	}
}
