package dashboard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// breadthPRs is n merged PRs of model in repo, the first firstPass of them
// merged on the first try, authored round-robin by authors. Numbers start at
// start so PRs of one repo never collide.
func breadthPRs(model, repo string, start, n, firstPass int, authors []string, now time.Time) []ghpkg.PullRequest {
	out := make([]ghpkg.PullRequest, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, ghpkg.PullRequest{
			Repo: repo, Number: start + i, Author: authors[i%len(authors)],
			HiveAttributed: true, HiveModel: model, HiveBackend: "claude",
			CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour), State: "closed",
			Rework: ghpkg.PRReworkStats{FirstPass: i < firstPass},
		})
	}
	return out
}

// breadthSummary builds the verdict summary over prs the way
// prModelsVerdictSummary does, with and without the PR facts.
func breadthSummary(t *testing.T, prs []ghpkg.PullRequest, now time.Time) (withFacts, pooled governorPRModelsSummary) {
	t.Helper()
	sample := effectiveModelsSample{MinMergedPRs: 5}
	resp := aggregateGovernorPRModels(prs, governorPRModelsWindowAll, now)
	applyGovernorPRModelConfigurations(&resp, prs, nil, sample, now, effectiveModelsFailureAttributionModel)
	facts := collectPRModelSummaryFacts(prs, nil, governorPRModelsWindowAll, now)
	return buildGovernorPRModelsSummaryFacts(resp, facts, sample), buildGovernorPRModelsSummary(resp, sample)
}

func breadthRow(t *testing.T, s governorPRModelsSummary, model string) governorPRModelSummaryRow {
	t.Helper()
	for _, r := range s.Rows {
		if r.Model == model {
			return r
		}
	}
	t.Fatalf("no summary row for %s in %+v", model, s.Rows)
	return governorPRModelSummaryRow{}
}

// A row that rests on one contributor says so in its reason and is kept out
// of Good, however good its interval (#24043).
func TestPRModelSummaryConcentratedRowCarriesNoteAndIsNotGood(t *testing.T) {
	now := time.Now().UTC()
	prs := breadthPRs("solo-model", "org/a", 1, 30, 29, []string{"alice"}, now)
	prs = append(prs, breadthPRs("broad-model", "org/a", 100, 30, 10, []string{"bob", "carol", "dave", "erin", "alice"}, now)...)
	got, pooled := breadthSummary(t, prs, now)

	// Without the facts the same interval reads Good: the demotion is the
	// concentration rule, not the baseline.
	if r := breadthRow(t, pooled, "solo-model"); r.Verdict != prModelVerdictGood {
		t.Fatalf("pooled verdict = %s (interval %v), want good before the concentration rule", r.Verdict, r.ScoreInterval)
	}
	solo := breadthRow(t, got, "solo-model")
	if !solo.Concentrated || solo.Contributors != 1 || solo.TopContributorShare != 1 {
		t.Fatalf("solo-model breadth = concentrated %v, contributors %d, top share %v", solo.Concentrated, solo.Contributors, solo.TopContributorShare)
	}
	if solo.Verdict != prModelVerdictMixed {
		t.Fatalf("concentrated row verdict = %s, want mixed (never good)", solo.Verdict)
	}
	if !strings.HasPrefix(solo.Reason, "1 contributor: this mostly measures that contributor") {
		t.Fatalf("concentrated reason = %q, want the one-contributor note first", solo.Reason)
	}
	if got.Counts[prModelVerdictGood] != 0 {
		t.Fatalf("counts = %v, want no good row", got.Counts)
	}

	broad := breadthRow(t, got, "broad-model")
	if broad.Concentrated || broad.Contributors != 5 {
		t.Fatalf("broad-model breadth = concentrated %v, contributors %d", broad.Concentrated, broad.Contributors)
	}
	if strings.Contains(broad.Reason, "contributor") {
		t.Fatalf("broad reason = %q, want no concentration note", broad.Reason)
	}

	// Usernames never leave the server.
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob", "carol"} {
		if strings.Contains(string(b), name) {
			t.Fatalf("summary JSON names contributor %q: %s", name, b)
		}
	}
}

// A share above the threshold is concentrated even with several
// contributors, and the note says how much came from one.
func TestPRModelSummaryMostlyOneContributorIsConcentrated(t *testing.T) {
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
	if !r.Concentrated || r.Contributors != 2 {
		t.Fatalf("breadth = concentrated %v, contributors %d", r.Concentrated, r.Contributors)
	}
	if want := "90% of its PRs from 1 of 2 contributors: this mostly measures that contributor"; !strings.HasPrefix(r.Reason, want) {
		t.Fatalf("reason = %q, want prefix %q", r.Reason, want)
	}
}

// A row whose PRs are all in one strict repo is compared with that repo, not
// with a pool dominated by a lenient one (#24043).
func TestPRModelSummaryPerRepoBaselineChangesStrictRepoVerdict(t *testing.T) {
	now := time.Now().UTC()
	four := []string{"a1", "a2", "a3", "a4"}
	prs := breadthPRs("lenient-model", "org/lenient", 1, 100, 95, four, now)
	prs = append(prs, breadthPRs("strict-model", "org/strict", 1, 20, 8, four, now)...)
	prs = append(prs, breadthPRs("other-model", "org/strict", 100, 20, 8, four, now)...)
	got, pooled := breadthSummary(t, prs, now)

	if pooled.BaselineScope != prModelSummaryBaselinePooled || got.BaselineScope != prModelSummaryBaselineRepo {
		t.Fatalf("baseline scope = %q / %q", pooled.BaselineScope, got.BaselineScope)
	}
	before := breadthRow(t, pooled, "strict-model")
	if before.Verdict != prModelVerdictPoor {
		t.Fatalf("pooled verdict = %s (interval %v, baseline %v), want poor against the lenient-dominated pool", before.Verdict, before.ScoreInterval, pooled.BaselineFirstPassInterval)
	}
	after := breadthRow(t, got, "strict-model")
	if after.Verdict != prModelVerdictMixed {
		t.Fatalf("per-repo verdict = %s (interval %v, baseline %v), want mixed against its own repo", after.Verdict, after.ScoreInterval, after.BaselineInterval)
	}
	if len(after.BaselineInterval) != 2 || len(got.BaselineFirstPassInterval) != 2 || after.BaselineInterval[0] >= got.BaselineFirstPassInterval[0] {
		t.Fatalf("row baseline %v, want below the pooled one %v", after.BaselineInterval, got.BaselineFirstPassInterval)
	}
	if after.Concentrated {
		t.Fatalf("four even contributors flagged as concentrated")
	}
}

// One repo: the per-repo baseline is the pooled one, so no verdict moves.
func TestPRModelSummarySingleRepoBaselineMatchesPooled(t *testing.T) {
	now := time.Now().UTC()
	four := []string{"a1", "a2", "a3", "a4"}
	prs := breadthPRs("good-model", "org/a", 1, 40, 38, four, now)
	prs = append(prs, breadthPRs("poor-model", "org/a", 100, 40, 8, four, now)...)
	got, pooled := breadthSummary(t, prs, now)
	for _, model := range []string{"good-model", "poor-model"} {
		a, b := breadthRow(t, got, model), breadthRow(t, pooled, model)
		if a.Verdict != b.Verdict {
			t.Errorf("%s: per-repo %s, pooled %s", model, a.Verdict, b.Verdict)
		}
		if fmt.Sprint(a.BaselineInterval) != fmt.Sprint(b.BaselineInterval) {
			t.Errorf("%s: baseline %v, pooled %v", model, a.BaselineInterval, b.BaselineInterval)
		}
	}
}

// Contributors who used more than one model get their models side by side,
// numbered rather than named.
func TestPRModelSummaryContributorComparison(t *testing.T) {
	now := time.Now().UTC()
	prs := breadthPRs("solo-model", "org/a", 1, 30, 29, []string{"alice"}, now)
	prs = append(prs, breadthPRs("broad-model", "org/a", 100, 30, 10, []string{"bob", "carol", "dave", "erin", "alice"}, now)...)
	got, pooled := breadthSummary(t, prs, now)
	if len(pooled.ContributorComparison) != 0 {
		t.Fatalf("pooled summary has a comparison without facts: %+v", pooled.ContributorComparison)
	}
	if len(got.ContributorComparison) != 1 {
		t.Fatalf("comparison = %+v, want alice only (the one contributor with two models)", got.ContributorComparison)
	}
	c := got.ContributorComparison[0]
	if c.Contributor != "contributor 1" || c.PRs != 36 || len(c.Models) != 2 {
		t.Fatalf("comparison = %+v", c)
	}
	if c.Models[0].Model != "solo-model" || c.Models[0].MergedPRs != 30 || c.Models[1].Model != "broad-model" || c.Models[1].MergedPRs != 6 {
		t.Fatalf("models = %+v, want solo-model (30) before broad-model (6)", c.Models)
	}
	// alice's broad-model PRs are #104 and #109 (first pass) and four more.
	if r := c.Models[1].FirstPassRate; r == nil || *r < 2.0/6-1e-9 || *r > 2.0/6+1e-9 || len(c.Models[0].ScoreInterval) != 2 {
		t.Fatalf("model rates = %+v", c.Models)
	}
}

// The first-pass marker uses the Wilson bounds of first-pass merges alone
// in the row's repos, even when the row is below the verdict sample minimum.
func TestPRModelSummaryFirstPassIntervalUsesRowsRepos(t *testing.T) {
	now := time.Now().UTC()
	authors := []string{"alice", "bob"}
	prs := breadthPRs("small-model", "org/strict", 1, 4, 2, authors, now)
	prs = append(prs, breadthPRs("other-model", "org/strict", 100, 16, 6, authors, now)...)
	prs = append(prs, breadthPRs("lenient-model", "org/lenient", 1, 100, 95, authors, now)...)
	got, pooled := breadthSummary(t, prs, now)

	row := breadthRow(t, got, "small-model")
	if row.Verdict != prModelVerdictInsufficient {
		t.Fatalf("small sample verdict = %s", row.Verdict)
	}
	// The other models' PRs in org/strict only: small-model's own 4 are left out.
	want := wilsonCI(6, 16)
	if interval := row.BaselineFirstPassInterval; len(interval) != 2 || interval[0] != want[0] || interval[1] != want[1] {
		t.Errorf("row first-pass baseline = %v, want %v", interval, want)
	}
	if interval := breadthRow(t, pooled, "small-model").BaselineFirstPassInterval; len(interval) != 0 {
		t.Errorf("row without repo facts has a first-pass baseline: %v", interval)
	}
}
