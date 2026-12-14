package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Dynamic work bundles (#22411): a held bundle is re-evaluated at every
// lease renewal, late children join it as a delta, an open bundle PR is
// amended rather than superseded, and the bundle stops growing when its PR
// closes, its holder releases it, or a maintainer freezes it.

var leaseT0 = time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

func leaseAt(holder string, at time.Duration, prs ...github.PullRequest) *bundleLease {
	return &bundleLease{holder: holder, prs: prs, now: leaseT0.Add(at)}
}

// dispatchFamily delivers the #101+#102 bundle to holder at t0.
func dispatchFamily(t *testing.T, s *Scheduler, holder, directive string) []github.Issue {
	t.Helper()
	issues := bundleFamily(t, directive,
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	_, bundles := s.bundleWorkPackagesLeased(issues, leaseAt(holder, 0))
	if len(bundles) != 1 || len(bundles[0].Joined) != 0 {
		t.Fatalf("dispatch: bundles = %+v, want one fresh bundle with no delta", bundles)
	}
	return issues
}

// lateChild is a child of #100 filed after dispatch.
func lateChild(number int, body string) github.Issue {
	return github.Issue{
		Repo: "test-org/console", Number: number, Title: "child " + body, AgeMinutes: 1,
		Body: body + "\n\n<!-- hive:parent 100 -->",
	}
}

func bundleNumbers(issues []github.Issue) []int {
	out := make([]int, 0, len(issues))
	for _, issue := range issues {
		out = append(out, issue.Number)
	}
	return out
}

func containsNumber(issues []github.Issue, n int) bool {
	for _, issue := range issues {
		if issue.Number == n {
			return true
		}
	}
	return false
}

func TestBundleLease_LateChildJoinsHeldBundleAtRenewal(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	late := lateChild(103, "tooltip copy in "+bundleFamilyFile)
	renewal := append(append([]github.Issue(nil), issues...), late)

	singles, bundles := s.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 5*time.Minute))
	if len(bundles) != 1 {
		t.Fatalf("renewal bundles = %d, want the one held bundle (no second batch): %+v", len(bundles), bundles)
	}
	w := bundles[0]
	if got := bundleNumbers(w.Joined); len(got) != 1 || got[0] != 103 {
		t.Fatalf("Joined = %v, want [103] (the late child is the delta)", got)
	}
	if !containsNumber(w.Children, 101) || !containsNumber(w.Children, 102) || !containsNumber(w.Children, 103) {
		t.Fatalf("children = %v, want the grown package #101+#102+#103", bundleNumbers(w.Children))
	}
	if containsNumber(singles, 103) {
		t.Fatal("the late child must join the bundle, not be offered as its own row")
	}
	if w.AmendPR != "" {
		t.Fatalf("AmendPR = %q with no bundle PR open; a not-yet-started bundle grows without a PR", w.AmendPR)
	}

	// The holder is told about the delta in its kick (a fresh scheduler, so
	// the render sees the same renewal as the first time).
	s2 := newSchedulerWithIoscan(false)
	dispatchFamily(t, s2, "fixer", "")
	out, _ := s2.formatIssueListLeased("fixer", renewal, false, leaseAt("fixer", 5*time.Minute))
	if !strings.Contains(out, "your bundle grew: #103 joined since dispatch") {
		t.Fatalf("holder kick missing the delta notice:\n%s", out)
	}
	if !strings.Contains(out, "Fixes #103") {
		t.Fatalf("grown package must carry the joined child's Fixes keyword:\n%s", out)
	}

	// The next renewal has no news: the child is now delivered.
	_, again := s2.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 10*time.Minute))
	if len(again) != 1 || len(again[0].Joined) != 0 {
		t.Fatalf("second renewal = %+v, want the bundle with no repeated delta", again)
	}
}

func TestBundleLease_UnrelatedLateChildDoesNotJoin(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	renewal := append(issues, lateChild(104, "edits src/pkg/other/widget.go"))
	singles, bundles := s.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 5*time.Minute))
	if len(bundles) != 1 || len(bundles[0].Joined) != 0 {
		t.Fatalf("bundles = %+v, want no join for a child that does not overlap", bundles)
	}
	if !containsNumber(singles, 104) {
		t.Fatal("a non-overlapping late child stays its own offer")
	}
}

func TestBundleLease_OpenBundlePRIsAmendedNotSuperseded(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	pr := github.PullRequest{
		Repo: "test-org/console", Number: 900,
		LinkedIssues: []github.PRLinkedIssue{{Number: 101}, {Number: 102}},
	}
	// The PR closes the delivered children, so GitHub drops them from the
	// actionable list; only the root and the late child are offered.
	renewal := []github.Issue{issues[0], lateChild(103, "tooltip copy in "+bundleFamilyFile)}

	_, bundles := s.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 5*time.Minute, pr))
	if len(bundles) != 1 {
		t.Fatalf("bundles = %+v, want the held bundle", bundles)
	}
	w := bundles[0]
	if w.AmendPR != "test-org/console#900" {
		t.Fatalf("AmendPR = %q, want the open bundle PR test-org/console#900", w.AmendPR)
	}
	lines := bundleDeltaLines(w)
	for _, want := range []string{"AMEND the open bundle PR test-org/console#900", "Fixes #103", "Do NOT open a second PR"} {
		if !strings.Contains(lines, want) {
			t.Errorf("delta missing %q:\n%s", want, lines)
		}
	}
}

func TestBundleLease_MergedPRStartsFreshBatch(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	open := github.PullRequest{Repo: "test-org/console", Number: 900, LinkedIssues: []github.PRLinkedIssue{{Number: 101}}}
	// Renewal while the PR is open records it.
	s.bundleWorkPackagesLeased(issues[:1], leaseAt("fixer", 5*time.Minute, open))

	merged := open
	merged.State = "closed"
	merged.MergedAt = leaseT0.Add(8 * time.Minute)
	post := []github.Issue{
		issues[0],
		lateChild(105, "sort order in "+bundleFamilyFile),
		lateChild(106, "empty state in "+bundleFamilyFile),
	}
	_, bundles := s.bundleWorkPackagesLeased(post, leaseAt("fixer", 10*time.Minute, merged))
	if len(bundles) != 1 {
		t.Fatalf("bundles = %+v, want one fresh batch", bundles)
	}
	if len(bundles[0].Joined) != 0 || bundles[0].AmendPR != "" {
		t.Fatalf("post-merge bundle = %+v, want a fresh batch (no delta, no amend of the merged PR)", bundles[0])
	}
	if got := bundleNumbers(bundles[0].Children); len(got) != 2 || containsNumber(bundles[0].Children, 101) {
		t.Fatalf("fresh batch children = %v, want only #105 and #106", got)
	}

	// A single post-merge child does not join anything: the old bundle is over.
	s2 := newSchedulerWithIoscan(false)
	dispatchFamily(t, s2, "fixer", "")
	s2.bundleWorkPackagesLeased(issues[:1], leaseAt("fixer", 5*time.Minute, open))
	singles, none := s2.bundleWorkPackagesLeased(post[:2], leaseAt("fixer", 10*time.Minute, merged))
	if len(none) != 0 || !containsNumber(singles, 105) {
		t.Fatalf("single post-merge child: bundles = %+v, want it offered alone", none)
	}
}

func TestBundleLease_PRMissingFromViewIsNotTreatedAsMerged(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	open := github.PullRequest{Repo: "test-org/console", Number: 900, LinkedIssues: []github.PRLinkedIssue{{Number: 101}}}
	s.bundleWorkPackagesLeased(issues[:1], leaseAt("fixer", 5*time.Minute, open))
	renewal := []github.Issue{issues[0], lateChild(103, "tooltip copy in "+bundleFamilyFile)}
	_, bundles := s.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 10*time.Minute))
	if len(bundles) != 1 || bundles[0].AmendPR != "test-org/console#900" {
		t.Fatalf("bundles = %+v, want the late child to amend the recorded PR, not start a second batch", bundles)
	}
}

func TestBundleLease_FreezeStopsGrowth(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	frozenRoot := issues[0]
	frozenRoot.Body += "\n\n<!-- hive:bundle freeze -->"
	renewal := []github.Issue{frozenRoot, issues[1], issues[2], lateChild(103, "tooltip copy in "+bundleFamilyFile)}

	singles, bundles := s.bundleWorkPackagesLeased(renewal, leaseAt("fixer", 5*time.Minute))
	if len(bundles) != 1 {
		t.Fatalf("bundles = %+v, want the frozen bundle", bundles)
	}
	if len(bundles[0].Joined) != 0 || containsNumber(bundles[0].Children, 103) || !bundles[0].Frozen {
		t.Fatalf("frozen bundle = %+v, want #101+#102 only, marked frozen", bundles[0])
	}
	if !containsNumber(singles, 103) {
		t.Fatal("a child filed after the freeze is offered separately")
	}
	if !strings.Contains(bundleDeltaLines(bundles[0]), "bundle frozen by a maintainer") {
		t.Fatal("the holder must be told the bundle is frozen")
	}
}

func TestBundleLease_OtherHolderDoesNotFormSecondBatch(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	lateA := lateChild(103, "tooltip copy in "+bundleFamilyFile)
	lateB := lateChild(104, "legend in "+bundleFamilyFile)
	unrelated := lateChild(105, "edits src/pkg/other/widget.go")
	// Another lane sees the late children but not the held root.
	singles, bundles := s.bundleWorkPackagesLeased([]github.Issue{lateA, lateB, unrelated}, leaseAt("architect", 5*time.Minute))
	if len(bundles) != 0 || containsNumber(singles, 103) || containsNumber(singles, 104) {
		t.Fatalf("other holder: singles=%v bundles=%+v, want the late children withheld for the holder", bundleNumbers(singles), bundles)
	}
	if !containsNumber(singles, 105) {
		t.Fatal("a non-overlapping child is not the holder's delta and stays offered")
	}
	// The holder receives them at its own renewal.
	_, held := s.bundleWorkPackagesLeased(append(issues, lateA, lateB), leaseAt("fixer", 6*time.Minute))
	if len(held) != 1 || len(held[0].Joined) != 2 {
		t.Fatalf("holder renewal = %+v, want #103 and #104 joined", held)
	}
}

func TestBundleLease_ContributorHolderRenewsTheSameWay(t *testing.T) {
	// A contributor bundle claim (#22408) renews through the exported entry
	// point with the same semantics as a hive lane.
	s := newSchedulerWithIoscan(false)
	holder := "contributor:octo"
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	if _, b := s.RenewWorkBundles(holder, issues, nil); len(b) != 1 {
		t.Fatalf("dispatch = %+v", b)
	}
	_, b := s.RenewWorkBundles(holder, append(issues, lateChild(103, "tooltip copy in "+bundleFamilyFile)), nil)
	if len(b) != 1 || len(b[0].Joined) != 1 || b[0].Joined[0].Number != 103 {
		t.Fatalf("contributor renewal = %+v, want #103 joined", b)
	}
	s.ReleaseWorkBundle(holder, "test-org/console#100")
	if h := s.bundleLedger.snapshot(leaseAt(holder, 0)); len(h) != 0 {
		t.Fatalf("ledger after release = %+v, want empty", h)
	}
}

func TestBundleLease_HeldRootInFlightStillAnchorsLateChildren(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := dispatchFamily(t, s, "fixer", "")
	late := lateChild(103, "tooltip copy in "+bundleFamilyFile)
	other := github.Issue{Repo: "test-org/console", Number: 200, Title: "other", Body: "edits src/pkg/x/y.go"}
	// The root is in flight with its holder and no longer offered.
	offered := []github.Issue{other, late}
	out, _ := s.formatIssueListLeased("fixer", offered, false, leaseAt("fixer", 5*time.Minute))
	if !strings.Contains(out, "your bundle grew: #103 joined") {
		t.Fatalf("holder must get the delta even with its root in flight:\n%s", out)
	}
	if strings.Index(out, "test-org/console#100") > strings.Index(out, "test-org/console#200") {
		t.Fatalf("work already under way goes first:\n%s", out)
	}
	// With no news the in-flight bundle is renewed but not re-offered.
	out, _ = s.formatIssueListLeased("fixer", offered, false, leaseAt("fixer", 10*time.Minute))
	if strings.Contains(out, "WORK PACKAGE") {
		t.Fatalf("an in-flight bundle with no delta must not be re-offered:\n%s", out)
	}
	if strings.Contains(out, "test-org/console#103 [") {
		t.Fatalf("a delivered child of an in-flight bundle must not be offered as its own row:\n%s", out)
	}
	if held := s.bundleLedger.snapshot(leaseAt("fixer", 10*time.Minute)); held["test-org/console#100"].RenewedAt != leaseT0.Add(10*time.Minute) {
		t.Fatalf("the renewal must extend the lease: %+v", held)
	}
	_ = issues
}

func TestBundleLease_LapsedLeaseReleasesTheBundle(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	dispatchFamily(t, s, "fixer", "")
	late := lateChild(103, "tooltip copy in "+bundleFamilyFile)
	singles, _ := s.bundleWorkPackagesLeased([]github.Issue{late}, leaseAt("architect", bundleLeaseTTL+time.Minute))
	if !containsNumber(singles, 103) {
		t.Fatal("after the lease lapses the late child is free for other holders")
	}
}

func TestBundleLease_StatelessBundlingIsUnchanged(t *testing.T) {
	// The nil-lease path (tests, the legacy wrapper) never touches the ledger.
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	s.bundleWorkPackages(issues)
	if len(s.bundleLedger.held) != 0 {
		t.Fatalf("stateless bundling recorded %d held bundles", len(s.bundleLedger.held))
	}
}
