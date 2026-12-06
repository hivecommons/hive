package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #20125: four L3 criteria matched only .claude/* paths. A project that does
// not use Claude Code could never pass them, so it could never reach L3, while
// an empty .claude/settings.json passed three of them. They are now listed as
// practices and left out of every total.

var acmmClaudeOnlyL3 = []string{
	"acmm:layered-safety",
	"acmm:mechanical-enforcement",
	"acmm:session-summary",
	"acmm:structural-gates",
}

// acmmResultsFromCatalog builds one CriterionResult per universal criterion at
// the given level, passing exactly the IDs in passed, the way evaluateAllRepos
// does for a single repo.
func acmmResultsFromCatalog(level int, passed ...string) []CriterionResult {
	want := make(map[string]bool, len(passed))
	for _, id := range passed {
		want[id] = true
	}
	var out []CriterionResult
	for _, c := range universalCriteria {
		if c.Level != level {
			continue
		}
		out = append(out, CriterionResult{
			ID:       c.ID,
			Name:     c.Name,
			Level:    c.Level,
			Category: c.Category,
			Patterns: c.Patterns,
			Passed:   want[c.ID],
			Unscored: c.Unscored,
		})
	}
	return out
}

func acmmScoredLevel(t *testing.T, eval ACMMEvaluation, level int) ACMMLevelScore {
	t.Helper()
	for _, l := range eval.Levels {
		if l.Level == level {
			return l
		}
	}
	t.Fatalf("level %d absent from scored levels", level)
	return ACMMLevelScore{}
}

// TestUniversalCriteria_ClaudeOnlyL3Unscored pins which criteria are unscored:
// exactly the four .claude-only L3 ones. Every other criterion keeps the zero
// value and therefore stays scored.
func TestUniversalCriteria_ClaudeOnlyL3Unscored(t *testing.T) {
	unscored := make(map[string]bool)
	for _, id := range acmmClaudeOnlyL3 {
		unscored[id] = true
	}
	for _, c := range universalCriteria {
		if got, want := c.Scored(), !unscored[c.ID]; got != want {
			t.Errorf("%s Scored() = %v, want %v", c.ID, got, want)
		}
		delete(unscored, c.ID)
	}
	for id := range unscored {
		t.Errorf("%s missing from universalCriteria; its ID must keep working", id)
	}
}

// TestScoreResults_L3PassesWithoutClaudeFiles is acceptance criterion 1: a
// repo with the three tool-neutral L3 files and no .claude/* file passes L3
// at 3 of 4. Before the fix it failed at 3 of 8.
func TestScoreResults_L3PassesWithoutClaudeFiles(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	results := acmmResultsFromCatalog(3, "acmm:pr-acceptance-metric", "acmm:pr-review-rubric", "acmm:ci-matrix")

	eval := s.scoreResults(results)
	l3 := acmmScoredLevel(t, eval, 3)
	if !l3.Passed {
		t.Fatalf("L3 = %d/%d detected (%.2f), want passed", l3.Detected, l3.Total, l3.DetectedScore)
	}
	if l3.Total != 4 || l3.Detected != 3 {
		t.Errorf("L3 detected/total = %d/%d, want 3/4", l3.Detected, l3.Total)
	}
	if eval.CriteriaTotal != 4 || eval.CriteriaPassed != 3 {
		t.Errorf("CriteriaPassed/Total = %d/%d, want 3/4", eval.CriteriaPassed, eval.CriteriaTotal)
	}

	// The unscored rows are still in the result for the panel to list.
	listed := 0
	for _, r := range eval.CriteriaResults {
		if r.Unscored {
			listed++
		}
	}
	if listed != len(acmmClaudeOnlyL3) {
		t.Errorf("unscored rows in CriteriaResults = %d, want %d", listed, len(acmmClaudeOnlyL3))
	}
}

// TestScoreResults_EmptyClaudeSettingsDoesNotLiftL3 is acceptance criterion 2:
// an empty .claude/settings.json passes three of the unscored criteria and
// must not move a failing L3.
func TestScoreResults_EmptyClaudeSettingsDoesNotLiftL3(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	results := acmmResultsFromCatalog(3,
		"acmm:pr-acceptance-metric", "acmm:ci-matrix",
		// What .claude/settings.json containing {} satisfies.
		"acmm:layered-safety", "acmm:mechanical-enforcement", "acmm:structural-gates")

	eval := s.scoreResults(results)
	l3 := acmmScoredLevel(t, eval, 3)
	if l3.Passed {
		t.Fatalf("L3 passed at %d/%d on an empty .claude/settings.json", l3.Detected, l3.Total)
	}
	if l3.Matched != 2 || l3.Total != 4 {
		t.Errorf("L3 matched/total = %d/%d, want 2/4", l3.Matched, l3.Total)
	}
}

// TestEvaluateAllRepos_UnscoredRowsListedAndTagged drives the real evaluator:
// the unscored criteria appear per repo and in the aggregate, tagged, and the
// totals exclude them.
func TestEvaluateAllRepos_UnscoredRowsListedAndTagged(t *testing.T) {
	s := acmmWaiverServer(t, acmmWaiverMux(t, nil, nil))
	eval := s.evaluateAllRepos()
	if len(eval.RepoResults) != 1 {
		t.Fatalf("RepoResults len = %d, want 1", len(eval.RepoResults))
	}

	for _, scope := range []struct {
		name  string
		rows  []CriterionResult
		total int
		lvls  []ACMMLevelScore
	}{
		{"aggregate", eval.CriteriaResults, eval.CriteriaTotal, eval.Levels},
		{"repo1", eval.RepoResults[0].CriteriaResults, eval.RepoResults[0].CriteriaTotal, eval.RepoResults[0].Levels},
	} {
		tagged := make(map[string]bool)
		for _, r := range scope.rows {
			if r.Unscored {
				tagged[r.ID] = true
			}
		}
		for _, id := range acmmClaudeOnlyL3 {
			if !tagged[id] {
				t.Errorf("%s: %s not listed as unscored", scope.name, id)
			}
		}
		if want := len(universalCriteria) - len(acmmClaudeOnlyL3); scope.total != want {
			t.Errorf("%s: CriteriaTotal = %d, want %d", scope.name, scope.total, want)
		}
		for _, l := range scope.lvls {
			if l.Level == 3 && l.Total != 4 {
				t.Errorf("%s: L3 total = %d, want 4", scope.name, l.Total)
			}
		}
	}
}

// TestACMMIssueContent_UnscoredSaysNotScored keeps "Open Issue" honest for an
// unscored criterion: the body must not promise that the file advances a level.
func TestACMMIssueContent_UnscoredSaysNotScored(t *testing.T) {
	for i := range universalCriteria {
		c := &universalCriteria[i]
		_, body := acmmIssueContent(c)
		promises := strings.Contains(body, "help the repository advance")
		if c.Scored() && !promises {
			t.Errorf("%s: scored criterion's issue lost the advance sentence", c.ID)
		}
		if !c.Scored() {
			if promises {
				t.Errorf("%s: unscored criterion's issue says it advances a level", c.ID)
			}
			if !strings.Contains(body, "not scored") {
				t.Errorf("%s: unscored criterion's issue does not say it is not scored", c.ID)
			}
		}
	}
}

// TestACMMCriterionRowRendersUnscored executes the panel's row renderer: an
// unscored row carries the "practice, not scored" label and, when it fails,
// still offers Open Issue. A scored row carries no label.
func TestACMMCriterionRowRendersUnscored(t *testing.T) {
	html := indexHTML(t)
	row := jsFunc(t, html, "acmmCriterionRow")
	if !strings.Contains(row, "acmmUnscoredChip(c)") {
		t.Fatal("acmmCriterionRow() does not render acmmUnscoredChip; an unscored row reads as a scored failure")
	}
	all, ok := jsFuncOptional(html, "acmmShowAllCriteriaDialog")
	if ok && !strings.Contains(all, "acmmUnscoredChip(c)") {
		t.Error("acmmShowAllCriteriaDialog() lists criteria without the unscored label")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the unscored row rendering was NOT executed by this run")
	}
	script := "let _acmmSelectedRepo = 'repo1'; const _acmmOpenedIssues = {}; const ACMM_CRITERION_TIPS = {};\n" +
		"function acmmTrackerName() { return 'GitHub'; }\nfunction acmmEffectiveTracker() { return 'github'; }\n" +
		"function acmmIssueRef(e) { return e.url; }\n" +
		"const _acmmEvalData = null;\nfunction acmmCreditChip() { return ''; }\nfunction acmmMergeLaneAction() { return ''; }\n" +
		jsFunc(t, html, "escapeHtml") + "\n" +
		jsFunc(t, html, "acmmWaiverDetail") + "\n" +
		jsFunc(t, html, "acmmUnscoredChip") + "\n" +
		"const ACMM_HIVE_USE_LABELS = {};\n" + jsFunc(t, html, "acmmHiveUseChip") + "\n" +
		row + "\n" + acmmUnscoredRowAssertions

	path := filepath.Join(t.TempDir(), "unscored.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("ACMM unscored rendering check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const acmmUnscoredRowAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }

const unscored = acmmCriterionRow({ id: 'acmm:layered-safety', name: 'Layered safety model', level: 3,
  passed: false, unscored: true, patterns: ['.claude/settings.json'] }, 'repo1');
check('unscored row is labelled', unscored.includes('practice, not scored'));
check('failing unscored row still offers Open Issue', unscored.includes('Open Issue'));

const scored = acmmCriterionRow({ id: 'acmm:ci-matrix', name: 'CI test matrix', level: 3,
  passed: false, patterns: ['.github/workflows/ci.yml'] }, 'repo1');
check('scored row is not labelled', !scored.includes('not scored'));

if (fails) { console.log(fails + ' unscored rendering assertion(s) failed'); process.exit(1); }
`
