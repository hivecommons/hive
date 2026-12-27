package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The suggestion ranks only models with enough evidence and leaves every
// other model where the owner put it.
func TestSuggestModelPreference(t *testing.T) {
	row := func(model string, score float64, merged, contributors, runs int) contributeEffectiveModelRow {
		return contributeEffectiveModelRow{Model: model, Score: score, MergedPRs: merged, FirstPassMerged: merged,
			DistinctContributors: contributors, RunCount: runs}
	}
	opus := row("claude-opus-5.6", 0.36, 100, 2, 140)
	opus.ReworkNoPushRuns = 60
	rows := []contributeEffectiveModelRow{
		row("gemini-4-hydrogen", 0.40, 13, 2, 13),
		row("gpt-6.1-terra", 0.10, 60, 2, 150),
		opus,
		row("claude-sonnet-5.6", 0.30, 200, 2, 0),
		row("router-alias-unresolved", 0.90, 900, 3, 900),
		row("glm-5.3", 0.50, 700, 1, 1100),
		row("gpt-6.2-sol", 0.20, 100, 4, 150),
	}
	got := suggestModelPreference(rows, []string{"claude-opus-5*", "glm-5-3* gpt-6.1-terra*"})
	want := []struct {
		model              string
		current, suggested int
		reason             string
	}{
		{"claude-opus-5.6", 1, 1, "100% of the best score"},
		{"glm-5.3", 2, 2, "kept: 1 of 2 contributors"},
		{"gpt-6.2-sol", 0, 2, "56% of the best score"},
		{"gpt-6.1-terra", 2, 3, "28% of the best score"},
		{"gemini-4-hydrogen", 0, 0, "kept: 13 of 30 merged PRs"},
		{"claude-sonnet-5.6", 0, 0, "kept: no recorded runs"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d suggestions, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Model != w.model || g.CurrentGroup != w.current || g.SuggestedGroup != w.suggested || g.Reason != w.reason {
			t.Errorf("suggestion %d = %+v, want %+v", i, g, w)
		}
	}
	if got[0].ScoreWithoutRework < 0.5 {
		t.Errorf("score without rework = %v, want the 60 rework runs that pushed nothing left out", got[0].ScoreWithoutRework)
	}
}

func TestModelPreferenceViewCarriesSuggestions(t *testing.T) {
	s, _ := modelPreferenceHive(t, true)
	rec := doOwnerGet(s, "/api/config/model-preference")
	if rec.Code != http.StatusOK {
		t.Fatalf("owner read = %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := view["suggested"].([]any); !ok {
		t.Fatalf("suggested = %v, want a list", view["suggested"])
	}
	if groups := s.deps.Config.Hub.ContributeModelPreference; len(groups) != 1 || groups[0] != "claude-opus-5*" {
		t.Fatalf("the saved preference changed to %v", groups)
	}
}

func TestModelPreferenceSuggestionIsOnTheSettingsPage(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, "What our own stats suggest (not in use)") {
		t.Fatal("static/index.html does not show the suggested order")
	}
	runNodeScript(t, `
const assert = require('node:assert/strict');
const esc = s => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');
`+jsFunc(t, html, "modelPreferenceActivityHTML")+`
const out = modelPreferenceActivityHTML({ suggested: [{ model: 'glm-<5.3', current_group: 0, suggested_group: 2, score: 0.1849,
  score_without_rework: 0.5831, merged_prs: 741, contributors: 2, runs: 1131, reason: '51% of the best score' }] });
assert.ok(out.includes('<td>glm-&lt;5.3</td><td>not listed</td><td>group 2</td><td>0.18</td><td>0.58</td><td>741</td><td>2</td><td>1131</td><td>51% of the best score</td>'), out);
`)
}
