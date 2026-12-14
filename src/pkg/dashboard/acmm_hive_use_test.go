package dashboard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// #21514: every ACMM criterion says whether the hive reads its files, so an
// operator choosing which gap issues to file can tell the criteria that
// change how the hive works from the ones that only add a document.

var acmmValidHiveUse = map[ACMMHiveUse]bool{
	ACMMHiveUseUsed:          true,
	ACMMHiveUseOtherTool:     true,
	ACMMHiveUseInformational: true,
}

// TestACMMHiveUse_EveryCriterionMarked: each universal criterion has an
// explicit entry with a known value and a note, and the table names no
// criterion that no longer exists.
func TestACMMHiveUse_EveryCriterionMarked(t *testing.T) {
	ids := make(map[string]bool, len(universalCriteria))
	for _, c := range universalCriteria {
		ids[c.ID] = true
		m, ok := acmmHiveUseByID[c.ID]
		if !ok {
			t.Errorf("%s has no hive_use marker in acmmHiveUseByID", c.ID)
			continue
		}
		if !acmmValidHiveUse[m.use] {
			t.Errorf("%s hive_use = %q, want used, other_tool or informational", c.ID, m.use)
		}
		if strings.TrimSpace(m.note) == "" {
			t.Errorf("%s hive_use note is empty; say where the hive reads it or which tool does", c.ID)
		}
		use, note := c.HiveUse()
		if use != m.use || note != m.note {
			t.Errorf("%s HiveUse() = (%q, %q), want the table entry", c.ID, use, note)
		}
	}
	for id := range acmmHiveUseByID {
		if !ids[id] {
			t.Errorf("acmmHiveUseByID names %s, which is not a universal criterion", id)
		}
	}
}

// TestACMMHiveUse_ClassificationsPinned pins markers checked against the
// code, so a later edit that flips one has to change this test too.
func TestACMMHiveUse_ClassificationsPinned(t *testing.T) {
	want := map[string]ACMMHiveUse{
		// crux/agentsmd prepends AGENTS.md to kicks.
		"acmm:agent-instructions": ACMMHiveUseUsed,
		"aef:cross-tool-config":   ACMMHiveUseUsed,
		"aef:session-continuity":  ACMMHiveUseUsed,
		// crux/agentsmd loads skills/<name>.md.
		"acmm:simple-skills": ACMMHiveUseUsed,
		// cmd/hive/boot_knowledge_seed.go seeds docs/knowledge.
		"acmm:cross-session-knowledge": ACMMHiveUseUsed,
		// pkg/workflowmodel/ingest intake files.
		"acmm:prereq-pr-template":    ACMMHiveUseUsed,
		"acmm:prereq-issue-template": ACMMHiveUseUsed,
		"acmm:prereq-contrib-guide":  ACMMHiveUseUsed,
		"acmm:auto-label":            ACMMHiveUseUsed,
		"aef:structural-gates":       ACMMHiveUseUsed,
		"acmm:prereq-cicd":           ACMMHiveUseUsed,
		// Other tools.
		"acmm:layered-safety":       ACMMHiveUseOtherTool,
		"acmm:github-actions-ai":    ACMMHiveUseOtherTool,
		"acmm:ai-fix-workflow":      ACMMHiveUseOtherTool,
		"acmm:editor-config":        ACMMHiveUseOtherTool,
		"acmm:prompts-catalog":      ACMMHiveUseOtherTool,
		"acmm:merge-queue":          ACMMHiveUseOtherTool,
		"acmm:copilot-review-apply": ACMMHiveUseOtherTool,
		// Read by nothing in the hive.
		"acmm:pr-review-rubric":       ACMMHiveUseInformational,
		"acmm:security-ai-md":         ACMMHiveUseInformational,
		"acmm:tier-classifier":        ACMMHiveUseInformational,
		"acmm:risk-assessment-config": ACMMHiveUseInformational,
		"acmm:observability-runbook":  ACMMHiveUseInformational,
		"acmm:reflection-log":         ACMMHiveUseInformational,
		"aef:task-traceability":       ACMMHiveUseInformational,
		"aef:change-classification":   ACMMHiveUseInformational,
	}
	for id, w := range want {
		c := findCriterion(t, id)
		if got, _ := c.HiveUse(); got != w {
			t.Errorf("%s hive_use = %q, want %q", id, got, w)
		}
	}
}

// TestACMMHiveUse_ChangesNoScore: the marker is information only. Scoring a
// level with and without it gives the same result.
func TestACMMHiveUse_ChangesNoScore(t *testing.T) {
	s := NewServer(0, acmmEvalTestLogger())
	plain := acmmResultsFromCatalog(0, "acmm:prereq-test-suite", "acmm:prereq-cicd")
	marked := acmmResultsFromCatalog(0, "acmm:prereq-test-suite", "acmm:prereq-cicd")
	for i := range marked {
		c := findCriterion(t, marked[i].ID)
		marked[i].HiveUse, marked[i].HiveUseNote = c.HiveUse()
	}
	a, b := s.scoreResults(plain), s.scoreResults(marked)
	if a.CriteriaPassed != b.CriteriaPassed || a.CriteriaTotal != b.CriteriaTotal || a.CodebaseLevel != b.CodebaseLevel {
		t.Errorf("marker changed the score: %d/%d L%d vs %d/%d L%d",
			a.CriteriaPassed, a.CriteriaTotal, a.CodebaseLevel, b.CriteriaPassed, b.CriteriaTotal, b.CodebaseLevel)
	}
}

// TestEvaluateAllRepos_CarriesHiveUse drives the real evaluator: the
// aggregate and per-repo rows carry the marker, and the JSON the dashboard
// reads names it hive_use.
func TestEvaluateAllRepos_CarriesHiveUse(t *testing.T) {
	s := acmmWaiverServer(t, acmmWaiverMux(t, nil, nil))
	eval := s.evaluateAllRepos()
	if len(eval.RepoResults) != 1 {
		t.Fatalf("RepoResults len = %d, want 1", len(eval.RepoResults))
	}
	for _, scope := range []struct {
		name string
		rows []CriterionResult
	}{
		{"aggregate", eval.CriteriaResults},
		{"repo1", eval.RepoResults[0].CriteriaResults},
	} {
		if len(scope.rows) != len(universalCriteria) {
			t.Fatalf("%s: %d rows, want %d", scope.name, len(scope.rows), len(universalCriteria))
		}
		for _, r := range scope.rows {
			if !acmmValidHiveUse[r.HiveUse] || r.HiveUseNote == "" {
				t.Errorf("%s: %s hive_use = (%q, %q), want a marker and a note", scope.name, r.ID, r.HiveUse, r.HiveUseNote)
			}
		}
	}
	raw, err := json.Marshal(eval)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"hive_use":"used"`, `"hive_use":"other_tool"`, `"hive_use":"informational"`, `"hive_use_note":`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("evaluation JSON lacks %s", want)
		}
	}
}

// TestACMMIssueContent_HasHiveUseLine: each filed issue says whether the
// hive will read what it asks for.
func TestACMMIssueContent_HasHiveUseLine(t *testing.T) {
	prefix := map[ACMMHiveUse]string{
		ACMMHiveUseUsed:          "**Used by the hive:** ",
		ACMMHiveUseOtherTool:     "**For another tool:** ",
		ACMMHiveUseInformational: "**Informational:** ",
	}
	for i := range universalCriteria {
		c := &universalCriteria[i]
		use, note := c.HiveUse()
		_, body := acmmIssueContent(c)
		if want := prefix[use] + note; !strings.Contains(body, want) {
			t.Errorf("%s: issue body lacks %q", c.ID, want)
		}
		for u, p := range prefix {
			if u != use && strings.Contains(body, p) {
				t.Errorf("%s: issue body carries %q but the marker is %q", c.ID, p, use)
			}
		}
	}
}

// TestACMMHiveUseChipRendered: the criterion row, the all-criteria dialog and
// the per-level "Create issues" picker all show the marker, and the chip
// renderer labels each value and carries the note as its tooltip.
func TestACMMHiveUseChipRendered(t *testing.T) {
	html := indexHTML(t)
	for _, fn := range []string{"acmmCriterionRow", "acmmShowAllCriteriaDialog", "acmmOpenAllIssuesForLevel"} {
		if !strings.Contains(jsFunc(t, html, fn), "acmmHiveUseChip(c)") {
			t.Errorf("%s() does not render acmmHiveUseChip(c)", fn)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the hive_use chip rendering was NOT executed by this run")
	}
	labels := "const ACMM_HIVE_USE_LABELS = { used: 'used by the hive', other_tool: 'other tool', informational: 'informational' };\n"
	if !strings.Contains(html, labels) {
		t.Fatal("ACMM_HIVE_USE_LABELS not found in index.html")
	}
	script := labels + jsFunc(t, html, "escapeHtml") + "\n" + jsFunc(t, html, "acmmHiveUseChip") + "\n" + acmmHiveUseChipAssertions
	path := filepath.Join(t.TempDir(), "hiveuse.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("ACMM hive_use chip check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const acmmHiveUseChipAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }

const used = acmmHiveUseChip({ hive_use: 'used', hive_use_note: 'AGENTS.md is prepended to agent prompts' });
check('used label', used.includes('used by the hive'));
check('used note as tooltip', used.includes('title="AGENTS.md is prepended to agent prompts"'));
check('used class', used.includes('acmm-hive-use-used'));
check('other tool label', acmmHiveUseChip({ hive_use: 'other_tool', hive_use_note: 'x' }).includes('other tool'));
check('informational label', acmmHiveUseChip({ hive_use: 'informational', hive_use_note: 'x' }).includes('informational'));
check('no marker renders nothing', acmmHiveUseChip({}) === '');
check('unknown marker renders nothing', acmmHiveUseChip({ hive_use: '<b>' }) === '');

if (fails) { console.log(fails + ' hive_use chip assertion(s) failed'); process.exit(1); }
`

// TestACMMHiveUsePicker: the per-level "Open Issues" picker has one ticked box
// per criterion, filter buttons that tick by marker, and creates issues only
// for the ticked ones.
func TestACMMHiveUsePicker(t *testing.T) {
	html := indexHTML(t)
	picker := jsFunc(t, html, "acmmOpenAllIssuesForLevel")
	for _, want := range []string{
		`class="acmm-pick" checked`,
		`data-arg0="all"`,
		`data-arg0="used"`,
		`data-arg0="no_informational"`,
	} {
		if !strings.Contains(picker, want) {
			t.Errorf("acmmOpenAllIssuesForLevel() lacks %s", want)
		}
	}
	if !strings.Contains(jsFunc(t, html, "acmmBatchCreateIssues"), "acmmUntickedCriteria()") {
		t.Error("acmmBatchCreateIssues() ignores the picker's ticks")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the picker filter was NOT executed by this run")
	}
	script := acmmHiveUsePickerStubs +
		jsFunc(t, html, "acmmPickByHiveUse") + "\n" +
		jsFunc(t, html, "acmmUpdatePickCount") + "\n" +
		jsFunc(t, html, "acmmUntickedCriteria") + "\n" +
		acmmHiveUsePickerAssertions
	path := filepath.Join(t.TempDir(), "picker.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("ACMM picker filter check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const acmmHiveUsePickerStubs = `
const box = (value, hiveUse) => ({ value, checked: true, dataset: { hiveUse } });
const boxes = [box('u', 'used'), box('o', 'other_tool'), box('i', 'informational')];
const btn = { textContent: '', disabled: false };
const document = {
  querySelectorAll: () => boxes,
  getElementById: () => btn,
};
`

const acmmHiveUsePickerAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }
const unticked = () => Array.from(acmmUntickedCriteria()).join(',');

check('default ticks everything', unticked() === '');
acmmPickByHiveUse('used');
check('only used', unticked() === 'o,i');
check('count follows', btn.textContent === 'Create 1 Issue(s)' && !btn.disabled);
acmmPickByHiveUse('no_informational');
check('exclude informational', unticked() === 'i');
acmmPickByHiveUse('all');
check('select all', unticked() === '' && btn.textContent === 'Create 3 Issue(s)');
boxes.forEach(b => { b.checked = false; });
acmmUpdatePickCount();
check('nothing ticked disables create', btn.disabled);

if (fails) { console.log(fails + ' picker assertion(s) failed'); process.exit(1); }
`
