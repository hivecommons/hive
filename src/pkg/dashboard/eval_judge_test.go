package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Blinded judge tests (hivecommons/hive#22359, family #22316): the judge is
// off by default, the prompt is blinded by construction, the presentation
// order is randomized with the preference mapped back, and the daily cap
// holds.

// TestEvalJudgePromptBlinded: the judge prompt contains no model, contributor
// or configuration identity - only the issue text and the two diffs.
func TestEvalJudgePromptBlinded(t *testing.T) {
	prompt := buildEvalJudgePrompt(
		"Fix the flaky widget test",
		"The widget test fails on cold start.",
		"diff --git a/widget.go b/widget.go\n+++ b/widget.go\n",
		"diff --git a/other.go b/other.go\n+++ b/other.go\n",
	)
	for _, want := range []string{"Diff A", "Diff B", "Fix the flaky widget test"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	// Nothing the builder could leak: it never receives identities, and the
	// test pins that by feeding it identity-free inputs and asserting the
	// only structural labels are A and B.
	for _, leak := range []string{"model", "contributor", "username", "configuration", "claude", "gpt", "Karibhou"} {
		if strings.Contains(strings.ToLower(prompt), leak) {
			t.Fatalf("prompt contains the identifying string %q:\n%s", leak, prompt)
		}
	}
}

// TestEvalJudgePromptBounded: an oversized diff is truncated inside the
// prompt - the diff is untrusted repo content, and an unbounded prompt is a
// cost and an injection surface.
func TestEvalJudgePromptBounded(t *testing.T) {
	huge := strings.Repeat("x", evalJudgeMaxDiffChars+10000)
	prompt := buildEvalJudgePrompt("t", "b", huge, huge)
	if len(prompt) > 3*evalJudgeMaxDiffChars+8000 {
		t.Fatalf("prompt not bounded: %d chars", len(prompt))
	}
	if !strings.Contains(prompt, "(diff truncated)") {
		t.Fatal("truncated diff does not carry its marker")
	}
}

// TestNormalizeEvalJudgePreference: A/B/TIE map cleanly; anything else is a
// tie - a judge that cannot say must not decide.
func TestNormalizeEvalJudgePreference(t *testing.T) {
	for reply, want := range map[string]string{
		"A": "a", "b": "b", "TIE": "tie", " \"A\" ": "a",
		"Both are fine": "tie", "": "tie", "`B`": "b",
	} {
		if got := normalizeEvalJudgePreference(reply); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", reply, got, want)
		}
	}
}

// TestEvalJudgeOrderRandomization: with the shuffle seam pinned each way,
// the stored preference refers to the PAIR's own A/B, not the presentation
// order - the judge's labels cannot leak into the stored record.
func TestEvalJudgeOrderRandomization(t *testing.T) {
	hub, s, conn := evalEndpointFixture(t)
	evalOptedConn(conn, 5)
	s.deps.Config.Hub.EvalJudgeModel = "judge-model"
	s.deps.Config.Hub.EvalJudgeMaxPerDay = 10
	t.Setenv("HIVE_EVAL_JUDGE_ENDPOINT", "https://judge.example.com")
	t.Setenv("HIVE_EVAL_JUDGE_MODEL", "")
	t.Setenv("HIVE_EVAL_JUDGE_MAX_PER_DAY", "")

	// Two entries, two configurations: m-a (tests pass) and m-b (tests
	// fail). The automated pair says m-a wins; the judge here will say the
	// FIRST presented diff won ("A").
	for i := 0; i < 2; i++ {
		id := "ev-j" + string(rune('0'+i))
		hub.appendEvalRun(EvalRunRecord{EvalID: id, TaskID: "ta" + string(rune('0'+i)), Username: "ua", Model: "m-a", Outcome: evalOutcomeCompleted, Diff: "diffA-content", TS: "2026-12-08T10:00:0" + string(rune('0'+i)) + "Z"})
		hub.appendEvalRun(EvalRunRecord{EvalID: id, TaskID: "tb" + string(rune('0'+i)), Username: "ub", Model: "m-b", Outcome: evalOutcomeCompleted, Diff: "diffB-content", TS: "2026-12-08T10:00:1" + string(rune('0'+i)) + "Z"})
	}

	orig := evalJudgeHTTPPost
	var seenPrompt string
	evalJudgeHTTPPost = func(ctx context.Context, endpoint, model, apiKey, prompt string) (string, error) {
		seenPrompt = prompt
		return "A", nil
	}
	t.Cleanup(func() { evalJudgeHTTPPost = orig })

	// Presentation order 1: the pair's A (m-a) is presented first. The judge
	// says "A" -> the pair's A won.
	origShuffle := evalJudgeShuffle
	evalJudgeShuffle = func() bool { return true }
	judged, failed := s.runEvalJudgePass(context.Background(), time.Now())
	evalJudgeShuffle = origShuffle
	if judged != 2 || failed != 0 {
		t.Fatalf("judge pass: judged=%d failed=%d", judged, failed)
	}
	if !strings.Contains(seenPrompt, "diffA-content") || strings.Contains(seenPrompt, "m-a") {
		t.Fatalf("prompt not blinded or wrong diff: %.200s", seenPrompt)
	}
	recs := readEvalJudgePairs(hub.evalJudgeLogPath())
	if len(recs) != 2 {
		t.Fatalf("want 2 judge records, got %d", len(recs))
	}
	for _, rec := range recs {
		if rec.Preference != "a" || rec.JudgeModel != "judge-model" {
			t.Fatalf("preference not mapped back to the pair's A: %+v", rec)
		}
	}

	// Presentation order 2: the pair's B is presented first ("A" in the
	// prompt). The judge's "A" maps back to the pair's B.
	hub.evalJudgeLogFile = hub.evalJudgeLogFile + "-flipped" // fresh log
	evalJudgeShuffle = func() bool { return false }
	judged, failed = s.runEvalJudgePass(context.Background(), time.Now())
	evalJudgeShuffle = origShuffle
	if judged != 2 || failed != 0 {
		t.Fatalf("flipped judge pass: judged=%d failed=%d", judged, failed)
	}
	for _, rec := range readEvalJudgePairs(hub.evalJudgeLogPath()) {
		if rec.Preference != "b" {
			t.Fatalf("flipped preference not mapped back: %+v", rec)
		}
	}
}

// TestEvalJudgeDailyCap: the cap counts today's stored judge rows; a pass
// over the cap makes no calls.
func TestEvalJudgeDailyCap(t *testing.T) {
	hub, s, conn := evalEndpointFixture(t)
	evalOptedConn(conn, 5)
	s.deps.Config.Hub.EvalJudgeModel = "judge-model"
	s.deps.Config.Hub.EvalJudgeMaxPerDay = 1
	t.Setenv("HIVE_EVAL_JUDGE_ENDPOINT", "https://judge.example.com")

	hub.appendEvalRun(EvalRunRecord{EvalID: "ev-c1", TaskID: "ta", Username: "ua", Model: "m-a", Outcome: evalOutcomeCompleted})
	hub.appendEvalRun(EvalRunRecord{EvalID: "ev-c1", TaskID: "tb", Username: "ub", Model: "m-b", Outcome: evalOutcomeCompleted})
	hub.appendEvalRun(EvalRunRecord{EvalID: "ev-c2", TaskID: "tc", Username: "uc", Model: "m-a", Outcome: evalOutcomeCompleted})
	hub.appendEvalRun(EvalRunRecord{EvalID: "ev-c2", TaskID: "td", Username: "ud", Model: "m-b", Outcome: evalOutcomeCompleted})

	calls := 0
	orig := evalJudgeHTTPPost
	evalJudgeHTTPPost = func(ctx context.Context, endpoint, model, apiKey, prompt string) (string, error) {
		calls++
		return "A", nil
	}
	t.Cleanup(func() { evalJudgeHTTPPost = orig })

	// First pass: budget 1, two candidate pairs -> exactly one call.
	judged, _ := s.runEvalJudgePass(context.Background(), time.Now())
	if judged != 1 || calls != 1 {
		t.Fatalf("cap not enforced on the first pass: judged=%d calls=%d", judged, calls)
	}
	// Second pass the same day: the budget is spent, and the judged pair is
	// skipped as done - no further calls.
	judged, _ = s.runEvalJudgePass(context.Background(), time.Now())
	if judged != 0 || calls != 1 {
		t.Fatalf("cap not carried across passes: judged=%d calls=%d", judged, calls)
	}
}

// TestEvalJudgeHeadToHeadColumn: judge outcomes appear as their own column,
// never merged into the automated win/tie/loss counts.
func TestEvalJudgeHeadToHeadColumn(t *testing.T) {
	_, _, conn := evalEndpointFixture(t)
	evalOptedConn(conn, 5)
	recs := []EvalRunRecord{
		evalRec("e1", "m-a", evalTests(1, 0, 0), ""),
		evalRec("e1", "m-b", evalTests(1, 0, 0), ""),
	}
	pairs := []evalPairOutcome{pair("e1", evalConfigKey(recs[0]), evalConfigKey(recs[1]), "tie")}
	keyA, keyB := evalConfigKey(recs[0]), evalConfigKey(recs[1])
	judge := []evalJudgePairRecord{{EvalID: "e1", A: keyA, B: keyB, Preference: "a"}}
	resp := computeEvalHeadToHead(recs, pairs, judge)
	for _, row := range resp.Rows {
		switch row.Model {
		case "m-a":
			if row.Wins != 0 || row.Ties != 1 || row.JudgeWins != 1 {
				t.Fatalf("judge outcome leaked into the automated counts or missing: %+v", row)
			}
		case "m-b":
			if row.Losses != 0 || row.Ties != 1 || row.JudgeLosses != 1 {
				t.Fatalf("judge outcome leaked into the automated counts or missing: %+v", row)
			}
		}
	}
}
