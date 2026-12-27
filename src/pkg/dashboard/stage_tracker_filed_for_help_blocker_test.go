package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An approve on the pull request's current head lifts a filed-for-help park
// (hivecommons/hive#27011), so the popover must not say the opposite.
func TestStageTrackerFiledForHelpPRBlockerNamesTheApproval(t *testing.T) {
	it := StageTrackerItem{Repo: "Danathar/sensi", Kind: "pr", Number: 790, Stage: stagelabels.NeedsDecision.Number(), Reason: "filed-for-help:Danathar/sensi#788:scanner"}
	stageTrackerApplyFiledForHelpPR(&it, "Danathar/sensi", nil)
	d := stageTrackerDecisionNeeded(it, nil, "")
	if d == nil {
		t.Fatal("no decision for a filed-for-help park")
	}
	want := "The merge gate holds this PR while someone else has taken #788. It lets the PR through once nobody has, once the filed-for-help marker is removed, or once a person approves the PR's current head."
	if !strings.HasPrefix(d.Blocker, want) {
		t.Fatalf("blocker = %q, want it to start with %q", d.Blocker, want)
	}
}
