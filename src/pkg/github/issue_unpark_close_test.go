package github

import (
	"context"
	"strings"
	"testing"
)

func TestSweepIssueUnparkCloseDecisionNeedsExplicitAction(t *testing.T) {
	for _, mode := range []struct {
		name        string
		labelDriven bool
		approval    bool
	}{
		{name: "default"},
		{name: "label-driven", labelDriven: true},
		{name: "label-driven-approval", labelDriven: true, approval: true},
	} {
		for _, command := range []string{
			"/hive decision Close this umbrella issue as superseded. Each failing scenario now has its own issue: #1551, #1557, #1558. No agent work is left here.",
			"/hive decision Close this issue as superseded by #1551.",
			"/hive decision Please close this issue as a duplicate of #1551.",
			"/hive decision Close as won't fix.",
			"Decision: close this issue as superseded.",
		} {
			t.Run(mode.name+"/"+command, func(t *testing.T) {
				issue := parkedIssue(31, humanComment(310, laWriter, command))
				issue.User = wireUser{Login: laProwBot}
				issue.Labels = []wireLabel{{Name: issueNeedsHumanLabel}, {Name: NeedsDecisionStageLabel}}
				c, rec := laServer(t, []unparkWireIssue{issue})
				rec.postAuthor = laHive
				rec.timelines[31] = []unparkWireTimelineEvent{
					labeledAt(1, laProwBot, issueNeedsHumanLabel, laBase),
					labeledAt(2, laHive, NeedsDecisionStageLabel, laBase),
				}
				audits := 0
				opts := IssueUnparkSweepOptions{
					LabelDriven:   func(string) bool { return mode.labelDriven },
					LabelApproval: laPolicyFn(laPolicy(), mode.approval),
					Audit:         func(IssueUnparkEvent) { audits++ },
					ClosedAudit:   func(IssueUnparkEvent) { audits++ },
				}
				for pass := 0; pass < 2; pass++ {
					result, err := c.SweepIssueUnparkCommands(context.Background(), opts)
					if err != nil {
						t.Fatalf("sweep: %v", err)
					}
					if len(result.Unparked) != 0 || len(result.Closed) != 0 || audits != 0 {
						t.Fatalf("a close instruction must not be recorded as accepted: result=%+v audits=%d", result, audits)
					}
					if want := 1 - pass; result.Replies != want {
						t.Fatalf("pass %d: replies=%d, want %d", pass, result.Replies, want)
					}
				}
				if len(rec.added[31]) != 0 || len(rec.removed[31]) != 0 || len(rec.patched[31]) != 0 {
					t.Fatalf("an explicit-action reply must not mutate the issue: added=%v removed=%v patched=%v",
						rec.added[31], rec.removed[31], rec.patched[31])
				}
				replies := 0
				for _, body := range rec.posted[31] {
					if strings.Contains(body, unparkAcceptedMarker) || strings.Contains(body, "Approved by @") {
						t.Fatalf("must not claim to approve a close instruction: %s", body)
					}
					if !strings.Contains(body, unparkReplyMarkerPrefix+"310 -->") {
						continue
					}
					replies++
					for _, want := range []string{"not closed", "stays open", "decide:close-superseded", "decide:close-wontfix"} {
						if !strings.Contains(body, want) {
							t.Fatalf("close reply missing %q: %s", want, body)
						}
					}
				}
				if replies != 1 {
					t.Fatalf("expected one actionable reply across two sweeps, got %d: %v", replies, rec.posted[31])
				}
			})
		}
	}
}
