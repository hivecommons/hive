package github

import (
	"context"
	"io"
	"log/slog"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/reviewgate"
)

// Tests for #20561 (folded into #20562): the review gates read the reviewer
// App login as the hive's own; with no reviewer identity nothing changes.

func reviewerGateClient(t *testing.T, withReviewer bool) *Client {
	t.Helper()
	c := NewClientForTest("http://127.0.0.1:1", "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.SetAppBotLogin(testAuthorLogin)
	if withReviewer {
		c.SetReviewerIdentity(gh.NewClient(nil), testReviewerLogin)
	}
	return c
}

func TestReviewerLoginIsTheHiveInReviewGates(t *testing.T) {
	c := reviewerGateClient(t, true)
	if !c.IsHiveAuthorLogin(testReviewerLogin) {
		t.Error("IsHiveAuthorLogin must match the reviewer App login")
	}
	if !c.isHiveLogin(testReviewerLogin) {
		t.Error("isHiveLogin must match the reviewer App login, so thread-reply counts include its replies")
	}
	if !c.isHiveAccount(&gh.User{Login: gh.Ptr(testReviewerLogin)}) {
		t.Error("isHiveAccount must match the reviewer App login")
	}
	if !isHiveBotLogin(c.hiveBotLogins(), testReviewerLogin) {
		t.Errorf("hiveBotLogins = %v, want the reviewer App login", c.hiveBotLogins())
	}
	if !c.IsHiveAuthorLogin(testAuthorLogin) || !c.isHiveLogin(testAuthorLogin) {
		t.Error("the author App login must still be the hive")
	}
	if c.IsHiveAuthorLogin("someone-else[bot]") || c.isHiveLogin("alice") {
		t.Error("another account must never be the hive")
	}
}

func TestReviewerLoginUnsetChangesNothing(t *testing.T) {
	c := reviewerGateClient(t, false)
	if c.IsHiveAuthorLogin(testReviewerLogin) || c.isHiveLogin(testReviewerLogin) ||
		c.isHiveAccount(&gh.User{Login: gh.Ptr(testReviewerLogin)}) || isHiveBotLogin(c.hiveBotLogins(), testReviewerLogin) {
		t.Fatal("with no reviewer identity the reviewer login must not be the hive")
	}
	if !isHiveBotLogin(c.hiveBotLogins(), testAuthorLogin) {
		t.Fatalf("hiveBotLogins = %v, want the author App login", c.hiveBotLogins())
	}
}

func TestReviewerChangeRequestIsSupersededAsOwn(t *testing.T) {
	prev := openChangeRequestsCheck
	openChangeRequestsCheck = func(context.Context, *gh.Client, string, string, int) ([]reviewgate.Block, error) {
		return []reviewgate.Block{{Reviewer: testReviewerLogin, ReviewID: 3}}, nil
	}
	t.Cleanup(func() { openChangeRequestsCheck = prev })

	opts := changesRequestedGateOptions{supersedesOwn: true}
	with := reviewerGateClient(t, true)
	if err := with.gateChangesRequested(context.Background(), "o/r", 7, ChangesRequestedGateActionApprove, PRAuditPathRelay, opts); err != nil {
		t.Fatalf("reviewer App change request blocked the hive's own approval: %v", err)
	}
	without := reviewerGateClient(t, false)
	if err := without.gateChangesRequested(context.Background(), "o/r", 7, ChangesRequestedGateActionApprove, PRAuditPathRelay, opts); err == nil {
		t.Fatal("with no reviewer identity that login is a stranger, and its change request must block")
	}
}
