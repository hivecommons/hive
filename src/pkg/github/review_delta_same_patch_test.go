package github

import (
	"context"
	"os"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// reviewSamePRPatchAcrossBaseMove is the proof behind the diff-based review
// carry: the PR's three-dot diff is identical at the two heads, and the base
// moved only through paths the refresh-only contract treats as safe. These
// tests pin every refusal, since a false positive here carries a verdict onto
// a change nobody reviewed.

func TestReviewSamePRPatchAcrossBaseMove(t *testing.T) {
	const (
		oldHead = "1111111111111111111111111111111111111111"
		newHead = "2222222222222222222222222222222222222222"
		oldBase = "aaaa"
		newBase = "bbbb"
	)
	prDiffAt := func(mb, patch string) *gh.CommitsComparison {
		return refreshCompare(mb, refreshFile("src/a.go", "blob-a", patch))
	}
	prDiff := func(patch string) *gh.CommitsComparison { return prDiffAt(oldBase, patch) }
	movedBase := func(paths ...string) *gh.CommitsComparison {
		var files []*gh.CommitFile
		for _, p := range paths {
			files = append(files, refreshFile(p, "blob-"+p, "@@ -1,2 +1,2 @@\n x\n-y\n+y2"))
		}
		return refreshCompare(newBase, files...)
	}

	tests := []struct {
		name        string
		compares    map[string]*gh.CommitsComparison
		wantSame    bool
		wantBase    []string
		wantDefinit bool
	}{
		{
			name: "identical diff and base unmoved carries",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead: prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead: prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
			},
			wantSame: true, wantDefinit: true,
		},
		{
			name: "identical diff and a safe base move carries",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead:       prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead:       prDiffAt(newBase, "@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				oldBase + "..." + newBase: movedBase("src/docs/guide.md", "src/pkg/base.go"),
			},
			wantSame: true, wantBase: []string{"src/docs/guide.md", "src/pkg/base.go"}, wantDefinit: true,
		},
		{
			name: "one changed line in the PR diff is not carried",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead: prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead: prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+zz"),
			},
			wantSame: false, wantDefinit: true,
		},
		{
			name: "a base move into a dependency manifest is not carried",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead:       prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead:       prDiffAt(newBase, "@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				oldBase + "..." + newBase: movedBase("go.sum"),
			},
			wantSame: false, wantDefinit: true,
		},
		{
			name: "a base move into CI is not carried",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead:       prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead:       prDiffAt(newBase, "@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				oldBase + "..." + newBase: movedBase(".github/workflows/ci.yml"),
			},
			wantSame: false, wantDefinit: true,
		},
		{
			name: "a base move into a Dockerfile is not carried",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead:       prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				"main..." + newHead:       prDiffAt(newBase, "@@ -1,2 +1,2 @@\n x\n-y\n+z"),
				oldBase + "..." + newBase: movedBase("src/Dockerfile.contributor"),
			},
			wantSame: false, wantDefinit: true,
		},
		{
			name: "an unreadable compare proves nothing",
			compares: map[string]*gh.CommitsComparison{
				"main..." + oldHead: prDiff("@@ -1,2 +1,2 @@\n x\n-y\n+z"),
			},
			wantSame: false, wantDefinit: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeBaseRefreshRepos{compares: tc.compares}
			same, baseFiles, definite := reviewSamePRPatchAcrossBaseMove(context.Background(), api, "o", "r", "main", oldHead, newHead)
			if same != tc.wantSame || definite != tc.wantDefinit {
				t.Fatalf("same=%v definite=%v, want %v/%v", same, definite, tc.wantSame, tc.wantDefinit)
			}
			if tc.wantBase != nil {
				if len(baseFiles) != len(tc.wantBase) {
					t.Fatalf("base files = %v, want %v", baseFiles, tc.wantBase)
				}
				for i := range tc.wantBase {
					if baseFiles[i] != tc.wantBase[i] {
						t.Fatalf("base files = %v, want %v", baseFiles, tc.wantBase)
					}
				}
			}
		})
	}
}

// TestCarriedVerdictLeavesReviewerLaneUnclaimable pins the queue-side effect:
// a same-patch carry is a settled aggregate for the new head, so the entry is
// reviewed=true and review_incomplete=false. The reviewer lane's
// reviewerLaneHeadClaimable predicate (hivecommons/hive#25861) withholds
// exactly that entry, so the carried head stops being offered.
func TestCarriedVerdictLeavesReviewerLaneUnclaimable(t *testing.T) {
	const head = "2222222222222222222222222222222222222222"
	agg := review.Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: head, Verdict: review.VerdictApprove,
		MergeEligible: true,
		Perspectives: map[review.Perspective]review.Verdict{
			review.PerspectiveCorrectness: review.VerdictApprove,
		},
		Delta: &review.DeltaReviewInfo{PreviousHead: "1111111", Trivial: true, SamePatch: true},
	}
	queue := BuildReviewQueue(
		[]PullRequest{{Repo: "hive", Number: 7, HeadSHA: head, Title: "fix"}},
		ReviewQueueOptions{Org: "acme", Verdicts: review.Artifact{Items: []review.Aggregate{agg}}},
	)
	if len(queue) != 1 {
		t.Fatalf("queue len = %d, want 1", len(queue))
	}
	if !queue[0].Reviewed {
		t.Fatal("carried head is not reviewed; the reviewer lane would offer it again")
	}
	if queue[0].ReviewIncomplete {
		t.Fatal("carried head reads review_incomplete; the lane would offer it again")
	}
}

func TestBaseDeltaRestrictedPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"go.sum", true},
		{"src/go.mod", true},
		{"package-lock.json", true},
		{"package.json", true},
		{"src/requirements-dev.txt", true},
		{"pyproject.toml", true},
		{"Cargo.lock", true},
		{"src/Dockerfile", true},
		{"src/Dockerfile.contributor", true},
		{".dockerignore", true},
		{".fossa.yml", true},
		{"src/deploy/kustomize.yaml", true},
		{".github/workflows/ci.yml", true},
		{".github/actions/setup/action.yml", true},
		{".github/scripts/refresh-only-head.sh", true},
		{"src/docs/guide.md", false},
		{"src/pkg/a.go", false},
		{".github/scripts/other.sh", false},
		{"docs/go.sum.md", false},
	}
	for _, tc := range tests {
		if got := baseDeltaRestrictedPath(tc.path); got != tc.want {
			t.Errorf("baseDeltaRestrictedPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// refreshOnlyHeadScript is the refresh-only head contract whose SENSITIVE path
// list the carry's restricted-path policy must not drift from. Same repository
// layout as v2TestsWorkflowPath: the tests run from src/pkg/github inside a
// full checkout.
const refreshOnlyHeadScript = "../../../.github/scripts/refresh-only-head.sh"

// TestBaseDeltaRestrictedMatchesRefreshOnlyScript pins the two copies of the
// SENSITIVE list together: baseDeltaRestrictedRE here and the refresh-only
// head contract's SENSITIVE regex in .github/scripts/refresh-only-head.sh.
// The list is the same on purpose — a carry must refuse exactly the base
// paths the refresh-only contract refuses, no weaker and no stronger — and a
// silent edit to either side is precisely the drift this test refuses. Edit
// them together.
func TestBaseDeltaRestrictedMatchesRefreshOnlyScript(t *testing.T) {
	raw, err := os.ReadFile(refreshOnlyHeadScript)
	if err != nil {
		t.Fatalf("read %s: %v", refreshOnlyHeadScript, err)
	}
	script := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "SENSITIVE="); ok {
			script = strings.Trim(rest, "'\"")
			break
		}
	}
	if script == "" {
		t.Fatalf("%s defines no SENSITIVE= regex; carry the edit into baseDeltaRestrictedRE", refreshOnlyHeadScript)
	}
	if script != baseDeltaRestrictedRE.String() {
		t.Fatalf("the carry's restricted-path policy drifted from the refresh-only script:\n carry:  %s\n script: %s\nedit them together: the carry must refuse exactly the base paths the refresh-only contract refuses", baseDeltaRestrictedRE.String(), script)
	}
}
