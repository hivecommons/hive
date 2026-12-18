package scheduler

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Dispatch-time work bundling (#22364): same-file children of one root are
// offered as ONE work package (one claim on the root, one PR carrying a
// Fixes keyword per child, sequenced by dependency), unrelated children
// stay separate, a maintainer directive on the root is the grouping
// instruction, and every decision is visible in the lane log.

const bundleFamilyFile = "src/pkg/dashboard/contribute_effective_models.go"

// bundleFamily builds a root with its children. Each child's body cites the
// files it edits and carries the parent marker the issue relay writes.
func bundleFamily(t *testing.T, directive string, children ...github.Issue) []github.Issue {
	t.Helper()
	root := github.Issue{
		Repo: "test-org/console", Number: 100, Title: "effective models family", AgeMinutes: 30,
		Body: "Tracker for the effective-models work." + directiveBody(directive),
	}
	out := []github.Issue{root}
	for _, child := range children {
		child.Repo = "test-org/console"
		child.Body = strings.TrimRight(child.Body, "\n") + "\n\n<!-- hive:parent 100 -->"
		out = append(out, child)
	}
	return out
}

func directiveBody(directive string) string {
	switch directive {
	case github.BundleDirectiveConsolidate:
		return "\n\n<!-- hive:bundle consolidate -->"
	case github.BundleDirectiveSeparate:
		return "\n\n<!-- hive:bundle separate -->"
	default:
		return ""
	}
}

func bundleChild(number int, age int, body string, deps ...github.IssueDependency) github.Issue {
	return github.Issue{
		Number: number, Title: "child " + body, AgeMinutes: age,
		Body: body, DependsOn: deps,
	}
}

func TestBundleWorkPackages_SameFileChildrenGroupIntoOnePackage(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	singles, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 1 {
		t.Fatalf("bundles = %d, want 1 (same primary file):\n%+v", len(bundles), bundles)
	}
	w := bundles[0]
	if w.Root.Number != 100 {
		t.Fatalf("bundle root = #%d, want the family root #100 (claim the root, not the child)", w.Root.Number)
	}
	if len(w.Children) != 2 || w.Children[0].Number != 101 || w.Children[1].Number != 102 {
		t.Fatalf("bundle children = %+v, want #101 and #102", w.Children)
	}
	if !strings.Contains(w.Reason, bundleFamilyFile) {
		t.Fatalf("bundle reason = %q, want the shared file named", w.Reason)
	}
	// The children leave the singles list; the root stays as the package's
	// anchor and is rendered as the bundle, not as a standalone row.
	for _, number := range []int{101, 102} {
		for _, single := range singles {
			if single.Number == number {
				t.Fatalf("#%d must be consumed by the bundle, not offered separately", number)
			}
		}
	}
	if len(singles) != 1 || singles[0].Number != 100 {
		t.Fatalf("singles = %+v, want only the root anchoring the bundle", singles)
	}
}

func TestBundleWorkPackages_UnrelatedChildrenStaySeparate(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
	)

	singles, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 0 {
		t.Fatalf("bundles = %d, want 0 for children editing unrelated files:\n%+v", len(bundles), bundles)
	}
	if len(singles) != 3 {
		t.Fatalf("singles = %d, want all three issues offered one by one", len(singles))
	}
}

func TestBundleWorkPackages_DirectiveConsolidateBundlesUnrelatedChildren(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, github.BundleDirectiveConsolidate,
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
	)

	_, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 1 || len(bundles[0].Children) != 2 {
		t.Fatalf("bundles = %+v, want one package carrying both children despite disjoint files", bundles)
	}
	if bundles[0].Directive != github.BundleDirectiveConsolidate ||
		!strings.Contains(bundles[0].Reason, "directive") {
		t.Fatalf("bundle = %+v, want the maintainer directive recorded as the grouping instruction", bundles[0])
	}
}

func TestBundleWorkPackages_DirectiveSeparateKeepsSameFileChildrenApart(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, github.BundleDirectiveSeparate,
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	singles, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 0 {
		t.Fatalf("bundles = %d, want 0: the directive overrules the overlap rule", len(bundles))
	}
	if len(singles) != 3 {
		t.Fatalf("singles = %d, want all three issues offered one by one", len(singles))
	}
}

func TestBundleWorkPackages_SequencesByDependency(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	// #102 consumes #101's output, and the list offers #102 first: the
	// bundle must sequence the dependency ahead of its consumer.
	issues := bundleFamily(t, "",
		bundleChild(102, 10, "rows split in "+bundleFamilyFile,
			github.IssueDependency{Key: "test-org/console#101"}),
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
	)

	_, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 1 {
		t.Fatalf("bundles = %d, want 1", len(bundles))
	}
	got := bundles[0].Children
	if got[0].Number != 101 || got[1].Number != 102 {
		t.Fatalf("bundle sequence = [#%d #%d], want #101 (dependency) before #102 (consumer)",
			got[0].Number, got[1].Number)
	}
}

func TestBundleWorkPackages_ChildBlockedOutsideTheBundleStaysOut(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile,
			github.IssueDependency{Key: "test-org/console#900"}),
	)

	singles, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 0 {
		t.Fatalf("bundles = %d, want 0: #102 is blocked by an issue outside the family", len(bundles))
	}
	// #102 returns to the singles list, where the existing blocked partition
	// defers it exactly as before.
	found := false
	for _, single := range singles {
		if single.Number == 102 {
			found = true
		}
	}
	if !found {
		t.Fatal("#102 must return to the singles list, not vanish")
	}
}

func TestBundleWorkPackages_RootNotOfferedMeansNoBundle(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	children := []github.Issue{
		{Repo: "test-org/console", Number: 101, Title: "child one", AgeMinutes: 20,
			Body: "edits " + bundleFamilyFile + "\n\n<!-- hive:parent 100 -->"},
		{Repo: "test-org/console", Number: 102, Title: "child two", AgeMinutes: 10,
			Body: "edits " + bundleFamilyFile + "\n\n<!-- hive:parent 100 -->"},
	}
	singles, bundles := s.bundleWorkPackages(children)
	if len(bundles) != 0 {
		t.Fatalf("bundles = %d, want 0: the claim lands on the root, so a family whose root is not offered cannot bundle", len(bundles))
	}
	if len(singles) != 2 {
		t.Fatalf("singles = %d, want both children offered", len(singles))
	}
}

func TestFormatIssueList_RendersWorkPackage(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(102, 10, "rows split in "+bundleFamilyFile,
			github.IssueDependency{Key: "test-org/console#101"}),
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
	)
	issues = append(issues, github.Issue{
		Repo: "test-org/console", Number: 105, Title: "unrelated work", AgeMinutes: 5,
		Body: "edits src/pkg/other/widget.go",
	})

	out, failClosed := s.formatIssueListForAgent("architect", issues, false)
	if failClosed {
		t.Fatal("list fail-closed without cause")
	}
	for _, want := range []string{
		"WORK PACKAGE (2 children bundled at dispatch)",
		"claim the ROOT test-org/console#100",
		"why bundled: children edit overlapping file sets (" + bundleFamilyFile + ")",
		"ONE PR for the whole bundle",
		"Fixes #101, Fixes #102",
		"sequence: test-org/console#101 -> test-org/console#102",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("work package render missing %q:\n%s", want, out)
		}
	}
	// The unrelated issue stays a standalone offer.
	if !strings.Contains(out, "unrelated work") {
		t.Errorf("unrelated issue must still be offered separately:\n%s", out)
	}
	// The bundled children are not offered as standalone rows: their only
	// appearance is inside the package.
	if strings.Contains(out, "test-org/console#101 [") {
		t.Errorf("bundled child #101 must not be offered as its own row:\n%s", out)
	}
}

func TestFormatIssueList_ScannerLaneDoesNotBundle(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	scannerOut, _ := s.formatIssueListForAgent("scanner", issues, false)
	if strings.Contains(scannerOut, "WORK PACKAGE") {
		t.Errorf("scanner lane files and decomposes work; it must not be handed implementation bundles:\n%s", scannerOut)
	}
	implOut, _ := s.formatIssueListForAgent("architect", issues, false)
	if !strings.Contains(implOut, "WORK PACKAGE") {
		t.Errorf("implementing lane missing the work package:\n%s", implOut)
	}
}

// scannerKickScheduler builds a scheduler whose scanner lane runs in the
// given mode (empty: the ACMM default table at level), optionally with a
// materialized replica (scanner-4), so a test can pin the kick a filing or an
// implementing scanner receives. The mode is the kick's own view of what the
// relays let the lane do (kickWriteMode).
func scannerKickScheduler(mode string, level int, replica bool) *Scheduler {
	agents := map[string]config.AgentConfig{
		"scanner": {Enabled: true, Mode: mode},
	}
	if replica {
		agents["scanner-4"] = config.AgentConfig{Enabled: true, ReplicaOf: "scanner"}
	}
	var levelPtr *int
	if level > 0 {
		levelPtr = &level
	}
	cfg := &config.Config{
		ACMMLevel:          levelPtr,
		Project:            config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}},
		AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: agents},
	}
	return New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// hivecommons/hive#22685: a scanner whose kick mode can open PRs is
// dispatched to implement, so its kick is bundled exactly like every other
// implementing lane's.
func TestFormatIssueList_ScannerImplementationKickBundles(t *testing.T) {
	s := scannerKickScheduler("ISSUES_AND_PRS", 0, false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	out, _ := s.formatIssueListForAgent("scanner", issues, false)
	if !strings.Contains(out, "WORK PACKAGE (2 children bundled at dispatch)") {
		t.Errorf("an implementing scanner kick must bundle same-file children:\n%s", out)
	}
	if strings.Contains(out, "test-org/console#101 [") {
		t.Errorf("bundled child #101 must not be offered as its own row:\n%s", out)
	}
}

// The filing side of the same distinction: a scanner below ISSUES_AND_PRS
// only files and decomposes, so its kick keeps every child as its own row.
func TestFormatIssueList_ScannerFilingKickKeepsPerChildRows(t *testing.T) {
	s := scannerKickScheduler("ISSUES_ONLY", 0, false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	out, _ := s.formatIssueListForAgent("scanner", issues, false)
	if strings.Contains(out, "WORK PACKAGE") {
		t.Errorf("a filing scanner kick keeps per-child rows; it must not be handed implementation bundles:\n%s", out)
	}
	for _, row := range []string{"test-org/console#101 [", "test-org/console#102 ["} {
		if !strings.Contains(out, row) {
			t.Errorf("filing kick missing the per-child row %q:\n%s", row, out)
		}
	}
}

// The regression from hivecommons/hive#22685: a scanner replica (scanner-4
// on an L6 hive, whose scanner mode comes from the ACMM default table) took
// decomposed children one PR at a time because the lane exemption held on
// its implementing kicks too. Two children with identical file-ref sets must
// arrive as one work package on that path.
func TestFormatIssueList_ScannerReplicaIdenticalFileSetsBundle(t *testing.T) {
	s := scannerKickScheduler("", 6, true)
	const budgetDecisionFile = "src/cmd/hive/api_budget_decision.go"
	issues := bundleFamily(t, "",
		bundleChild(149, 20, "gate the budget decision in "+budgetDecisionFile),
		bundleChild(150, 10, "log the budget decision from "+budgetDecisionFile),
	)

	out, _ := s.formatIssueListForAgent("scanner-4", issues, false)
	for _, want := range []string{
		"WORK PACKAGE (2 children bundled at dispatch)",
		"Fixes #149, Fixes #150",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("implementing scanner replica kick missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "test-org/console#149 [") {
		t.Errorf("bundled child #149 must not be offered as its own row:\n%s", out)
	}
}

func TestBundleDecisionIsVisibleInTheLaneLog(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := &config.Config{Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}}}
	s := New(cfg, logger)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)

	s.bundleWorkPackages(issues)
	logged := buf.String()
	for _, want := range []string{
		"work bundle: same-file children grouped into one work package",
		"root=test-org/console#100",
		"children=test-org/console#101,test-org/console#102",
		"children edit overlapping file sets",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("lane log missing %q:\n%s", want, logged)
		}
	}

	// A separate directive is a decision too: it must be visible with its
	// reason, not silent.
	buf.Reset()
	issues = bundleFamily(t, github.BundleDirectiveSeparate,
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	s.bundleWorkPackages(issues)
	if !strings.Contains(buf.String(), "work bundle: maintainer directive keeps children separate") {
		t.Errorf("lane log missing the separate-directive decision:\n%s", buf.String())
	}
}

// The renewal case from hivecommons/hive#25196: a bundle delivered on an
// earlier render was logged only once, so the kick that actually carried it
// (a renewal of the held bundle) had no lane-log trace. Every render must
// log the package with its delivery state.
func TestBundleRenewalIsVisibleInTheLaneLog(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	cfg := &config.Config{Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}}}
	s := New(cfg, logger)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	first := &bundleLease{holder: "fixer", now: leaseT0}
	if _, bundles := s.bundleWorkPackagesLeased(issues, first); len(bundles) != 1 {
		t.Fatalf("first render bundles = %+v, want one", bundles)
	}
	if !strings.Contains(buf.String(), "work bundle: same-file children grouped into one work package") ||
		!strings.Contains(buf.String(), "delivery=delivered") {
		t.Fatalf("first render must log the grouping as delivered:\n%s", buf.String())
	}

	// Second render of the same held bundle: same list, nothing joined.
	buf.Reset()
	second := &bundleLease{holder: "fixer", now: leaseT0.Add(5 * time.Minute)}
	if _, bundles := s.bundleWorkPackagesLeased(issues, second); len(bundles) != 1 {
		t.Fatalf("renewal bundles = %+v, want the held bundle re-offered", bundles)
	}
	for _, want := range []string{
		"work bundle: held bundle renewed",
		"root=test-org/console#100",
		"children=test-org/console#101,test-org/console#102",
		"children edit overlapping file sets",
		"delivery=delivered",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("renewal lane log missing %q:\n%s", want, buf.String())
		}
	}

	// A renewal whose children are all in flight (only the root is offered)
	// is withheld from the list, and the log says so.
	buf.Reset()
	third := &bundleLease{holder: "fixer", now: leaseT0.Add(10 * time.Minute)}
	if _, bundles := s.bundleWorkPackagesLeased(issues[:1], third); len(bundles) != 0 {
		t.Fatalf("in-flight renewal bundles = %+v, want none offered", bundles)
	}
	for _, want := range []string{
		"work bundle: held bundle renewed",
		"root=test-org/console#100",
		"children=test-org/console#101,test-org/console#102",
		"delivery=withheld",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("in-flight renewal lane log missing %q:\n%s", want, buf.String())
		}
	}
}

func TestBundleWorkPackages_ProseDirectiveOnRootIsHonored(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	// The plain-language form a maintainer writes by hand, as on #22310.
	root := github.Issue{Repo: "test-org/console", Number: 200, Title: "family", AgeMinutes: 30,
		Body: "Dispatch directive for the family: CONSOLIDATE. Implement them as ONE PR PER ROOT."}
	issues := []github.Issue{
		root,
		{Repo: "test-org/console", Number: 201, Title: "child one", AgeMinutes: 20,
			Body: "edits " + bundleFamilyFile + "\n\n<!-- hive:parent 200 -->"},
		{Repo: "test-org/console", Number: 202, Title: "child two", AgeMinutes: 10,
			Body: "edits src/pkg/other/widget.go\n\n<!-- hive:parent 200 -->"},
	}

	_, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 1 || len(bundles[0].Children) != 2 {
		t.Fatalf("bundles = %+v, want one package covering both children per the prose directive", bundles)
	}
}

// The decompose-time stamp (#22364): the issue relay appends the marker the
// directive parser reads to the root's body when it files the children, so a
// root body shaped exactly like the relay's output - plain tracker prose
// plus github.BundleDirectiveMarker - bundles the whole family, children
// editing disjoint files included.
func TestBundleWorkPackages_DecomposeTimeStampBundlesFamily(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	root := github.Issue{Repo: "test-org/console", Number: 100, Title: "effective models family", AgeMinutes: 30,
		Body: "Tracker for the effective-models work.\n\n" + github.BundleDirectiveMarker(github.BundleDirectiveConsolidate)}
	issues := append([]github.Issue{root},
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
	)
	for i := range issues {
		if i == 0 {
			continue
		}
		issues[i].Repo = "test-org/console"
		issues[i].Body = strings.TrimRight(issues[i].Body, "\n") + "\n\n<!-- hive:parent 100 -->"
	}

	_, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 1 || len(bundles[0].Children) != 2 {
		t.Fatalf("bundles = %+v, want one package carrying both children though their files are disjoint", bundles)
	}
	if bundles[0].Directive != github.BundleDirectiveConsolidate {
		t.Fatalf("bundle directive = %q, want consolidate read off the stamped marker", bundles[0].Directive)
	}
}

// A root decomposed before the stamp existed carries no marker: the default
// overlap rule still decides for it, same-file children bundling and
// disjoint-file children staying separate.
func TestBundleWorkPackages_PreStampRootFallsBackToOverlapRule(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	sameFile := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
	)
	if _, bundles := s.bundleWorkPackages(sameFile); len(bundles) != 1 {
		t.Fatalf("same-file children of an unmarked root: bundles = %d, want 1 by the overlap rule", len(bundles))
	}
	disjoint := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
	)
	singles, bundles := s.bundleWorkPackages(disjoint)
	if len(bundles) != 0 || len(singles) != 3 {
		t.Fatalf("disjoint-file children of an unmarked root: bundles = %d, singles = %d; want 0 and 3 by the overlap rule", len(bundles), len(singles))
	}
}

func TestBundleWorkPackages_SplitFamilyYieldsOnePackagePerFileGroup(t *testing.T) {
	s := newSchedulerWithIoscan(false)
	issues := bundleFamily(t, "",
		bundleChild(101, 20, "min-sample threshold in "+bundleFamilyFile),
		bundleChild(102, 10, "rows split in "+bundleFamilyFile),
		bundleChild(103, 15, "widget fix in src/pkg/other/widget.go"),
		bundleChild(104, 8, "widget polish in src/pkg/other/widget.go"),
	)

	singles, bundles := s.bundleWorkPackages(issues)
	if len(bundles) != 2 {
		t.Fatalf("bundles = %d, want 2 (one per file group):\n%+v", len(bundles), bundles)
	}
	for _, w := range bundles {
		if w.Root.Number != 100 {
			t.Fatalf("bundle root = #%d, want the family root: both packages anchor on one claim", w.Root.Number)
		}
		if len(w.Children) != 2 {
			t.Fatalf("bundle children = %+v, want the two children of its file group", w.Children)
		}
	}
	// Both packages are offered at the root's position, not one of them lost.
	entries := bundleEntries(singles, bundles)
	packages := 0
	for _, e := range entries {
		if e.bundle != nil {
			packages++
		}
	}
	if packages != 2 {
		t.Fatalf("bundleEntries offered %d packages, want 2", packages)
	}
}

func TestBundleCreditMarker_GrowsAndKeepsEarlierCredits(t *testing.T) {
	w := WorkBundle{
		Root: github.Issue{Number: 100},
		Children: []github.Issue{
			{Number: 101, Body: "x\n\n<!-- hive:credit=spektacular,decomposer:scanner -->"},
			{Number: 102, Body: "y\n\n<!-- hive:credit=spektacular,decomposer:scanner -->"},
		},
	}
	want := "<!-- hive:credit=spektacular,decomposer:scanner,consolidator:bundle -->"
	if got := bundleCreditMarker(w); got != want {
		t.Fatalf("bundleCreditMarker = %q, want %q", got, want)
	}
	bare := WorkBundle{Root: github.Issue{Number: 1}, Children: []github.Issue{{Number: 2}}}
	if got := bundleCreditMarker(bare); got != "<!-- hive:credit=consolidator:bundle -->" {
		t.Fatalf("bare bundle marker = %q", got)
	}
}
