package dashboard

import (
	"strings"
	"testing"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A CI-aware hold on an advisory workflow run carries its bound in the
// reason, and the stage caption keeps it: an operator reads why the merge
// waits and for how long ("mutation (advisory, held 12m/30m)").
func TestStageTrackerCaptionCIAwarenessInFlight(t *testing.T) {
	reason := stageengineprstage.CIAwarenessReasonInFlight + ":mutation (advisory, held 12m/30m)"
	clause := humanizeStageReason(reason)
	if want := "waiting for mutation (advisory, held 12m/30m) on this head"; clause != want {
		t.Fatalf("humanizeStageReason = %q, want %q", clause, want)
	}
	caption, _ := stageTrackerCaption(stagelabels.AwaitingMergeAdmission, reason, "mallory", "pr", false, stagelabels.Record{}, false, 0, "aaa")
	if !strings.Contains(caption, "(advisory, held 12m/30m)") {
		t.Fatalf("caption = %q, want the advisory bound visible", caption)
	}
	// A required hold keeps the bare reason it always had.
	if got, want := humanizeStageReason(stageengineprstage.CIAwarenessReasonInFlight+":build"), "waiting for build on this head"; got != want {
		t.Fatalf("required hold = %q, want %q", got, want)
	}
}
