package review

import (
	"strings"
	"testing"
	"time"
)

// baseRiskDelta is the case in hivecommons/hive#23185: the base's own review
// flipped the Tier 1/2 review value in risk-config.json (an owner decision,
// merged on the base earlier), and the hive then merged that base into a PR
// whose only own change is AGENTS.md. The compare from the PR's reviewed head
// to the merge head lists the base's files and nothing of the PR's.
func baseRiskDelta(prev string) *DeltaDiff {
	d := knownDelta(prev,
		DeltaFile{Path: "docs/risk-tiers.md", Additions: 20, Deletions: 4},
		DeltaFile{Path: "risk-config.json", Additions: 2, Deletions: 2},
	)
	d.BaseSync = true
	d.BaseFiles = []string{"docs/risk-tiers.md", "risk-config.json"}
	d.PRFiles = []string{"AGENTS.md"}
	return d
}

// A delta review of a head that is only the hive's own merge of the base must
// not ask the reviewer to judge the base's changes, so the security
// perspective cannot charge a Tier 1 policy change to the PR and park it for
// the owner (hivecommons/hive#23185).
func TestPlanDeltaBaseMergeDoesNotChargeTheBaseToThePR(t *testing.T) {
	prior := priorAggregate("sha1", VerdictRequiresHuman, deltaNow.Add(-time.Hour))
	pr := dispatchPR("sha2")
	pr.DeltaDiff = baseRiskDelta("sha1")
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{prior}}, DispatchState{}, deltaOpts(reviewer("r1")))
	if len(plan.DeltaRestamps) != 0 || len(plan.ReviewKicks) != 1 {
		t.Fatalf("kicks=%d restamps=%+v, want one delta review", len(plan.ReviewKicks), plan.DeltaRestamps)
	}
	k := plan.ReviewKicks[0]
	if k.DeltaPreviousHead != "sha1" {
		t.Fatalf("not a delta kick: %+v", k)
	}
	msg := k.Message
	for _, want := range []string{
		"The hive itself merged the base branch into this PR at head sha2",
		"they are NOT this PR's change",
		"risk-config.json",
		"docs/risk-tiers.md",
		"The PR's own change since the previous head is empty",
		"never changes the verdict",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("delta prompt lacks %q:\n%s", want, msg)
		}
	}
	// The base's files are not the delta the reviewer is asked to review: the
	// unreviewed compare is not handed over as the PR's change.
	for _, unwanted := range []string{
		"Review ONLY what changed since that head",
		"The delta is",
	} {
		if strings.Contains(msg, unwanted) {
			t.Fatalf("delta prompt still scopes the review to the base merge (%q):\n%s", unwanted, msg)
		}
	}
}

// A base merge that also touches a file the PR changes stays in scope, because
// the merge result of that file holds the PR's own hunks; only the base's own
// files leave the scope.
func TestPlanDeltaBaseMergeKeepsFilesThePRAlsoChanges(t *testing.T) {
	diff := baseSyncDelta("sha1")
	diff.PRFiles = append(diff.PRFiles, "elements/valkey/valkey.bst")
	plan := planBaseSync(t, priorAggregate("sha1", VerdictApprove, deltaNow.Add(-2*time.Hour)), diff, deltaOpts(reviewer("r1")))
	if len(plan.DeltaRestamps) != 0 || len(plan.ReviewKicks) != 1 {
		t.Fatalf("kicks=%d restamps=%+v, want one delta review", len(plan.ReviewKicks), plan.DeltaRestamps)
	}
	msg := plan.ReviewKicks[0].Message
	if !strings.Contains(msg, "The PR's own delta is 300 changed line(s) across 1 file(s): elements/valkey/valkey.bst") {
		t.Fatalf("delta scope did not keep the PR's own file:\n%s", msg)
	}
	if !strings.Contains(msg, "the base's lines in it are the base's") {
		t.Fatalf("intersecting file not called out:\n%s", msg)
	}
}

func TestScopeDeltaBaseMerge(t *testing.T) {
	// The base's docs-only change is no longer a docs-only delta for the PR.
	ctx := &DeltaContext{}
	scopeDeltaBaseMerge(ctx, *baseRiskDelta("sha1"))
	if len(ctx.BaseMerge) != 2 || ctx.BaseMerge[0] != "docs/risk-tiers.md" || ctx.BaseMerge[1] != "risk-config.json" {
		t.Fatalf("BaseMerge = %v", ctx.BaseMerge)
	}
	if len(ctx.Files) != 0 || ctx.ChangedLines != 0 || ctx.DocsOnly {
		t.Fatalf("base files stayed in scope: files=%v lines=%d docsOnly=%v", ctx.Files, ctx.ChangedLines, ctx.DocsOnly)
	}
	// Whitespace in the compare's paths matches the base's list.
	diff := baseRiskDelta("sha1")
	diff.Files[1].Path = " risk-config.json "
	if got := scopeFiles(diff); len(got) != 0 {
		t.Fatalf("whitespace path kept in scope: %v", got)
	}
	// A diff that is not a hive base-sync is left exactly as it was.
	plain := knownDelta("sha1", DeltaFile{Path: "pkg/a/a.go", Additions: 7})
	ctx = &DeltaContext{DiffKnown: true, Files: []string{"pkg/a/a.go"}, ChangedLines: 7}
	scopeDeltaBaseMerge(ctx, *plain)
	if len(ctx.BaseMerge) != 0 || len(ctx.Files) != 1 || ctx.ChangedLines != 7 {
		t.Fatalf("non base-sync delta changed: %+v", ctx)
	}
}

// scopeFiles is the in-scope file list scopeDeltaBaseMerge leaves for diff.
func scopeFiles(diff *DeltaDiff) []string {
	ctx := &DeltaContext{}
	scopeDeltaBaseMerge(ctx, *diff)
	return ctx.Files
}
