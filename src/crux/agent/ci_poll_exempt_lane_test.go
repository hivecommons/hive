package agent

import (
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestCIPollNudgeExemptAgentLaneVariants(t *testing.T) {
	for name, want := range map[string]bool{
		"ci-maintainer":      true,
		"ci-maintainer-2":    true,
		"ci-maintainer_full": true,
		"Quality-advisory":   true,
		"reviewer":           true,
		"code-reviewer":      true,
		"scanner":            false,
		"ci-maintainers":     false,
	} {
		a := &AgentProcess{Name: name, Config: config.AgentConfig{Role: name}}
		if got := ciPollNudgeExemptAgent(a); got != want {
			t.Errorf("%q: got %v want %v", name, got, want)
		}
	}
	// The configured role decides: a review-shaped name cannot make a
	// non-review role exempt, and a reviewer may be named anything.
	for name, tc := range map[string]struct {
		role string
		want bool
	}{
		"reviewer":   {role: "worker", want: false},
		"gatekeeper": {role: "reviewer", want: true},
		"reviewer-2": {role: "Reviewer", want: true},
	} {
		a := &AgentProcess{Name: name, Config: config.AgentConfig{Role: tc.role}}
		if got := ciPollNudgeExemptAgent(a); got != tc.want {
			t.Errorf("%q role %q: got %v want %v", name, tc.role, got, tc.want)
		}
	}
}
