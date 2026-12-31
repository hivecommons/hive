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

// askFactsFromEval states the evaluator's own forge-neutral facts to the
// ask rule: the same EvalFacts Evaluate read, so the rule's ask and the
// verdict's ask are two answers to one input, not two readings of the
// item. A field the facts do not carry stays zero ("not so"), which is
// also what Evaluate read: the comparison measures the two rules on the
// facts both of them read. The fields only askpolicy has (per-point
// change-request evidence, sign-off state, review-owner questions,
// shared-CI names, an issue's own open PR) and the cap's level gate
// (compared apart in the level rows) have no forge-neutral fact yet, so
// asks that turn on them are compared only where a scripted scenario
// states them by hand.
func askFactsFromEval(f EvalFacts, cap Cap) askpolicy.Facts {
	af := askpolicy.Facts{
		Finished: !f.Open || f.Merged,
		Held:     f.HeldByPerson,
		Draft:    f.Draft,
	}
	if f.Kind == stagelabels.PRItem && f.PR != nil {
		af.Kind = askpolicy.KindPR
		switch {
		case cap.Opener.Class == OpenerHive:
			af.Author = askpolicy.TrustHive
		case cap.Opener.Trusted:
			af.Author = askpolicy.TrustTrusted
		default:
			af.Author = askpolicy.TrustUntrusted
		}
		pr := f.PR
		switch pr.Checks {
		case ChecksPassed:
			af.CI = askpolicy.CIGreen
		case ChecksFailed:
			af.CI = askpolicy.CIRed
		case ChecksCancelled:
			af.CI = askpolicy.CICancelled
		case ChecksPending:
			af.CI = askpolicy.CIPending
		}
		af.Conflicting = pr.Conflicting == TriYes
		af.BehindBase = pr.BehindBase == TriYes
		af.ReviewFinished = pr.Approved != TriUnknown || pr.ChangesRequested || pr.HumanChangesRequested
		af.ChangesRequested = pr.ChangesRequested
		af.PersonChangeRequest = pr.HumanChangesRequested
		af.PushedSinceChangeRequest = pr.PushedSinceChangeRequest
		af.SentinelFlag = f.SentinelFlag
		af.SecurityReviewRequiresPerson = f.SecurityReviewRequiresPerson
		af.SecurityUnknown = f.SecurityUnknown
		af.Unreadable = f.Unreadable
		af.WorkflowRunNeedsApproval = pr.WorkflowRunNeedsApproval
		af.WorkflowRunIsPersons = pr.WorkflowRunIsPersons
		af.MergeKind = pr.MergeKind
		af.OwnerApproved = pr.HumanApproved
		af.Superseded = pr.Superseded
		af.BaseRed = pr.BaseBranchRed
		return af
	}
	if f.Kind == stagelabels.IssueItem && f.Issue != nil {
		af.Kind = askpolicy.KindIssue
		af.TriagePending = f.Issue.TriagePending
		af.ChoiceOwed = f.DecisionRequested
		af.Options = f.OptionsCount
		af.Recommendation = f.HasRecommendation
	}
	return af
}

// askHalf renders the rule's ask for a report row: whether one is made,
// its kind and its sentence. evalAskHalf renders the verdict's the same
// way.
func askHalf(a *askpolicy.Ask) string {
	if a == nil {
		return "none"
	}
	return string(a.Kind) + " (" + a.Reason + ")"
}

func evalAskHalf(a *EvalAsk) string {
	if a == nil {
		return "none"
	}
	return string(a.Kind) + " (" + a.Question + ")"
}

// abstainMark renders one side's abstention for a report row: "" when it
// has an opinion, " (abstains)" when it does not.
func abstainMark(abstain bool) string {
	if abstain {
		return " (abstains)"
	}
	return ""
}

// asksDiverge reports whether the rule's ask and the verdict's ask
// disagree on the same facts: one made and the other not, or a different
// kind, or the same kind worded differently (the sentences are the shared
// askpolicy ones, so a wording drift is a real divergence).
func asksDiverge(today *askpolicy.Ask, got *EvalAsk) bool {
	if today == nil || got == nil {
		return today != nil || got != nil
	}
	return today.Kind != got.Kind || today.Reason != got.Question
}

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
// (testdata/stage_goldens/*.json), the issue fact corpus (named cases plus a
// precedence matrix), scripted scenarios, and the known live disagreements
// from #28656, compares its answers against today's functions — the stage and
// the deriver's abstention against the deriver, the ask against pkg/askpolicy
// on the same facts — and records every difference in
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
		if todayDec.Abstain != ev.Stage.Abstain {
			disagreements = append(disagreements, fmt.Sprintf("[stage_golden:%s] abstain: today=%s%s (%s) vs evaluate=%s%s (%s)",
				fx.Name, todayDec.Stage, abstainMark(todayDec.Abstain), todayDec.Reason,
				ev.Stage.Stage, abstainMark(ev.Stage.Abstain), ev.Stage.AbstainReason))
		}
		if askToday := askpolicy.Decide(askFactsFromEval(ef, cap6)); asksDiverge(askToday, ev.Ask) {
			disagreements = append(disagreements, fmt.Sprintf("[stage_golden:%s] ask: today=%s vs evaluate=%s",
				fx.Name, askHalf(askToday), evalAskHalf(ev.Ask)))
		}
	}

	// 2. Issue fact corpus. The named cases below pin the bucket → stage
	// mapping; the matrix after them crosses the facts the two issue
	// ladders settle in different orders (deriveIssue decides likely-done
	// and remainder-covered ahead of holds, blocks, parks and claims,
	// evaluateIssue decides holds, blocks and parks first, and the two
	// read a standing direction differently: directionMakesWork against
	// the bucket, versus the flag alone), so every interaction of those
	// facts that disagrees gets a row instead of only the seven the
	// corpus carried before the #28656 review asked for them.
	issueEngine := DeriveFromModel(b, stagelabels.IssueItem)
	pr99 := &Ref{Owner: "acme", Repo: "widgets", Number: 99, Kind: stagelabels.PRItem}
	compareIssueFacts := func(name string, f Facts) {
		todayDec := issueEngine.Derive(f)
		ef, cap6 := EvalFactsFromEngine(f, 6, nil)
		ev := Evaluate(b, ef, cap6)
		if todayDec.Stage != ev.Stage.Stage || todayDec.Abstain != ev.Stage.Abstain {
			disagreements = append(disagreements, fmt.Sprintf("[issue:%s] stage: today=%s%s (%s) vs evaluate=%s%s (%s)",
				name, todayDec.Stage, abstainMark(todayDec.Abstain), todayDec.Reason,
				ev.Stage.Stage, abstainMark(ev.Stage.Abstain), ev.Row.Why))
		}
		if askToday := askpolicy.Decide(askFactsFromEval(ef, cap6)); asksDiverge(askToday, ev.Ask) {
			disagreements = append(disagreements, fmt.Sprintf("[issue:%s] ask: today=%s vs evaluate=%s",
				name, askHalf(askToday), evalAskHalf(ev.Ask)))
		}
	}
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
		compareIssueFacts(ic.name, ic.f)
	}
	// The precedence matrix: every combination of the interacting facts
	// (each toggle on or off) against two buckets, so {likely-done,
	// hold}, {likely-done, needs-human}, {likely-done, claim} and their
	// kin are all measured, not only the ones somebody thought of.
	issueToggles := []struct {
		name  string
		apply func(f *Facts)
	}{
		{"likely-done", func(f *Facts) { f.Issue.LikelyDone = true }},
		{"remainder-covered", func(f *Facts) { f.Issue.RemainderCovered = true }},
		{"hold", func(f *Facts) { f.Issue.HoldLabel = "hold" }},
		{"blocked", func(f *Facts) { f.Issue.BlockedReason = "blocked: waiting on #12" }},
		{"needs-human", func(f *Facts) { f.Park.NeedsHuman = true }},
		{"standing-direction", func(f *Facts) { f.Issue.StandingDirection = true }},
		{"decision-requested", func(f *Facts) { f.Park.DecisionLabel = "stage/045-needs-decision" }},
		{"claimed", func(f *Facts) {
			f.Issue.Bucket = BucketClaimed
			f.Issue.Claim = &ClaimFact{Holder: "worker", Kind: claims.KindAgent}
		}},
	}
	issueBuckets := []struct {
		name   string
		bucket IssueBucket
		apply  func(f *Facts)
	}{
		{"actionable", BucketActionable, nil},
		{"covered-by-pr", BucketCoveredByPR, func(f *Facts) {
			f.Issue.CoveringPR = pr99
			f.Issue.CoveringPRStage = stagelabels.MergeQueue
		}},
	}
	for mask := 0; mask < 1<<len(issueToggles); mask++ {
		parts := []string{}
		for i, tg := range issueToggles {
			if mask&(1<<i) != 0 {
				parts = append(parts, tg.name)
			}
		}
		if len(parts) == 0 {
			continue // the plain buckets are the named cases above
		}
		for _, bk := range issueBuckets {
			claimed := mask&(1<<(len(issueToggles)-1)) != 0
			if claimed && bk.bucket != BucketActionable {
				continue // the claim toggle carries its own bucket
			}
			bucketName := bk.name
			if claimed {
				bucketName = "claimed" // the toggle overrode the bucket
			}
			name := strings.Join(parts, "+") + "@" + bucketName
			compareIssueFacts(name, derivedIssueFacts(func(f *Facts) {
				f.Issue.Bucket = bk.bucket
				if bk.apply != nil {
					bk.apply(f)
				}
				for i, tg := range issueToggles {
					if mask&(1<<i) != 0 {
						tg.apply(f)
					}
				}
			}))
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

	// 3h. A person's change request answered by a push: askpolicy asks the
	// reviewer to look again (the request stands until its every point is
	// checked on the new head), while Evaluate hands the head onward with
	// no ask of a person. No corpus row carried this before the #28656
	// review named it: the engine facts do not state a push-since, so it
	// is scripted here with the facts both rules read.
	{
		ask := askpolicy.Decide(askpolicy.Facts{
			Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIGreen,
			ReviewFinished: true, PersonChangeRequest: true, PushedSinceChangeRequest: true,
		})
		ef := EvalFacts{
			Kind: stagelabels.PRItem,
			Open: true,
			PR: &EvalPRFacts{
				Checks:                   ChecksPassed,
				Approved:                 TriYes,
				Conflicting:              TriNo,
				Mergeable:                TriYes,
				HumanChangesRequested:    true,
				PushedSinceChangeRequest: true,
			},
		}
		ev := Evaluate(b, ef, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}})
		if ask != nil && ev.Ask == nil {
			disagreements = append(disagreements, fmt.Sprintf("[known:fix-pushed-look-again] today: ask=%s (%s) vs evaluate.Next=%s (%s), no ask",
				ask.Kind, ask.Reason, ev.Next.Kind, ev.Row.Why))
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
	buf.WriteString("What each row compares: the stage and the deriver's abstention\n")
	buf.WriteString("against the stage engine's own deriver, and the ask — whether one is\n")
	buf.WriteString("made, its kind, its sentence — against pkg/askpolicy. The ask rule is\n")
	buf.WriteString("fed the same EvalFacts Evaluate read (askFactsFromEval in\n")
	buf.WriteString("evaluate_compare_test.go); a field the facts do not carry reads as\n")
	buf.WriteString("\"not so\" on both sides, so asks that turn on per-point change-request\n")
	buf.WriteString("evidence, sign-off state, review-owner questions, shared-CI names or\n")
	buf.WriteString("an issue's own open PR are compared only where a scripted scenario\n")
	buf.WriteString("states them by hand, and the cap's level gate is compared apart in\n")
	buf.WriteString("the level rows. The verdict's hold, next action and ready flag have\n")
	buf.WriteString("no single today-side answer — the deriver has no next step, and\n")
	buf.WriteString("askpolicy's nineteen bounded steps are not the verdict's eight\n")
	buf.WriteString("actions — so they are measured only where a scripted scenario runs\n")
	buf.WriteString("both halves; the stage rows carry the hold-level disagreements (a\n")
	buf.WriteString("park in today's stage against the verdict's hold).\n\n")
	buf.WriteString("Row classes: [stage_golden:...] the engine's PR fact corpus\n")
	buf.WriteString("(testdata/stage_goldens/*.json); [issue:...] the issue fact corpus —\n")
	buf.WriteString("named cases plus a matrix crossing the facts the two issue ladders\n")
	buf.WriteString("settle in different orders; [known:...] scripted scenarios for the\n")
	buf.WriteString("disagreements #28656 names; [level:...] level-only differences,\n")
	buf.WriteString("listed apart below.\n\n")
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
