package github

import (
	"encoding/json"
	"strings"
	"testing"
)

// hivecommons/hive#19325: the PR batch fed the review-state cache with only
// reviewDecision, so a PR whose MEMBER reviewer requested changes read as
// "no human review yet". The batch now carries latestOpinionatedReviews and
// derives the same state as the per-repo review query.
func TestGraphQLPRBatchReviewStateCarriesLatestHumanReview(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var n graphQLPRBatchNode
	if err := json.Unmarshal([]byte(`{"number":424,"reviewDecision":"CHANGES_REQUESTED",
		"latestOpinionatedReviews":{"nodes":[
			{"state":"CHANGES_REQUESTED","submittedAt":"2026-11-18T20:25:19Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"nate"}},
			{"state":"APPROVED","submittedAt":"2026-11-18T21:00:00Z","authorAssociation":"NONE","author":{"__typename":"User","login":"stranger"}},
			{"state":"APPROVED","submittedAt":"2026-11-18T22:00:00Z","authorAssociation":"NONE","author":{"__typename":"Bot","login":"hive[bot]"}}
		]},
		"comments":{"totalCount":3},"reviewThreads":{"totalCount":7}}`), &n); err != nil {
		t.Fatal(err)
	}
	c.storeGraphQLPRBatchReview("cncf/techdocs", n)
	states, ok := c.graphQLBatchReviewStates("cncf/techdocs")
	if !ok {
		t.Fatal("batch review states not cached")
	}
	st := states[424]
	if st.decision != ReviewDecisionChangesRequested || st.latestHumanState != ReviewDecisionChangesRequested || st.latestHumanBy != "nate" {
		t.Fatalf("state = %+v, want CHANGES_REQUESTED by nate", st)
	}
	if st.latestHumanAt.IsZero() || st.approvals != 2 || len(st.changesRequestedBy) != 1 || st.comments != 3 || st.reviewThreads != 7 {
		t.Fatalf("state = %+v", st)
	}
}

// GitHub's review decision counts a change request only from someone with
// write access, so the writers' list keeps only OWNER, MEMBER and
// COLLABORATOR reviewers, while changesRequestedBy keeps every one as
// before. The batch cache hands out its own copy of both lists.
func TestReviewStateChangesRequestedByWriters(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var n graphQLPRBatchNode
	if err := json.Unmarshal([]byte(`{"number":7,"reviewDecision":"CHANGES_REQUESTED",
		"latestOpinionatedReviews":{"nodes":[
			{"state":"CHANGES_REQUESTED","submittedAt":"2026-11-30T10:00:00Z","authorAssociation":"COLLABORATOR","author":{"__typename":"User","login":"contrib1"}},
			{"state":"CHANGES_REQUESTED","submittedAt":"2026-11-30T11:00:00Z","authorAssociation":"CONTRIBUTOR","author":{"__typename":"User","login":"outsider1"}},
			{"state":"CHANGES_REQUESTED","submittedAt":"2026-11-30T12:00:00Z","authorAssociation":"member","author":{"__typename":"User","login":"maint2"}},
			{"state":"APPROVED","submittedAt":"2026-11-30T13:00:00Z","authorAssociation":"OWNER","author":{"__typename":"User","login":"maint1"}}
		]}}`), &n); err != nil {
		t.Fatal(err)
	}
	st := c.reviewStateFromNode(n.reviewDecisionNode)
	if got := strings.Join(st.changesRequestedBy, ","); got != "contrib1,outsider1,maint2" {
		t.Fatalf("changesRequestedBy = %q, want every reviewer", got)
	}
	if got := strings.Join(st.changesRequestedByWriters, ","); got != "contrib1,maint2" {
		t.Fatalf("changesRequestedByWriters = %q, want the writers only", got)
	}

	c.storeGraphQLPRBatchReview("acme/widgets", n)
	states, ok := c.graphQLBatchReviewStates("acme/widgets")
	if !ok {
		t.Fatal("batch review states not cached")
	}
	if w := states[7].changesRequestedByWriters; len(w) > 0 {
		w[0] = "changed"
	}
	again, _ := c.graphQLBatchReviewStates("acme/widgets")
	if got := strings.Join(again[7].changesRequestedByWriters, ","); got != "contrib1,maint2" {
		t.Fatalf("cached writers = %q after the caller changed its copy", got)
	}
}
