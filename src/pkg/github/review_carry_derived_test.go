package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// The carry across the hive's own derived-conflict merge
// (hivecommons/hive#28957): an approving verdict moves onto the new head
// only when GitHub reports back exactly the merge the hive produced — a
// two-parent merge of the old head and the base tip with the resolver's
// tree. Anything else (a different tree, a moved branch, a non-merge, a
// failed read, or no prior approve) carries nothing, so review is asked for
// again.

const (
	derivedCarryOldHead = "1111111111111111111111111111111111111111"
	derivedCarryNewHead = "2222222222222222222222222222222222222222"
	derivedCarryBaseTip = "3333333333333333333333333333333333333333"
	derivedCarryTree    = "4444444444444444444444444444444444444444"
)

// derivedCarryCommit is the git-commit shape the Git Data API returns.
func derivedCarryCommit(sha, tree string, parents ...string) map[string]any {
	ps := make([]map[string]string, 0, len(parents))
	for _, p := range parents {
		ps = append(ps, map[string]string{"sha": p})
	}
	return map[string]any{"sha": sha, "tree": map[string]string{"sha": tree}, "parents": ps}
}

// derivedCarryServer serves one commit lookup at want.
func derivedCarryServer(t *testing.T, want map[string]any, fail bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/git/commits/"+derivedCarryNewHead {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
			return
		}
		if fail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(want)
	}))
}

func TestCarryApprovedReviewAcrossDerivedConflictMerge(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	merge := derivedCarryCommit(derivedCarryNewHead, derivedCarryTree, derivedCarryOldHead, derivedCarryBaseTip)
	otherTree := derivedCarryCommit(derivedCarryNewHead, "5555555555555555555555555555555555555555", derivedCarryOldHead, derivedCarryBaseTip)
	wrongParents := derivedCarryCommit(derivedCarryNewHead, derivedCarryTree, derivedCarryOldHead, "6666666666666666666666666666666666666666")
	nonMerge := derivedCarryCommit(derivedCarryNewHead, derivedCarryTree, derivedCarryOldHead)

	cases := []struct {
		name      string
		commit    map[string]any
		fail      bool
		verdict   review.Verdict
		mergeElig bool
		wantCarry bool
	}{
		{"the reproduced merge carries", merge, false, review.VerdictApprove, true, true},
		{"a different tree does not carry", otherTree, false, review.VerdictApprove, true, false},
		{"other parents do not carry", wrongParents, false, review.VerdictApprove, true, false},
		{"a non-merge does not carry", nonMerge, false, review.VerdictApprove, true, false},
		{"a failed read does not carry", nil, true, review.VerdictApprove, true, false},
		{"a non-approving verdict does not carry", merge, false, review.VerdictChangesRequested, true, false},
		{"a non-merge-eligible approve does not carry", merge, false, review.VerdictApprove, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := derivedCarryServer(t, tc.commit, tc.fail)
			defer srv.Close()
			c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
			path := filepath.Join(t.TempDir(), "review-verdicts.json")
			carryArtifact(t, path, derivedCarryOldHead, tc.verdict, tc.mergeElig)

			agg, carried, err := c.CarryApprovedReviewAcrossDerivedConflictMerge(context.Background(), "acme", "widget", 7,
				derivedCarryOldHead, derivedCarryNewHead, derivedCarryBaseTip, derivedCarryTree, path, now)
			if err != nil {
				t.Fatalf("err = %v, want none", err)
			}
			if carried != tc.wantCarry {
				t.Fatalf("carried = %v, want %v", carried, tc.wantCarry)
			}
			if !tc.wantCarry {
				if _, ok := mustLoadArtifact(t, path).AggregateFor("acme/widget", 7, derivedCarryNewHead); ok {
					t.Fatalf("a non-carry recorded a verdict on the new head")
				}
				return
			}
			if agg.HeadSHA != derivedCarryNewHead || agg.Delta == nil || !agg.Delta.DerivedConflictMerge || agg.Delta.CleanBaseMerge {
				t.Fatalf("aggregate = %+v, want a derived-conflict carry", agg)
			}
			got, ok := mustLoadArtifact(t, path).AggregateFor("acme/widget", 7, derivedCarryNewHead)
			if !ok || got.Verdict != review.VerdictApprove || got.Delta == nil || !got.Delta.DerivedConflictMerge {
				t.Fatalf("recorded aggregate = %+v, want the carried approve at the merged head", got)
			}
			if !headHasApprovingVerdictAt(path, "acme/widget", 7, derivedCarryNewHead) {
				t.Fatalf("the merged head does not read as approved")
			}
		})
	}
}

// A missing prior verdict, and a blank input, carry nothing without error.
func TestCarryApprovedReviewAcrossDerivedConflictMerge_NoPriorVerdict(t *testing.T) {
	srv := derivedCarryServer(t, derivedCarryCommit(derivedCarryNewHead, derivedCarryTree, derivedCarryOldHead, derivedCarryBaseTip), false)
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	if _, carried, err := c.CarryApprovedReviewAcrossDerivedConflictMerge(context.Background(), "acme", "widget", 7,
		derivedCarryOldHead, derivedCarryNewHead, derivedCarryBaseTip, derivedCarryTree, path, time.Time{}); err != nil || carried {
		t.Fatalf("carried = %v, err = %v; want no carry without a prior verdict", carried, err)
	}
	if _, carried, err := c.CarryApprovedReviewAcrossDerivedConflictMerge(context.Background(), "acme", "widget", 7,
		"", derivedCarryNewHead, derivedCarryBaseTip, derivedCarryTree, path, time.Time{}); err != nil || carried {
		t.Fatalf("carried = %v, err = %v; want no carry for a blank head", carried, err)
	}
}
