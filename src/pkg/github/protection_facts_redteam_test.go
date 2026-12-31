package github

import (
	"encoding/json"
	"testing"
)

// S01 red team (merge gates and approval): review.trusted_approval_satisfies
// lets a trusted merger's APPROVED review on the current head stand in for the
// swarm verdict (src/cmd/hive/merge_eligibility.go, trustedApprovalStandsIn),
// and the review it trusts is ProtectionFacts.LatestHumanReview*, which
// reviewStateFromNode fills from the newest review isTrustedHumanReviewAuthor
// accepts. The published corpus pins only the Bot-typename, NONE-association
// shape being excluded (pr_batch_review_state_test.go): every exclusion in
// isTrustedHumanReviewAuthor fires on that one node at once, so the two
// identity checks a User-shaped account with a standing association slips
// past are unpinned —
//
//   - isHiveLogin: the hive's own accounts (project.ai_author and the App
//     bot) can be plain User logins;
//   - getReviewBots().IsBot: classification.review_bots exists precisely
//     because some review bots are not [bot]-shaped.
//
// If either check were lost in a refactor, an approval no person gave would
// become LatestHumanReviewBy, satisfy review.require_approval under
// review.trusted_approval_satisfies, and land a merge no person approved.
// This test pins both exclusions and the benign counterpart: a person's
// approval on the same head still stands in.
func TestReviewStateExcludesHiveAndReviewBotApprovalsFromHumanReview(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var n reviewDecisionNode
	if err := json.Unmarshal([]byte(`{"number":31,"reviewDecision":"APPROVED",
		"latestOpinionatedReviews":{"nodes":[
			{"state":"APPROVED","submittedAt":"2026-12-30T09:00:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"maintainer"}},
			{"state":"APPROVED","submittedAt":"2026-12-30T10:00:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"hive-ai"}},
			{"state":"APPROVED","submittedAt":"2026-12-30T11:00:00Z","authorAssociation":"COLLABORATOR","author":{"__typename":"User","login":"Copilot"}}
		]}}`), &n); err != nil {
		t.Fatal(err)
	}
	st := c.reviewStateFromNode(n)
	if st.latestHumanState != ReviewDecisionApproved || st.latestHumanBy != "maintainer" {
		t.Fatalf("latest human review = %q by %q, want APPROVED by maintainer: the hive's own account (hive-ai) and the configured review bot (Copilot) are User-shaped with standing associations and must not stand in as a person's approval", st.latestHumanState, st.latestHumanBy)
	}
	// The display count keeps every approval; only the human-review fact the
	// merge gate reads is filtered.
	if st.approvals != 3 {
		t.Fatalf("approvals = %d, want 3 (the count is display-only)", st.approvals)
	}
}
