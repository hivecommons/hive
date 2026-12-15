package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Tests for the operator-run backlog close (hivecommons/hive#23935): only
// still-eligible PRs are listed and closed, the run is recorded as the
// operator's action, and batching keeps new PRs ahead.

func clankerBacklogApproval() ClankerApprovalFunc {
	return func(_ string, login string, _ int64, _ string) (ClankerApproval, error) {
		if login == "maint" {
			return ClankerApproval{Approved: true}, nil
		}
		return ClankerApproval{Reasons: []ClankerReason{ClankerReasonNoAssociation, ClankerReasonNotOnAccountList}}, nil
	}
}

// clankerBacklogHarness builds four labelled-ish PRs: an eligible one, one
// whose author is now approved, one released (no label), and one through the
// relay.
func clankerBacklogHarness(t *testing.T) (*clankerPRHarness, *Client) {
	t.Helper()
	label := "clanker-requested"
	h := newClankerPRHarness(t,
		clankerTestPR{number: 1, login: "stranger", userType: "User", association: "NONE", userID: 1, labels: []string{label}},
		clankerTestPR{number: 2, login: "maint", userType: "User", association: "NONE", userID: 2, labels: []string{label}},
		clankerTestPR{number: 3, login: "released", userType: "User", association: "NONE", userID: 3},
		clankerTestPR{number: 4, login: "relay", userType: "User", association: "NONE", userID: 4, labels: []string{label}},
	)
	// PR 1 already carries the park notice (the policy parked it earlier).
	h.comments[1] = []clankerTestComment{{login: clankerTestAppBot, body: ClankerRequestedNoticeMarker + "\n\nparked"}}
	c := clankerCloseTestClient(t, h, config.ClankerPolicy{Action: config.ClankerActionClose, Label: label}, clankerBacklogApproval(), nil)
	c.SetRelayPR(func(_ string, _ int, login string) bool { return login == "relay" })
	return h, c
}

func TestClankerBacklog_ListsOnlyEligible(t *testing.T) {
	_, c := clankerBacklogHarness(t)
	items, err := c.ListClankerBacklog(context.Background(), "o/r")
	if err != nil {
		t.Fatalf("list backlog: %v", err)
	}
	if len(items) != 1 || items[0].Number != 1 {
		t.Fatalf("backlog = %+v, want only PR 1", items)
	}
}

func TestClankerBacklog_ClosesEligibleWithOneMoreNotice(t *testing.T) {
	h, c := clankerBacklogHarness(t)
	items, err := c.ListClankerBacklog(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	numbers := make([]int, 0, len(items))
	for _, it := range items {
		numbers = append(numbers, it.Number)
	}
	c.QueueClankerBacklog("o/r", numbers, "operator")
	c.processClankerBacklog(context.Background(), "o/r", newClankerRequestedBudget())

	if !h.isClosed(1) {
		t.Fatal("eligible PR was not closed by the backlog")
	}
	if h.commentCount(1) != 2 {
		t.Fatalf("PR 1 comments = %d, want the park notice plus exactly one close notice", h.commentCount(1))
	}
	for _, n := range []int{2, 3, 4} {
		if h.isClosed(n) {
			t.Fatalf("PR %d was closed; only the eligible PR may be", n)
		}
	}
}

func TestClankerBacklog_NotOfferedOutsideParkAndClose(t *testing.T) {
	h := newClankerPRHarness(t, clankerTestPR{number: 1, login: "stranger", userType: "User", association: "NONE", userID: 1, labels: []string{"clanker-requested"}})
	for _, action := range []config.ClankerAction{config.ClankerActionReport, config.ClankerActionOff} {
		c := clankerCloseTestClient(t, h, config.ClankerPolicy{Action: action, Label: "clanker-requested"}, clankerBacklogApproval(), nil)
		if _, err := c.ListClankerBacklog(context.Background(), "o/r"); err == nil {
			t.Fatalf("action %q offered the backlog; only park and close may", action)
		}
	}
}

func TestClankerBacklogFingerprintIsOrderStable(t *testing.T) {
	a := []ClankerBacklogItem{{Number: 3}, {Number: 1}, {Number: 2}}
	b := []ClankerBacklogItem{{Number: 1}, {Number: 2}, {Number: 3}}
	if ClankerBacklogFingerprint(a) != ClankerBacklogFingerprint(b) {
		t.Fatal("fingerprint depends on list order")
	}
	c := []ClankerBacklogItem{{Number: 1}, {Number: 2}}
	if ClankerBacklogFingerprint(a) == ClankerBacklogFingerprint(c) {
		t.Fatal("fingerprint did not change when a PR was removed")
	}
}
