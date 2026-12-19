package automerge

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

func TestSuppressedStageMoveDropsUnreadableRerouteReply(t *testing.T) {
	label := stagelabels.NeedsDecision.Label()
	body := ForkRerouteQuestion("alice") + "\n\nMoving to `" + label + "` until a person answers."
	got := suppressedStageMove(body, label, writeback.Decision{Reason: "needs-opt-in-label"})
	if strings.Contains(got, "reply `/hive decision reroute`") {
		t.Errorf("suppressed note still tells the maintainer to reply /hive decision reroute:\n%s", got)
	}
	for _, want := range []string{
		"choose Reroute on this PR's dashboard row",
		"`repository.item_decision`",
		"is not read here",
		"the write-back gate keeps its labels off this PR (needs-opt-in-label)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("suppressed note missing %q:\n%s", want, got)
		}
	}
}

func TestForkRerouteQuestionKeepsReplyWhenLabelsLand(t *testing.T) {
	if got := ForkRerouteQuestion("alice"); !strings.Contains(got, "reply `/hive decision reroute` (any online contributor)") {
		t.Errorf("fork reroute question lost the reply instruction:\n%s", got)
	}
}
