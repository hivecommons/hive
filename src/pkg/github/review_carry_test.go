package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A head that moved only through clean merges of the base carries the review;
// any other commit, a merge with conflict resolution, or a rewritten history
// does not. The invariant: fromHead is a PR commit, and every commit toHead
// adds over it is a two-parent merge of a non-PR base commit whose patch-id
// comparison proves the PR's own patch did not move.
func TestReviewCarriedAcrossCommits(t *testing.T) {
	clean := allClean13086
	dirty := func(string, string, string) bool { return false }

	// a: the reviewed PR commit; m1/m2: `Merge branch 'base'` updates whose
	// second parent is on the base branch; b: a further PR change; a2: a
	// rebased/squashed rewrite of a.
	a := prCommit13086("a", "base0")
	m1 := prCommit13086("m1", "a", "base1")
	m2 := prCommit13086("m2", "m1", "base2")
	b := prCommit13086("b", "a")
	mb := prCommit13086("mb", "b", "base1")
	a2 := prCommit13086("a2", "base1")
	// The second parent is itself a PR commit: not a base merge.
	secondPRParent := prCommit13086("m3", "a", "b")

	for _, tc := range []struct {
		name    string
		commits []*gh.RepositoryCommit
		from    string
		to      string
		clean   cleanMergeFunc
		want    bool
	}{
		{"one clean base merge carries", []*gh.RepositoryCommit{a, m1}, "a", "m1", clean, true},
		{"several clean base merges carry", []*gh.RepositoryCommit{a, m1, m2}, "a", "m2", clean, true},
		{"conflict resolution does not carry", []*gh.RepositoryCommit{a, m1}, "a", "m1", dirty, false},
		{"an unknown cleanliness does not carry", []*gh.RepositoryCommit{a, m1}, "a", "m1", nil, false},
		{"an extra non-merge commit does not carry", []*gh.RepositoryCommit{a, b, mb}, "a", "mb", clean, false},
		{"a rebase or squash does not carry", []*gh.RepositoryCommit{a2, m1}, "a", "m1", clean, false},
		{"a merge whose second parent is a PR commit does not carry", []*gh.RepositoryCommit{a, b, secondPRParent}, "a", "m3", clean, false},
		{"the same head is not a move", []*gh.RepositoryCommit{a, m1}, "a", "a", clean, false},
		{"a head the commits do not hold does not carry", []*gh.RepositoryCommit{a, m1}, "zz", "m1", clean, false},
		{"a head no commit reaches does not carry", []*gh.RepositoryCommit{a, m1}, "m1", "zz", clean, false},
	} {
		if got := reviewCarriedAcrossCommits(tc.commits, tc.from, tc.to, tc.clean); got != tc.want {
			t.Errorf("%s: reviewCarriedAcrossCommits = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func carryCommit(sha string, parents ...string) map[string]any {
	c := map[string]any{"sha": sha}
	var ps []map[string]string
	for _, p := range parents {
		ps = append(ps, map[string]string{"sha": p})
	}
	c["parents"] = ps
	return c
}

func carryFiles(patch string) map[string]any {
	return map[string]any{"files": []map[string]any{{
		"filename": "main.go", "status": "modified", "patch": patch,
	}}}
}

// carryReviewedPatch is the PR's patch at the reviewed head. The merge compare
// returns mergePatch, so a clean merge returns it too while a merge that
// resolved a conflict returns something different.
const carryReviewedPatch = "@@ -1,2 +1,2 @@\n-old\n+new"

// carryServer serves the PR's commit list and the two compares cleanMerge
// reads: baseParent...prParent (the reviewed head's patch) and
// baseParent...merge (mergePatch).
func carryServer(t *testing.T, commits []map[string]any, mergePatch string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/widget/pulls/7/commits":
			_ = json.NewEncoder(w).Encode(commits)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widget/compare/"):
			patch := carryReviewedPatch
			if strings.Contains(r.URL.Path, "..."+carryMergedHead) {
				patch = mergePatch
			}
			_ = json.NewEncoder(w).Encode(carryFiles(patch))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
}

func carryArtifact(t *testing.T, path, head string, verdict review.Verdict, mergeEligible bool) {
	t.Helper()
	agg := review.Aggregate{Repo: "acme/widget", Number: 7, HeadSHA: head, Verdict: verdict, MergeEligible: mergeEligible,
		Perspectives: map[review.Perspective]review.Verdict{review.Perspective("code"): verdict},
		RecordedAt:   time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)}
	if err := review.WriteArtifact(path, review.Artifact{Items: []review.Aggregate{agg}}); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
}

const (
	carryReviewedHead = "0f27d51900000000000000000000000000000000"
	carryMergedHead   = "f662a19b00000000000000000000000000000000"
)

// A clean base merge carries the approving verdict onto the new head, and the
// carry is recorded with CleanBaseMerge so the board can say where the
// approval was earned. A conflicting merge and a rebase do not carry.
func TestCarryApprovedReviewAcrossCleanBaseMerge(t *testing.T) {
	cleanCommits := []map[string]any{
		carryCommit(carryReviewedHead, "base0"),
		carryCommit(carryMergedHead, carryReviewedHead, "base1"),
	}
	rebasedCommits := []map[string]any{
		carryCommit("9999999999999999999999999999999999999999", "base1"),
		carryCommit(carryMergedHead, "9999999999999999999999999999999999999999", "base2"),
	}
	now := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)

	// The clean merge's patch equals the reviewed head's patch; the conflict
	// resolution merged in a different tree.
	const changedPatch = "@@ -1,2 +1,2 @@\n-old\n+conflict"

	t.Run("clean base merge carries", func(t *testing.T) {
		srv := carryServer(t, cleanCommits, carryReviewedPatch)
		defer srv.Close()
		c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
		path := filepath.Join(t.TempDir(), "review-verdicts.json")
		carryArtifact(t, path, carryReviewedHead, review.VerdictApprove, true)

		agg, carried, err := CarryApprovedReviewAcrossCleanBaseMerge(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, carryMergedHead, path, now)
		if err != nil || !carried {
			t.Fatalf("carried = %v, err = %v; want a carry", carried, err)
		}
		if agg.HeadSHA != carryMergedHead || agg.Delta == nil || !agg.Delta.CleanBaseMerge || agg.Delta.PreviousHead != carryReviewedHead {
			t.Fatalf("aggregate = %+v, want a clean-base-merge carry from %s", agg, carryReviewedHead)
		}
		got, ok := mustLoadArtifact(t, path).AggregateFor("acme/widget", 7, carryMergedHead)
		if !ok || got.Verdict != review.VerdictApprove || got.Delta == nil || !got.Delta.CleanBaseMerge {
			t.Fatalf("recorded aggregate = %+v, want an approve at the carried head", got)
		}
		if !headHasApprovingVerdictAt(path, "acme/widget", 7, carryMergedHead) {
			t.Fatalf("the carried head does not read as approved")
		}
	})

	t.Run("a conflicting merge does not carry", func(t *testing.T) {
		srv := carryServer(t, cleanCommits, changedPatch)
		defer srv.Close()
		c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
		path := filepath.Join(t.TempDir(), "review-verdicts.json")
		carryArtifact(t, path, carryReviewedHead, review.VerdictApprove, true)

		if _, carried, err := CarryApprovedReviewAcrossCleanBaseMerge(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, carryMergedHead, path, now); err != nil || carried {
			t.Fatalf("carried = %v, err = %v; a merge that resolved a conflict must not carry", carried, err)
		}
		if _, ok := mustLoadArtifact(t, path).AggregateFor("acme/widget", 7, carryMergedHead); ok {
			t.Fatalf("a verdict was recorded for the conflicting merge")
		}
	})

	t.Run("a rebase does not carry", func(t *testing.T) {
		srv := carryServer(t, rebasedCommits, carryReviewedPatch)
		defer srv.Close()
		c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
		path := filepath.Join(t.TempDir(), "review-verdicts.json")
		carryArtifact(t, path, carryReviewedHead, review.VerdictApprove, true)

		if _, carried, err := CarryApprovedReviewAcrossCleanBaseMerge(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, carryMergedHead, path, now); err != nil || carried {
			t.Fatalf("carried = %v, err = %v; a rewritten history must not carry", carried, err)
		}
	})

	t.Run("a non-approving verdict does not carry", func(t *testing.T) {
		srv := carryServer(t, cleanCommits, carryReviewedPatch)
		defer srv.Close()
		c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
		path := filepath.Join(t.TempDir(), "review-verdicts.json")
		carryArtifact(t, path, carryReviewedHead, review.VerdictChangesRequested, false)

		if _, carried, err := CarryApprovedReviewAcrossCleanBaseMerge(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, carryMergedHead, path, now); err != nil || carried {
			t.Fatalf("carried = %v, err = %v; only an approving verdict carries", carried, err)
		}
	})
}

func mustLoadArtifact(t *testing.T, path string) review.Artifact {
	t.Helper()
	artifact, err := review.LoadArtifact(path)
	if err != nil {
		t.Fatalf("load artifact: %v", err)
	}
	return artifact
}

// After an accepted update-branch, GitHub makes the merge asynchronously: the
// first read of the PR can still return the reviewed head. The carry keeps
// reading until the merged head appears, then carries the approval onto it.
func TestCarryApprovalAfterBranchUpdateRetriesTheReadBack(t *testing.T) {
	saved := branchUpdateReadBackDelays
	branchUpdateReadBackDelays = []time.Duration{0, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { branchUpdateReadBackDelays = saved })

	commits := []map[string]any{
		carryCommit(carryReviewedHead, "base0"),
		carryCommit(carryMergedHead, carryReviewedHead, "base1"),
	}
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/widget/pulls/7":
			reads++
			head := carryReviewedHead
			if reads > 1 {
				head = carryMergedHead
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "head": map[string]any{"sha": head}})
		case r.URL.Path == "/repos/acme/widget/pulls/7/commits":
			_ = json.NewEncoder(w).Encode(commits)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widget/compare/"):
			_ = json.NewEncoder(w).Encode(carryFiles(carryReviewedPatch))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	carryArtifact(t, path, carryReviewedHead, review.VerdictApprove, true)

	newHead, carried, err := CarryApprovalAfterBranchUpdate(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, "test", path)
	if err != nil || !carried || newHead != carryMergedHead {
		t.Fatalf("newHead = %q, carried = %v, err = %v; want a carry onto %s", newHead, carried, err, carryMergedHead)
	}
	if reads < 2 {
		t.Fatalf("read the PR %d times; the stale first read must be retried", reads)
	}
	if !headHasApprovingVerdictAt(path, "acme/widget", 7, carryMergedHead) {
		t.Fatalf("the carried head does not read as approved")
	}
}

// A head without an approving verdict is not read back at all.
func TestCarryApprovalAfterBranchUpdateSkipsAnUnapprovedHead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, nil)
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	carryArtifact(t, path, carryReviewedHead, review.VerdictChangesRequested, false)

	if newHead, carried, err := CarryApprovalAfterBranchUpdate(context.Background(), c.client, "acme", "widget", 7, carryReviewedHead, "test", path); newHead != "" || carried || err != nil {
		t.Fatalf("newHead = %q, carried = %v, err = %v; an unapproved head must not be carried", newHead, carried, err)
	}
}
