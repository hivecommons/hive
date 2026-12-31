package github

import (
	"context"
	"testing"
	"time"
)

func recordUnparkedHook(t *testing.T) *[]IssueUnparkEvent {
	t.Helper()
	var got []IssueUnparkEvent
	SetIssueUnparkedHook(func(event IssueUnparkEvent, at time.Time) {
		if at.IsZero() {
			t.Error("hook called with a zero time")
		}
		got = append(got, event)
	})
	t.Cleanup(func() { SetIssueUnparkedHook(nil) })
	return &got
}

func TestSweepIssueUnparkCommandsNotifiesUnparkedHook(t *testing.T) {
	got := recordUnparkedHook(t)
	issues := []unparkWireIssue{parkedIssue(8, humanComment(21, "maintainer", "/hive decision keep 10 stable tags"))}
	server, _ := newUnparkServer(t, "org", "repo", issues, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	audited := 0
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		Audit: func(IssueUnparkEvent) { audited++ },
	}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(*got) != 1 || (*got)[0].Number != 8 || audited != 1 {
		t.Fatalf("hook events = %+v, audited = %d, want one of each for issue 8", *got, audited)
	}
}

// A close the sweep performed on a person's word reports to ClosedAudit, not
// Audit, so the close paths need the same chained hook: the event names the
// command it answered and must reach the un-parked hook with it, or the
// adjudicator's track record counts the close as nobody's decision
// (hivecommons/hive#28820).
func TestSweepIssueUnparkCommandsNotifiesUnparkedHookForClose(t *testing.T) {
	got := recordUnparkedHook(t)
	issue := parkedIssue(459, humanComment(41, "maintainer", "/fixed admin change made"))
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: NeedsDecisionStageLabel}}
	server, _ := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	audited := 0
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		ClosedAudit: func(IssueUnparkEvent) { audited++ },
	}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("hook events = %+v, want one for issue 459", *got)
	}
	event := (*got)[0]
	if event.Number != 459 || event.Actor != "maintainer" || event.Command != "fixed" {
		t.Fatalf("hook event = %+v, want maintainer's /fixed on issue 459", event)
	}
	if audited != 1 {
		t.Fatalf("closed audit fired %d times, want once", audited)
	}
}

// `/hive close` on a pull request stands on merger trust and reports to
// ClosedAudit too; its event must carry the command so the hook counts the
// close as that person's decision (hivecommons/hive#28820).
func TestSweepIssueUnparkCommandsNotifiesUnparkedHookForPRClose(t *testing.T) {
	got := recordUnparkedHook(t)
	pr := hiveParkedPR(humanComment(4244, "clubanderson", "/hive close superseded by #13000"))
	c, _ := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
	audited := 0
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		TrustedMerger: trustedMergerSet("clubanderson"),
		ClosedAudit:   func(IssueUnparkEvent) { audited++ },
	}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("hook events = %+v, want one for PR %d", *got, liveDecisionPR)
	}
	event := (*got)[0]
	if event.Number != liveDecisionPR || event.Actor != "clubanderson" || event.Command != "close" {
		t.Fatalf("hook event = %+v, want clubanderson's /hive close on PR %d", event, liveDecisionPR)
	}
	if audited != 1 {
		t.Fatalf("closed audit fired %d times, want once", audited)
	}
}

func TestRecordOperatorIssueDecisionNotifiesUnparkedHook(t *testing.T) {
	got := recordUnparkedHook(t)
	server, _ := newUnparkServer(t, "org", "repo", []unparkWireIssue{parkedIssue(8)}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.RecordOperatorIssueDecision(context.Background(), "org/repo", 8, "maintainer", "keep 10 stable tags"); err != nil {
		t.Fatalf("decision: %v", err)
	}
	if len(*got) != 1 || (*got)[0].Number != 8 || (*got)[0].Repo != "org/repo" {
		t.Fatalf("hook events = %+v, want one for org/repo#8", *got)
	}
}
