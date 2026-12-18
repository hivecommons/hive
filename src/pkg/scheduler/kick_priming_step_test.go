package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A step kick receives the skills its agent declares, within the byte room it
// is given; a section that does not fit is dropped whole (#24447).
func TestPrimeStepKickCarriesDeclaredSkillsWithinRoom(t *testing.T) {
	dir := useSkillsDir(t)
	writeSkill(t, dir, "ace-e2e.md", "---\nname: ace-e2e\n---\nSTEP-SKILL-BODY\n")
	s := schedulerWithDefaultSkills(nil, map[string]config.AgentConfig{
		"bob-1": {Skills: []string{"ace-e2e"}},
		"bob-2": {},
	})
	if got := s.PrimeStepKick("bob-1", "framing\n\nrun the tests", 5000); !strings.Contains(got, "STEP-SKILL-BODY") {
		t.Fatalf("declared skill missing from the step kick: %q", got)
	}
	if got := s.PrimeStepKick("bob-1", "framing\n\nrun the tests", 20); got != "" {
		t.Fatalf("skill that does not fit must be dropped whole, got %q", got)
	}
	if got := s.PrimeStepKick("bob-2", "framing\n\nrun the tests", 5000); got != "" {
		t.Fatalf("agent without skills got %q", got)
	}
}
