package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// While needs-human keeps native-queue-policy red, the row does not read red and
// no worker is asked to fix it; the reviewer lane may take the head.
func TestNeedsHumanPolicyRedIsNoWorkForAFixer(t *testing.T) {
	check := func(name, conclusion string) ghpkg.PRActivityCheck {
		return ghpkg.PRActivityCheck{Name: name, State: "completed", Conclusion: conclusion, Head: "abc"}
	}
	row := func(labels []string, unit string) StageTrackerItem {
		pr := ghpkg.PullRequest{HeadSHA: "abc", Labels: labels, CIActivity: &ghpkg.PRCIActivity{Head: "abc", RequiredKnown: true, RequiredSource: "branch",
			Checks: []ghpkg.PRActivityCheck{check("unit", unit), check(ghpkg.NativeQueuePolicyCheck, "failure")}}}
		return StageTrackerItem{Kind: "pr", Head: "abc", Stage: trackerNumberReviewPending, CIActivity: stageTrackerCIActivity(pr, time.Now())}
	}
	held := []string{"needs-human"}
	if it := row(held, "success"); it.CIActivity.ChecksFailed != 0 || simpleNeedsFix(it) {
		t.Fatalf("held policy check: ci = %+v, want no red and no fix owed", it.CIActivity)
	}
	if it := row(held, "failure"); it.CIActivity.ChecksFailed != 1 || !simpleNeedsFix(it) {
		t.Fatalf("a real red beside it: ci = %+v, want one red and a fix owed", it.CIActivity)
	}
	if it := row(nil, "success"); !simpleNeedsFix(it) {
		t.Fatal("without the label the policy red is still a red check")
	}
}
