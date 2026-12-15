package github

import (
	"context"
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Tests for the clanker-requested webhook event path and its review gate
// (hivecommons/hive#23935): a delivery decides without a poll, and review
// work is held only while a close repository's decision is pending.

func TestClanker_EventPathClosesWithoutPoll(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(11))
	c.EvaluateClankerRequestedPR(context.Background(), "o/r", 11, ClankerEventOpened, "stranger")
	if !h.isClosed(11) {
		t.Fatal("PR opened via a delivery was not closed without a poll")
	}
	if h.commentCount(11) != 1 {
		t.Fatalf("close notices = %d, want exactly one", h.commentCount(11))
	}
}

func TestClanker_EventPathIgnoresParkRepository(t *testing.T) {
	h := newClankerPRHarness(t, clankerStrangerPR(12))
	c := clankerCloseTestClient(t, h, config.ClankerPolicy{Action: config.ClankerActionPark, Label: "clanker-requested"}, clankerUnapproved(), nil)
	c.EvaluateClankerRequestedPR(context.Background(), "o/r", 12, ClankerEventOpened, "stranger")
	if h.called("post-comment") != 0 {
		t.Fatal("a park repository acted on a webhook delivery instead of leaving it to the poll")
	}
}

func TestClanker_ReviewHoldWhileDecisionPending(t *testing.T) {
	_, c, _ := clankerCloseScenario(t, clankerStrangerPR(13))
	// An approval check that cannot complete leaves the PR held from review.
	c.SetClankerApproval(func(string, string, int64, string) (ClankerApproval, error) {
		return ClankerApproval{}, errors.New("registry unavailable")
	})
	c.EvaluateClankerRequestedPR(context.Background(), "o/r", 13, ClankerEventOpened, "stranger")
	if !c.ClankerRequestedBlocksReview("o/r", 13, nil) {
		t.Fatal("a PR whose decision deferred was not held from review")
	}
	// The check completes and the author is approved: review is allowed again.
	c.SetClankerApproval(clankerApprovedBy())
	c.EvaluateClankerRequestedPR(context.Background(), "o/r", 13, ClankerEventOpened, "stranger")
	if c.ClankerRequestedBlocksReview("o/r", 13, nil) {
		t.Fatal("an approved PR stayed held from review")
	}
}

func TestClanker_ReviewGateOnlyBlocksClose(t *testing.T) {
	h := newClankerPRHarness(t, clankerStrangerPR(14))
	labels := []string{"clanker-requested"}
	for _, action := range []config.ClankerAction{config.ClankerActionPark, config.ClankerActionReport, config.ClankerActionOff} {
		c := clankerCloseTestClient(t, h, config.ClankerPolicy{Action: action, Label: "clanker-requested"}, clankerUnapproved(), nil)
		if c.ClankerRequestedBlocksReview("o/r", 14, labels) {
			t.Fatalf("action %q blocked review; only close may", action)
		}
	}
}
