package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// A superseded PR and its replacement count as one PR (hivecommons/hive#24969).

const (
	chainModelX = "claude-opus-5-5"
	chainModelY = "gpt-6.1-terra"
)

func chainNow() time.Time { return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC) }

// chainPR is an attributed PR in org/repo opened two days before chainNow.
func chainPR(number int, model, author string) ghpkg.PullRequest {
	return ghpkg.PullRequest{
		Repo: "org/repo", Number: number, Author: author,
		HiveAttributed: true, HiveModel: model, HiveBackend: "claude",
		CreatedAt: chainNow().Add(-48 * time.Hour),
	}
}

func chainClosed(pr ghpkg.PullRequest, labels ...string) ghpkg.PullRequest {
	pr.State, pr.ClosedAt, pr.Labels = "closed", chainNow().Add(-24*time.Hour), labels
	return pr
}

func chainMerged(pr ghpkg.PullRequest) ghpkg.PullRequest {
	pr.State, pr.ClosedAt, pr.MergedAt = "closed", chainNow().Add(-time.Hour), chainNow().Add(-time.Hour)
	pr.Rework.FirstPass = true
	return pr
}

func chainSupersedes(pr ghpkg.PullRequest, n int) ghpkg.PullRequest {
	pr.Supersedes = n
	return pr
}

func chainBucket(resp governorPRModelsResponse, model string) (governorPRModelBucket, bool) {
	for _, b := range resp.Buckets {
		if b.Model == modelfamily.Canonical(model) {
			return b, true
		}
	}
	return governorPRModelBucket{}, false
}

func chainRow(s governorPRModelsSummary, model string) (governorPRModelSummaryRow, bool) {
	for _, r := range s.Rows {
		if r.Model == modelfamily.Canonical(model) {
			return r, true
		}
	}
	return governorPRModelSummaryRow{}, false
}

// 1. X opens A; A is closed as superseded; Y opens B with "Supersedes #A";
// B merges. X has one merged, not first-pass PR and a 100% merge rate; Y
// has no merged PR from B.
func TestPRModelsSupersededChainCreditsOriginalOnce(t *testing.T) {
	now := chainNow()
	a := chainClosed(chainPR(1, chainModelX, "alice"), ghpkg.SupersededLabel)
	b := chainSupersedes(chainMerged(chainPR(2, chainModelY, "bob")), 1)
	b.CreatedAt = now.Add(-12 * time.Hour)
	prs, moved := foldGovernorPRModelSupersededChains([]ghpkg.PullRequest{a, b})
	if len(prs) != 1 || prs[0].Number != 1 {
		t.Fatalf("folded = %+v, want only #1 standing for the chain", prs)
	}
	if len(moved) != 1 || moved[0].Number != 1 {
		t.Fatalf("moved = %+v, want #1", moved)
	}
	if want := int((47 * time.Hour) / time.Minute); prs[0].Rework.TimeToMergeMinutes != want {
		t.Fatalf("time to merge = %d min, want %d (from A opening)", prs[0].Rework.TimeToMergeMinutes, want)
	}

	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelCloseReasons(&resp, prs, governorPRModelsSupersededKeys(prs), now)
	applyGovernorPRModelMovedPRs(&resp, moved, now)
	x, ok := chainBucket(resp, chainModelX)
	if !ok || x.Merged != 1 || x.ClosedUnmerged != 0 || x.PRs != 1 {
		t.Fatalf("X bucket = %+v, want 1 PR, 1 merged, 0 closed", x)
	}
	if x.Rework.FirstPassMerged != 0 {
		t.Fatalf("X first pass merged = %d, want 0 (the chain needed rework)", x.Rework.FirstPassMerged)
	}
	if want := (governorPRModelCloseReasons{Moved: 1}); x.ClosedUnmergedReasons != want {
		t.Fatalf("X reasons = %+v, want %+v", x.ClosedUnmergedReasons, want)
	}
	if y, ok := chainBucket(resp, chainModelY); ok && y.Merged != 0 {
		t.Fatalf("Y bucket = %+v, want no merged PR from the replacement", y)
	}

	s := modelOnlySummary(t, prs, now)
	row, ok := chainRow(s, chainModelX)
	if !ok {
		t.Fatalf("no X row in %+v", s.Rows)
	}
	if row.MergedPRs != 1 || row.DecidedPRs != 1 || row.MergeRate == nil || *row.MergeRate != 1 {
		t.Fatalf("X row merged %d decided %d rate %v, want 1, 1, 100%%", row.MergedPRs, row.DecidedPRs, row.MergeRate)
	}
	if row.FirstPassRate == nil || *row.FirstPassRate != 0 {
		t.Fatalf("X first pass rate = %v, want 0", row.FirstPassRate)
	}
	if y, ok := chainRow(s, chainModelY); ok && y.MergedPRs != 0 {
		t.Fatalf("Y row = %+v, want no merged PR", y)
	}

	facts := collectPRModelSummaryFacts(prs, nil, governorPRModelsWindowAll, now)
	if got := facts.rows[prModelSummaryRowKey(modelfamily.Canonical(chainModelX))].contributors; got["alice"] != 1 || got["bob"] != 0 {
		t.Fatalf("X contributors = %v, want the chain credited to alice only", got)
	}
}

// 2. A superseded by B and B closed unmerged too: one closed PR for X.
func TestPRModelsSupersededChainClosedCountsOnce(t *testing.T) {
	now := chainNow()
	a := chainClosed(chainPR(1, chainModelX, "alice"), ghpkg.SupersededLabel)
	b := chainSupersedes(chainClosed(chainPR(2, chainModelY, "bob")), 1)
	prs, moved := foldGovernorPRModelSupersededChains([]ghpkg.PullRequest{a, b})
	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelCloseReasons(&resp, prs, governorPRModelsSupersededKeys(prs), now)
	applyGovernorPRModelMovedPRs(&resp, moved, now)
	x, ok := chainBucket(resp, chainModelX)
	if !ok || x.ClosedUnmerged != 1 || x.PRs != 1 || x.Merged != 0 {
		t.Fatalf("X bucket = %+v, want one closed-unmerged PR", x)
	}
	if want := (governorPRModelCloseReasons{Other: 1, Moved: 1}); x.ClosedUnmergedReasons != want {
		t.Fatalf("X reasons = %+v, want %+v (the chain is closed, not superseded)", x.ClosedUnmergedReasons, want)
	}
	if _, ok := chainBucket(resp, chainModelY); ok {
		t.Fatalf("Y has a bucket %+v, want none: B is counted through the chain", resp.Buckets)
	}
}

// 3. A PR closed for another reason still counts as closed for its model.
func TestPRModelsSupersededChainOtherCloseUnchanged(t *testing.T) {
	now := chainNow()
	a := chainClosed(chainPR(1, chainModelX, "alice"))
	b := chainMerged(chainPR(2, chainModelX, "alice"))
	prs, moved := foldGovernorPRModelSupersededChains([]ghpkg.PullRequest{a, b})
	if len(prs) != 2 || len(moved) != 0 {
		t.Fatalf("folded %d moved %d, want 2 and 0", len(prs), len(moved))
	}
	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelCloseReasons(&resp, prs, governorPRModelsSupersededKeys(prs), now)
	x, _ := chainBucket(resp, chainModelX)
	if x.ClosedUnmerged != 1 || x.Merged != 1 || x.ClosedUnmergedReasons != (governorPRModelCloseReasons{Other: 1}) {
		t.Fatalf("X bucket = %+v, want 1 closed (other) and 1 merged", x)
	}
}

// 4. A → B → C credits C's outcome to A's model once.
func TestPRModelsSupersededChainWalksToLast(t *testing.T) {
	now := chainNow()
	a := chainClosed(chainPR(1, chainModelX, "alice"), ghpkg.SupersededLabel)
	b := chainSupersedes(chainClosed(chainPR(2, chainModelY, "bob"), ghpkg.SupersededLabel), 1)
	c := chainSupersedes(chainMerged(chainPR(3, chainModelY, "carol")), 2)
	prs, moved := foldGovernorPRModelSupersededChains([]ghpkg.PullRequest{c, b, a})
	if len(prs) != 1 || prs[0].Number != 1 || governorPRModelOutcome(prs[0]) != "merged" || prs[0].Rework.FirstPass {
		t.Fatalf("folded = %+v, want #1 merged, not first pass", prs)
	}
	if len(moved) != 2 {
		t.Fatalf("moved = %+v, want #1 and #2", moved)
	}
	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelMovedPRs(&resp, moved, now)
	x, _ := chainBucket(resp, chainModelX)
	if x.PRs != 1 || x.Merged != 1 || x.ClosedUnmerged != 0 || x.ClosedUnmergedReasons.Moved != 1 {
		t.Fatalf("X bucket = %+v, want one merged PR and one moved", x)
	}
	if _, ok := chainBucket(resp, chainModelY); ok {
		t.Fatalf("Y has a bucket %+v, want none", resp.Buckets)
	}
}

// A replacement that is only in the live queue (not counted itself) still
// carries the chain: an open replacement leaves the chain open.
func TestPRModelsSupersededChainLookupOnlyReplacement(t *testing.T) {
	a := chainClosed(chainPR(1, chainModelX, "alice"))
	open := ghpkg.PullRequest{Repo: "org/repo", Number: 5, State: "open", Supersedes: 1}
	prs, moved := foldGovernorPRModelSupersededChains([]ghpkg.PullRequest{a}, []ghpkg.PullRequest{open})
	if len(prs) != 1 || governorPRModelOutcome(prs[0]) != "open" || len(moved) != 1 {
		t.Fatalf("folded = %+v moved = %+v, want #1 open and moved", prs, moved)
	}
}

// A merged or open PR is never folded, and a replacement in another repo
// does not match.
func TestPRModelsSupersededChainOnlyClosedSameRepo(t *testing.T) {
	merged := chainMerged(chainPR(1, chainModelX, "alice"))
	b := chainSupersedes(chainMerged(chainPR(2, chainModelY, "bob")), 1)
	other := chainClosed(chainPR(3, chainModelX, "alice"))
	elsewhere := chainSupersedes(chainMerged(chainPR(4, chainModelY, "bob")), 3)
	elsewhere.Repo = "org/other"
	in := []ghpkg.PullRequest{merged, b, other, elsewhere}
	prs, moved := foldGovernorPRModelSupersededChains(in)
	if len(prs) != len(in) || len(moved) != 0 {
		t.Fatalf("folded %d moved %d, want %d and 0", len(prs), len(moved), len(in))
	}
}
