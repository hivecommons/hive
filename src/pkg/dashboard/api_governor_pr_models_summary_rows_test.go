package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Rank models, not setups (hivecommons/hive#24297).

// modelOnlyPRs is one model under several spellings, harnesses and efforts,
// each trailer its own run configuration.
func modelOnlyPRs(now time.Time) []ghpkg.PullRequest {
	type slice struct {
		model, backend, effort string
		n, closed              int
	}
	slices := []slice{
		{"anthropic/claude-opus-5-5", "claude", "", 6, 1},
		{"claude-opus-5-5", "claude", "medium", 4, 0},
		{"claude-opus-5.5", "omp", "", 3, 1},
		{"claude-opus-5.5", "omp", "high", 2, 0},
		{"claude-opus-5-5", "copilot", "xhigh", 2, 1},
		{"claude-opus-5.5", "copilot", "default", 1, 0},
		{"gpt-6.1-terra", "omp", "", 7, 0},
	}
	var prs []ghpkg.PullRequest
	n := 0
	authors := []string{"a1", "a2", "a3"}
	for _, s := range slices {
		for i := 0; i < s.n+s.closed; i++ {
			n++
			pr := ghpkg.PullRequest{
				Repo: "org/repo", Number: n, Author: authors[n%len(authors)],
				HiveAttributed: true, HiveModel: s.model, HiveBackend: s.backend, HiveEffort: s.effort,
				CreatedAt: now.Add(-2 * time.Hour), State: "closed",
				Rework: ghpkg.PRReworkStats{FirstPass: i%2 == 0},
			}
			if i < s.n {
				pr.MergedAt = now.Add(-time.Hour)
			}
			prs = append(prs, pr)
		}
	}
	return prs
}

func modelOnlySummary(t *testing.T, prs []ghpkg.PullRequest, now time.Time) governorPRModelsSummary {
	t.Helper()
	sample := effectiveModelsSample{MinMergedPRs: 5}
	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelConfigurations(&resp, prs, nil, sample, now, effectiveModelsFailureAttributionModel)
	facts := collectPRModelSummaryFacts(prs, nil, governorPRModelsWindowAll, now)
	return buildGovernorPRModelsSummaryFacts(resp, facts, sample)
}

// assertModelRowsUnique is the table-wide invariant: model rows are unique by
// canonical model and no two rows share a heading.
func assertModelRowsUnique(t *testing.T, s governorPRModelsSummary) {
	t.Helper()
	models, headings := map[string]bool{}, map[string]bool{}
	for _, r := range s.Rows {
		if models[r.Model] {
			t.Errorf("model %q has more than one row: %+v", r.Model, s.Rows)
		}
		if headings[r.Heading] {
			t.Errorf("heading %q repeats: %+v", r.Heading, s.Rows)
		}
		models[r.Model], headings[r.Heading] = true, true
		if r.Heading == "" {
			t.Errorf("row %q has no heading", r.Model)
		}
	}
}

// 1 + 2: one canonical model across harnesses, efforts and spellings is one
// ranked row whose PRs are the sum, and its breakdown lists each setup with
// its own count, adding up to the row's total.
func TestPRModelSummaryOneRowPerCanonicalModel(t *testing.T) {
	now := time.Now().UTC()
	got := modelOnlySummary(t, modelOnlyPRs(now), now)
	assertModelRowsUnique(t, got)
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %d, want one per model: %+v", len(got.Rows), got.Rows)
	}
	opus := breadthRow(t, got, "claude-opus-5.5")
	if opus.PRs != 21 || opus.MergedPRs != 18 || opus.DecidedPRs != 21 {
		t.Fatalf("opus row = prs %d merged %d decided %d, want 21 / 18 / 21", opus.PRs, opus.MergedPRs, opus.DecidedPRs)
	}
	if opus.Heading != "claude-opus-5.5" {
		t.Errorf("heading = %q, want the canonical model alone", opus.Heading)
	}
	if opus.Verdict == prModelVerdictInsufficient {
		t.Errorf("opus verdict = %s, want a ranked verdict for 18 merged PRs", opus.Verdict)
	}
	if opus.CLI != "claude, copilot, omp" {
		t.Errorf("cli = %q", opus.CLI)
	}
	if len(opus.Breakdown) < 4 {
		t.Fatalf("breakdown = %+v, want each harness / effort listed", opus.Breakdown)
	}
	prs, merged := 0, 0
	for _, b := range opus.Breakdown {
		prs += b.PRs
		merged += b.MergedPRs
		if b.PRs == 0 {
			t.Errorf("empty breakdown entry %+v", b)
		}
	}
	if prs != opus.PRs || merged != opus.MergedPRs {
		t.Errorf("breakdown sums to %d PRs / %d merged, want %d / %d", prs, merged, opus.PRs, opus.MergedPRs)
	}
	for i := 1; i < len(opus.Breakdown); i++ {
		if opus.Breakdown[i].PRs > opus.Breakdown[i-1].PRs {
			t.Errorf("breakdown not PRs descending: %+v", opus.Breakdown)
		}
	}
}

// Legacy and current records of one harness and effort (two config IDs
// rendering the same heading) are one row, not two rows with one heading.
func TestPRModelSummaryLegacyAndCurrentConfigsAreOneRow(t *testing.T) {
	legacy := summaryConfig("", 10, 6, 2)
	legacy.ConfigID, legacy.Legacy, legacy.Heading, legacy.CLI = "legacy-4e09", true, "claude-opus-5.5 (default (unverified)) · omp", "omp"
	current := summaryConfig("", 39, 30, 4)
	current.ConfigID, current.Heading, current.CLI = "rc1-154c", "claude-opus-5.5 (default (unverified)) · omp", "omp"
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{{
		Model: "claude-opus-5.5", Configurations: []governorPRModelConfiguration{legacy, current},
	}}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	assertModelRowsUnique(t, got)
	if len(got.Rows) != 1 || got.Rows[0].PRs != 55 || got.Rows[0].MergedPRs != 49 || len(got.Rows[0].Breakdown) != 2 {
		t.Fatalf("rows = %+v, want one row of 55 PRs with two breakdown entries", got.Rows)
	}
	if got.Rows[0].ConfigID != "" {
		t.Errorf("model row carries config id %q", got.Rows[0].ConfigID)
	}
}

// 3: a configuration whose PRs recorded two models counts each PR once under
// its own model, and its runs are not joined to both rows.
func TestPRModelSummaryConfigWithTwoModelsCountsOnce(t *testing.T) {
	shared := func(merged int) governorPRModelConfiguration {
		c := summaryConfig("", merged, merged, 0)
		c.ConfigID, c.Heading, c.CLI = "rc1-3230", "gpt-5.6-luna (unknown) · copilot", "copilot"
		// The old summary joined the configuration's 69 runs to every
		// model that shared it.
		c.Effectiveness = &governorPRModelEffectiveness{RunCount: 69}
		return c
	}
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{
		{Model: "gpt-5.6-luna", Effectiveness: governorPRModelEffectiveness{RunCount: 69}, Configurations: []governorPRModelConfiguration{shared(55)}},
		{Model: "claude-sonnet-5.5", Configurations: []governorPRModelConfiguration{shared(4)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	assertModelRowsUnique(t, got)
	luna, sonnet := breadthRow(t, got, "gpt-5.6-luna"), breadthRow(t, got, "claude-sonnet-5.5")
	if luna.PRs != 55 || sonnet.PRs != 4 {
		t.Errorf("PRs = luna %d sonnet %d, want 55 and 4", luna.PRs, sonnet.PRs)
	}
	if luna.Runs+sonnet.Runs != 69 || luna.Runs != 69 {
		t.Errorf("runs = luna %d sonnet %d, want 69 counted once, under the model that ran them", luna.Runs, sonnet.Runs)
	}
	if sonnet.Heading == luna.Heading {
		t.Errorf("both models read %q", luna.Heading)
	}
}

// 5: placeholders produce no ranked row; they are one "model not recorded"
// line, never judged, and stay out of the baseline.
func TestPRModelSummaryPlaceholdersAreOneUnrankedLine(t *testing.T) {
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{
		{Model: "real-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 20, 10, 5)}},
		{Model: modelfamily.Unknown, Configurations: []governorPRModelConfiguration{summaryConfig("solo", 7, 7, 0)}},
		{Model: modelStatsUnknownSource, Configurations: []governorPRModelConfiguration{summaryConfig("solo", 19, 19, 0), summaryConfig("advisor", 6, 6, 0)}},
		{Model: modelStatsUnresolvedAlias, Configurations: []governorPRModelConfiguration{summaryConfig("solo", 3, 3, 0)}},
		{Model: "none", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 2, 2, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	assertModelRowsUnique(t, got)
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %+v, want the real model and one not-recorded line", got.Rows)
	}
	for _, r := range got.Rows {
		switch r.Model {
		case "real-model":
		case modelfamily.Unknown:
			if r.Heading != prModelSummaryNotRecordedHeading || r.Verdict != prModelVerdictInsufficient || r.PRs != 37 || len(r.Breakdown) != 5 {
				t.Errorf("not-recorded line = %+v", r)
			}
		default:
			t.Errorf("placeholder %q got its own row", r.Model)
		}
	}
	if want := 10.0 / 20.0; got.BaselineFirstPass != want {
		t.Errorf("baseline first pass = %v, want %v over the real model only", got.BaselineFirstPass, want)
	}
}

// 4: the invariant holds on the PR-driven path with placeholder trailers and
// the per-repo facts keyed on the same rows.
func TestPRModelSummaryRowsUniqueWithPlaceholders(t *testing.T) {
	now := time.Now().UTC()
	prs := modelOnlyPRs(now)
	for i, model := range []string{"", "none", "unknown", "none"} {
		prs = append(prs, ghpkg.PullRequest{
			Repo: "org/repo", Number: 900 + i, Author: "a1", HiveAttributed: true, HiveModel: model, HiveBackend: "omp",
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour), State: "closed",
		})
	}
	got := modelOnlySummary(t, prs, now)
	assertModelRowsUnique(t, got)
	nr := breadthRow(t, got, modelfamily.Unknown)
	if nr.Heading != prModelSummaryNotRecordedHeading || nr.Verdict != prModelVerdictInsufficient || nr.PRs != 4 {
		t.Errorf("not-recorded line = %+v", nr)
	}
	for _, r := range got.Rows {
		if r.Model != modelfamily.Unknown && prModelSummaryPlaceholder(r.Model) {
			t.Errorf("placeholder %q ranked as a model", r.Model)
		}
	}
}
