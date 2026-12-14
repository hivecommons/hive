package dashboard

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Bradley-Terry rating tests (hivecommons/hive#22351 and #22358, family
// #22316): deterministic pairwise outcomes, a fit that converges on a known
// ordering, intervals that widen with fewer evals, sample sizes on every
// row, and the strict separation from the production score.

// pair builds one pairwise outcome between two config keys. cfgKey spells a
// key exactly the way evalConfigKey does, so test pairs match the rows the
// aggregation builds from records.
func pair(evalID, a, b, outcome string) evalPairOutcome {
	return evalPairOutcome{EvalID: evalID, A: a, B: b, Outcome: outcome}
}

func cfgKey(model string) string { return evalConfigKey(EvalRunRecord{Model: model}) }

// TestBradleyTerryKnownOrdering: on a fixture where A always beats B and B
// always beats C, the fitted strengths come out in that order, and a
// round-robin of ties comes out equal.
func TestBradleyTerryKnownOrdering(t *testing.T) {
	pairs := []evalPairOutcome{
		pair("e1", "A", "B", "a"),
		pair("e2", "A", "B", "a"),
		pair("e3", "A", "B", "a"),
		pair("e4", "B", "C", "a"),
		pair("e5", "B", "C", "a"),
		pair("e6", "B", "C", "a"),
		pair("e7", "A", "C", "a"),
		pair("e8", "A", "C", "a"),
		pair("e9", "A", "C", "a"),
	}
	strength := bradleyTerryMM(pairs)
	if !(strength["A"] > strength["B"] && strength["B"] > strength["C"]) {
		t.Fatalf("known ordering not recovered: %+v", strength)
	}
	// Ties count as half a win each: an all-tie tournament is flat.
	ties := []evalPairOutcome{
		pair("e1", "A", "B", "tie"),
		pair("e2", "A", "B", "tie"),
		pair("e3", "B", "C", "tie"),
		pair("e4", "A", "C", "tie"),
	}
	flat := bradleyTerryMM(ties)
	for _, v := range flat {
		if v < 0.99 || v > 1.01 {
			t.Fatalf("all-tie tournament is not flat: %+v", flat)
		}
	}
	// Order independence: shuffling the pair list does not change the fit.
	shuffled := []evalPairOutcome{pairs[4], pairs[0], pairs[8], pairs[2], pairs[6], pairs[1], pairs[3], pairs[7], pairs[5]}
	other := bradleyTerryMM(shuffled)
	for k, v := range strength {
		if other[k] != v {
			t.Fatalf("fit depends on pair order: %s %v vs %v", k, v, other[k])
		}
	}
}

// TestEvalHeadToHeadMinPairsRule: configurations with fewer than
// evalRatingMinPairs compared pairs are listed but unrated.
func TestEvalHeadToHeadMinPairsRule(t *testing.T) {
	recs := []EvalRunRecord{
		evalRec("e1", "m-strong", evalTests(1, 0, 0), ""),
		evalRec("e1", "m-weak", evalTests(0, 1, 1), ""),
		evalRec("e2", "m-sparse", evalTests(1, 0, 0), ""),
		evalRec("e2", "m-weak", evalTests(0, 1, 1), ""),
	}
	// m-strong plays m-weak enough times to be rated; m-sparse plays once.
	var pairs []evalPairOutcome
	for _, id := range []string{"e1", "e2", "e3", "e4", "e5", "e6"} {
		pairs = append(pairs, pair(id, cfgKey("m-strong"), cfgKey("m-weak"), "a"))
	}
	pairs = append(pairs, pair("e7", cfgKey("m-sparse"), cfgKey("m-weak"), "a"))
	resp := computeEvalHeadToHead(recs, pairs, nil)
	byModel := map[string]evalHeadToHeadRow{}
	for _, row := range resp.Rows {
		byModel[row.Model] = row
	}
	if row := byModel["m-strong"]; row.Rating == nil {
		t.Fatalf("configuration with enough pairs is unrated: %+v", row)
	}
	if row := byModel["m-sparse"]; row.Rating != nil {
		t.Fatalf("sparse configuration is rated: %+v", row)
	} else if row.Pairs != 1 {
		t.Fatalf("sparse row must still list its counts: %+v", row)
	}
	// Sample sizes: every row carries evals and pairs.
	for _, row := range resp.Rows {
		if row.Evals == 0 || row.Pairs == 0 {
			t.Fatalf("row missing sample sizes: %+v", row)
		}
	}
}

// TestEvalIntervalsWidenWithFewerEvals: the bootstrap interval over a sparse
// fixture is wider than over a dense one (fixed seed, so deterministic).
func TestEvalIntervalsWidenWithFewerEvals(t *testing.T) {
	build := func(entries int) ([]EvalRunRecord, []evalPairOutcome) {
		var recs []EvalRunRecord
		var pairs []evalPairOutcome
		for i := 0; i < entries; i++ {
			id := "e" + string(rune('a'+i%26)) + string(rune('0'+i/26))
			recs = append(recs, evalRec(id, "m-a", evalTests(1, 0, 0), ""))
			recs = append(recs, evalRec(id, "m-b", evalTests(0, 1, 1), ""))
			// m-a wins 3 of 4, loses 1: a real but not overwhelming edge.
			outcome := "a"
			if i%4 == 3 {
				outcome = "b"
			}
			pairs = append(pairs, pair(id, cfgKey("m-a"), cfgKey("m-b"), outcome))
		}
		return recs, pairs
	}
	denseRecs, densePairs := build(40)
	sparseRecs, sparsePairs := build(6)
	width := func(resp evalHeadToHeadResponse) float64 {
		for _, row := range resp.Rows {
			if row.Model == "m-a" && row.Rating != nil && row.IntervalLo != nil {
				return *row.IntervalHi - *row.IntervalLo
			}
		}
		t.Fatalf("m-a not rated with an interval: %+v", resp.Rows)
		return 0
	}
	dense := computeEvalHeadToHead(denseRecs, densePairs, nil)
	sparse := computeEvalHeadToHead(sparseRecs, sparsePairs, nil)
	if width(sparse) <= width(dense) {
		t.Fatalf("sparse interval (%.1f) not wider than dense (%.1f)", width(sparse), width(dense))
	}
}

// TestEvalRatingsEndpointsAgree: the two rating endpoints serve identical
// rows from one aggregation path, so the Operations page and the governor
// panel cannot drift.
func TestEvalRatingsEndpointsAgree(t *testing.T) {
	hub, s, conn := evalEndpointFixture(t)
	evalOptedConn(conn, 5)
	for i := 0; i < 6; i++ {
		id := "ev-" + string(rune('0'+i))
		hub.appendEvalRun(EvalRunRecord{
			EvalID: id, TaskID: "t-a-" + string(rune('0'+i)), Username: "ua",
			Model: "m-a", Outcome: evalOutcomeCompleted,
			Tests: &EvalTestReport{Passed: 1},
			TS:    time.Now().UTC().Format(time.RFC3339),
		})
		hub.appendEvalRun(EvalRunRecord{
			EvalID: id, TaskID: "t-b-" + string(rune('0'+i)), Username: "ub",
			Model: "m-b", Outcome: evalOutcomeCompleted,
			Tests: &EvalTestReport{Failed: 1, ExitCode: 1},
			TS:    time.Now().UTC().Format(time.RFC3339),
		})
	}
	for _, path := range []string{"/api/contribute/eval/ratings", "/api/contribute/eval-head-to-head?window=30d"} {
		rec := doOwnerGet(s, path)
		if rec.Code != 200 {
			t.Fatalf("%s: %d - %s", path, rec.Code, rec.Body.String())
		}
		body := decodeJSON(t, rec)
		if body["source"] != "eval" {
			t.Fatalf("%s: source marker missing: %v", path, body)
		}
		rows, _ := body["rows"].([]any)
		if len(rows) != 2 {
			t.Fatalf("%s: want 2 rows, got %d", path, len(rows))
		}
		first, _ := rows[0].(map[string]any)
		if first["model"] != "m-a" {
			t.Fatalf("%s: the passing configuration does not lead: %v", path, first)
		}
		if first["rating"] == nil || first["pairs"] != float64(6) {
			t.Fatalf("%s: rating or pair count wrong: %v", path, first)
		}
	}
	// Both endpoints byte-identical on the shared payload keys.
	a := doOwnerGet(s, "/api/contribute/eval/ratings").Body.String()
	b := doOwnerGet(s, "/api/contribute/eval-head-to-head").Body.String()
	if a != b {
		t.Fatalf("the two rating endpoints disagree:\n%s\n%s", a, b)
	}
}

// TestEvalRatingsNeverFeedEffectiveModelScore: a source-level ratchet - the
// ratings file must not reference the production score.
func TestEvalRatingsNeverFeedEffectiveModelScore(t *testing.T) {
	for _, file := range []string{"contribute_eval_ratings.go", "eval_scoring.go", "contribute_eval.go"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if strings.Contains(string(data), "effectiveModelScore") {
			t.Fatalf("%s references effectiveModelScore: eval ratings must never feed the production score", file)
		}
	}
}

// TestEvalRatingsEmptyLog: an empty eval log serves an empty table, not an
// error - the card renders "no evaluation results" on a fresh hive.
func TestEvalRatingsEmptyLog(t *testing.T) {
	_, s, _ := evalEndpointFixture(t)
	rec := doOwnerGet(s, "/api/contribute/eval-head-to-head")
	if rec.Code != 200 {
		t.Fatalf("empty log: %d", rec.Code)
	}
	body := decodeJSON(t, rec)
	rows, _ := body["rows"].([]any)
	if len(rows) != 0 {
		t.Fatalf("empty log served rows: %v", rows)
	}
}
