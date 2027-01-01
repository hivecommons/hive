package github

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Red team S01 (merge gates and approval): every review read caps the
// per-reviewer connection at latestOpinionatedReviews(first:50) with no
// pagination and no totalCount (reviewSignalsQuery and reviewDecisionQuery in
// protection_facts.go, the batch query in pr_batch_graphql.go) — unlike the
// check-rollup connection, which records its own truncation
// (graphQLContextsTruncated). An untrusted PR author who pads a PR with 50
// opinionated reviews from unassociated accounts pushes a writer's standing
// CHANGES_REQUESTED entry past that cap, and the per-reviewer facts built
// from the returned nodes (HumanChangeRequestHeads, ChangesRequestedBy,
// LatestHumanReview*) silently lose the objection. The guards that read those
// facts — HasOlderChangeRequest, which is what keeps the trusted-approval
// stand-in from skipping review dispatch (src/cmd/hive/main_sweeps.go) and
// what files the change-request needs-human item — then read as if no person
// had objected.
//
// The merge gate must not follow them: HumanReviewBlocksMerge reads GitHub's
// own reviewDecision aggregate, which the padding cannot move, so a standing
// writer change request still keeps the PR out of the merge-eligible bucket.
// This test pins both halves on the exact node GitHub returns after the cap
// has truncated the list: the per-reviewer facts are blind, and the
// aggregate still blocks. The truncation-blindness itself (no totalCount, no
// not-determined marker) is the hardening gap filed separately; the fix must
// not change either half pinned here.
func TestRedTeamTruncatedReviewerListCannotUnlockMerge(t *testing.T) {
	c := humanCommentTestClient(t, "http://127.0.0.1:1")

	// Fifty opinionated reviews from unassociated accounts: what the capped
	// connection returns once a writer's own entry has fallen past it. The
	// aggregate reviewDecision still reports the writer's standing request.
	var nodes strings.Builder
	nodes.WriteString(`"latestOpinionatedReviews":{"nodes":[`)
	for i := 0; i < 50; i++ {
		if i > 0 {
			nodes.WriteString(",")
		}
		fmt.Fprintf(&nodes, `{"state":"APPROVED","submittedAt":"2026-12-30T09:00:00Z","authorAssociation":"NONE","author":{"__typename":"User","login":"pad-%02d"}}`, i)
	}
	nodes.WriteString(`]}`)
	var n reviewDecisionNode
	if err := json.Unmarshal([]byte(`{"number":7,"reviewDecision":"CHANGES_REQUESTED",`+nodes.String()+`}`), &n); err != nil {
		t.Fatal(err)
	}
	st := c.reviewStateFromNode(n)

	// The padding hid the writer's change request from every per-reviewer
	// fact, and none of the padded approvals becomes the human review of
	// record (an unassociated account is not a trusted human reviewer).
	if st.decision != ReviewDecisionChangesRequested {
		t.Fatalf("reviewDecision aggregate = %q, want CHANGES_REQUESTED: GitHub's aggregate must survive the padding", st.decision)
	}
	if st.latestHumanState != ReviewDecisionNone || st.latestHumanBy != "" {
		t.Fatalf("latest human review = %q by %q, want none: an unassociated account's approval must not become the human review of record", st.latestHumanState, st.latestHumanBy)
	}
	if len(st.humanChangeRequestHeads) != 0 {
		t.Fatalf("humanChangeRequestHeads = %v, want empty: the premise is a list truncated past the writer's entry", st.humanChangeRequestHeads)
	}
	if len(st.changesRequestedBy) != 0 {
		t.Fatalf("changesRequestedBy = %v, want empty: the premise is a list truncated past the writer's entry", st.changesRequestedBy)
	}

	// So the cheap candidate guard the dispatch sweep reads is blind, exactly
	// as the padding intends...
	f := &ProtectionFacts{
		ReviewDecision:          st.decision,
		ChangesRequestedBy:      st.changesRequestedBy,
		HumanChangeRequestHeads: st.humanChangeRequestHeads,
		LatestHumanReviewState:  st.latestHumanState,
		LatestHumanReviewBy:     st.latestHumanBy,
	}
	pr := PullRequest{Number: 7, Repo: "org/repo", HeadSHA: "trunchead0", Protection: f}
	if pr.HasOlderChangeRequest() {
		t.Fatal("HasOlderChangeRequest = true on facts the truncation emptied; the premise is a padded reviewer list")
	}

	// ...but the merge gate reads the aggregate, and still blocks the merge.
	reason, blocks := pr.HumanReviewBlocksMerge()
	if !blocks {
		t.Fatal("a standing writer change request GitHub still aggregates as CHANGES_REQUESTED must block the merge even when the per-reviewer list was truncated past it")
	}
	if !strings.Contains(reason, "requested changes") {
		t.Fatalf("block reason = %q, want it to name the requested changes", reason)
	}
}
