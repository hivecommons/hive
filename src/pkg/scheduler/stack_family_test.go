package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking, family mode (hivecommons/hive#22848): the ungrouped
// siblings of one decomposed root are dispatched one at a time as
// consecutive layers of one native stack; every guard falls back to today.

// familySiblings is root #100 with children citing different files, so the
// consolidator keeps each its own package.
func familySiblings(t *testing.T, numbers ...int) []github.Issue {
	t.Helper()
	var children []github.Issue
	for _, n := range numbers {
		children = append(children, bundleChild(n, 10, "edit src/pkg/part"+string(rune('a'+n%26))+".go"))
	}
	return bundleFamily(t, "", children...)
}

// familyLayerPR is the hive's open PR for sibling n, naming the root.
func familyLayerPR(number, sibling int, head, base string) github.PullRequest {
	return github.PullRequest{
		Repo: "test-org/console", Number: number, State: github.PRStateOpen,
		HeadRef: head, BaseRef: base, AppAuthored: true, HiveAttributed: true,
		LinkedIssues:     []github.PRLinkedIssue{{Number: sibling}},
		ReferencedIssues: []github.PRLinkedIssue{{Number: 100, Via: github.PRLinkViaRefs}},
	}
}

func assertKick(t *testing.T, out string, want []string, notWant []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("kick missing %q:\n%s", w, out)
		}
	}
	for _, w := range notWant {
		if strings.Contains(out, w) {
			t.Errorf("kick must not contain %q:\n%s", w, out)
		}
	}
}

// stackDispatchCount reads the process-wide stacked-dispatch counter for
// repo (#22849: family/red-main promotions are counted, not only dependent).
func stackDispatchCount(repo string) int {
	for _, sample := range github.DefaultStackCounters().Snapshot() {
		if sample.Repo == repo {
			return sample.Dispatches
		}
	}
	return 0
}

func TestStackFamily_ThreeSiblingsBecomeOneStackInOrder(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	dispatchesBefore := stackDispatchCount("test-org/console")

	// Kick 1: no layer yet. The first sibling opens the bottom; the others
	// wait instead of racing it on the default branch.
	out, _ := s.formatIssueListLeased("fixer", familySiblings(t, 101, 102, 103), false, leaseAt("fixer", 0))
	assertKick(t, out,
		[]string{"family stack: sibling of #100; it opens the bottom layer", "Part of #100",
			"Waiting to stack", "test-org/console#102 waits for the PR of test-org/console#101",
			"test-org/console#103 waits for the PR of test-org/console#101"},
		[]string{"Stacked on"})

	// Kick 2: #101's PR #500 is open. #102 is layer 2 on its head.
	pr500 := familyLayerPR(500, 101, "hive/fix-101", "main")
	out, _ = s.formatIssueListLeased("fixer", familySiblings(t, 102, 103), false, leaseAt("fixer", 10*time.Minute, pr500))
	assertKick(t, out,
		[]string{"top open layer is PR #500", "base `hive/fix-101`", "layer 2 of #500", "Stacked on #500",
			"test-org/console#103 waits for the PR of test-org/console#102"},
		[]string{"bottom layer"})

	if after := stackDispatchCount("test-org/console"); after <= dispatchesBefore {
		t.Errorf("family promotions not counted: dispatches %d -> %d", dispatchesBefore, after)
	}

	// Kick 3: #102's PR #501 is open on #500's head. #103 is layer 3 on
	// #501, found by the base chain without GitHub's stack entry.
	pr501 := familyLayerPR(501, 102, "hive/fix-102", "hive/fix-101")
	out, _ = s.formatIssueListLeased("fixer", familySiblings(t, 103), false, leaseAt("fixer", 20*time.Minute, pr500, pr501))
	assertKick(t, out,
		[]string{"top open layer is PR #501", "base `hive/fix-102`", "layer 3 of #501", "Stacked on #501"},
		[]string{"Waiting to stack", "layer 2 of"})
}

func TestStackFamily_AnotherLaneWaitsForTheOfferedLayer(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	issues := familySiblings(t, 101, 102)
	s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0))
	out, _ := s.formatIssueListLeased("other", issues, false, leaseAt("other", 5*time.Minute))
	assertKick(t, out,
		[]string{"test-org/console#101 waits for the PR of test-org/console#101", "test-org/console#102 waits for the PR of test-org/console#101"},
		[]string{"family stack:"})
	// The holder keeps its offer.
	out, _ = s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 6*time.Minute))
	assertKick(t, out, []string{"family stack: sibling of #100; it opens the bottom layer"}, nil)
}

func TestStackFamily_SiblingChainStacksOnTheBlocker(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	issues := familySiblings(t, 101, 102)
	issues[2].DependsOn = []github.IssueDependency{{Key: "test-org/console#101"}}
	out, _ := s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0))
	assertKick(t, out,
		[]string{"it opens the bottom layer", "test-org/console#102 waits for the PR of test-org/console#101"},
		[]string{"Blocked by open dependencies"})

	// #101 has its PR but is still open, so #102 is still blocked by it:
	// it is promoted as the layer above that PR.
	pr500 := familyLayerPR(500, 101, "hive/fix-101", "main")
	out, _ = s.formatIssueListLeased("fixer", issues[2:], false, leaseAt("fixer", 10*time.Minute, pr500))
	assertKick(t, out, []string{"test-org/console#102", "layer 2 of #500", "base `hive/fix-101`"}, []string{"Blocked by open dependencies"})
}

func TestStackFamily_OverMaxLayersStartsANewStack(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 2, true)
	pr500 := familyLayerPR(500, 101, "hive/fix-101", "main")
	pr500.NativeStack = &github.NativeStackEntry{Stack: 7, OpenPosition: 1, OpenSize: 2}
	pr501 := familyLayerPR(501, 102, "hive/fix-102", "hive/fix-101")
	pr501.NativeStack = &github.NativeStackEntry{Stack: 7, OpenPosition: 2, OpenSize: 2}

	out, _ := s.formatIssueListLeased("fixer", familySiblings(t, 103, 104), false, leaseAt("fixer", 0, pr500, pr501))
	assertKick(t, out,
		[]string{"stack under #501 is at max_layers (2), so it opens the bottom layer of a new stack",
			"test-org/console#104 waits for the PR of test-org/console#103"},
		[]string{"Stacked on"})

	// #103's PR #502 opens the new stack; #104 builds on it, not on the
	// full one.
	pr502 := familyLayerPR(502, 103, "hive/fix-103", "main")
	out, _ = s.formatIssueListLeased("fixer", familySiblings(t, 104), false, leaseAt("fixer", 10*time.Minute, pr500, pr501, pr502))
	assertKick(t, out, []string{"layer 2 of #502", "base `hive/fix-103`"}, []string{"#501's GitHub native stack"})
}

func TestStackFamily_KickIssueRefsClaimsOnlyTheNextLayer(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	refs := s.kickIssueRefsFor("fixer", familySiblings(t, 101, 102, 103), nil)
	got := map[int]bool{}
	for _, r := range refs {
		got[r.Number] = true
	}
	if !got[100] || !got[101] || got[102] || got[103] {
		t.Fatalf("kickIssueRefs = %+v, want the root and #101 only", refs)
	}
}

func TestStackFamily_OtherModesAndNoStackEntryAreUnchanged(t *testing.T) {
	pr500 := familyLayerPR(500, 101, "hive/fix-101", "main")
	issues := familySiblings(t, 102, 103, 104)
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, pr500))
	wantRefs := baseline.kickIssueRefsFor("fixer", issues, []github.PullRequest{pr500})
	cases := []struct {
		name   string
		mode   string
		native bool
	}{
		{"mode unset", "", true},
		{"mode off", config.StackModeOff, true},
		{"mode dependent", config.StackModeDependent, true},
		{"family without stackEntry", config.StackModeFamily, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackingScheduler(tc.mode, 0, tc.native)
			got, _ := s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, pr500))
			if got != want {
				t.Fatalf("kick changed:\ngot:\n%s\nwant:\n%s", got, want)
			}
			if refs := s.kickIssueRefsFor("fixer", issues, []github.PullRequest{pr500}); len(refs) != len(wantRefs) {
				t.Fatalf("kickIssueRefs = %+v, want %+v", refs, wantRefs)
			}
		})
	}
}

func TestFamilyLayerPRs_Guards(t *testing.T) {
	good := familyLayerPR(500, 101, "hive/fix-101", "main")
	fork := good
	fork.FromFork = true
	person := good
	person.AppAuthored = false
	closed := good
	closed.State = "closed"
	otherRepo := good
	otherRepo.Repo = "test-org/other"
	noRoot := good
	noRoot.ReferencedIssues = nil
	rootOnly := good
	rootOnly.LinkedIssues = []github.PRLinkedIssue{{Number: 100}}
	rootOnly.ReferencedIssues = nil

	for name, pr := range map[string]github.PullRequest{
		"fork": fork, "person's PR": person, "closed": closed, "other repo": otherRepo,
		"does not name the root": noRoot, "closes only the root": rootOnly,
	} {
		if got := familyLayerPRs([]github.PullRequest{pr}, "test-org/console", 100, nil, nil); len(got) != 0 {
			t.Errorf("%s: counted as a family layer: %+v", name, got)
		}
	}
	if got := familyLayerPRs([]github.PullRequest{good, good}, "test-org/console", 100, nil, nil); len(got) != 1 {
		t.Fatalf("the hive's own PR naming the root is one layer, got %+v", got)
	}
	// The sibling the ledger waits on counts even without `Part of #root`.
	if got := familyLayerPRs([]github.PullRequest{noRoot}, "test-org/console", 100, map[int]bool{101: true}, nil); len(got) != 1 {
		t.Fatalf("the pending sibling's PR is a layer, got %+v", got)
	}
}
