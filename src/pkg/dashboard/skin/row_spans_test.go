package skin

import (
	"testing"
)

// layoutFor builds a one-block spoke skin from a section order, a span map and
// only:true so the row under test is the whole rendered grid.
func layoutFor(order []string, spans map[string]string) Skin {
	return Skin{
		Spec: Spec{
			Layouts: map[string]FormFactorLayouts{
				"spoke": {
					"base": Layout{Order: order, Spans: spans, Only: true},
				},
			},
		},
	}
}

func spanOf(snap LayoutSnapshot, id string) string {
	if s, ok := snap.Spans[id]; ok {
		return s
	}
	return "full"
}

// A half or third span only makes sense when the sections behind it fill the
// rest of its row; otherwise the row is left with an empty gap. A lone half is
// promoted to full, a half pair stays half.
func TestLoneHalfIsPromoted(t *testing.T) {
	lone := CompileLayout(layoutFor([]string{"runs-section", "advisory-section"},
		map[string]string{"runs-section": "half"}), "spoke", "base")
	if got := spanOf(lone, "runs-section"); got != "full" {
		t.Errorf("lone half runs-section = %q, want full (an empty half row wastes the row)", got)
	}
	pair := CompileLayout(layoutFor([]string{"runs-section", "repos-section"},
		map[string]string{"runs-section": "half", "repos-section": "half"}), "spoke", "base")
	if spanOf(pair, "runs-section") != "half" || spanOf(pair, "repos-section") != "half" {
		t.Errorf("half pair = %q/%q, want half/half", spanOf(pair, "runs-section"), spanOf(pair, "repos-section"))
	}
}

// Three thirds fill the twelve-column row; a partial third group has no
// siblings to complete it and is promoted.
func TestThirdGroupsFillOrPromote(t *testing.T) {
	trio := CompileLayout(layoutFor(
		[]string{"runs-section", "repos-section", "review-queue-section"},
		map[string]string{"runs-section": "third", "repos-section": "third", "review-queue-section": "third"}), "spoke", "base")
	for _, id := range []string{"runs-section", "repos-section", "review-queue-section"} {
		if got := spanOf(trio, id); got != "third" {
			t.Errorf("third trio %s = %q, want third", id, got)
		}
	}
	partial := CompileLayout(layoutFor(
		[]string{"runs-section", "repos-section"},
		map[string]string{"runs-section": "third", "repos-section": "third"}), "spoke", "base")
	for _, id := range []string{"runs-section", "repos-section"} {
		if got := spanOf(partial, id); got != "full" {
			t.Errorf("partial third group %s = %q, want full", id, got)
		}
	}
}

// A half plus a third under-fills the row (6+4) and is promoted too.
func TestHalfPlusThirdIsPromoted(t *testing.T) {
	snap := CompileLayout(layoutFor([]string{"runs-section", "repos-section"},
		map[string]string{"runs-section": "half", "repos-section": "third"}), "spoke", "base")
	if spanOf(snap, "runs-section") != "full" || spanOf(snap, "repos-section") != "full" {
		t.Errorf("half+third = %q/%q, want full/full", spanOf(snap, "runs-section"), spanOf(snap, "repos-section"))
	}
}

// The Control panel full-width invariant runs before the row check, so a half
// next to it is orphaned and promoted.
func TestControlPanelInvariantFeedsRowCheck(t *testing.T) {
	snap := CompileLayout(layoutFor([]string{"agents-section", "runs-section"},
		map[string]string{"agents-section": "half", "runs-section": "half"}), "spoke", "base")
	if got := spanOf(snap, "agents-section"); got != "full" {
		t.Errorf("agents-section = %q, want full", got)
	}
	if got := spanOf(snap, "runs-section"); got != "full" {
		t.Errorf("half orphaned by the Control panel invariant = %q, want full", got)
	}
}

// hiddenSections returns ids the compiled snapshot hides, and asideSections the
// ids placed in the aside region; neither occupies a main-grid row.
func hiddenSections(snap LayoutSnapshot) map[string]bool {
	out := map[string]bool{}
	for id, hidden := range snap.Hidden {
		if hidden {
			out[id] = true
		}
	}
	return out
}

func asideSections(snap LayoutSnapshot) map[string]bool {
	out := map[string]bool{}
	for _, id := range snap.Regions["aside"] {
		out[id] = true
	}
	return out
}

// assertNoEmptyRowGap walks the rendered order the way the grid packs it and
// fails when a half/third run does not fill its twelve columns.
func assertNoEmptyRowGap(t *testing.T, label string, snap LayoutSnapshot) {
	t.Helper()
	hidden, aside := hiddenSections(snap), asideSections(snap)
	col := func(id string) int {
		if c, ok := SpanColumns[spanOf(snap, id)]; ok {
			return c
		}
		return SpanColumns["full"]
	}
	partial := func(id string) bool {
		s := spanOf(snap, id)
		return s == "half" || s == "third"
	}
	for i := 0; i < len(snap.Layout.Main); {
		id := snap.Layout.Main[i]
		if hidden[id] || aside[id] || !partial(id) {
			i++
			continue
		}
		total, end := col(id), i+1
		for end < len(snap.Layout.Main) && total < SpanColumns["full"] {
			next := snap.Layout.Main[end]
			if hidden[next] {
				end++
				continue
			}
			if aside[next] || !partial(next) {
				break
			}
			total += col(next)
			end++
		}
		if total != SpanColumns["full"] {
			t.Errorf("%s: row starting at %s fills %d of %d columns — empty gap", label, id, total, SpanColumns["full"])
		}
		i = end
	}
}

// Every built-in skin, in every form factor, leaves no empty half/third row.
func TestLaunchSkinsHaveNoEmptyRowGaps(t *testing.T) {
	skins, err := Launchskins()
	if err != nil {
		t.Fatalf("loading launch skins: %v", err)
	}
	formFactors := []string{"base", "phone", "tablet", "desktop", "wide", "tv"}
	for _, s := range skins {
		for _, ff := range formFactors {
			snap := CompileLayout(s, "spoke", ff)
			assertNoEmptyRowGap(t, s.Metadata.ID+" "+ff, snap)
		}
	}
}
