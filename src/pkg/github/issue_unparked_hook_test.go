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
