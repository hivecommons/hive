package github

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// hivecommons/hive#25980: on 2026-12-21 the owner typed directions in the
// dashboard on three issues that carried no parking label; each was answered
// "issue is not waiting on a decision" and booked as a no-op. A direction on
// an open issue that is not parked is now recorded: `approved-direction`
// applied, one reply the enumeration reads back as the standing direction,
// and no label taken off.
func TestRecordOperatorIssueDirectionAppliesOnAnUnparkedIssue(t *testing.T) {
	plain := parkedIssue(160)
	plain.Labels = []wireLabel{{Name: "roadmap"}}
	acked := parkedIssue(148)
	acked.Labels = []wireLabel{{Name: "roadmap"}, {Name: HumanAckLabel}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{plain, acked}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})

	event, err := c.RecordOperatorIssueDirection(context.Background(), "org/repo", 160, " owner ", "  ship the follow-ups in one PR ")
	if err != nil {
		t.Fatalf("direction: %v", err)
	}
	if event.Repo != "org/repo" || event.Number != 160 || event.Actor != "owner" || event.Decision != "ship the follow-ups in one PR" {
		t.Fatalf("event = %+v", event)
	}
	if got := strings.Join(rec.added[160], ","); got != HumanAckLabel {
		t.Fatalf("added = %q, want only %s", got, HumanAckLabel)
	}
	if len(rec.removed[160]) != 0 {
		t.Fatalf("no label may come off an issue that was not parked, removed %v", rec.removed[160])
	}
	if len(rec.posted[160]) != 1 {
		t.Fatalf("want exactly one reply, got %v", rec.posted[160])
	}
	reply := rec.posted[160][0]
	// The enumeration reads the standing direction from this reply.
	if got := extractUnparkAcceptedDecision(reply); got != "ship the follow-ups in one PR" {
		t.Fatalf("the reply does not read back as the standing direction: %q from\n%s", got, reply)
	}
	for _, want := range []string{unparkReplyMarkerPrefix + "0 -->", "Direction recorded from @owner", "was not parked", "hive dashboard"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}

	// An issue already wearing the label gets the reply and no second label.
	if _, err := c.RecordOperatorIssueDirection(context.Background(), "org/repo", 148, "owner", "do the smaller half first"); err != nil {
		t.Fatalf("direction on an acknowledged issue: %v", err)
	}
	if len(rec.added[148]) != 0 || len(rec.posted[148]) != 1 {
		t.Fatalf("acknowledged issue: added=%v posted=%v, want no label write and one reply", rec.added[148], rec.posted[148])
	}
}

// Every refusal names its reason and writes nothing: the dashboard shows the
// reason to the person who typed the direction.
func TestRecordOperatorIssueDirectionRefusalsWriteNothing(t *testing.T) {
	held := parkedIssue(1)
	held.Labels = []wireLabel{{Name: "roadmap"}, {Name: "hold"}}
	closed := parkedIssue(2)
	closed.Labels = []wireLabel{{Name: "roadmap"}}
	closed.State = "closed"
	parked := parkedIssue(3)
	pr := parkedIssue(4)
	pr.Labels = []wireLabel{{Name: "roadmap"}}
	pr.PullRequest = &unparkWirePRLink{URL: "https://api.example.test/pulls/4"}
	open := parkedIssue(5)
	open.Labels = []wireLabel{{Name: "roadmap"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{held, closed, parked, pr, open}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})
	ctx := context.Background()

	_, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 1, "owner", "do it")
	var heldErr *DirectionHeldError
	if !errors.As(err, &heldErr) || heldErr.Label != "hold" || !strings.Contains(err.Error(), "hold") {
		t.Fatalf("held issue: err = %v, want a DirectionHeldError naming the hold label", err)
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 2, "owner", "do it"); !errors.Is(err, ErrDirectionIssueClosed) {
		t.Fatalf("closed issue: err = %v, want ErrDirectionIssueClosed", err)
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 3, "owner", "do it"); !errors.Is(err, ErrIssueParked) {
		t.Fatalf("parked issue: err = %v, want ErrIssueParked (the park's own path answers it)", err)
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 4, "owner", "do it"); !errors.Is(err, ErrDecisionTargetIsPR) {
		t.Fatalf("pull request: err = %v, want ErrDecisionTargetIsPR", err)
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 5, " ", "do it"); err == nil {
		t.Fatal("blank actor must be refused")
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 5, "owner", "  "); err == nil {
		t.Fatal("blank direction must be refused")
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "org/repo", 0, "owner", "do it"); err == nil {
		t.Fatal("a missing issue number must be refused")
	}
	if _, err := c.RecordOperatorIssueDirection(ctx, "/", 5, "owner", "do it"); err == nil {
		t.Fatal("an invalid repository must be refused")
	}
	var nilClient *Client
	if _, err := nilClient.RecordOperatorIssueDirection(ctx, "org/repo", 5, "owner", "do it"); !errors.Is(err, ErrNoGitHubClient) {
		t.Fatalf("nil client: err = %v, want ErrNoGitHubClient", err)
	}
	for n := 1; n <= 5; n++ {
		if len(rec.added[n])+len(rec.removed[n])+len(rec.posted[n]) != 0 {
			t.Fatalf("#%d: a refused direction must write nothing, got added=%v removed=%v posted=%v", n, rec.added[n], rec.removed[n], rec.posted[n])
		}
	}
}

func TestRenderOperatorDirectionReplyCarriesFilterNote(t *testing.T) {
	plain := renderOperatorDirectionReply("owner", "do it", "")
	noted := renderOperatorDirectionReply("owner", "do it", "FILTER NOTE")
	if strings.Contains(plain, "FILTER NOTE") || !strings.Contains(noted, "FILTER NOTE") {
		t.Fatalf("the filter note must appear exactly when given:\n%s\n---\n%s", plain, noted)
	}
	if !strings.HasSuffix(noted, "_Recorded from the hive dashboard._") {
		t.Fatalf("the dashboard attribution closes the reply:\n%s", noted)
	}
}
