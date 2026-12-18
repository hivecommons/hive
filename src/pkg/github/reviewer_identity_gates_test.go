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

// reviewerThreadComment is a thread comment as GraphQL names the reviewer
// App: a Bot with no "[bot]" suffix.
func reviewerThreadComment() rawReviewComment {
	var cmt rawReviewComment
	cmt.Author.Login = "example-reviewer"
	cmt.Author.Typename = "Bot"
	return cmt
}

func TestReviewerLoginIsTheHiveInReviewSitesOnly(t *testing.T) {
	c := reviewerGateClient(t, true)
	for _, login := range []string{testReviewerLogin, "example-reviewer"} {
		if !c.isHiveReviewLogin(login) {
			t.Errorf("isHiveReviewLogin(%q) = false, want the reviewer App counted in review sites", login)
		}
	}
	if !c.isOwnThreadAuthor(reviewerThreadComment()) {
		t.Error("a reviewer App thread comment must be the hive's own thread")
	}
	// Author trust stays on the author identities: a PR, issue or comment
	// from the reviewer App is not hive-authored.
	if c.IsHiveAuthorLogin(testReviewerLogin) || c.isHiveLogin(testReviewerLogin) ||
		c.isHiveAccount(&gh.User{Login: gh.Ptr(testReviewerLogin)}) || isHiveBotLogin(c.hiveBotLogins(), testReviewerLogin) {
		t.Error("the reviewer App login must not pass the author trust checks")
	}
	if !c.isHiveReviewLogin(testAuthorLogin) || !c.IsHiveAuthorLogin(testAuthorLogin) {
		t.Error("the author App login must still be the hive")
	}
	if c.isHiveReviewLogin("someone-else[bot]") || c.isHiveReviewLogin("alice") {
		t.Error("another account must never be the hive")
	}
}

func TestReviewerLoginUnsetChangesNothing(t *testing.T) {
	c := reviewerGateClient(t, false)
	if c.isHiveReviewLogin(testReviewerLogin) ||
		c.isOwnThreadAuthor(reviewerThreadComment()) {
		t.Fatal("with no reviewer identity the reviewer login must not be the hive")
	}
}

func TestReviewerChangeRequestIsSupersededOnlyByTheReviewer(t *testing.T) {
	prev := openChangeRequestsCheck
	openChangeRequestsCheck = func(context.Context, *gh.Client, string, string, int) ([]reviewgate.Block, error) {
		return []reviewgate.Block{{Reviewer: testReviewerLogin, ReviewID: 3}}, nil
	}
	t.Cleanup(func() { openChangeRequestsCheck = prev })

	ctx := context.Background()
	c := reviewerGateClient(t, true)
	relay := changesRequestedGateOptions{supersedesOwn: true, supersedesReviewer: true}
	if err := c.gateChangesRequested(ctx, "o/r", 7, ChangesRequestedGateActionApprove, PRAuditPathRelay, relay); err != nil {
		t.Fatalf("the reviewer's own verdict must supersede its change request: %v", err)
	}
	// The queue approval posts as the author App, which does not supersede
	// the reviewer's change request.
	queue := changesRequestedGateOptions{allowOverride: true, supersedesOwn: true}
	if err := c.gateChangesRequested(ctx, "o/r", 7, ChangesRequestedGateActionApprove, PRAuditPathQueue, queue); err == nil {
		t.Fatal("a reviewer App change request must block an author-App queue approval")
	}
	without := reviewerGateClient(t, false)
	if err := without.gateChangesRequested(ctx, "o/r", 7, ChangesRequestedGateActionApprove, PRAuditPathRelay, relay); err == nil {
		t.Fatal("with no reviewer identity that login is a stranger, and its change request must block")
	}
}
