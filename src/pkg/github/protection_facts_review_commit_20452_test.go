package github

import (
	"encoding/json"
	"testing"
)

// hivecommons/hive#20452: the latest trusted human review carries the head
// it was submitted against, so the dashboard can tell an approval at the
// current head from one made before a later push. A bot approval never
// becomes the human review.
func TestReviewStateFromNodeRecordsHumanReviewCommit20452(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")
	var n reviewDecisionNode
	if err := json.Unmarshal([]byte(`{"latestOpinionatedReviews":{"nodes":[
		{"state":"APPROVED","submittedAt":"2026-11-27T02:38:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"owner"},"commit":{"oid":"fb8cd940"}},
		{"state":"APPROVED","submittedAt":"2026-11-28T00:00:00Z","authorAssociation":"NONE","author":{"__typename":"Bot","login":"hive[bot]"},"commit":{"oid":"deadbeef"}}
	]}}`), &n); err != nil {
		t.Fatal(err)
	}
	st := c.reviewStateFromNode(n)
	if st.latestHumanState != ReviewDecisionApproved || st.latestHumanBy != "owner" || st.latestHumanCommit != "fb8cd940" {
		t.Fatalf("state = %+v, want APPROVED by owner at fb8cd940", st)
	}
}

// A plain review comment tells the board a person is reviewing the head it was
// left on; it is no opinion, so it decides nothing. Bots do not count.
func TestReviewStateFromNodeRecordsTheLastHumanReviewOfAnyKind(t *testing.T) {
	var n reviewDecisionNode
	if err := json.Unmarshal([]byte(`{"latestReviews":{"nodes":[
		{"state":"COMMENTED","submittedAt":"2026-12-23T10:00:00Z","authorAssociation":"MEMBER","author":{"__typename":"User","login":"ann"},"commit":{"oid":"abc"}},
		{"state":"COMMENTED","submittedAt":"2026-12-23T11:00:00Z","authorAssociation":"MEMBER","author":{"__typename":"Bot","login":"robot[bot]"},"commit":{"oid":"def"}}
	]}}`), &n); err != nil {
		t.Fatal(err)
	}
	st := (&Client{}).reviewStateFromNode(n)
	if st.lastReviewBy != "ann" || st.lastReviewCommit != "abc" || st.lastReviewAt.IsZero() {
		t.Fatalf("last review = %q on %q", st.lastReviewBy, st.lastReviewCommit)
	}
	if st.latestHumanBy != "" || st.approvals != 0 || len(st.changesRequestedBy) != 0 {
		t.Fatalf("a comment became an opinion: %+v", st)
	}
}
