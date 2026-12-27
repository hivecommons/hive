package dashboard

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func sizedPR(files, lines int, labels ...string) ghpkg.PullRequest {
	return ghpkg.PullRequest{Labels: labels, DiffChangedFiles: files, DiffAdditions: lines, DiffSizeKnown: true}
}

func TestPRDifficultyBucket(t *testing.T) {
	cases := []struct {
		name string
		pr   ghpkg.PullRequest
		want string
	}{
		{"no labels no size", ghpkg.PullRequest{}, difficultyUnknown},
		{"easy at both limits", sizedPR(2, 50), difficultyEasy},
		{"one line over easy", sizedPR(2, 51), difficultyMedium},
		{"one file over easy", sizedPR(3, 10), difficultyMedium},
		{"hard by files", sizedPR(8, 10), difficultyHard},
		{"hard by lines", sizedPR(1, 400), difficultyHard},
		{"just under hard", sizedPR(7, 399), difficultyMedium},
		{"lines are additions plus deletions", ghpkg.PullRequest{DiffChangedFiles: 1, DiffAdditions: 30, DiffDeletions: 30, DiffSizeKnown: true}, difficultyMedium},
		{"explicit label beats size", sizedPR(20, 2000, "complexity/simple"), difficultyEasy},
		{"size label beats size", sizedPR(1, 1, "size/XL"), difficultyHard},
		{"size/L is medium work", sizedPR(1, 1, "size/L"), difficultyMedium},
		{"hardest explicit label wins", ghpkg.PullRequest{Labels: []string{"size/xs", "complexity/medium"}}, difficultyMedium},
		{"size beats kind lean", sizedPR(1, 5, "kind/feature"), difficultyEasy},
		{"kind lean without size: feature", ghpkg.PullRequest{Labels: []string{"kind/feature"}}, difficultyHard},
		{"kind lean without size: docs", ghpkg.PullRequest{Labels: []string{"kind/docs"}}, difficultyEasy},
		{"unrelated labels", ghpkg.PullRequest{Labels: []string{"kind/bug", "v6"}}, difficultyUnknown},
	}
	for _, tc := range cases {
		if got := prDifficultyBucket(tc.pr); got != tc.want {
			t.Errorf("%s: prDifficultyBucket = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func evidencePR(n int, model string, now time.Time, firstPass bool, files, lines int) ghpkg.PullRequest {
	return ghpkg.PullRequest{
		Repo: "org/repo", Number: n, URL: fmt.Sprintf("https://github.com/org/repo/pull/%d", n),
		HiveAttributed: true, HiveModel: model, HiveBackend: "copilot", CreatedAt: now, MergedAt: now,
		Rework:           ghpkg.PRReworkStats{FirstPass: firstPass},
		DiffChangedFiles: files, DiffAdditions: lines, DiffSizeKnown: files > 0,
	}
}

func evidenceRun(user, model, repo string, now time.Time) TaskRunRecord {
	return TaskRunRecord{TS: now.Format(time.RFC3339), Username: user, Repo: repo, Backend: "copilot", Model: model, Outcome: outcomeCompleted}
}

func findEffectiveRow(t *testing.T, resp contributeEffectiveModelsResponse, model string) contributeEffectiveModelRow {
	t.Helper()
	for _, row := range append(append([]contributeEffectiveModelRow(nil), resp.Ranked...), resp.Insufficient...) {
		if row.Model == model {
			return row
		}
	}
	t.Fatalf("no row for %q in %+v", model, resp)
	return contributeEffectiveModelRow{}
}

func TestEffectiveModelsDifficultyMixSumsToMergedPRs(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{
		evidencePR(1, "opus", now, true, 1, 10),
		evidencePR(2, "opus", now, true, 4, 100),
		evidencePR(3, "opus", now, false, 9, 900),
		evidencePR(4, "opus", now, true, 0, 0),
	}
	open := evidencePR(5, "opus", now, false, 1, 1)
	open.MergedAt = time.Time{}
	prs = append(prs, open)
	got := findEffectiveRow(t, aggregateContributeEffectiveModels(prs, nil, "7d", "all", 1, now), "opus")
	m := got.DifficultyMix
	if m == nil || m.Easy != 1 || m.Medium != 1 || m.Hard != 1 || m.Unknown != 1 {
		t.Fatalf("difficulty mix = %+v, want 1/1/1/1", m)
	}
	if sum := m.Easy + m.Medium + m.Hard + m.Unknown; sum != got.MergedPRs {
		t.Fatalf("mix sums to %d, merged PRs %d", sum, got.MergedPRs)
	}
}

func TestEffectiveModelsEvidenceBreadthAndConcentration(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var prs []ghpkg.PullRequest
	for i := 1; i <= 4; i++ {
		prs = append(prs, evidencePR(i, "solo", now, true, 1, 1))
		prs = append(prs, evidencePR(10+i, "pair", now, true, 1, 1))
		hive := evidencePR(20+i, "hivemodel", now, true, 1, 1)
		hive.Repo = fmt.Sprintf("org/repo%d", i%2)
		hive.URL = fmt.Sprintf("https://github.com/%s/pull/%d", hive.Repo, 20+i)
		hive.Author = "hive-app[bot]"
		prs = append(prs, hive)
	}
	var runs []TaskRunRecord
	for i := 0; i < 4; i++ {
		runs = append(runs, evidenceRun("alice", "solo", "org/repo", now))
		user := "alice"
		if i%2 == 1 {
			user = "bob"
		}
		runs = append(runs, evidenceRun(user, "pair", fmt.Sprintf("org/r%d", i), now))
	}
	t.Setenv(effectiveModelsConcentrationEnv, "")
	resp := aggregateContributeEffectiveModels(prs, runs, "7d", "all", 1, now)
	if resp.ConcentrationThreshold != effectiveModelsConcentrationDefault {
		t.Fatalf("threshold = %v, want default", resp.ConcentrationThreshold)
	}

	solo := findEffectiveRow(t, resp, "solo")
	if solo.DistinctContributors != 1 || solo.TopContributorShare != 1 || !solo.Concentrated {
		t.Fatalf("one-contributor row = %+v, want 1 contributor, flagged", solo)
	}

	// pair is 50/50 between two contributors but still one configuration:
	// it is flagged only because every run used the same setup.
	pair := findEffectiveRow(t, resp, "pair")
	if pair.DistinctContributors != 2 || pair.TopContributorShare != 0.5 {
		t.Fatalf("pair breadth = %+v, want 2 contributors at 50%%", pair)
	}
	if pair.DistinctRepos != 5 {
		t.Fatalf("pair repos = %d, want 5 (4 run repos + 1 PR repo)", pair.DistinctRepos)
	}
	if pair.DistinctConfigurations != 1 || !pair.Concentrated {
		t.Fatalf("pair configurations = %+v, want one configuration, flagged", pair)
	}

	// No runs: repos and contributors come from the PRs.
	hive := findEffectiveRow(t, resp, "hivemodel")
	if hive.RunCount != 0 || hive.DistinctRepos != 2 || hive.DistinctContributors != 1 {
		t.Fatalf("hive-agent row breadth = %+v, want 2 repos and 1 author from PRs", hive)
	}
}

func TestEffectiveModelsTwoContributorsTwoConfigsNotConcentrated(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := []ghpkg.PullRequest{evidencePR(1, "opus", now, true, 1, 1)}
	runs := []TaskRunRecord{
		evidenceRun("alice", "opus", "org/a", now),
		evidenceRun("bob", "opus", "org/b", now),
	}
	runs[1].Effort = "high"
	row := findEffectiveRow(t, aggregateContributeEffectiveModels(prs, runs, "7d", "all", 1, now), "opus")
	if row.DistinctConfigurations != 2 || row.Concentrated {
		t.Fatalf("50/50 row = %+v, want 2 configurations, not flagged", row)
	}
}

func TestEffectiveModelsConcentrationEnvOverride(t *testing.T) {
	t.Setenv(effectiveModelsConcentrationEnv, "0.95")
	if got := effectiveModelsConcentration(); got != 0.95 {
		t.Fatalf("override = %v, want 0.95", got)
	}
	for _, bad := range []string{"0.4", "1.5", "x"} {
		t.Setenv(effectiveModelsConcentrationEnv, bad)
		if got := effectiveModelsConcentration(); got != effectiveModelsConcentrationDefault {
			t.Fatalf("%q: threshold = %v, want default", bad, got)
		}
	}
	row := contributeEffectiveModelRow{}
	ev := newEffectiveModelEvidence()
	ev.runs, ev.runContributors["a"], ev.runContributors["b"] = 10, 9, 1
	ev.runConfigs["c1"], ev.runConfigs["c2"] = 5, 5
	row.setBreadth(ev, 0.95)
	if row.Concentrated {
		t.Fatalf("90%% share flagged at a 95%% threshold: %+v", row)
	}
	row.setBreadth(ev, 0.8)
	if !row.Concentrated {
		t.Fatalf("90%% share not flagged at an 80%% threshold: %+v", row)
	}
}

// Two models with the same raw record: one solved only easy PRs, the other
// only hard ones. A third model fixes the population's per-bucket rates.
func adjustedFixture(now time.Time) []ghpkg.PullRequest {
	var prs []ghpkg.PullRequest
	n := 0
	add := func(model string, count, firstPass, files int) {
		for i := 0; i < count; i++ {
			n++
			prs = append(prs, evidencePR(n, model, now, i < firstPass, files, 10))
		}
	}
	add("easybot", 10, 8, 1)
	add("hardbot", 10, 8, 9)
	add("mixbot", 10, 9, 1)
	add("mixbot", 10, 3, 9)
	return prs
}

func TestEffectiveModelsAdjustedScoreRewardsHarderTasks(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := adjustedFixture(now)
	raw := aggregateContributeEffectiveModels(prs, nil, "7d", "all", 1, now)
	easy, hard := findEffectiveRow(t, raw, "easybot"), findEffectiveRow(t, raw, "hardbot")
	if easy.Score != hard.Score {
		t.Fatalf("fixture: raw scores differ %v vs %v", easy.Score, hard.Score)
	}
	if !(hard.AdjustedScore > easy.AdjustedScore) {
		t.Fatalf("adjusted: hard %v should beat easy %v", hard.AdjustedScore, easy.AdjustedScore)
	}
	if easy.DifficultyFactor >= 1 || hard.DifficultyFactor <= 1 || easy.AdjustedFallback || hard.AdjustedFallback {
		t.Fatalf("factors easy=%v hard=%v, want <1 and >1", easy.DifficultyFactor, hard.DifficultyFactor)
	}
	if raw.Sort != effectiveModelsSortRaw {
		t.Fatalf("default sort = %q, want raw", raw.Sort)
	}

	adj := aggregateContributeEffectiveModelsSorted(prs, nil, "7d", "all", effectiveModelsSample{MinMergedPRs: 1}, effectiveModelsSortAdjusted, now, effectiveModelsFailureAttributionAll)
	if adj.Sort != effectiveModelsSortAdjusted {
		t.Fatalf("sort = %q, want adjusted", adj.Sort)
	}
	pos := map[string]int{}
	for i, row := range adj.Ranked {
		pos[row.Model] = i
		if row.EffectivenessRank != i+1 {
			t.Fatalf("rank %d at index %d", row.EffectivenessRank, i)
		}
		if i > 0 && row.AdjustedScore > adj.Ranked[i-1].AdjustedScore {
			t.Fatalf("adjusted order broken: %s", rankedSummary(adj.Ranked))
		}
	}
	if pos["hardbot"] > pos["easybot"] {
		t.Fatalf("adjusted sort put easybot above hardbot: %s", rankedSummary(adj.Ranked))
	}
}

func TestEffectiveModelsRawSortUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := adjustedFixture(now)
	got := aggregateContributeEffectiveModels(prs, nil, "7d", "all", 1, now)
	want := append([]contributeEffectiveModelRow(nil), got.Ranked...)
	sortEffectiveModelRows(want, true)
	for i := range want {
		if got.Ranked[i].Model != want[i].Model || got.Ranked[i].EffectivenessRank != i+1 {
			t.Fatalf("raw order changed: got %s want %s", rankedSummary(got.Ranked), rankedSummary(want))
		}
	}
}

func TestEffectiveModelsAdjustedFallbackAndRenormalisation(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := adjustedFixture(now)
	for i := 0; i < 5; i++ {
		prs = append(prs, evidencePR(100+i, "mystery", now, true, 0, 0))
	}
	resp := aggregateContributeEffectiveModels(prs, nil, "7d", "all", 1, now)
	m := findEffectiveRow(t, resp, "mystery")
	if !m.AdjustedFallback || m.AdjustedScore != m.Score || m.DifficultyFactor != 1 {
		t.Fatalf("unknown-only row = %+v, want fallback to the raw score", m)
	}
	// easybot has no medium or hard PRs: its factor rests on the easy bucket
	// alone (renormalised), not on zero-weighted missing buckets.
	easy := findEffectiveRow(t, resp, "easybot")
	base := effectiveModelsDifficultyBaseline(collectEffectiveModelEvidence(prs, nil, "7d", "all", now))
	if want := base.overall / base.rate[difficultyEasy]; absFloat(easy.DifficultyFactor-want) > 1e-9 {
		t.Fatalf("easybot factor = %v, want %v", easy.DifficultyFactor, want)
	}
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func tierRow(model string, low, high float64) contributeEffectiveModelRow {
	return contributeEffectiveModelRow{Model: model, Score: low, ScoreInterval: []float64{low, high}}
}

func tiersOf(rows []contributeEffectiveModelRow) string {
	var parts []string
	for _, r := range rows {
		parts = append(parts, fmt.Sprintf("%s:%d", r.Model, r.Tier))
	}
	return strings.Join(parts, " ")
}

func TestAssignEffectiveModelTiers(t *testing.T) {
	overlap := []contributeEffectiveModelRow{tierRow("a", 0.6, 0.9), tierRow("b", 0.55, 0.85)}
	assignEffectiveModelTiers(overlap)
	if got := tiersOf(overlap); got != "a:1 b:1" {
		t.Fatalf("overlapping rows: %s, want one tier", got)
	}

	disjoint := []contributeEffectiveModelRow{tierRow("a", 0.7, 0.9), tierRow("b", 0.3, 0.6)}
	assignEffectiveModelTiers(disjoint)
	if got := tiersOf(disjoint); got != "a:1 b:2" {
		t.Fatalf("disjoint rows: %s, want two tiers", got)
	}

	// Each row overlaps the next, but the chain drifts far below the leader:
	// anchoring on the leader splits it.
	var chain []contributeEffectiveModelRow
	for i := 0; i < 8; i++ {
		low := 0.8 - 0.08*float64(i)
		chain = append(chain, tierRow(fmt.Sprintf("m%d", i), low, low+0.1))
	}
	assignEffectiveModelTiers(chain)
	if chain[len(chain)-1].Tier < 3 {
		t.Fatalf("chain collapsed: %s", tiersOf(chain))
	}
	for i := 1; i < len(chain); i++ {
		if chain[i].Tier < chain[i-1].Tier {
			t.Fatalf("tiers must not decrease: %s", tiersOf(chain))
		}
	}
}

func TestEffectiveModelsTiersOnRankedRowsOnly(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	prs := adjustedFixture(now)
	prs = append(prs, evidencePR(500, "tiny", now, true, 1, 1))
	resp := aggregateContributeEffectiveModels(prs, nil, "7d", "all", 5, now)
	for _, row := range resp.Ranked {
		if row.Tier < 1 || len(row.ScoreInterval) != 2 || row.ScoreInterval[0] > row.ScoreInterval[1] {
			t.Fatalf("ranked row without tier/interval: %+v", row)
		}
		if row.ScoreInterval[0] != row.Score {
			t.Fatalf("raw interval low %v != score %v", row.ScoreInterval[0], row.Score)
		}
	}
	tiny := findEffectiveRow(t, resp, "tiny")
	if tiny.Tier != 0 || tiny.ScoreInterval != nil {
		t.Fatalf("unranked row carries a tier: %+v", tiny)
	}
}

func TestGovernorEffectivenessMirrorsEvidenceFields(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	resp := aggregateContributeEffectiveModels(adjustedFixture(now), nil, "7d", "all", 1, now)
	for _, row := range resp.Ranked {
		eff := governorPRModelEffectivenessFor(row)
		if eff.Tier != row.Tier || eff.AdjustedScore != row.AdjustedScore || eff.DifficultyMix != row.DifficultyMix ||
			eff.DistinctRepos != row.DistinctRepos || eff.DistinctContributors != row.DistinctContributors ||
			eff.DistinctConfigurations != row.DistinctConfigurations || eff.Concentrated != row.Concentrated ||
			len(eff.ScoreInterval) != len(row.ScoreInterval) {
			t.Fatalf("governor effectiveness %+v does not mirror row %+v", eff, row)
		}
	}
}

func TestEffectiveModelsDocsAndUIWired(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/model-rankings.md")
	if err != nil {
		t.Fatalf("docs/model-rankings.md: %v", err)
	}
	for _, want := range []string{"## Evidence breadth", "## Difficulty", "## Difficulty-adjusted score", "## Tiers and ties", "## Known limits"} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("docs/model-rankings.md missing %q", want)
		}
	}
	page, err := os.ReadFile("contribute_landing.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-eff-sort="adjusted"`, `&sort='+encodeURIComponent(effectiveModelsSort)`, "effectiveBreadthCell(x)", "effectiveDifficultyCell(x)", "differences within a tier are not significant", "docs/model-rankings.md"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("Operations card missing %q", want)
		}
	}
	html := indexHTML(t)
	for _, want := range []string{"setGovernorPRModelsRankOrder", "&sort=${encodeURIComponent(govPRModelsRankOrder)}", "gov-pr-model-tier", "governorPRModelEvidenceText", "single setup", "docs/model-rankings.md"} {
		if !strings.Contains(html, want) {
			t.Errorf("governor view missing %q", want)
		}
	}
}
