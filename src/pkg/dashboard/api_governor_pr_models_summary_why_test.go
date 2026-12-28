package dashboard

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Every summary row says which rule decided its verdict, with the numbers it
// compared (#24950).
func TestPRModelSummaryVerdictWhyPerCode(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Total: 120, Buckets: []governorPRModelBucket{
		{Model: "good-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 38, 2)}},
		{Model: "poor-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 5, 30)}},
		{Model: "mixed-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 6, 0)}},
		{Model: "small-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 3, 3, 0)}},
		{Model: modelfamily.Unknown, Configurations: []governorPRModelConfiguration{summaryConfig("solo", 20, 20, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})

	mixed := summaryRow(t, got, "mixed-model", "solo")
	w := mixed.VerdictWhy
	if w.Code != prModelWhyMixedOverlap || !reflect.DeepEqual(w.Codes, []string{prModelWhyMixedOverlap}) {
		t.Fatalf("mixed why = %+v, want mixed_overlap alone", w)
	}
	if !reflect.DeepEqual(w.ScoreInterval, mixed.ScoreInterval) || !reflect.DeepEqual(w.BaselineInterval, mixed.BaselineInterval) || len(w.BaselineInterval) != 2 {
		t.Fatalf("mixed why intervals = %v vs %v, want the row's %v vs %v", w.ScoreInterval, w.BaselineInterval, mixed.ScoreInterval, mixed.BaselineInterval)
	}
	wantData := fmt.Sprintf("score %.2f–%.2f vs baseline %.2f–%.2f for this hive · 10 merged PRs", w.ScoreInterval[0], w.ScoreInterval[1], w.BaselineInterval[0], w.BaselineInterval[1])
	if w.Data != wantData || w.WouldBeGood || strings.Contains(w.Text, "one person") {
		t.Fatalf("mixed why = %+v, want data %q and no concentration", w, wantData)
	}
	if !strings.HasPrefix(w.Text, "Not clearly better or worse than the baseline yet") {
		t.Fatalf("mixed text = %q", w.Text)
	}

	good := summaryRow(t, got, "good-model", "solo").VerdictWhy
	if good.Code != prModelWhyGood || !strings.Contains(good.Data, fmt.Sprintf("lowest likely score %.2f above baseline lowest %.2f for this hive", good.ScoreInterval[0], good.BaselineInterval[0])) {
		t.Fatalf("good why = %+v", good)
	}
	poor := summaryRow(t, got, "poor-model", "solo").VerdictWhy
	if poor.Code != prModelWhyPoor || !strings.Contains(poor.Data, fmt.Sprintf("highest likely score %.2f below baseline lowest %.2f", poor.ScoreInterval[1], poor.BaselineInterval[0])) {
		t.Fatalf("poor why = %+v", poor)
	}
	small := summaryRow(t, got, "small-model", "solo").VerdictWhy
	if small.Code != prModelWhyNotEnoughData || small.Text != "Not judged yet: 3 merged PRs of the 5 needed." || small.MergedPRs != 3 || small.MinMergedPRs != 5 || small.ScoreInterval != nil {
		t.Fatalf("small why = %+v", small)
	}
	unk := summaryRow(t, got, modelfamily.Unknown, "solo").VerdictWhy
	if unk.Code != prModelWhyNotEnoughData || unk.Text != "Not judged: no model was recorded on these PRs." {
		t.Fatalf("unrecorded why = %+v", unk)
	}
	// The numbers summary stays the reason, unchanged.
	if r := summaryRow(t, got, "small-model", "solo"); r.Reason != "Only 3 merged PRs so far; needs 5 to be judged" {
		t.Fatalf("small reason = %q", r.Reason)
	}
}

// A concentrated row whose range clears the baseline says it cannot be Good
// and that its numbers alone would be.
func TestPRModelSummaryVerdictWhyConcentratedWouldBeGood(t *testing.T) {
	now := time.Now().UTC()
	prs := breadthPRs("solo-model", "org/a", 1, 30, 29, []string{"alice"}, now)
	prs = append(prs, breadthPRs("broad-model", "org/a", 100, 30, 10, []string{"bob", "carol", "dave", "erin", "alice"}, now)...)
	got, _ := breadthSummary(t, prs, now)
	w := breadthRow(t, got, "solo-model").VerdictWhy
	if w.Code != prModelWhyMixedConcentrated || !w.WouldBeGood || w.Contributors != 1 || w.TopContributorShare != 1 {
		t.Fatalf("concentrated why = %+v, want mixed_concentrated with would_be_good", w)
	}
	if want := "Cannot be Good: all of its PRs come from one person, so this mostly measures that person. Its numbers alone would be Good."; w.Text != want {
		t.Fatalf("text = %q, want %q", w.Text, want)
	}
	if !strings.HasPrefix(w.Data, "all PRs from 1 contributor · lowest likely score") || !strings.Contains(w.Data, "for its repos · 30 merged PRs") {
		t.Fatalf("data = %q", w.Data)
	}
}

// A concentrated row that overlaps the baseline names both reasons,
// overlap first.
func TestPRModelSummaryVerdictWhyConcentratedAndOverlap(t *testing.T) {
	now := time.Now().UTC()
	authors := make([]string, 10)
	for i := range authors {
		authors[i] = "alice"
	}
	authors[9] = "bob"
	prs := breadthPRs("m", "org/a", 1, 10, 5, authors, now)
	prs = append(prs, breadthPRs("n", "org/a", 100, 10, 5, []string{"carol", "dave"}, now)...)
	got, _ := breadthSummary(t, prs, now)
	r := breadthRow(t, got, "m")
	w := r.VerdictWhy
	if r.Verdict != prModelVerdictMixed || w.Code != prModelWhyMixedOverlap || !reflect.DeepEqual(w.Codes, []string{prModelWhyMixedOverlap, prModelWhyMixedConcentrated}) || w.WouldBeGood {
		t.Fatalf("why = %+v (verdict %s), want overlap then concentration", w, r.Verdict)
	}
	if !strings.Contains(w.Text, "most of its PRs come from one person") {
		t.Fatalf("text = %q", w.Text)
	}
	if !strings.HasPrefix(w.Data, "90% of PRs from 1 of 2 contributors · score ") || !strings.Contains(w.Data, " for its repos · 10 merged PRs") {
		t.Fatalf("data = %q", w.Data)
	}
}

// A baseline whose low bound is 0 judges nothing: the row says so.
func TestPRModelSummaryVerdictWhyBaselineUnavailable(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "a", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 0, 0)}},
		{Model: "b", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 0, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	w := summaryRow(t, got, "a", "solo").VerdictWhy
	if w.Code != prModelWhyBaselineUnavailable || w.Text != "Not judged against a baseline: the hive's baseline is unavailable this window." {
		t.Fatalf("why = %+v, want baseline_unavailable", w)
	}
}

// A row above the baseline's lowest that is Mixed only because of its larger
// sample says so, with the low bound it did not beat (#27459).
func TestPRModelSummaryVerdictWhyLargerSampleAlone(t *testing.T) {
	now := time.Now().UTC()
	four := []string{"a1", "a2", "a3", "a4"}
	prs := breadthPRs("big-model", "org/a", 1, 300, 210, four, now)
	prs = append(prs, breadthPRs("rest-model", "org/a", 1000, 60, 42, four, now)...)
	got, _ := breadthSummary(t, prs, now)

	big := breadthRow(t, got, "big-model")
	w := big.VerdictWhy
	if big.Verdict != prModelVerdictMixed || w.Code != prModelWhyMixedOverlap || w.ScoreInterval[0] <= w.BaselineInterval[0] {
		t.Fatalf("big-model = %s, why %+v, want mixed with a low end above the baseline's", big.Verdict, w)
	}
	if want := "Not clearly better than the baseline yet: its lead could come from its larger sample alone."; w.Text != want {
		t.Errorf("text = %q, want %q", w.Text, want)
	}
	low, _, _ := prModelSummaryCounts{merged: 360, firstPass: 252}.interval()
	if want := fmt.Sprintf("lowest likely score %.3f not above %.3f, the baseline's lowest at the sample size of all models together", w.ScoreInterval[0], low); !strings.Contains(w.Data, want) {
		t.Errorf("data = %q, want it to contain %q", w.Data, want)
	}
	if rest := breadthRow(t, got, "rest-model").VerdictWhy; strings.Contains(rest.Text+rest.Data, "sample") {
		t.Errorf("rest-model why = %+v, want no larger-sample note", rest)
	}
}
