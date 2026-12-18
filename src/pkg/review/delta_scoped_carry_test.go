package review

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// scopedCarryOpts gives the planner enough reviewers for a whole default set,
// so the number of kicks a cycle plans is the number of perspectives it
// decided to ask, not the number of free slots.
func scopedCarryOpts() DispatchOptions {
	return deltaOpts(reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4"), reviewer("r5"))
}

func hasPerspective(ps []Perspective, want Perspective) bool {
	for _, p := range ps {
		if p == want {
			return true
		}
	}
	return false
}

// docsOnlyDeltaPR is a PR at the new head whose compare from the reviewed head
// touches documentation and changelog files only, at a size above the trivial
// threshold (so the plain re-stamp does not apply).
func docsOnlyDeltaPR(head string) PullRequest {
	pr := dispatchPR(head)
	pr.DeltaDiff = knownDelta("old",
		DeltaFile{Path: "docs/guide.md", Additions: 40, Deletions: 4},
		DeltaFile{Path: "changelog.d/changed-1-note.md", Additions: 3},
	)
	return pr
}

// TestScopedDeltaCarryKeepsOutOfScopePerspectives: a push that changes only
// documentation under a merge-eligible approve costs the two perspectives a
// docs change can move, not a full five-perspective re-review. The three code
// perspectives are carried, and the carry is recorded on the new head rather
// than implied.
func TestScopedDeltaCarryKeepsOutOfScopePerspectives(t *testing.T) {
	art := Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
	plan := PlanDispatch([]PullRequest{docsOnlyDeltaPR("new")}, art, DispatchState{}, scopedCarryOpts())

	got := kickedPerspectives(plan)
	if len(got) != len(DeltaDocsOnlyFocusPerspectives) {
		t.Fatalf("kicked %v, want only %v", got, DeltaDocsOnlyFocusPerspectives)
	}
	for _, p := range DeltaDocsOnlyFocusPerspectives {
		if !hasPerspective(got, p) {
			t.Fatalf("kicked %v, missing focus perspective %s", got, p)
		}
	}
	for _, p := range DeltaCodeCarryPerspectives {
		if hasPerspective(got, p) {
			t.Fatalf("carried perspective %s was asked again: %v", p, got)
		}
	}
	if len(plan.DeltaRestamps) != 1 {
		t.Fatalf("carry not recorded: %d restamps", len(plan.DeltaRestamps))
	}
	agg := plan.DeltaRestamps[0].Aggregate
	if agg.HeadSHA != "new" || agg.Verdict != VerdictIncomplete {
		t.Fatalf("carry aggregate = head %s verdict %s, want new/incomplete", agg.HeadSHA, agg.Verdict)
	}
	if len(agg.Delta.CarriedPerspectives) != len(DeltaCodeCarryPerspectives) {
		t.Fatalf("recorded carried = %v, want %v", agg.Delta.CarriedPerspectives, DeltaCodeCarryPerspectives)
	}
	for _, p := range DeltaCodeCarryPerspectives {
		if agg.Perspectives[p] != VerdictApprove {
			t.Fatalf("carried %s recorded as %q, want approve", p, agg.Perspectives[p])
		}
	}
}

// TestScopedDeltaCarryRefusedForInScopeChange: a push that touches code asks
// every perspective again. A code change is inside all five scopes, so the
// carry never applies and the head costs the full re-review it always did.
func TestScopedDeltaCarryRefusedForInScopeChange(t *testing.T) {
	pr := dispatchPR("new")
	pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "src/main.go", Additions: 40, Deletions: 4})
	art := Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
	plan := PlanDispatch([]PullRequest{pr}, art, DispatchState{}, scopedCarryOpts())
	if len(plan.ReviewKicks) != len(DefaultPerspectives) {
		t.Fatalf("in-scope change kicked %v, want the whole set", kickedPerspectives(plan))
	}
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("in-scope change recorded a carry: %+v", plan.DeltaRestamps)
	}
}

// TestScopedDeltaCarryFallsBackWhenUnmappable: when the change to perspective
// mapping cannot be established the planner reviews in full. That covers an
// unknown compare, a delta file a prior finding named, a prior verdict that is
// not a merge-eligible approve, and a perspective outside the two carry groups.
func TestScopedDeltaCarryFallsBackWhenUnmappable(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(pr *PullRequest, opts *DispatchOptions) Artifact
		wantFull bool
	}{
		{
			name: "compare not fetched",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = nil
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "delta touches a previously flagged file",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "docs/guide.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour), flagged("docs/guide.md", 12, "the example is wrong"))}}
			},
		},
		{
			name: "prior verdict is not merge-eligible",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
				prior.MergeEligible = false
				return Artifact{Items: []Aggregate{prior}}
			},
		},
		{
			name: "perspective set carries one outside both groups",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				opts.Perspectives = opts.Perspectives.WithPlanMatch()
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			// src/policies is agent instruction text, including the reviewer
			// policy itself: a change there is security-relevant, not docs.
			name: "policy markdown is not docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "src/policies/security-reviewer.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "repository configuration markdown is not docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: ".github/copilot-instructions.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			// Root agent instructions are injected into every kick and
			// override hive defaults: the security perspective must re-judge.
			name: "root agent-instruction markdown is not docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "AGENTS.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "governance markdown is not docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "SECURITY.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "injected knowledge markdown is not docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "src/docs/knowledge/ci-is-the-verdict.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "a program living in a docs tree",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "docs/readme/render-charts.mjs", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "an example script living in a docs tree",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "docs/bootstrap.sh.example", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			// A rename changes both paths: a .go file moved into docs/ still
			// changed Go code.
			name: "a code file renamed into docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "docs/example.md", PreviousPath: "src/example.go", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
		{
			name: "a doc renamed out of docs",
			mutate: func(pr *PullRequest, opts *DispatchOptions) Artifact {
				pr.DeltaDiff = knownDelta("old", DeltaFile{Path: "src/notes.txt", PreviousPath: "docs/notes.md", Additions: 40})
				return Artifact{Items: []Aggregate{priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))}}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := docsOnlyDeltaPR("new")
			opts := scopedCarryOpts()
			art := tt.mutate(&pr, &opts)
			plan := PlanDispatch([]PullRequest{pr}, art, DispatchState{}, opts)
			if len(plan.DeltaRestamps) != 0 {
				t.Fatalf("unmappable change recorded a carry: %+v", plan.DeltaRestamps)
			}
			for _, p := range DeltaCodeCarryPerspectives {
				if !hasPerspective(kickedPerspectives(plan), p) {
					t.Fatalf("unmappable change did not re-review %s: %v", p, kickedPerspectives(plan))
				}
			}
		})
	}
}

// TestFoldScopedDeltaCarrySettlesOnReportedPlusCarried: once the perspectives
// the delta moved report on the new head, the aggregate settles on those plus
// the carried ones, so the head is not left asking the carried perspectives on
// every later cycle (the "silently dropped to 1/5" failure the carry exists to
// avoid).
func TestFoldScopedDeltaCarrySettlesOnReportedPlusCarried(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, Files: []string{"docs/guide.md"}, ChangedLines: 40}
	carried := append([]Perspective(nil), DeltaCodeCarryPerspectives...)
	prev := scopedCarryAggregate(prior, pr, ctx, carried, deltaNow)

	fresh := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		// The production shape: a delta-dispatched report stamps
		// DeltaPreviousHead and aggregateReports writes this minimal Delta,
		// so a fresh aggregate is never Delta-nil.
		Delta: &DeltaReviewInfo{PreviousHead: "old"},
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictApprove,
			PerspectiveIntentAlignment: VerdictApprove,
		},
	}
	got := foldScopedDeltaCarry(prev, fresh)
	if got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("folded verdict = %s eligible=%v, want approve/true", got.Verdict, got.MergeEligible)
	}
	for _, p := range DefaultPerspectives {
		if got.Perspectives[p] != VerdictApprove {
			t.Fatalf("folded aggregate missing %s: %v", p, got.Perspectives)
		}
	}
	if got.Delta == nil || len(got.Delta.CarriedPerspectives) != len(carried) {
		t.Fatalf("fold did not keep the carry record: %+v", got.Delta)
	}
}

// TestFoldScopedDeltaCarryWaitsForEveryOwedPerspective: the two perspectives a
// docs delta moves report independently, so the collect after the first one is
// itself incomplete. The fold must not settle there: the second perspective
// was never asked, and folding would mark the head approve and re-fold the
// same one-report item on every later cycle.
func TestFoldScopedDeltaCarryWaitsForEveryOwedPerspective(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, Files: []string{"docs/guide.md"}, ChangedLines: 40}
	carry := scopedCarryAggregate(prior, pr, ctx, append([]Perspective(nil), DeltaCodeCarryPerspectives...), deltaNow)

	// First collect: docs-currency alone. intent-alignment is still owed.
	first := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		// Production shape: the fresh aggregate already carries the minimal
		// Delta the delta-dispatched report stamped.
		Delta:        &DeltaReviewInfo{PreviousHead: "old"},
		Perspectives: map[Perspective]Verdict{PerspectiveDocsCurrency: VerdictApprove},
	}
	afterFirst := foldScopedDeltaCarry(carry, first)
	if afterFirst.Verdict == VerdictApprove || afterFirst.MergeEligible {
		t.Fatalf("fold settled with intent-alignment still owed: %s eligible=%v", afterFirst.Verdict, afterFirst.MergeEligible)
	}
	if afterFirst.Perspectives[PerspectiveDocsCurrency] != VerdictApprove {
		t.Fatal("fold dropped the reported focus perspective")
	}
	if _, ok := afterFirst.Perspectives[PerspectiveIntentAlignment]; ok {
		t.Fatal("fold invented a verdict for a perspective that has not reported")
	}
	for _, p := range DeltaCodeCarryPerspectives {
		if afterFirst.Perspectives[p] != VerdictApprove {
			t.Fatalf("intermediate aggregate lost carried perspective %s", p)
		}
	}
	// The carry record must survive the intermediate write, or the later
	// collect cannot fold it.
	if afterFirst.Delta == nil || len(afterFirst.Delta.CarriedPerspectives) != len(DeltaCodeCarryPerspectives) {
		t.Fatalf("intermediate aggregate lost the carry record: %+v", afterFirst.Delta)
	}

	// Second collect: the second focus report landed.
	second := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		Delta: &DeltaReviewInfo{PreviousHead: "old"},
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictApprove,
			PerspectiveIntentAlignment: VerdictApprove,
		},
	}
	got := foldScopedDeltaCarry(afterFirst, second)
	if got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("fold did not settle once both owed perspectives reported: %s eligible=%v", got.Verdict, got.MergeEligible)
	}
	for _, p := range DefaultPerspectives {
		if got.Perspectives[p] != VerdictApprove {
			t.Fatalf("settled aggregate missing %s: %v", p, got.Perspectives)
		}
	}
	// The settled aggregate must keep the carry record: the dashboard reads
	// CarriedPerspectives to accept the carried half without a bundle verdict
	// for this head (trackerBundleApproves).
	if got.Delta == nil || len(got.Delta.CarriedPerspectives) != len(DeltaCodeCarryPerspectives) {
		t.Fatalf("settled aggregate lost the carry record: %+v", got.Delta)
	}
}

// TestFoldScopedDeltaCarryNeedsItsOwedSet: a carry record that does not say
// which perspectives it owes (one written before OwedPerspectives existed) is
// never folded: without the owed set the fold cannot prove the reviewed half
// of the head reported.
func TestFoldScopedDeltaCarryNeedsItsOwedSet(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, ChangedLines: 40}
	prev := scopedCarryAggregate(prior, pr, ctx, append([]Perspective(nil), DeltaCodeCarryPerspectives...), deltaNow)
	prev.Delta.OwedPerspectives = nil
	fresh := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		// The production shape: a delta-dispatched report stamps
		// DeltaPreviousHead and aggregateReports writes this minimal Delta,
		// so a fresh aggregate is never Delta-nil.
		Delta: &DeltaReviewInfo{PreviousHead: "old"},
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictApprove,
			PerspectiveIntentAlignment: VerdictApprove,
		},
	}
	if got := foldScopedDeltaCarry(prev, fresh); got.Verdict == VerdictApprove {
		t.Fatal("fold settled without its owed set")
	}
}

// TestFoldScopedDeltaCarryNeverChangesAFreshVerdict: the fold is the one place
// a carried verdict could launder an unreviewed change into a settled state, so
// it acts only on an equally shaped approve: a fresh changes_requested or
// requires_human keeps its verdict, and a fresh report for a carried
// perspective is never overwritten.
func TestFoldScopedDeltaCarryNeverChangesAFreshVerdict(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, ChangedLines: 40}
	prev := scopedCarryAggregate(prior, pr, ctx, append([]Perspective(nil), DeltaCodeCarryPerspectives...), deltaNow)

	changes := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictChangesRequested, FixCycle: true,
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictChangesRequested,
			PerspectiveIntentAlignment: VerdictApprove,
		},
	}
	if got := foldScopedDeltaCarry(prev, changes); got.Verdict != VerdictChangesRequested || got.MergeEligible {
		t.Fatalf("fold changed a changes_requested verdict: %s eligible=%v", got.Verdict, got.MergeEligible)
	}

	dissent := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictApprove,
			PerspectiveIntentAlignment: VerdictApprove,
			PerspectiveSecurity:        VerdictChangesRequested,
		},
	}
	got := foldScopedDeltaCarry(prev, dissent)
	if got.Perspectives[PerspectiveSecurity] != VerdictChangesRequested {
		t.Fatal("fold overwrote a fresh verdict for a carried perspective")
	}
	if got.Verdict == VerdictApprove {
		t.Fatal("fold settled a head whose carried perspective dissented")
	}
}

// TestDeltaScopedCarryRequiresBothFocusPerspectives: the carry reviews only
// what the delta moves, so a set that leaves one of those perspectives out
// would settle a docs delta nobody read. It falls back to the full review.
func TestDeltaScopedCarryRequiresBothFocusPerspectives(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, Files: []string{"docs/guide.md"}, ChangedLines: 40}
	diff := *pr.DeltaDiff

	if got := deltaScopedCarry(prior, diff, ctx, DispatchOptions{}); len(got) != len(DeltaCodeCarryPerspectives) {
		t.Fatalf("default set carried %v, want %v", got, DeltaCodeCarryPerspectives)
	}

	docsOnly, err := NewPerspectiveSet([]string{string(PerspectiveDocsCurrency), string(PerspectiveIntentAlignment)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaScopedCarry(prior, diff, ctx, DispatchOptions{Perspectives: docsOnly}); got != nil {
		t.Fatalf("a set with no code perspective carried %v", got)
	}

	codeOnly, err := NewPerspectiveSet([]string{string(PerspectiveCorrectness), string(PerspectiveSecurity), string(PerspectiveStyle)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaScopedCarry(prior, diff, ctx, DispatchOptions{Perspectives: codeOnly}); got != nil {
		t.Fatalf("a set with no focus perspective carried %v", got)
	}
}

// TestScopedCarryReasonFallsBackWithoutNote: the fold's reason line uses the
// carry's note when it has one and names the carried set otherwise, so an
// older carry record with no note still says what was carried.
func TestScopedCarryReasonFallsBackWithoutNote(t *testing.T) {
	got := scopedCarryReason(&DeltaReviewInfo{PreviousHead: "old", CarriedPerspectives: []Perspective{PerspectiveStyle, PerspectiveCorrectness}})
	if !strings.Contains(got, "correctness, style") || !strings.Contains(got, shortSHA("old")) {
		t.Fatalf("reason = %q, want the carried set and the previous head", got)
	}
	noted := scopedCarryReason(&DeltaReviewInfo{PreviousHead: "old", Note: "documentation only"})
	if !strings.Contains(noted, "documentation only") {
		t.Fatalf("reason = %q, want the note", noted)
	}
}

// TestFoldScopedDeltaCarryNeedsRecordedEligibility: the fold restores merge
// eligibility only when the carry recorded that the verdict it came from was
// merge-eligible. A carry record without it leaves the head as the collect
// produced it.
func TestFoldScopedDeltaCarryNeedsRecordedEligibility(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, ChangedLines: 40}
	prev := scopedCarryAggregate(prior, pr, ctx, append([]Perspective(nil), DeltaCodeCarryPerspectives...), deltaNow)
	prev.Delta.CarriedFromMergeEligible = false
	fresh := Aggregate{
		Repo: "acme/hive", Number: 7, HeadSHA: "new", Verdict: VerdictIncomplete,
		// The production shape: a delta-dispatched report stamps
		// DeltaPreviousHead and aggregateReports writes this minimal Delta,
		// so a fresh aggregate is never Delta-nil.
		Delta: &DeltaReviewInfo{PreviousHead: "old"},
		Perspectives: map[Perspective]Verdict{
			PerspectiveDocsCurrency:    VerdictApprove,
			PerspectiveIntentAlignment: VerdictApprove,
		},
	}
	if got := foldScopedDeltaCarry(prev, fresh); got.Verdict != VerdictIncomplete || got.MergeEligible {
		t.Fatalf("fold settled without recorded eligibility: %s eligible=%v", got.Verdict, got.MergeEligible)
	}
	// A fresh aggregate with no perspective map at all is still foldable.
	fresh.Perspectives = nil
	if got := foldScopedDeltaCarry(prev, fresh); got.Verdict == VerdictApprove {
		t.Fatal("fold settled an empty fresh aggregate")
	}
	// An aggregate that is not a carry is passed through untouched.
	if got := foldScopedDeltaCarry(Aggregate{}, fresh); !reflect.DeepEqual(got, fresh) {
		t.Fatal("fold changed an aggregate with no carry record")
	}
}

// TestScopedCarryAggregateIsIncomplete: the carry record must not settle the
// head by itself. It holds the carried approves and owes the focus
// perspectives, so the planner asks them and nothing is settled before they
// report.
func TestScopedCarryAggregateIsIncomplete(t *testing.T) {
	prior := priorAggregate("old", VerdictApprove, deltaNow.Add(-time.Hour))
	pr := docsOnlyDeltaPR("new")
	ctx := DeltaContext{PreviousHead: "old", PreviousVerdict: VerdictApprove, DiffKnown: true, DocsOnly: true, ChangedLines: 40}
	agg := scopedCarryAggregate(prior, pr, ctx, []Perspective{PerspectiveCorrectness}, deltaNow)
	if agg.Verdict != VerdictIncomplete || agg.MergeEligible {
		t.Fatalf("carry aggregate = %s eligible=%v, want incomplete/not eligible", agg.Verdict, agg.MergeEligible)
	}
	if agg.Delta == nil || !agg.Delta.CarriedFromMergeEligible {
		t.Fatalf("carry aggregate did not record the prior's merge eligibility: %+v", agg.Delta)
	}
	if len(agg.Perspectives) != 1 || agg.Perspectives[PerspectiveCorrectness] != VerdictApprove {
		t.Fatalf("carry aggregate perspectives = %v", agg.Perspectives)
	}
	for _, p := range DeltaDocsOnlyFocusPerspectives {
		if !hasPerspective(agg.Owed, p) {
			t.Fatalf("carry aggregate owes %v, want %v", agg.Owed, DeltaDocsOnlyFocusPerspectives)
		}
		if !hasPerspective(agg.Delta.OwedPerspectives, p) {
			t.Fatalf("carry record owes %v, want %v", agg.Delta.OwedPerspectives, DeltaDocsOnlyFocusPerspectives)
		}
	}
}
