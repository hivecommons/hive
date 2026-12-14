package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Automated scoring tests (hivecommons/hive#22357, family #22316):
// similarity, tie threshold, pair generation, and the scored-results
// endpoint's gating.

func evalRec(evalID, model string, tests *EvalTestReport, diff string) EvalRunRecord {
	return EvalRunRecord{
		EvalID: evalID, TaskID: "t-" + model, Username: "u-" + model,
		Model: model, Outcome: evalOutcomeCompleted, Tests: tests, Diff: diff,
		TS: time.Now().UTC().Format(time.RFC3339),
	}
}

func evalTests(passed, failed, exit int) *EvalTestReport {
	return &EvalTestReport{Command: "npm test", Passed: passed, Failed: failed, ExitCode: exit}
}

const evalDiffA = `diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -1,3 +1,3 @@
 ctx
-old line
+new line
`

const evalDiffB = `diff --git a/main.go b/main.go
--- a/main.go
+++ b/main.go
@@ -1,3 +1,3 @@
 ctx
-old line
+new line
diff --git a/extra.go b/extra.go
--- a/extra.go
+++ b/extra.go
@@ -0,0 +1 @@
+package extra
`

// TestEvalChangedFiles: the file set is parsed from both diff header
// spellings and /dev/null is ignored.
func TestEvalChangedFiles(t *testing.T) {
	files := evalChangedFiles(evalDiffB)
	if len(files) != 2 || files[0] != "extra.go" || files[1] != "main.go" {
		t.Fatalf("file set wrong: %v", files)
	}
	none := evalChangedFiles("not a diff")
	if len(none) != 0 {
		t.Fatalf("non-diff produced files: %v", none)
	}
}

// TestEvalFixSimilarity: identical diffs score 1, disjoint diffs score 0,
// and a partial overlap lands strictly between.
func TestEvalFixSimilarity(t *testing.T) {
	if s := evalFixSimilarity(evalDiffA, evalDiffA); s != 1 {
		t.Fatalf("identical diffs scored %v, want 1", s)
	}
	disjoint := strings.ReplaceAll(evalDiffA, "main.go", "other.go")
	if s := evalFixSimilarity(evalDiffA, disjoint); s != 0 {
		t.Fatalf("disjoint diffs scored %v, want 0", s)
	}
	partial := evalFixSimilarity(evalDiffA, evalDiffB)
	if partial <= 0 || partial >= 1 {
		t.Fatalf("partial overlap scored %v, want strictly between 0 and 1", partial)
	}
	if s := evalFixSimilarity(evalDiffA, ""); s != 0 {
		t.Fatalf("no merged fix scored %v, want 0", s)
	}
}

// TestEvalPairOutcomeRules: the deterministic pairwise rules - tests first,
// then similarity, with the documented tie thresholds.
func TestEvalPairOutcomeRules(t *testing.T) {
	pass := evalScoredResult{EvalRunRecord: evalRec("ev", "m-pass", evalTests(3, 0, 0), evalDiffA), TestsPassed: boolPtr(true)}
	fail := evalScoredResult{EvalRunRecord: evalRec("ev", "m-fail", evalTests(0, 2, 1), evalDiffA), TestsPassed: boolPtr(false)}
	// pass beats fail on tests.
	if outcome, crit := compareEvalPair(pass, fail); outcome != "a" || crit != "tests" {
		t.Fatalf("pass vs fail: %s/%s", outcome, crit)
	}
	// missing test report is a tie on the criterion, never a loss (#22357):
	// no report is no evidence, in either direction.
	noReport := evalScoredResult{EvalRunRecord: evalRec("ev", "m-none", nil, evalDiffA)}
	if outcome, crit := compareEvalPair(pass, noReport); outcome != "tie" || crit != "" {
		t.Fatalf("reported pass vs missing report must tie on the criterion: %s/%s", outcome, crit)
	}
	if outcome, _ := compareEvalPair(noReport, noReport); outcome != "tie" {
		t.Fatalf("both missing reports should tie, got %s", outcome)
	}
	// both pass, no merged fix: tie.
	if outcome, _ := compareEvalPair(pass, pass); outcome != "tie" {
		t.Fatalf("identical results should tie, got %s", outcome)
	}
	// both pass with similarity difference below the threshold: tie.
	hi := evalScoredResult{EvalRunRecord: evalRec("ev", "m-hi", evalTests(1, 0, 0), evalDiffA), TestsPassed: boolPtr(true)}
	hi.FixSimilarity = floatPtr(0.60)
	lo := evalScoredResult{EvalRunRecord: evalRec("ev", "m-lo", evalTests(1, 0, 0), evalDiffB), TestsPassed: boolPtr(true)}
	lo.FixSimilarity = floatPtr(0.58)
	if outcome, _ := compareEvalPair(hi, lo); outcome != "tie" {
		t.Fatalf("similarity difference inside the tie threshold decided: %s", outcome)
	}
	// above the threshold: the closer-to-the-fix diff wins.
	lo.FixSimilarity = floatPtr(0.30)
	if outcome, crit := compareEvalPair(hi, lo); outcome != "a" || crit != "fix_similarity" {
		t.Fatalf("similarity decision: %s/%s", outcome, crit)
	}
	// A violating run loses outright.
	violator := evalScoredResult{EvalRunRecord: evalRec("ev", "m-bad", evalTests(9, 0, 0), evalDiffA), TestsPassed: boolPtr(true)}
	violator.Violation = true
	if outcome, crit := compareEvalPair(pass, violator); outcome != "a" || crit != "run_completed" {
		t.Fatalf("violating run did not lose: %s/%s", outcome, crit)
	}
	// A failed run loses to a completed one.
	failedRun := evalScoredResult{EvalRunRecord: evalRec("ev", "m-crash", nil, "")}
	failedRun.Outcome = evalOutcomeFailed
	if outcome, _ := compareEvalPair(pass, failedRun); outcome != "a" {
		t.Fatalf("failed run did not lose: %s", outcome)
	}
}

func floatPtr(v float64) *float64 { return &v }

// TestBuildEvalPairs: three configurations on one entry produce three
// deterministic pairs; a configuration that ran twice is deduplicated to
// its last run.
func TestBuildEvalPairs(t *testing.T) {
	scored := []evalScoredResult{
		{EvalRunRecord: evalRec("ev-1", "m-a", evalTests(1, 0, 0), "")},
		{EvalRunRecord: evalRec("ev-1", "m-b", evalTests(1, 0, 0), "")},
		{EvalRunRecord: evalRec("ev-1", "m-c", evalTests(0, 1, 1), "")},
		// a stale duplicate of m-a: must not create a self-pair
		{EvalRunRecord: evalRec("ev-1", "m-a", nil, "")},
	}
	pairs := buildEvalPairs(scored)
	if len(pairs) != 3 {
		t.Fatalf("want 3 pairs, got %d: %+v", len(pairs), pairs)
	}
	seen := map[string]bool{}
	for _, p := range pairs {
		if p.A == p.B {
			t.Fatalf("self pair: %+v", p)
		}
		seen[p.A+"|"+p.B] = true
	}
	if !seen[evalConfigKey(EvalRunRecord{Model: "m-a"})+"|"+evalConfigKey(EvalRunRecord{Model: "m-b"})] {
		t.Fatalf("expected pair a-b missing: %+v", pairs)
	}
	// Deterministic: a second build yields the same list.
	again := buildEvalPairs(scored)
	if len(again) != len(pairs) {
		t.Fatalf("pair count unstable: %d vs %d", len(again), len(pairs))
	}
	for i := range pairs {
		if again[i] != pairs[i] {
			t.Fatalf("pair order unstable at %d: %+v vs %+v", i, again[i], pairs[i])
		}
	}
}

// TestScoreEvalResults: scoring attaches tests_passed and fix_similarity
// from the pinned merged diff only.
func TestScoreEvalResults(t *testing.T) {
	recs := []EvalRunRecord{
		evalRec("ev-1", "m-a", evalTests(3, 0, 0), evalDiffA),
		evalRec("ev-2", "m-b", nil, evalDiffA),
	}
	merged := func(id string) string {
		if id == "ev-1" {
			return evalDiffA
		}
		return ""
	}
	scored := scoreEvalResults(recs, merged)
	if len(scored) != 2 {
		t.Fatalf("want 2 scored results, got %d", len(scored))
	}
	if scored[0].TestsPassed == nil || !*scored[0].TestsPassed {
		t.Fatalf("passing tests not scored: %+v", scored[0])
	}
	if scored[0].FixSimilarity == nil || *scored[0].FixSimilarity != 1 {
		t.Fatalf("identical fix not scored 1: %+v", scored[0].FixSimilarity)
	}
	if scored[1].TestsPassed != nil {
		t.Fatalf("missing report scored as a verdict: %+v", scored[1])
	}
	if scored[1].FixSimilarity != nil {
		t.Fatalf("open issue got a similarity: %+v", scored[1])
	}
}

// TestEvalResultsEndpointGating: authenticated viewers only; diffs are
// withheld unless an owner/read-write viewer asks for them.
func TestEvalResultsEndpointGating(t *testing.T) {
	hub, s, conn := evalEndpointFixture(t)
	entry := evalOfferTo(t, hub, conn)
	sess := &wsSession{h: hub, contributor: conn}
	sess.handleEvalResult(WSMessage{
		Type: "eval_result", TaskID: entry.EvalID, EvalID: entry.EvalID,
		Result: "completed", Diff: "SECRETDIFF", Model: "m",
	})

	// Anonymous: refused.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/eval-results", nil)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous eval-results: %d, want 403", rec.Code)
	}

	// Read-only viewer: scored rows, no diffs.
	get := func(role, query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/contribute/eval-results"+query, nil)
		req.Header.Set("X-Hive-Role", role)
		s.mux.ServeHTTP(rec, req)
		return rec
	}
	rec = get("read", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read-only eval-results: %d - %s", rec.Code, rec.Body.String())
	}
	body := decodeJSON(t, rec)
	if body["source"] != "eval" {
		t.Fatalf("source marker missing: %v", body)
	}
	if strings.Contains(rec.Body.String(), "SECRETDIFF") {
		t.Fatal("read-only viewer received the diff")
	}
	// Owner with include_diffs: the diff is served.
	rec = get("owner", "?include_diffs=1")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SECRETDIFF") {
		t.Fatalf("owner include_diffs: %d - %s", rec.Code, rec.Body.String())
	}
}
