package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The label relay refuses a request that removes needs-human, and refuses the
// whole request with it. A contract that asks for both in one command loses the
// reviewer-passed label too (hivecommons/hive#26669 and #26680, 2026-12-24).
func TestReviewerContractAsksOnlyForLabelsTheRelayAccepts(t *testing.T) {
	for _, level := range []int{reviewerLaneMinACMMLevel, reviewerCloseACMMLevel} {
		s := reviewerTestScheduler(t, level, reviewerFixture)
		msg := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
		if strings.Contains(msg, "--remove-label needs-human") {
			t.Errorf("L%d: the contract tells the adjudicator to remove needs-human, which the label relay refuses", level)
		}
		if got := strings.Count(msg, "gh pr edit <number> --add-label "+ReviewerPassedLabel); got != 2 {
			t.Errorf("L%d: the contract adds %s in %d places, want 2 (REPAIR and DE-ESCALATE)", level, ReviewerPassedLabel, got)
		}
	}
}
