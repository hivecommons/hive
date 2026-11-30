package github

import (
	"encoding/json"
	"testing"
)

// hivecommons/hive#20452: the latest trusted human review carries the head
// it was submitted against, so the dashboard can tell an approval at the
// current head from one made before a later push. A bot approval never
// becomes the human review.
func TestApplyOpinionatedReviewsRecordsHumanReviewCommit20452(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var nodes []opinionatedReviewNode
	if err := json.Unmarshal([]byte(`[
		{"state":"APPROVED","submittedAt":"2026-11-27T02:38:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"owner"},"commit":{"oid":"fb8cd940"}},
		{"state":"APPROVED","submittedAt":"2026-11-28T00:00:00Z","authorAssociation":"NONE","author":{"__typename":"Bot","login":"hive[bot]"},"commit":{"oid":"deadbeef"}}
	]`), &nodes); err != nil {
		t.Fatal(err)
	}
	var st prReviewState
	c.applyOpinionatedReviews(&st, nodes)
	if st.latestHumanState != ReviewDecisionApproved || st.latestHumanBy != "owner" || st.latestHumanCommit != "fb8cd940" {
		t.Fatalf("state = %+v, want APPROVED by owner at fb8cd940", st)
	}
}
