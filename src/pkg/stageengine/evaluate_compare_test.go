package stageengine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const evaluateDiffReportPath = "testdata/evaluate_differences.txt"

// scriptedPRFacts builds the engine Facts of a green, reviewed, open pull
// request from the hive's own account, with mut applying the scenario's own
// facts: the shape the known live disagreements of #28656 are stated in, so
// today's deriver and Evaluate both answer for the same facts.
func scriptedPRFacts(mut func(f *Facts)) Facts {
	f := Facts{
		Ref:    Ref{Owner: "acme", Repo: "widgets", Number: 42, Kind: stagelabels.PRItem},
		Open:   true,
		Author: AuthorFacts{Login: "hive-app[bot]", Kind: authorkind.Hive, SelfAuthored: true},
		PR: &PRFacts{
			HeadSHA: "abc1234def",
			Checks:  stagelabels.CheckSummary{Known: true, Total: 1, Green: 1},
			Review:  ReviewFacts{VerdictKnown: true, Verdict: "approve", State: stagelabels.VerdictApproved},
		},
	}
	if mut != nil {
		mut(&f)
	}
	return f
}

// loadStageGoldens reads every stage-golden fixture file into one case list
// (the same corpus TestStageGoldens replays), for Evaluate to be compared
// against today's derivation.
func loadStageGoldens(t *testing.T) []stageGoldenCase {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(stageGoldenDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no fixtures under %s", stageGoldenDir)
	}
	var all []stageGoldenCase
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var cases []stageGoldenCase
		if err := json.Unmarshal(raw, &cases); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		all = append(all, cases...)
	}
	return all
}

// TestEvaluateCompareWithToday runs Evaluate over the engine's PR fact corpus
// (testdata/stage_goldens/*.json), the issue fact corpus, scripted scenarios,
// and the known live disagreements from #28656, compares its answers against
// today's functions, and records every difference in
// testdata/evaluate_differences.txt (with level-only differences listed apart).
func TestEvaluateCompareWithToday(t *testing.T) {
	b := evalTestBundle(t)

	var levelOnly []string
	var disagreements []string

	// 1. PR fact corpus (testdata/stage_goldens/*.json).
	fixtures := loadStageGoldens(t)
	sort.Slice(fixtures, func(i, j int) bool { return fixtures[i].Name < fixtures[j].Name })

	prEngine := DeriveFromModel(b, stagelabels.PRItem)
	for _, fx := range fixtures {
		want, facts := runStageGoldenWithFacts(fx.Input)
		if want.Skipped {
			continue
		}
		todayDec := prEngine.Derive(facts)
		ef, cap6 := EvalFactsFromEngine(facts, 6, nil)
		ev := Evaluate(b, ef, cap6)

		todayStage := todayDec.Stage
		evalStage := ev.Stage.Stage
		if todayStage != evalStage {
			disagreements = append(disagreements, fmt.Sprintf("[stage_golden:%s] stage: today=%s (%s) vs evaluate=%s (%s)",
				fx.Name, todayStage, todayDec.Reason, evalStage, ev.Row.Why))
		}
	}

	// 2. Issue fact corpus.
	issueEngine := DeriveFromModel(b, stagelabels.IssueItem)
	pr99 := &Ref{Owner: "acme", Repo: "widgets", Number: 99, Kind: stagelabels.PRItem}
	issueCases := []struct {
		name string
		f    Facts
	}{
		{"actionable", derivedIssueFacts(nil)},
		{"triage-needed", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketReporterTriage
			f.Issue.TriageAwaiting = "reporter-trust gate"
		})},
		{"claimed", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "worker", Kind: claims.KindAgent}
		})},
		{"pr-in-progress", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "worker", Kind: claims.KindAgent, PRStarted: true}
		})},
		{"covered-by-pr", derivedIssueFacts(func(f *Facts) {
			f.Issue.Bucket = BucketCoveredByPR
			f.Issue.CoveringPR = pr99
			f.Issue.CoveringPRStage = stagelabels.MergeQueue
		})},
		{"needs-decision", derivedIssueFacts(func(f *Facts) {
			f.Park.NeedsHuman = true
		})},
		{"hold-outranks-park", derivedIssueFacts(func(f *Facts) {
			f.Issue.HoldLabel = "hold"
			f.Park.NeedsHuman = true
		})},
	}
	for _, ic := range issueCases {
		todayDec := issueEngine.Derive(ic.f)
		ef, cap6 := EvalFactsFromEngine(ic.f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if todayDec.Stage != ev.Stage.Stage {
			disagreements = append(disagreements, fmt.Sprintf("[issue:%s] stage: today=%s vs evaluate=%s", ic.name, todayDec.Stage, ev.Stage.Stage))
		}
	}

	// 3. Known live disagreements from #28656 / #28638. Every line reports
	// what today's code answers for the scenario's facts and what Evaluate
	// answers, and is recorded only when the two disagree: the report never
	// asserts a side it did not run. Where a disagreement's legacy half is
	// the row's words (pkg/dashboard), the scenario states the facts in
	// engine terms and compares against the engine's own deriver, the part
	// of today's answer this package can run. A legacy half that cannot run
	// from this package at all (pkg/dashboard sits behind an import cycle,
	// cmd/hive's forgePRStage lives in package main) is stated from the
	// cited code and marked read-not-run in the row, so the owner's list
	// still names the disagreement; the row names the test that pins the
	// legacy half where one can run it.
	// 3a. "It is ready" while the label writer refuses: today's next step
	// merges it and today's ask (the writer's own refusal, a human-merge-path
	// kind) asks a person; Evaluate sides with the writer.
	{
		ns := askpolicy.NextStep(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen, ReviewFinished: true,
		}, nil)
		writer := askpolicy.Decide(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen, ReviewFinished: true,
			MergeKind: askpolicy.MergeKindHumanMergePath,
		})
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:      ChecksPassed,
				Approved:    TriYes,
				Conflicting: TriNo,
				Mergeable:   TriYes,
				MergeKind:   askpolicy.MergeKindHumanMergePath,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		if ns.Kind == askpolicy.StepMerge && writer != nil && ev.Next.Kind != ActionMerge {
			disagreements = append(disagreements, fmt.Sprintf("[known:ready-vs-writer-refuses] today: next-step=%s, ask=%s (%s) vs evaluate.Next=%s (%s)",
				ns.Kind, writer.Kind, writer.Reason, ev.Next.Kind, ev.Row.Why))
		}
	}

	// 3b. "Merge train slot" with trains off (#28600): the row's half of
	// this disagreement is pkg/dashboard's (stageTrackerWaitsForTrainSlot)
	// and cannot run from this package, so it is stated from its code and
	// marked read-not-run: the predicate keys on the base-refresh lane
	// reason alone, and the caption path that applies it carries no
	// trains-disabled check, so with trains off an approved head still
	// reads as waiting for its train slot. The engine's own deriver on the
	// same base-refresh facts can run, and is compared against Evaluate
	// here; the row is recorded unconditionally because the disagreement
	// the issue names is between the row's words and both evaluators.
	{
		f := scriptedPRFacts(func(f *Facts) {
			f.PR.Lanes = []LaneFact{{Lane: "trusted-author", Reason: "base-refresh:queued"}}
		})
		today := prEngine.Derive(f)
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		disagreements = append(disagreements, fmt.Sprintf("[known:merge-train-with-trains-off] today: the row's words — pkg/dashboard's stageTrackerWaitsForTrainSlot (src/pkg/dashboard/stage_tracker_consistency.go:1129, read-not-run; its caption use at src/pkg/dashboard/stage_tracker_train_queued_caption.go:29 carries no trains-disabled check) reads a base-refresh reason as waiting for a merge train slot with trains off, while the engine answers %s (%s) vs evaluate=%s (%s)",
			today.Stage, today.Reason, ev.Stage.Stage, ev.Row.Why))
	}

	// 3c. An approval that is recorded while the row keeps asking: the head
	// is human-approved, but the stale needs-human park keeps today's
	// deriver at 085 asking a person; Evaluate clears the ask and proceeds.
	{
		f := scriptedPRFacts(func(f *Facts) {
			f.Author = AuthorFacts{Login: "alice", Kind: authorkind.Human, Role: stagelabels.RoleTrusted}
			f.PR.Review.HumanApprover = "maintainer"
			f.Park.NeedsHuman = true
		})
		today := prEngine.Derive(f)
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if today.Stage != ev.Stage.Stage {
			disagreements = append(disagreements, fmt.Sprintf("[known:approval-recorded-stale-park] stage: today=%s (%s) vs evaluate=%s (%s)",
				today.Stage, today.Reason, ev.Stage.Stage, ev.Row.Why))
		}
	}

	// 3d. Two gates parking one pull request: today's deriver parks the head
	// at 085 for the review's verdict while today's ask policy asks for the
	// sentinel sign-off, two answers from two systems; Evaluate returns one
	// verdict carrying both.
	{
		f := scriptedPRFacts(func(f *Facts) {
			f.PR.Lanes = []LaneFact{{Lane: "trusted-author", Reason: prstage.AutoMergeReasonSentinelDecision}}
			f.PR.Review.Verdict = "requires_human"
			f.PR.Review.State = stagelabels.VerdictRequiresHuman
			f.Park.Sentinel = true
		})
		today := prEngine.Derive(f)
		gate := askpolicy.Decide(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen, ReviewFinished: true,
			SentinelFlag: true, SecurityReviewRequiresPerson: true,
		})
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if today.Stage == stagelabels.NeedsDecision && gate != nil && ev.Ask != nil && ev.Hold != nil {
			disagreements = append(disagreements, fmt.Sprintf("[known:two-gates-one-pr] today: stage=%s (%s) + ask=%s (%s) vs evaluate: one verdict stage=%s ask=%s hold=%s",
				today.Stage, today.Reason, gate.Kind, gate.Reason, ev.Stage.Stage, ev.Ask.Kind, ev.Hold.By))
		}
	}

	// 3e. A human approval does not retire the security ask: askpolicy
	// places the security cases ahead of OwnerApproved, so today still
	// asks a person to sign off on a sentinel-flagged head the owner
	// already approved (an unanswered owner question keeps the same
	// shape); Evaluate clears every ask the moment HumanApproved is set
	// and answers merge.
	{
		f := scriptedPRFacts(func(f *Facts) {
			f.PR.Review.HumanApprover = "maintainer"
			f.Park.Sentinel = true
		})
		gate := askpolicy.Decide(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen, ReviewFinished: true,
			SentinelFlag: true, OwnerApproved: true,
		})
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if gate != nil && ev.Next.Kind == ActionMerge {
			disagreements = append(disagreements, fmt.Sprintf("[known:approved-head-keeps-sentinel-ask] today: ask=%s (%s) with the head already owner-approved vs evaluate.Next=%s (%s)",
				gate.Kind, gate.Reason, ev.Next.Kind, ev.Row.Why))
		}
	}

	// 3f. Mergeability the engine does not know: the lane stopped at
	// mergeable-unknown and today's deriver abstains (no opinion on a
	// head nobody vouched for). The owner's 2026-12-30 decision settled
	// that unknown never counts as mergeable, so the adapter maps the
	// lane's mergeable-unknown reason to Mergeable: TriUnknown and
	// Evaluate waits on mergeability with the engine; this scenario
	// records the row again only if a future change launders unknown
	// mergeability back to a quiet yes.
	{
		f := scriptedPRFacts(func(f *Facts) {
			f.PR.Lanes = []LaneFact{{Lane: "contributor-lane", Reason: prstage.StageReasonMergeableUnknown}}
		})
		today := prEngine.Derive(f)
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if today.Abstain && ev.Next.Kind == ActionMerge {
			disagreements = append(disagreements, fmt.Sprintf("[known:mergeable-unknown-laundered-to-yes] today: abstains (%s: no opinion) vs evaluate.Next=%s (%s)",
				today.Reason, ev.Next.Kind, ev.Row.Why))
		}
	}

	// 3g. A forge that cannot tell the hive's own change requests from a
	// person's: Forgejo's listing leaves AppAuthored empty
	// (src/cmd/hive/forge_enumerate.go:282), so forgePRStage stages a red
	// change request of the hive's own as 071-needs-author instead of
	// 070-fixing (#28656 names it). forgePRStage lives in package main and
	// cannot run from here; its half is stated from the code and marked
	// read-not-run, pinned by TestForgePRStageCompareWithEvaluate
	// (src/cmd/hive/forge_evaluate_compare_test.go), which runs both
	// sides. The runnable halves here: the same facts through Evaluate
	// twice, once with the opener the forge can see and once with the
	// true one.
	{
		red := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:      ChecksFailed,
				Approved:    TriUnknown,
				Conflicting: TriNo,
				Mergeable:   TriYes,
			},
		}
		forgeVisible := Evaluate(b, red, Cap{Level: 6, Opener: Opener{Class: OpenerUnknown}})
		own := Evaluate(b, red, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		if forgeVisible.Stage.Stage != own.Stage.Stage {
			disagreements = append(disagreements, fmt.Sprintf("[known:forgejo-appauthored-empty] today: forgePRStage on Forgejo stages a red change request of the hive's own as %s, because the listing leaves AppAuthored empty (src/cmd/hive/forge_enumerate.go:282, read-not-run; pinned by TestForgePRStageCompareWithEvaluate in src/cmd/hive/forge_evaluate_compare_test.go) — the opener the forge can see answers the same vs evaluate=%s (%s) with the opener known to be the hive",
				forgeVisible.Stage.Stage, own.Stage.Stage, own.Row.Why))
		}
	}

	// 4. Level-only differences (listed apart from the others per #28656).
	for lvl := 1; lvl <= 5; lvl++ {
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:      ChecksPassed,
				Approved:    TriYes,
				Conflicting: TriNo,
				Mergeable:   TriYes,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: lvl, Opener: Opener{Class: OpenerHive, Agent: "scanner", Trusted: true}})
		// Engine today has no level input, so at L6 it says 080-awaiting-merge-admission.
		evL6 := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Agent: "scanner", Trusted: true}})
		if ev.Stage.Stage != evL6.Stage.Stage || ev.Next.Kind != evL6.Next.Kind {
			levelOnly = append(levelOnly, fmt.Sprintf("[level:L%d] today-engine-no-level=%s/%s vs evaluate=%s/%s (%s)",
				lvl, evL6.Stage.Stage, evL6.Next.Kind, ev.Stage.Stage, ev.Next.Kind, ev.Row.Why))
		}
	}

	var buf strings.Builder
	buf.WriteString("# Evaluate vs Today Differences (#28656)\n\n")
	buf.WriteString("Every line is one place where the one verdict evaluator,\n")
	buf.WriteString("stageengine.Evaluate, and today's answers disagree on the same facts.\n")
	buf.WriteString("The list is this step's deliverable: the owner picks the right answer\n")
	buf.WriteString("before anything reads the evaluator (hivecommons/hive#28656).\n\n")
	buf.WriteString("\"Today\" is the code that answers now, run on the same facts: the stage\n")
	buf.WriteString("engine's own deriver (DeriveFromModel(...).Derive) for stages, and\n")
	buf.WriteString("pkg/askpolicy for asks. Rows marked read-not-run state a legacy half\n")
	buf.WriteString("that cannot run from this package — pkg/dashboard sits behind an import\n")
	buf.WriteString("cycle, and cmd/hive's forgePRStage lives in package main — as read in\n")
	buf.WriteString("the cited code; the runnable half is still executed, and the row names\n")
	buf.WriteString("the test that pins the legacy half where one can run it.\n\n")
	buf.WriteString("Row classes: [stage_golden:...] the engine's PR fact corpus\n")
	buf.WriteString("(testdata/stage_goldens/*.json); [issue:...] the issue fact corpus;\n")
	buf.WriteString("[known:...] scripted scenarios for the disagreements #28656 names;\n")
	buf.WriteString("[level:...] level-only differences, listed apart below.\n\n")
	buf.WriteString("Regenerate with HIVE_UPDATE_GOLDEN=1 go test ./pkg/stageengine -run\n")
	buf.WriteString("TestEvaluateCompareWithToday from src/, and review the diff: this file\n")
	buf.WriteString("is the deliverable, not noise.\n\n")
	buf.WriteString("## Level-only differences (right answer: the repository's own ACMM level)\n\n")
	for _, l := range levelOnly {
		buf.WriteString("- " + l + "\n")
	}
	buf.WriteString("\n## Other disagreements\n\n")
	for _, d := range disagreements {
		buf.WriteString("- " + d + "\n")
	}
	got := buf.String()

	if os.Getenv("HIVE_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(evaluateDiffReportPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(evaluateDiffReportPath, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	wantBytes, err := os.ReadFile(evaluateDiffReportPath)
	if err != nil {
		t.Fatalf("read %s: %v (run with HIVE_UPDATE_GOLDEN=1 to generate)", evaluateDiffReportPath, err)
	}
	if string(wantBytes) != got {
		t.Fatalf("difference report %s drifted; re-run with HIVE_UPDATE_GOLDEN=1 and review.\n--- got ---\n%s", evaluateDiffReportPath, got)
	}
}
