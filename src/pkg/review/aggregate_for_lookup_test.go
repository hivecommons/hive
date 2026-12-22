package review

import (
	"testing"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// AggregateFor normalizes the aggregate it returns and leaves the artifact's
// other aggregates alone: it matches on identity first, so a lookup does not
// run the routing normalization over every recorded aggregate
// (hivecommons/hive#26188).
func TestAggregateForNormalizesOnlyTheMatch(t *testing.T) {
	raw := func(number int) Aggregate {
		return Aggregate{
			Repo: "o/r", Number: number, HeadSHA: "abc123",
			Verdict: VerdictRequiresHuman, RequiresHuman: true,
			Findings: []PerspectiveFinding{{Perspective: PerspectiveCorrectness,
				Finding: outputschema.Finding{Title: "nil map write", Summary: "guard the map", File: "a.go", Line: 3}}},
			Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictRequiresHuman},
		}
	}
	artifact := Artifact{Items: []Aggregate{raw(1), raw(2)}}
	if got := raw(1).Normalize(); got.Verdict != VerdictChangesRequested {
		t.Fatalf("fixture is not one Normalize reroutes: %+v", got)
	}

	got, ok := artifact.AggregateFor("o/r", 2, "abc123")
	if !ok {
		t.Fatal("the recorded aggregate was not found")
	}
	if got.Verdict != VerdictChangesRequested || got.RequiresHuman || !got.FixCycle {
		t.Fatalf("the returned aggregate is not normalized: verdict=%s requires_human=%v fix_cycle=%v", got.Verdict, got.RequiresHuman, got.FixCycle)
	}
	if v := artifact.Items[0].Perspectives[PerspectiveCorrectness]; v != VerdictRequiresHuman {
		t.Fatalf("a lookup of #2 normalized #1 (its perspective now reads %s)", v)
	}
	if _, ok := artifact.AggregateFor("o/r", 3, "abc123"); ok {
		t.Fatal("found an aggregate for a PR that has none")
	}
	if _, ok := artifact.AggregateFor("o/r", 2, "ffff00"); ok {
		t.Fatal("found an aggregate for a head that has none")
	}
}
