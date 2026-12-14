package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// #21515: for each criterion a repository fails, the evaluation says whether
// the hive recommends filing it and why. The fixtures are the
// projectbluefin/media-writer cases from 2026-12-04, where "Create issues"
// filed 44 gap issues and most were sorted by hand afterwards.

func acmmCriterionByID(t *testing.T, id string) ACMMCriterion {
	t.Helper()
	for _, c := range universalCriteria {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no universal criterion %s", id)
	return ACMMCriterion{}
}

// acmmAllFailing is the failing set for a repo that meets nothing.
func acmmAllFailing() map[string]bool {
	m := make(map[string]bool, len(universalCriteria))
	for _, c := range universalCriteria {
		m[c.ID] = true
	}
	return m
}

func acmmPathSet(paths ...string) map[string]bool {
	m := make(map[string]bool, len(paths))
	for _, p := range paths {
		m[p] = true
	}
	return m
}

func TestACMMRecommend_MediaWriterCases(t *testing.T) {
	bare := acmmRecommendFacts{FullRepo: "projectbluefin/media-writer", Paths: map[string]bool{}}
	hive := bare
	hive.MergeTrain = true
	hive.Reviewer = true
	hive.StageLabels = true
	hive.Scanner = true
	hive.ActiveAgents = 3

	withQueue := bare
	withQueue.NativeMergeQueue = true

	monorepo := bare
	monorepo.Tree = acmmPathSet("web", "web/go.mod", "cli", "cli/pyproject.toml", "vendor/x/go.mod")

	falseGaps := bare
	falseGaps.Tree = acmmPathSet(".github", ".github/workflows", ".github/workflows/web-e2e.yml", ".github/workflows/build.yml", "AGENTS.md", "CLAUDE.md")

	prow := bare
	prow.Paths = acmmPathSet("OWNERS")

	// The 2026-12-04 run: main's ruleset requires GitHub's merge queue, but
	// the hive was not configured to enqueue, so it recommended filing one.
	rulesetQueue := bare
	rulesetQueue.RulesBranch = "main"
	rulesetQueue.RulesMergeQueue = true

	rulesetChecks := bare
	rulesetChecks.RulesBranch = "main"
	rulesetChecks.RulesRequiredChecks = []string{"build", "test"}

	claudeUser := bare
	claudeUser.Paths = acmmPathSet("CLAUDE.md")

	cases := []struct {
		name      string
		id        string
		facts     acmmRecommendFacts
		failing   map[string]bool
		want      ACMMRecommendation
		wantKind  ACMMRecommendKind
		reasonHas string
	}{
		// Equivalent exists (#53): the merge queue is enforced by a ruleset
		// the hive is configured to hand PRs to.
		{"merge queue via native queue", "acmm:merge-queue", withQueue, nil, ACMMRecommendSkip, ACMMRecommendEquivalentExists, "native merge queue"},
		{"merge queue via ruleset", "acmm:merge-queue", rulesetQueue, nil, ACMMRecommendSkip, ACMMRecommendEquivalentExists, "ruleset on main requires GitHub's merge queue"},
		{"required checks via ruleset", "acmm:merge-queue", rulesetChecks, nil, ACMMRecommendSkip, ACMMRecommendEquivalentExists, "2 status checks (build, test) on an up-to-date branch"},
		{"merge queue in a Prow repo", "acmm:merge-queue", prow, nil, ACMMRecommendSkip, ACMMRecommendWouldConflict, "OWNERS"},
		{"merge queue via merge train", "acmm:merge-queue", hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "merge train"},

		// Monorepo (#18): per-project modules exist, a root one would interfere.
		{"test suite per project", "acmm:prereq-test-suite", monorepo, nil, ACMMRecommendSkip, ACMMRecommendAlreadyThere, "web/go.mod"},

		// Already there (#19, #20, #26, #60): false gaps the tree shows.
		{"e2e workflow", "acmm:prereq-e2e", falseGaps, nil, ACMMRecommendSkip, ACMMRecommendAlreadyThere, ".github/workflows/web-e2e.yml"},
		{"ci/cd", "acmm:prereq-cicd", falseGaps, nil, ACMMRecommendSkip, ACMMRecommendAlreadyThere, ".github/workflows"},
		{"agent instructions", "acmm:agent-instructions", falseGaps, nil, ACMMRecommendSkip, ACMMRecommendAlreadyThere, "exists"},
		{"cross-tool config", "aef:cross-tool-config", falseGaps, nil, ACMMRecommendSkip, ACMMRecommendAlreadyThere, "AGENTS.md"},

		// Duplicate across levels (#46 = #37) and the same files at L2 and L6.
		{"auto-qa self-tuning duplicates L4", "acmm:auto-qa-self-tuning", bare, nil, ACMMRecommendSkip, ACMMRecommendDuplicate, "Auto-QA self-tuning"},
		{"session continuity duplicates agent instructions", "aef:session-continuity", bare, nil, ACMMRecommendSkip, ACMMRecommendDuplicate, "Agent instruction file"},

		// Hive provides it (#39, #40, #41, #50, #51).
		{"review application", "acmm:copilot-review-apply", hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "review"},
		{"labelling", "acmm:auto-label", hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "labels"},
		{"ai-fix workflow", "acmm:ai-fix-workflow", hive, nil, ACMMRecommendSkip, ACMMRecommendWouldConflict, "ai-fix-requested"},
		{"issue generation", "acmm:auto-issue-gen", hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "scanner"},
		{"orchestration", "acmm:multi-agent-orchestration", hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "3 active agents"},
		{"actions AI", acmmGitHubActionsAIID, hive, nil, ACMMRecommendSkip, ACMMRecommendHiveProvides, "second agent loop"},

		// Other tool not in use.
		{"claude settings without claude", "acmm:layered-safety", bare, nil, ACMMRecommendSkip, ACMMRecommendOtherToolUnused, "Claude Code"},
		// claude.yml is also an L4 AI-fix-requested pattern.
		{"actions AI without agents", acmmGitHubActionsAIID, bare, nil, ACMMRecommendSkip, ACMMRecommendDuplicate, "AI-fix-requested workflow"},
		{"session notes without claude", "acmm:correction-capture", bare, nil, ACMMRecommendSkip, ACMMRecommendOtherToolUnused, "Claude Code"},
		{"claude settings in a claude repo", "acmm:layered-safety", claudeUser, nil, ACMMRecommend, ACMMRecommendNoBlocker, "another tool"},

		// Otherwise recommend.
		{"pr template", "acmm:prereq-pr-template", bare, nil, ACMMRecommend, ACMMRecommendNoBlocker, "the hive reads"},
		{"review rubric", "acmm:pr-review-rubric", bare, nil, ACMMRecommend, ACMMRecommendNoBlocker, "documentation"},
		{"labelling with stage labels off", "acmm:auto-label", bare, nil, ACMMRecommend, ACMMRecommendNoBlocker, ""},
		// The first of a duplicate pair stays recommended.
		{"auto-qa tuning is the one to file", "acmm:auto-qa-tuning", bare, nil, ACMMRecommend, ACMMRecommendNoBlocker, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failing := tc.failing
			if failing == nil {
				failing = acmmAllFailing()
			}
			got, kind, reason := acmmRecommendFor(acmmCriterionByID(t, tc.id), false, failing, tc.facts)
			if got != tc.want || kind != tc.wantKind {
				t.Fatalf("%s = (%q, %q, %q), want (%q, %q)", tc.id, got, kind, reason, tc.want, tc.wantKind)
			}
			if strings.TrimSpace(reason) == "" {
				t.Fatalf("%s has no reason", tc.id)
			}
			if !strings.Contains(reason, tc.reasonHas) {
				t.Fatalf("%s reason %q lacks %q", tc.id, reason, tc.reasonHas)
			}
		})
	}
}

// A passed criterion gets no recommendation, and a duplicate is only a
// duplicate of a criterion that also fails.
func TestACMMRecommend_PassedAndDuplicateNeedsFailingPeer(t *testing.T) {
	facts := acmmRecommendFacts{Paths: map[string]bool{}}
	if got, kind, reason := acmmRecommendFor(acmmCriterionByID(t, "acmm:prereq-pr-template"), true, acmmAllFailing(), facts); got != "" || kind != "" || reason != "" {
		t.Fatalf("passed criterion = (%q, %q, %q), want empty", got, kind, reason)
	}
	failing := map[string]bool{"acmm:auto-qa-self-tuning": true}
	if got, kind, _ := acmmRecommendFor(acmmCriterionByID(t, "acmm:auto-qa-self-tuning"), false, failing, facts); kind == ACMMRecommendDuplicate {
		t.Fatalf("auto-qa-self-tuning = (%q, %q); the L4 peer passed, so it is no duplicate", got, kind)
	}
}

// A duplicate never points at a criterion the same run skips.
func TestACMMRecommend_DuplicateNeverPointsAtSkip(t *testing.T) {
	bare := acmmRecommendFacts{Paths: map[string]bool{}}
	failing := acmmAllFailing()
	for _, c := range universalCriteria {
		_, kind, reason := acmmRecommendFor(c, false, failing, bare)
		if kind != ACMMRecommendDuplicate {
			continue
		}
		other, _, ok := acmmDuplicateOf(c, failing, bare)
		if !ok {
			t.Fatalf("%s: duplicate without a peer (%q)", c.ID, reason)
		}
		if rec, _, _ := acmmRecommendFor(other, false, failing, bare); rec != ACMMRecommend {
			t.Errorf("%s points at %s, which is %q", c.ID, other.ID, rec)
		}
	}
	// correction-capture is skipped (no Claude Code), so its peer is not a
	// duplicate of it and something still gets filed.
	pair := map[string]bool{"acmm:correction-capture": true, "acmm:reflection-log": true}
	if got, kind, reason := acmmRecommendFor(acmmCriterionByID(t, "acmm:reflection-log"), false, pair, bare); got != ACMMRecommend {
		t.Errorf("reflection-log = (%q, %q, %q), want recommend", got, kind, reason)
	}
}

// Paused, on-demand and replica agents are not hive coverage.
func TestACMMRecommendFactsFor_InactiveAgents(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner":   {Enabled: true, Paused: true},
		"ondemand":  {Enabled: true, OnDemand: true},
		"quality":   {Enabled: true},
		"quality-2": {Enabled: true, ReplicaOf: "quality"},
	}}}
	if f := acmmRecommendFactsFor(cfg, "o/r", nil); f.Scanner || f.ActiveAgents != 1 {
		t.Errorf("Scanner = %v, ActiveAgents = %d; want false, 1", f.Scanner, f.ActiveAgents)
	}
}

// Nested matches skip vendored trees, and .github/ patterns are root-only.
func TestACMMRecommend_NestedRules(t *testing.T) {
	f := acmmRecommendFacts{Tree: acmmPathSet("vendor/x/go.mod", "web/.github/workflows/ci.yml", "a/b/c/d/e/f/g/go.mod", "testdata/x/go.mod", "examples/demo/go.mod", "pkg/fixtures/go.mod")}
	for _, p := range []string{"go.mod", ".github/workflows/ci.yml"} {
		if found, ok := f.nested(p); ok {
			t.Errorf("nested(%q) = %q, want no match", p, found)
		}
	}
	f.Tree["web/go.mod"] = true
	if found, ok := f.nested("go.mod"); !ok || found != "web/go.mod" {
		t.Errorf("nested(go.mod) = (%q, %v), want web/go.mod", found, ok)
	}
}

// Every criterion the tool-sign table names exists and is other_tool.
func TestACMMRecommend_ToolSignsNameOtherToolCriteria(t *testing.T) {
	for id := range acmmToolSignsByID {
		if use, _ := acmmCriterionByID(t, id).HiveUse(); use != ACMMHiveUseOtherTool {
			t.Errorf("%s is %q; the tool-sign check only applies to other_tool criteria", id, use)
		}
	}
}

// The facts come from the evaluation's directory cache and the config, with
// no API call: listings become paths, the tree slot becomes Tree.
func TestACMMRecommendFactsFor(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"scanner": {Enabled: true},
		"quality": {Enabled: true},
		"paused":  {Enabled: false},
	}}}
	cfg.AutoMerge.NativeMergeQueue = config.NativeMergeQueueAutoMergeConfig{Enabled: true, Repos: []string{"o/queued"}}
	dirCache := map[string]map[string]bool{
		"":                  {"AGENTS.md": true, ".claude": true, ".claude/": true},
		".github/workflows": {"ci.yml": true},
		acmmTreeCacheKey:    {"web/go.mod": true},
	}
	f := acmmRecommendFactsFor(cfg, "o/queued", dirCache)
	for _, p := range []string{"AGENTS.md", ".claude/", ".github/workflows/ci.yml"} {
		if !f.Paths[p] {
			t.Errorf("Paths lacks %s", p)
		}
	}
	if !f.Tree["web/go.mod"] || f.Paths[acmmTreeCacheKey+"/web/go.mod"] {
		t.Errorf("tree slot not mapped to Tree: %+v", f)
	}
	if !f.NativeMergeQueue || !f.MergeTrain || !f.StageLabels || !f.Scanner || f.ActiveAgents != 2 {
		t.Errorf("config facts = %+v", f)
	}
	if other := acmmRecommendFactsFor(cfg, "o/other", dirCache); other.NativeMergeQueue {
		t.Error("native merge queue leaked to a repo outside auto_merge.native_merge_queue.repos")
	}
	if nilCfg := acmmRecommendFactsFor(nil, "o/r", nil); nilCfg.ActiveAgents != 0 || nilCfg.Paths == nil {
		t.Errorf("nil config facts = %+v", nilCfg)
	}
}

// The rules read runs only when it can change a verdict: the merge-queue
// criterion fails and the native queue does not already answer it.
func TestACMMNeedsBranchRules(t *testing.T) {
	failing := []CriterionResult{{ID: acmmMergeQueueID}}
	passing := []CriterionResult{{ID: acmmMergeQueueID, Passed: true}}
	bare := acmmRecommendFacts{}
	queued := acmmRecommendFacts{NativeMergeQueue: true}
	if !acmmNeedsBranchRules(failing, bare) {
		t.Error("failing merge-queue criterion did not ask for the rules read")
	}
	if acmmNeedsBranchRules(passing, bare) || acmmNeedsBranchRules(failing, queued) || acmmNeedsBranchRules(nil, bare) {
		t.Error("rules read asked for when it cannot change the verdict")
	}
}

// One read of the default branch's rules (metadata read is enough) fills
// the facts; any API error leaves them as they were, so the verdict falls
// back to the pre-rules behaviour.
func TestACMMAddBranchRules(t *testing.T) {
	rules := `[
		{"type":"merge_queue","ruleset_source_type":"Repository","ruleset_source":"o/r","ruleset_id":1,
		 "parameters":{"check_response_timeout_minutes":60,"grouping_strategy":"ALLGREEN","max_entries_to_build":5,"max_entries_to_merge":5,"merge_method":"SQUASH","min_entries_to_merge":1,"min_entries_to_merge_wait_minutes":5}},
		{"type":"required_status_checks","ruleset_source_type":"Repository","ruleset_source":"o/r","ruleset_id":1,
		 "parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"build"},{"context":"test"}]}},
		{"type":"required_status_checks","ruleset_source_type":"Repository","ruleset_source":"o/r","ruleset_id":2,
		 "parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"lint"}]}}
	]`
	status := http.StatusOK
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"r","default_branch":"main"}`))
	})
	mux.HandleFunc("/repos/o/r/rules/branches/main", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if status != http.StatusOK {
			http.Error(w, `{"message":"boom"}`, status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(rules))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	s := &Server{deps: &Dependencies{GHClient: ghpkg.NewClientForTest(ts.URL, "o", []string{"r"}, covBLogger())}}

	var f acmmRecommendFacts
	s.addACMMBranchRules(context.Background(), "o", "r", &f)
	if calls != 1 || f.RulesBranch != "main" || !f.RulesMergeQueue || strings.Join(f.RulesRequiredChecks, ",") != "build,test" {
		t.Fatalf("calls = %d, facts = %+v; want one read finding main's merge queue and checks", calls, f)
	}

	// Without the strict policy a check may have passed against an older
	// base, so it is not an equivalent of the merge queue.
	rules = `[{"type":"required_status_checks","ruleset_source_type":"Repository","ruleset_source":"o/r","ruleset_id":2,
		"parameters":{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"build"}]}}]`
	var loose acmmRecommendFacts
	s.addACMMBranchRules(context.Background(), "o", "r", &loose)
	if loose.RulesBranch != "main" || loose.RulesRequiredChecks != nil {
		t.Fatalf("facts for non-strict checks = %+v, want no required checks", loose)
	}
	if got, kind, _ := acmmRecommendFor(acmmCriterionByID(t, acmmMergeQueueID), false, acmmAllFailing(), loose); got != ACMMRecommend || kind != ACMMRecommendNoBlocker {
		t.Fatalf("merge-queue with non-strict checks = (%q, %q), want recommend", got, kind)
	}

	status = http.StatusInternalServerError
	var failed acmmRecommendFacts
	s.addACMMBranchRules(context.Background(), "o", "r", &failed)
	if failed.RulesBranch != "" || failed.RulesMergeQueue || failed.RulesRequiredChecks != nil {
		t.Fatalf("facts after an API error = %+v, want unchanged", failed)
	}
	if got, kind, _ := acmmRecommendFor(acmmCriterionByID(t, acmmMergeQueueID), false, acmmAllFailing(), failed); got != ACMMRecommend || kind != ACMMRecommendNoBlocker {
		t.Fatalf("merge-queue after an API error = (%q, %q), want the pre-rules recommend", got, kind)
	}

	(&Server{}).addACMMBranchRules(context.Background(), "o", "r", &failed)
	if failed.RulesBranch != "" {
		t.Fatal("a server without a GitHub client set facts")
	}
}

// Annotating changes no pass/fail and no score: the recommendation is advice.
func TestACMMRecommend_AdvisoryOnly(t *testing.T) {
	var results []CriterionResult
	for i, c := range universalCriteria {
		results = append(results, CriterionResult{ID: c.ID, Level: c.Level, Passed: i%3 == 0, Unscored: c.Unscored})
	}
	s := &Server{}
	before := s.scoreResults(append([]CriterionResult(nil), results...))
	annotateACMMRecommendations(results, acmmRecommendFacts{Paths: map[string]bool{}})
	after := s.scoreResults(results)
	if before.CodebaseLevel != after.CodebaseLevel || before.CriteriaPassed != after.CriteriaPassed || before.CriteriaTotal != after.CriteriaTotal {
		t.Fatalf("score changed: before %+v after %+v", before, after)
	}
	for _, r := range results {
		if r.Passed != (r.Recommend == "") {
			t.Errorf("%s passed=%v recommend=%q: every failing row and only failing rows get a verdict", r.ID, r.Passed, r.Recommend)
		}
		if !r.Passed && r.RecommendReason == "" {
			t.Errorf("%s has a verdict but no reason", r.ID)
		}
	}
}

// The fleet row is recommended when any repo recommends it, skipped only when
// every repo skips it, and names the repo when there are several.
func TestACMMRecommend_Aggregate(t *testing.T) {
	row := func(rec ACMMRecommendation, reason string) []CriterionResult {
		return []CriterionResult{{ID: "acmm:merge-queue", Recommend: rec, RecommendReason: reason}}
	}
	agg := []CriterionResult{{ID: "acmm:merge-queue"}}
	annotateACMMAggregateRecommendations(agg, []RepoEvaluation{
		{Repo: "a", CriteriaResults: row(ACMMRecommendSkip, "x")},
		{Repo: "b", CriteriaResults: row(ACMMRecommend, "y")},
	})
	if agg[0].Recommend != ACMMRecommend || agg[0].RecommendReason != "b: y" {
		t.Fatalf("mixed = %+v, want recommend from b", agg[0])
	}
	agg = []CriterionResult{{ID: "acmm:merge-queue"}}
	annotateACMMAggregateRecommendations(agg, []RepoEvaluation{{Repo: "a", CriteriaResults: row(ACMMRecommendSkip, "x")}})
	if agg[0].Recommend != ACMMRecommendSkip || agg[0].RecommendReason != "x" {
		t.Fatalf("single repo = %+v, want its skip verbatim", agg[0])
	}
	agg = []CriterionResult{{ID: "acmm:merge-queue", Passed: true}}
	annotateACMMAggregateRecommendations(agg, []RepoEvaluation{{Repo: "a", CriteriaResults: row(ACMMRecommendSkip, "x")}})
	if agg[0].Recommend != "" {
		t.Fatalf("passed fleet row got %q", agg[0].Recommend)
	}
}

// The picker shows the verdict and reason, sorts recommended "used" rows
// first, keeps every box ticked by default, and only "Apply recommendations"
// unticks the skips.
func TestACMMRecommendPicker(t *testing.T) {
	html := indexHTML(t)
	picker := jsFunc(t, html, "acmmOpenAllIssuesForLevel")
	for _, want := range []string{
		`class="acmm-pick" checked`,
		`data-recommend="`,
		`acmmRecommendChip(c)`,
		`data-action="acmmApplyRecommendations"`,
		`acmmRecommendRank(a) - acmmRecommendRank(b)`,
	} {
		if !strings.Contains(picker, want) {
			t.Errorf("acmmOpenAllIssuesForLevel() lacks %s", want)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the recommendation chip and apply button were NOT executed by this run")
	}
	script := acmmHiveUsePickerStubsRecommend +
		jsFunc(t, html, "escapeHtml") + "\n" +
		jsFunc(t, html, "acmmRecommendChip") + "\n" +
		jsFunc(t, html, "acmmRecommendRank") + "\n" +
		jsFunc(t, html, "acmmApplyRecommendations") + "\n" +
		jsFunc(t, html, "acmmUpdatePickCount") + "\n" +
		jsFunc(t, html, "acmmUntickedCriteria") + "\n" +
		acmmRecommendPickerAssertions
	path := filepath.Join(t.TempDir(), "recommend.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("ACMM recommendation picker check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const acmmHiveUsePickerStubsRecommend = `
const box = (value, recommend) => ({ value, checked: true, dataset: { recommend } });
const boxes = [box('keep', 'recommend'), box('drop', 'skip'), box('none', '')];
const btn = { textContent: '', disabled: false };
const document = {
  querySelectorAll: () => boxes,
  getElementById: () => btn,
};
`

const acmmRecommendPickerAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }
const unticked = () => Array.from(acmmUntickedCriteria()).join(',');

const skip = acmmRecommendChip({ recommend: 'skip', recommend_reason: 'equivalent exists: <queue>' });
check('skip shows a cross', skip.includes('hive recommends ✗'));
check('skip shows the reason escaped', skip.includes('equivalent exists: &lt;queue&gt;'));
check('recommend shows a tick', acmmRecommendChip({ recommend: 'recommend', recommend_reason: 'r' }).includes('hive recommends ✓'));
check('no verdict renders nothing', acmmRecommendChip({}) === '');
check('unknown verdict renders nothing', acmmRecommendChip({ recommend: '<b>' }) === '');

const rows = [
  { id: 's', recommend: 'skip', hive_use: 'used' },
  { id: 'i', recommend: 'recommend', hive_use: 'informational' },
  { id: 'o', recommend: 'recommend', hive_use: 'other_tool' },
  { id: 'u', recommend: 'recommend', hive_use: 'used' },
];
rows.sort((a, b) => acmmRecommendRank(a) - acmmRecommendRank(b));
check('used first, skips last', rows.map(r => r.id).join('') === 'uois');

check('default ticks everything', unticked() === '');
acmmApplyRecommendations();
check('apply unticks only skips', unticked() === 'drop');
check('count follows', btn.textContent === 'Create 2 Issue(s)');

if (fails) { console.log(fails + ' recommendation picker assertion(s) failed'); process.exit(1); }
`
