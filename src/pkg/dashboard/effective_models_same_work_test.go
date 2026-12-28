package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The repository size labels start size/L at 100 changed lines, so size/L is
// medium work and only size/XL and up is hard.
func TestSizeLabelsMapToTheDifficultyTheyMeasure(t *testing.T) {
	for label, want := range map[string]string{
		"size/XS": difficultyEasy, "size/S": difficultyEasy, "size/M": difficultyEasy,
		"size/L": difficultyMedium, "size/XL": difficultyHard, "size/XXL": difficultyHard,
	} {
		if got := prDifficultyBucket(ghpkg.PullRequest{Labels: []string{label}}); got != want {
			t.Errorf("%s = %q, want %q", label, got, want)
		}
	}
}

// Each row says how many PRs passed on the first try per difficulty and per
// issue grade, so models can be compared on the same kind of work.
func TestEffectiveModelsReportFirstPassByDifficultyAndIssueGrade(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pr := func(n int, firstPass bool, size, grade string) ghpkg.PullRequest {
		out := evidencePR(n, "opus", now, firstPass, 1, 1)
		out.Labels, out.IssueQuality = []string{size}, grade
		return out
	}
	prs := []ghpkg.PullRequest{
		pr(1, true, "size/S", "code_given"),
		pr(2, false, "size/S", "partial"),
		pr(3, true, "size/L", "partial"),
		pr(4, false, "size/XL", "specified"),
	}
	row := findEffectiveRow(t, aggregateContributeEffectiveModels(prs, nil, "30d", "all", 1, now), "opus")
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"difficulty_mix":{"easy":2,"medium":1,"hard":1,"unknown":0}`,
		`"first_pass_by_difficulty":{"easy":1,"medium":1,"hard":0,"unknown":0}`,
		`"issue_quality_mix":{"code_given":1,"specified":1,"partial":2,"bare":0,"unknown":0}`,
		`"first_pass_by_issue_quality":{"code_given":1,"specified":0,"partial":1,"bare":0,"unknown":0}`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("row lacks %s: %s", want, data)
		}
	}
}

func TestFirstPassByDifficultyIsShown(t *testing.T) {
	html := indexHTML(t)
	runNodeScript(t, `
const assert = require('node:assert/strict');
`+jsFunc(t, html, "governorPRModelEvidenceText")+`
const out = governorPRModelEvidenceText({
  distinct_contributors: 1,
  difficulty_mix: { easy: 4, medium: 3, hard: 2 }, first_pass_by_difficulty: { easy: 3, medium: 2, hard: 0 },
  issue_quality_mix: { code_given: 5, specified: 1, partial: 2, bare: 1 }, first_pass_by_issue_quality: { code_given: 4 },
});
assert.ok(out.includes('first try: easy 3 of 4, medium 2 of 3, hard 0 of 2'), out);
assert.ok(out.includes('issue gave the code: 5 (first try 4)'), out);
`)
}
