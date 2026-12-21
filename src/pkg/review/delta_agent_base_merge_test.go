package review

import (
	"strings"
	"testing"
	"time"
)

// agentMergeDelta is hivecommons/hivecommons.github.io#429: the hive's agent
// merged main into its PR with git (no web-flow base-sync). The compare from
// the reviewed head lists main's viewport files beside the PR's own; the PR's
// diff against main is links.yml, README.md and a runbook.
func agentMergeDelta(prev string) *DeltaDiff {
	d := knownDelta(prev,
		DeltaFile{Path: ".github/workflows/links.yml", Additions: 24, Deletions: 0},
		DeltaFile{Path: "CONTRIBUTING.md", Additions: 12, Deletions: 0},
		DeltaFile{Path: "README.md", Additions: 6, Deletions: 0},
		DeltaFile{Path: "scripts/viewport-layout.mjs", Additions: 250, Deletions: 0},
		DeltaFile{Path: "scripts/viewport-layout.test.mjs", Additions: 160, Deletions: 0},
		DeltaFile{Path: "style.css", Additions: 8, Deletions: 2},
	)
	d.MergeOwnFilesKnown = true
	d.MergeOwnFiles = []string{".github/workflows/links.yml", "README.md", "runbooks/release-rollback.md"}
	return d
}

// A delta review after an agent's git merge of the base must not hand the
// reviewer the base's files as the PR's change (hivecommons/hive#25781).
func TestPlanDeltaAgentBaseMergeScopesBaseContent(t *testing.T) {
	prior := priorAggregate("sha1", VerdictRequiresHuman, deltaNow.Add(-time.Hour))
	pr := dispatchPR("sha2")
	pr.DeltaDiff = agentMergeDelta("sha1")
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
		"not in this PR's diff against its base: CONTRIBUTING.md, scripts/viewport-layout.mjs, scripts/viewport-layout.test.mjs, style.css",
		"not this PR's change",
		"gh pr diff",
		"The delta is 30 changed line(s) across 2 file(s): .github/workflows/links.yml, README.md",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("delta prompt lacks %q:\n%s", want, msg)
		}
	}
	// The hive-merge wording of #23185 is for proven base-syncs only.
	if strings.Contains(msg, "The hive itself merged the base branch") {
		t.Fatalf("agent merge described as a proven base-sync:\n%s", msg)
	}
}

func TestScopeDeltaMergedBaseContent(t *testing.T) {
	// The base's code file leaves the scope; the PR's docs file stays; DocsOnly
	// is not widened to true by dropping the base's code file.
	diff := knownDelta("sha1",
		DeltaFile{Path: "style.css", Additions: 5},
		DeltaFile{Path: "README.md", Additions: 3},
	)
	diff.MergeOwnFilesKnown = true
	diff.MergeOwnFiles = []string{"README.md"}
	ctx := &DeltaContext{DiffKnown: true, Files: []string{"README.md", "style.css"}, ChangedLines: 8}
	scopeDeltaMergedBaseContent(ctx, *diff)
	if strings.Join(ctx.BaseContent, ",") != "style.css" {
		t.Fatalf("BaseContent = %v, want [style.css]", ctx.BaseContent)
	}
	if strings.Join(ctx.Files, ",") != "README.md" || ctx.ChangedLines != 3 || ctx.DocsOnly {
		t.Fatalf("scope: files=%v lines=%d docsOnly=%v, want [README.md] 3 false", ctx.Files, ctx.ChangedLines, ctx.DocsOnly)
	}
	// A rename into the PR's files stays in scope through its old or new path.
	ren := knownDelta("sha1", DeltaFile{Path: "docs/new.md", PreviousPath: "docs/old.md", Additions: 1})
	ren.MergeOwnFilesKnown = true
	ren.MergeOwnFiles = []string{"docs/old.md"}
	ctx = &DeltaContext{DiffKnown: true, Files: []string{"docs/new.md"}, ChangedLines: 1}
	scopeDeltaMergedBaseContent(ctx, *ren)
	if len(ctx.BaseContent) != 0 || len(ctx.Files) != 1 {
		t.Fatalf("renamed PR file dropped: %+v", ctx)
	}
	// Unknown own files, or a proven base-sync, leave the context as it was.
	for name, d := range map[string]*DeltaDiff{
		"own files unknown": knownDelta("sha1", DeltaFile{Path: "style.css", Additions: 5}),
		"proven base-sync":  func() *DeltaDiff { x := agentMergeDelta("sha1"); x.BaseSync = true; return x }(),
	} {
		ctx = &DeltaContext{DiffKnown: true, Files: []string{"style.css"}, ChangedLines: 5}
		scopeDeltaMergedBaseContent(ctx, *d)
		if len(ctx.BaseContent) != 0 || len(ctx.Files) != 1 || ctx.ChangedLines != 5 {
			t.Fatalf("%s: context changed: %+v", name, ctx)
		}
	}
}
