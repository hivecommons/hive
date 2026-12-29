package github

import (
	"context"
	"net/http"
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
			"/hive decision Close, superseded by #1551.",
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
					for _, want := range []string{"not closed", "stays open", "`/hive close`", "decide:close-superseded", "decide:close-wontfix"} {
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

func TestUnparkCommandRequestsIssueClose(t *testing.T) {
	for decision, want := range map[string]bool{
		"Close this umbrella issue as superseded. No agent work is left here.": true,
		"close issue as duplicate":                true,
		"Please, CLOSE the issue as won't fix":    true,
		"close it":                                true,
		"close as superseded":                     true,
		"close-superseded #1551":                  true,
		"close-wontfix":                           true,
		"close.":                                  true,
		"Close, superseded by #1551.":             true,
		"Close this; superseded by #1551":         true,
		"close: duplicate of #12":                 true,
		"Close\nSuperseded by #1551.":             true,
		"Close. Each scenario has its own issue.": true,
		"close this":                              true,
		"Close this loop before retrying":         false,
		"closed, superseded by #1551":             false,
		"Do not close this issue; keep working":   false,
		"No agent work. Leave this issue open for the owner to close.": false,
		"Implement a close button":                                     false,
		"close the database connection on error":                       false,
		"> close this issue":                                           false,
		"keep working\n\n> close this issue":                           false,
	} {
		t.Run(decision, func(t *testing.T) {
			command, ok := parseUnparkCommand("/hive decision " + decision)
			if !ok {
				t.Fatal("decision did not parse")
			}
			if got := command.RequestsIssueClose(); got != want {
				t.Fatalf("RequestsIssueClose() = %v, want %v", got, want)
			}
		})
	}
}

func TestSweepIssueUnparkCloseReplyFailureLeavesIssueUntouched(t *testing.T) {
	s := &unparkFailServer{
		failPath: "/comments", failMethod: http.MethodPost, failStatus: http.StatusForbidden,
		issue:      parkedIssue(31, humanComment(310, "maintainer", "/hive decision Close as superseded.")),
		permission: "write",
	}
	server := newUnparkFailServer(t, s)
	c := newTestClient(t, server, "org", []string{"repo"})
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		LabelDriven:   func(string) bool { return true },
		LabelApproval: laPolicyFn(laPolicy(), true),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Replies != 0 || result.Skipped != 1 || len(result.Unparked) != 0 || len(result.Closed) != 0 {
		t.Fatalf("a failed reply must not be recorded as an action: %+v", result)
	}
	if len(s.added) != 0 || len(s.removed) != 0 {
		t.Fatalf("a failed reply must not mutate labels: added=%v removed=%v", s.added, s.removed)
	}
}
