package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// Correlation-first dispatch (#22416): a correlated child is never started
// on its own while its bundle is formable or already held.

func correlationFixture(t *testing.T) []github.Issue {
	t.Helper()
	return bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
		bundleChild(103, 5, "unrelated child edits src/pkg/other/widget.go"),
	)
}

func withSnapshot(s *Scheduler, issues []github.Issue, prs ...github.PullRequest) {
	a := &github.ActionableResult{}
	a.Issues.Items = issues
	a.PRs.Items = prs
	s.SetLastActionable(a)
}

func rootClaimedBy(holder string) PRLeaseLookup {
	return func(repo string, number int) (string, string, bool) {
		if repo == "test-org/console" && number == 100 {
			return holder + " (agent)", holder, true
		}
		return "", "", false
	}
}

func TestClaimWorkPackage_ChildClaimYieldsTheBundle(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	withSnapshot(s, correlationFixture(t))

	for _, repo := range []string{"test-org/console", "console"} {
		got, ok := s.ClaimWorkPackage("architect", repo, 102, nil)
		if !ok {
			t.Fatalf("claim of a child with a formable same-file sibling (repo %q) must yield the bundle", repo)
		}
		if got.Root != 100 || len(got.Children) != 2 || got.Children[0] != 101 || got.Children[1] != 102 {
			t.Fatalf("claim = %+v, want root #100 covering #101 and #102", got)
		}
		for _, want := range []string{
			"claim redirected from test-org/console#102 to its work bundle's root test-org/console#100",
			"do NOT claim the children separately",
			"Fixes #101, Fixes #102",
		} {
			if !strings.Contains(got.Note, want) {
				t.Errorf("claim note missing %q:\n%s", want, got.Note)
			}
		}
	}

	// The root's claim reports the package it anchors, without a redirect.
	got, ok := s.ClaimWorkPackage("architect", "test-org/console", 100, nil)
	if !ok || got.Root != 100 || len(got.Children) != 2 || !strings.Contains(got.Note, "anchors a work package") {
		t.Fatalf("root claim = %+v, %v; want the package it anchors", got, ok)
	}
}

func TestClaimWorkPackage_UnavailableOrParkedSiblingsDoNotBlockTheSingleClaim(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	family := correlationFixture(t)
	withSnapshot(s, family)

	siblingClaimed := func(issue github.Issue) bool { return issue.Number != 101 }
	if got, ok := s.ClaimWorkPackage("architect", "test-org/console", 102, siblingClaimed); ok {
		t.Fatalf("sibling claimed elsewhere: no bundle is formable, the single claim must proceed; got %+v", got)
	}
	rootListed := func(issue github.Issue) bool { return issue.Number != 100 }
	if got, ok := s.ClaimWorkPackage("architect", "test-org/console", 102, rootListed); ok {
		t.Fatalf("root unavailable: the single claim must proceed; got %+v", got)
	}

	// A parked sibling is not in the actionable snapshot at all.
	var withoutParked []github.Issue
	for _, issue := range family {
		if issue.Number != 101 {
			withoutParked = append(withoutParked, issue)
		}
	}
	withSnapshot(s, withoutParked)
	if got, ok := s.ClaimWorkPackage("architect", "test-org/console", 102, nil); ok {
		t.Fatalf("sibling parked: the single claim must proceed; got %+v", got)
	}

	// A child that bundles with nobody is its own work.
	withSnapshot(s, family)
	if got, ok := s.ClaimWorkPackage("architect", "test-org/console", 103, nil); ok {
		t.Fatalf("uncorrelated child must be claimed as asked; got %+v", got)
	}
	// The scanner files and decomposes; it is never redirected.
	if got, ok := s.ClaimWorkPackage("scanner", "test-org/console", 102, nil); ok {
		t.Fatalf("scanner claim must not be redirected; got %+v", got)
	}
}

func TestBundleHeldChildren_ClaimedRootHoldsItsChildrenForTheHolder(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	s.SetPRLeaseLookup(rootClaimedBy("architect-2"))
	// The claimed root has left the offer; its correlated children, and a
	// same-file child the scanner filed after the claim, are still listed.
	offer := correlationFixture(t)[1:]
	late := bundleChild(106, 1, "late follow-up in "+bundleFamilyFile)
	late.Repo = "test-org/console"
	late.Body += "\n\n" + github.ParentMarker(100)
	offer = append(offer, late)

	free, held := s.splitBundleHeld("architect", offer, offer, nil)
	if len(held) != 3 {
		t.Fatalf("held = %+v, want #101, #102 and the late #106 held for the bundle", held)
	}
	for _, h := range held {
		if !strings.Contains(h.Holder, "held for the work bundle on test-org/console#100 (root claimed by architect-2 (agent))") {
			t.Errorf("held reason = %q, want it to name the bundle and its holder", h.Holder)
		}
	}
	if len(free) != 1 || free[0].Number != 103 {
		t.Fatalf("free = %+v, want only the uncorrelated #103", free)
	}

	// The holder's own kick keeps them: they are its bundle's delta.
	if free, held := s.splitBundleHeld("architect-2", offer, offer, nil); len(held) != 0 || len(free) != len(offer) {
		t.Fatalf("holder kick: free=%d held=%+v, want nothing withheld", len(free), held)
	}

	// A direct claim of a held child is refused with the reason.
	withSnapshot(s, offer)
	got, ok := s.ClaimWorkPackage("architect", "test-org/console", 106, nil)
	if !ok || !strings.Contains(got.HeldFor, "test-org/console#106 is held for the work bundle on test-org/console#100") {
		t.Fatalf("claim of a born-held child = %+v, %v; want HeldFor naming the bundle", got, ok)
	}
}

func TestBundleHeldChildren_OpenBundlePRHoldsTheFamily(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	offer := correlationFixture(t)[1:]
	bundlePR := github.PullRequest{
		Repo: "test-org/console", Number: 900, State: github.PRStateOpen,
		LinkedIssues: []github.PRLinkedIssue{{Number: 101}, {Number: 102}},
	}
	free, held := s.splitBundleHeld("architect", offer, offer, []github.PullRequest{bundlePR})
	if len(held) != 2 || !strings.Contains(held[0].Holder, "open bundle PR test-org/console#900") {
		t.Fatalf("held = %+v, want #101 and #102 held for the open bundle PR", held)
	}
	if len(free) != 1 || free[0].Number != 103 {
		t.Fatalf("free = %+v, want only #103", free)
	}

	// A PR fixing one child is that child's PR, not the family's bundle.
	single := bundlePR
	single.LinkedIssues = []github.PRLinkedIssue{{Number: 101}}
	if _, held := s.splitBundleHeld("architect", offer, offer, []github.PullRequest{single}); len(held) != 0 {
		t.Fatalf("single-child PR must not hold the family: %+v", held)
	}
	// A soft mention of the root or of the children is a PR working towards
	// the family, not its bundle PR (hivecommons/hive#22429 review).
	soft := bundlePR
	soft.LinkedIssues = []github.PRLinkedIssue{{Number: 101}}
	soft.ReferencedIssues = []github.PRLinkedIssue{
		{Number: 100, Via: github.PRLinkViaRefs},
		{Number: 102, Via: github.PRLinkViaMention},
		{Number: 100, Via: github.PRLinkViaTitle},
	}
	if _, held := s.splitBundleHeld("architect", offer, offer, []github.PullRequest{soft}); len(held) != 0 {
		t.Fatalf("a soft root mention must not hold the family: %+v", held)
	}
	// A closing keyword for the root GitHub did not derive still marks the bundle PR.
	closesRoot := bundlePR
	closesRoot.LinkedIssues = nil
	closesRoot.ReferencedIssues = []github.PRLinkedIssue{{Number: 100, Via: github.PRLinkViaFixes}}
	if _, held := s.splitBundleHeld("architect", offer, offer, []github.PullRequest{closesRoot}); len(held) != 2 {
		t.Fatalf("a PR closing the root holds the family: %+v", held)
	}
	merged := bundlePR
	merged.State = "merged"
	if _, held := s.splitBundleHeld("architect", offer, offer, []github.PullRequest{merged}); len(held) != 0 {
		t.Fatalf("a closed bundle PR holds nothing: %+v", held)
	}
}

func TestFormatIssueList_BundlesSortAheadOfSingles(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	single := github.Issue{Repo: "test-org/console", Number: 105, Title: "unrelated single", Body: "edits src/pkg/other/widget.go"}
	issues := append([]github.Issue{single}, bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)...)

	out, _ := s.formatIssueListForAgent("architect", issues, false)
	pkg, one := strings.Index(out, "WORK PACKAGE"), strings.Index(out, "unrelated single")
	if pkg < 0 || one < 0 || pkg > one {
		t.Fatalf("work package must be listed ahead of the higher-ranked single:\n%s", out)
	}
	if !strings.Contains(out, bundlePriorityNote) {
		t.Errorf("list missing the bundle priority note:\n%s", out)
	}

	// A human-filed priority-labelled issue keeps its place at the top.
	urgent := github.Issue{
		Repo: "test-org/console", Number: 107, Title: "urgent human issue", AuthorIsHuman: true,
		Labels: []string{"triage/accepted", "priority/critical-urgent"},
	}
	out, _ = s.formatIssueListForAgent("architect", append([]github.Issue{urgent}, issues...), false)
	if first, pkg := strings.Index(out, "urgent human issue"), strings.Index(out, "WORK PACKAGE"); first < 0 || first > pkg {
		t.Fatalf("explicitly prioritised human issue must stay first:\n%s", out)
	}
}

// The effective-models first wave: lanes picked up a family's same-file
// children one by one until a maintainer posted a consolidation directive.
// With no directive, the first lane's child claim becomes the bundle, the
// second lane can neither claim a sibling nor see it in its kick, and the
// family reaches exactly one holder.
func TestCorrelationFirst_FirstWaveScenarioNeedsNoManualDirective(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	family := correlationFixture(t)
	withSnapshot(s, family)

	first, ok := s.ClaimWorkPackage("architect", "test-org/console", 101, nil)
	if !ok || first.Root != 100 {
		t.Fatalf("first lane's child claim = %+v, %v; want the bundle on root #100", first, ok)
	}
	// The hub records that claim on the root.
	s.SetPRLeaseLookup(rootClaimedBy("architect"))

	second, ok := s.ClaimWorkPackage("fixer", "test-org/console", 102, nil)
	if !ok || second.HeldFor == "" {
		t.Fatalf("second lane's sibling claim = %+v, %v; want it refused as held for the bundle", second, ok)
	}
	free, _ := s.splitBundleHeld("fixer", family, family, nil)
	for _, issue := range free {
		if issue.Number == 101 || issue.Number == 102 {
			t.Fatalf("second lane's kick still offers bundled child #%d individually", issue.Number)
		}
	}
}
