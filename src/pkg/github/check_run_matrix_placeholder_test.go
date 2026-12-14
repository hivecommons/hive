package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

const matrixPlaceholderName = "Build and push image (${{ matrix.arch }})"

func matrixRun(id int64, name, head string, app int64, conclusion string) *gh.CheckRun {
	return &gh.CheckRun{ID: gh.Ptr(id), Name: gh.Ptr(name), HeadSHA: gh.Ptr(head),
		App: &gh.App{ID: gh.Ptr(app)}, Status: gh.Ptr("completed"), Conclusion: gh.Ptr(conclusion),
		CheckSuite: &gh.CheckSuite{ID: gh.Ptr(id * 100)}}
}

func checkRunNames(runs []*gh.CheckRun) map[string]string {
	out := make(map[string]string, len(runs))
	for _, cr := range runs {
		out[cr.GetName()] = cr.GetConclusion()
	}
	return out
}

// hivecommons/hive#23645: concurrency cancelled a matrix workflow before
// GitHub expanded strategy.matrix, leaving a cancelled check run named with
// the literal expression. The superseding run on the same head expanded and
// passed; the placeholder must not read as a red check on that head.
func TestLatestCheckRunsDropsSupersededMatrixPlaceholder23645(t *testing.T) {
	const head, actions = "97a9eb7059aa", int64(15368)
	cases := []struct {
		name string
		runs []*gh.CheckRun
		want map[string]string
	}{
		{
			name: "expanded siblings passed",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "cancelled"),
				matrixRun(2, "Build and push image (aarch64)", head, actions, "success"),
				matrixRun(3, "Build and push image (x86_64)", head, actions, "success"),
				matrixRun(4, "Unit Tests", head, actions, "success"),
			},
			want: map[string]string{"Build and push image (aarch64)": "success", "Build and push image (x86_64)": "success", "Unit Tests": "success"},
		},
		{
			name: "expanded sibling failing stays red",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "cancelled"),
				matrixRun(2, "Build and push image (aarch64)", head, actions, "failure"),
			},
			want: map[string]string{"Build and push image (aarch64)": "failure"},
		},
		{
			name: "no expanded sibling keeps the placeholder",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "cancelled"),
				matrixRun(4, "Unit Tests", head, actions, "success"),
			},
			want: map[string]string{matrixPlaceholderName: "cancelled", "Unit Tests": "success"},
		},
		{
			name: "placeholder that failed is a verdict and stays",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "failure"),
				matrixRun(2, "Build and push image (aarch64)", head, actions, "success"),
			},
			want: map[string]string{matrixPlaceholderName: "failure", "Build and push image (aarch64)": "success"},
		},
		{
			name: "sibling from another app does not supersede",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "cancelled"),
				matrixRun(2, "Build and push image (aarch64)", head, 99, "success"),
			},
			want: map[string]string{matrixPlaceholderName: "cancelled", "Build and push image (aarch64)": "success"},
		},
		{
			name: "sibling on another head does not supersede",
			runs: []*gh.CheckRun{
				matrixRun(1, matrixPlaceholderName, head, actions, "cancelled"),
				matrixRun(2, "Build and push image (aarch64)", "otherhead", actions, "success"),
			},
			want: map[string]string{matrixPlaceholderName: "cancelled", "Build and push image (aarch64)": "success"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, prNumber := range []int{0, 1855} {
				got := checkRunNames(latestCheckRunsForPR(tc.runs, prNumber))
				if len(got) != len(tc.want) {
					t.Fatalf("pr %d: got %v, want %v", prNumber, got, tc.want)
				}
				for name, conclusion := range tc.want {
					if got[name] != conclusion {
						t.Fatalf("pr %d: got %v, want %v", prNumber, got, tc.want)
					}
				}
			}
		})
	}
}

// The CI activity view must agree with the enforced selection: the cancelled
// placeholder does not show as a red run there either.
func TestActivityCheckRunsDropsSupersededMatrixPlaceholder23645(t *testing.T) {
	runs := []*gh.CheckRun{
		matrixRun(1, matrixPlaceholderName, "head", 15368, "cancelled"),
		matrixRun(2, "Build and push image (aarch64)", "head", 15368, "success"),
	}
	got := checkRunNames(activityCheckRunsForPR(runs, 1855))
	if _, ok := got[matrixPlaceholderName]; ok || len(got) != 1 {
		t.Fatalf("got %v, want only the expanded run", got)
	}
}

func TestUnexpandedNamePattern(t *testing.T) {
	cases := []struct {
		template string
		name     string
		match    bool
	}{
		{matrixPlaceholderName, "Build and push image (aarch64)", true},
		{matrixPlaceholderName, "Build and push image", false},
		{matrixPlaceholderName, "Build and push image (aarch64) extra", false},
		{"test (${{ matrix.os }}, ${{ matrix.go }})", "test (ubuntu-latest, 1.24)", true},
		{"test (${{ matrix.os }}, ${{ matrix.go }})", "test (ubuntu-latest)", false},
		{"lint.[${{ matrix.x }}]", "lint.[a]", true},
		{"lint.[${{ matrix.x }}]", "lintx[a]", false},
	}
	for _, tc := range cases {
		re := unexpandedNamePattern(tc.template)
		if re == nil {
			t.Fatalf("%q: no pattern", tc.template)
		}
		if got := re.MatchString(tc.name); got != tc.match {
			t.Errorf("%q against %q: got %v, want %v", tc.template, tc.name, got, tc.match)
		}
	}
	for _, name := range []string{"Unit Tests", "${{ matrix.name }}", " ${{ a }} ${{ b }} ", "Build (${{ matrix.arch )"} {
		if re := unexpandedNamePattern(name); re != nil {
			t.Errorf("%q: got pattern %s, want none", name, re)
		}
	}
}
