package stageengine

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// evalTestBundle is a builtin-derivation profile covering every stage in
// stagelabels.Table: StateForNumber resolves each stage number the way the
// compiled hive-default profile does in production, without importing
// hivedefault (which would cycle through this package's test).
func evalTestBundle(t *testing.T) *workflowmodel.Profile {
	t.Helper()
	p := &workflowmodel.Profile{
		Name:          "test-bundle",
		Version:       "1",
		Mode:          workflowmodel.DerivationBuiltin,
		BuiltIn:       true,
		States:        map[string]*workflowmodel.State{},
		StateOfNumber: map[int]string{},
	}
	for _, def := range stagelabels.Table {
		if def.Number == 0 {
			continue
		}
		id := def.Stage.String()
		p.StateOfNumber[def.Number] = id
		p.States[id] = &workflowmodel.State{
			ID:        id,
			Label:     def.Stage.Label(),
			Lifecycle: workflowmodel.StateLifecycle{Number: def.Number, StageLabel: def.Stage.Label()},
		}
	}
	return p
}

func TestEvaluateUnknownNeverCountsAsYes(t *testing.T) {
	b := evalTestBundle(t)
	cap6 := Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}}

	// Unknown checks -> never ready, stays 050-review-pending.
	v := Evaluate(b, EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &EvalPRFacts{
			Checks:      ChecksUnknown,
			Approved:    TriYes,
			Conflicting: TriNo,
			Mergeable:   TriYes,
		},
	}, cap6)
	if v.Ready || v.Stage.Stage != stagelabels.ReviewPending {
		t.Fatalf("unknown checks: got ready=%v stage=%s, want ready=false stage=050-review-pending", v.Ready, v.Stage.Stage)
	}

	// Unknown review -> never approved, stays 050-review-pending.
	v = Evaluate(b, EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &EvalPRFacts{
			Checks:      ChecksPassed,
			Approved:    TriUnknown,
			Conflicting: TriNo,
			Mergeable:   TriYes,
		},
	}, cap6)
	if v.Ready || v.Stage.Stage != stagelabels.ReviewPending {
		t.Fatalf("unknown review: got ready=%v stage=%s, want ready=false stage=050-review-pending", v.Ready, v.Stage.Stage)
	}

	// Unknown mergeability -> never ready, stays 060-reviewed.
	v = Evaluate(b, EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &EvalPRFacts{
			Checks:      ChecksPassed,
			Approved:    TriYes,
			Conflicting: TriNo,
			Mergeable:   TriUnknown,
		},
	}, cap6)
	if v.Ready || v.Stage.Stage != stagelabels.Reviewed {
		t.Fatalf("unknown mergeable: got ready=%v stage=%s, want ready=false stage=060-reviewed", v.Ready, v.Stage.Stage)
	}
}

func TestEvaluateWrittenRulesAndCap(t *testing.T) {
	b := evalTestBundle(t)

	// Issue in 030-pr-in-progress never asks a person.
	v := Evaluate(b, EvalFacts{
		Kind: stagelabels.IssueItem,
		Open: true,
		Issue: &EvalIssueFacts{
			Bucket:    BucketClaimed,
			Claimed:   true,
			ClaimKind: claims.KindAgent,
			PRStarted: true,
		},
	}, Cap{Level: 6})
	if v.Stage.Stage != stagelabels.PRInProgress || v.Ask != nil {
		t.Fatalf("030-pr-in-progress: got stage=%s ask=%+v, want 030 and nil ask", v.Stage.Stage, v.Ask)
	}

	// Repo held at L5 on an L6 hive: cap always wins, a person merges it.
	ov := 5
	capL5 := CapForRepo(6, &ov, Opener{Class: OpenerHive, Agent: "scanner", Trusted: true})
	if capL5.Level != 5 {
		t.Fatalf("CapForRepo(6, &5) = %d, want 5", capL5.Level)
	}
	// Raising above hive level is clamped to hive level.
	raised := 6
	if got := EffectiveACMMLevel(4, &raised); got != 4 {
		t.Fatalf("EffectiveACMMLevel(4, &6) = %d, want 4", got)
	}

	v = Evaluate(b, EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &EvalPRFacts{
			Checks:      ChecksPassed,
			Approved:    TriYes,
			Conflicting: TriNo,
			Mergeable:   TriYes,
		},
	}, capL5)
	if !v.Ready || v.Stage.Stage != stagelabels.ReadyForHumanMerge || v.Ask == nil || v.Ask.Kind != askpolicy.AskPRHiveMayNotMerge {
		t.Fatalf("L5 cap: got ready=%v stage=%s ask=%+v", v.Ready, v.Stage.Stage, v.Ask)
	}
	if v.Next.Kind != ActionAsk {
		t.Fatalf("L5 cap next: got %s, want ask", v.Next.Kind)
	}

	// Red-team opener is held even at L6.
	vRed := Evaluate(b, EvalFacts{
		Kind: stagelabels.PRItem,
		Open: true,
		PR: &EvalPRFacts{
			Checks:      ChecksPassed,
			Approved:    TriYes,
			Conflicting: TriNo,
			Mergeable:   TriYes,
		},
	}, Cap{Level: 6, Opener: Opener{Class: OpenerHive, Agent: "redteam", Role: "redteam", AlwaysHold: true, Trusted: true}})
	if vRed.Hold == nil || vRed.Hold.By != "cap" || vRed.Stage.Stage != stagelabels.ReadyForHumanMerge {
		t.Fatalf("redteam at L6: got stage=%s hold=%+v", vRed.Stage.Stage, vRed.Hold)
	}
}

// TestEvalFactsFromEngineMapsMergeableUnknown pins the owner's decided rule
// (hivecommons/hive#28656): what the engine knows it does not know — the lane
// stopped at mergeable-unknown because GitHub was still computing the merge —
// is TriUnknown in the neutral facts, never a quiet yes, so a head nobody
// vouched for cannot evaluate to merge.
func TestEvalFactsFromEngineMapsMergeableUnknown(t *testing.T) {
	f := scriptedPRFacts(func(f *Facts) {
		f.PR.Lanes = []LaneFact{{Lane: "contributor-lane", Reason: prstage.StageReasonMergeableUnknown}}
	})
	ef, cap6 := EvalFactsFromEngine(f, 6, nil)
	if ef.PR.Mergeable != TriUnknown {
		t.Fatalf("mergeable-unknown lane: Mergeable = %v, want TriUnknown", ef.PR.Mergeable)
	}
	v := Evaluate(evalTestBundle(t), ef, cap6)
	if v.Next.Kind == ActionMerge {
		t.Fatalf("mergeable-unknown head evaluated to merge: next=%+v why=%q", v.Next, v.Row.Why)
	}
	if v.Next.WaitFor != "mergeability" {
		t.Fatalf("mergeable-unknown head: next waits for %q, want mergeability (why %q)", v.Next.WaitFor, v.Row.Why)
	}
}

func TestEvaluateFakeNonGitHubAdapterMatchesGitHubAdapter(t *testing.T) {
	b := evalTestBundle(t)

	// Scenario 1: Hive's own PR with failing commit status on a non-GitHub forge
	// (token identity, commit statuses only, no merge queue).
	ngFacts, ngCap := EvalFactsFromNonGitHubAdapter(NonGitHubForgeInput{
		TokenUser:      "hive-bot-token",
		AuthorLogin:    "hive-bot-token",
		AuthorTrusted:  true,
		Open:           true,
		CommitStatuses: []string{"success", "failure"},
		Approved:       TriUnknown,
		Conflicting:    TriNo,
		Mergeable:      TriYes,
		HiveLevel:      6,
	})
	ghFacts, ghCap := EvalFactsFromEngine(Facts{
		Ref:    Ref{Owner: "acme", Repo: "widgets", Number: 10, Kind: stagelabels.PRItem},
		Open:   true,
		Author: AuthorFacts{Login: "hive-app[bot]", Kind: authorkind.Hive, SelfAuthored: true},
		PR: &PRFacts{
			HeadSHA: "abc123",
			BaseRef: "main",
			Checks:  stagelabels.CheckSummary{Known: true, Total: 1, Red: []string{"ci"}},
		},
	}, 6, nil)

	vNG := Evaluate(b, ngFacts, ngCap)
	vGH := Evaluate(b, ghFacts, ghCap)
	if !reflect.DeepEqual(vNG, vGH) {
		t.Fatalf("red hive PR verdict mismatch between non-GitHub and GitHub adapters:\nnon-GitHub: %+v\nGitHub:     %+v", vNG, vGH)
	}
	if vNG.Stage.Stage != stagelabels.Fixing {
		t.Fatalf("expected 070-fixing for hive's own red PR, got %s", vNG.Stage.Stage)
	}

	// Scenario 2: Ready, green commit statuses, approved, L6 -> 080-awaiting-merge-admission.
	ngReady, ngReadyCap := EvalFactsFromNonGitHubAdapter(NonGitHubForgeInput{
		TokenUser:      "hive-bot-token",
		AuthorLogin:    "hive-bot-token",
		AuthorTrusted:  true,
		Open:           true,
		CommitStatuses: []string{"success", "success"},
		Approved:       TriYes,
		Conflicting:    TriNo,
		Mergeable:      TriYes,
		HiveLevel:      6,
	})
	ghReady, ghReadyCap := EvalFactsFromEngine(Facts{
		Ref:    Ref{Owner: "acme", Repo: "widgets", Number: 11, Kind: stagelabels.PRItem},
		Open:   true,
		Author: AuthorFacts{Login: "hive-app[bot]", Kind: authorkind.Hive, SelfAuthored: true},
		PR: &PRFacts{
			HeadSHA: "def456",
			BaseRef: "main",
			Checks:  stagelabels.CheckSummary{Known: true, Total: 1, Green: 1},
			Review:  ReviewFacts{State: stagelabels.VerdictApproved},
		},
	}, 6, nil)

	vNGReady := Evaluate(b, ngReady, ngReadyCap)
	vGHReady := Evaluate(b, ghReady, ghReadyCap)
	if !reflect.DeepEqual(vNGReady, vGHReady) {
		t.Fatalf("ready hive PR verdict mismatch between non-GitHub and GitHub adapters:\nnon-GitHub: %+v\nGitHub:     %+v", vNGReady, vGHReady)
	}
	if !vNGReady.Ready || vNGReady.Next.Kind != ActionMerge {
		t.Fatalf("expected ready+merge, got %+v", vNGReady)
	}
}

// verdictCase pins one branch of the Evaluate ladders. Empty want fields are
// not checked, so every case asserts exactly the fields that distinguish its
// branch; wantWhy is a substring of Row.Why.
type verdictCase struct {
	name        string
	facts       EvalFacts
	cap         Cap
	abstain     bool
	wantStage   stagelabels.Stage
	wantFact    string
	wantWhy     string
	wantNext    ActionKind
	wantWait    string
	wantNextWhy string
	wantHold    string
	wantAsk     askpolicy.AskKind
	wantReady   bool
}

func runVerdictCases(t *testing.T, b *workflowmodel.Profile, cases []verdictCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Evaluate(b, tc.facts, tc.cap)
			if v.Stage.Abstain != tc.abstain {
				t.Fatalf("abstain = %v (reason %q), want %v", v.Stage.Abstain, v.Stage.AbstainReason, tc.abstain)
			}
			if v.Stage.Stage != tc.wantStage {
				t.Fatalf("stage = %s, want %s (why %q)", v.Stage.Stage, tc.wantStage, v.Row.Why)
			}
			if tc.wantFact != "" && v.Row.Fact != tc.wantFact {
				t.Fatalf("row fact = %q, want %q (why %q)", v.Row.Fact, tc.wantFact, v.Row.Why)
			}
			if tc.wantWhy != "" && !strings.Contains(v.Row.Why, tc.wantWhy) {
				t.Fatalf("row why = %q, want it to contain %q", v.Row.Why, tc.wantWhy)
			}
			if v.Next.Kind != tc.wantNext {
				t.Fatalf("next kind = %q, want %q (why %q)", v.Next.Kind, tc.wantNext, v.Row.Why)
			}
			if tc.wantWait != "" && v.Next.WaitFor != tc.wantWait {
				t.Fatalf("next waits for %q, want %q", v.Next.WaitFor, tc.wantWait)
			}
			if tc.wantNextWhy != "" && !strings.Contains(v.Next.Reason, tc.wantNextWhy) {
				t.Fatalf("next reason = %q, want it to contain %q", v.Next.Reason, tc.wantNextWhy)
			}
			if tc.wantHold != "" && (v.Hold == nil || v.Hold.By != tc.wantHold) {
				t.Fatalf("hold = %+v, want by %q", v.Hold, tc.wantHold)
			}
			if tc.wantAsk != "" && (v.Ask == nil || v.Ask.Kind != tc.wantAsk) {
				t.Fatalf("ask = %+v, want kind %q", v.Ask, tc.wantAsk)
			}
			if v.Ready != tc.wantReady {
				t.Fatalf("ready = %v, want %v (why %q)", v.Ready, tc.wantReady, v.Row.Why)
			}
		})
	}
}

// TestEvaluateIssueVerdictPaths walks every branch of the issue ladder in
// order; each case names the branch it pins so a reordering of the ladder
// fails a named case instead of shifting rows silently.
func TestEvaluateIssueVerdictPaths(t *testing.T) {
	b := evalTestBundle(t)
	cap6 := Cap{Level: 6}
	issue := func(iss EvalIssueFacts) EvalFacts {
		return EvalFacts{Kind: stagelabels.IssueItem, Open: true, Issue: &iss}
	}
	runVerdictCases(t, b, []verdictCase{
		{
			name:      "closed issue",
			facts:     EvalFacts{Kind: stagelabels.IssueItem},
			cap:       cap6,
			wantStage: stagelabels.None,
			wantFact:  "closed",
			wantWhy:   reasonIssueClosed,
			wantNext:  ActionDone,
		},
		{
			name:      "merged issue counts as closed",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, Merged: true},
			cap:       cap6,
			wantStage: stagelabels.None,
			wantFact:  "closed",
			wantNext:  ActionDone,
		},
		{
			name:    "open issue without issue facts abstains",
			facts:   EvalFacts{Kind: stagelabels.IssueItem, Open: true},
			cap:     cap6,
			abstain: true,
			wantWhy: reasonIssueNotIssue,
		},
		{
			name:      "dependency dashboard is standing meta",
			facts:     issue(EvalIssueFacts{Bucket: BucketDependencyDashboard}),
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "meta issue",
			wantWhy:   reasonIssueStandingMeta + string(BucketDependencyDashboard),
			wantNext:  ActionNone,
			wantHold:  "hive",
		},
		{
			name:      "hive advisory is standing meta",
			facts:     issue(EvalIssueFacts{Bucket: BucketHiveAdvisory}),
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "meta issue",
			wantHold:  "hive",
		},
		{
			name:      "held by a person without a reason",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, HeldByPerson: true, Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "held",
			wantWhy:   "held by a person",
			wantNext:  ActionWait,
			wantWait:  "unhold",
			wantHold:  "person",
		},
		{
			name:      "held with a hold label names the label",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, HeldByPerson: true, HoldLabel: "hold/review", Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantWhy:   "held: hold/review",
			wantNext:  ActionWait,
			wantWait:  "unhold",
			wantHold:  "person",
		},
		{
			name:      "blocked with a reason",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, Blocked: true, BlockedReason: "waits for #10", Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "blocked",
			wantWhy:   "waits for #10",
			wantNext:  ActionWait,
			wantWait:  "blocker",
			wantHold:  "blocked",
		},
		{
			name:      "blocked without a reason",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, Blocked: true, Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantWhy:   "blocked",
			wantNext:  ActionWait,
			wantWait:  "blocker",
			wantHold:  "blocked",
		},
		{
			name:      "needs a person via the blocker summary",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, NeedsHuman: true, Issue: &EvalIssueFacts{BlockerShort: "flaky tests"}},
			cap:       cap6,
			wantStage: stagelabels.IssueNeedsDecision,
			wantFact:  "needs decision",
			wantWhy:   "blocked: flaky tests",
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "hive",
		},
		{
			name:      "needs a person with a question and options asks",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, NeedsHuman: true, DecisionQuestion: "Merge or close?", OptionsCount: 2, Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.IssueNeedsDecision,
			wantFact:  "needs decision",
			wantWhy:   "Merge or close?",
			wantNext:  ActionAsk,
			wantHold:  "hive",
			wantAsk:   askpolicy.AskIssueChoice,
		},
		{
			name:      "needs a person with nothing named",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, NeedsHuman: true, Issue: &EvalIssueFacts{}},
			cap:       cap6,
			wantStage: stagelabels.IssueNeedsDecision,
			wantFact:  "needs decision",
			wantWhy:   "needs a person",
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "hive",
		},
		{
			name:      "decided direction is held for the person",
			facts:     EvalFacts{Kind: stagelabels.IssueItem, Open: true, NeedsHuman: true, Issue: &EvalIssueFacts{ApprovedDirection: true}},
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "decided",
			wantWhy:   reasonIssueDecidedHumanWork,
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "person",
		},
		{
			name:      "possibly existing asks for the author first",
			facts:     issue(EvalIssueFacts{PossiblyExists: true}),
			cap:       cap6,
			wantStage: stagelabels.PossiblyExisting,
			wantFact:  "needs decision",
			wantWhy:   "needs a person",
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "hive",
		},
		{
			name:      "covered by an open PR",
			facts:     issue(EvalIssueFacts{CoveredByPR: true, CoveringPRNumber: 42, CoveringPRStage: stagelabels.ReviewPending}),
			cap:       cap6,
			wantStage: stagelabels.CoveredByPR,
			wantFact:  "covered by PR",
			wantWhy:   "open PR #42 covers it",
			wantNext:  ActionWait,
			wantWait:  "covering-pr",
		},
		{
			name:      "partially covered by an open PR",
			facts:     issue(EvalIssueFacts{CoveredByPR: true, CoveringPRPartial: true, CoveringPRNumber: 43, CoveringPRStage: stagelabels.Fixing}),
			cap:       cap6,
			wantStage: stagelabels.CoveredByPR,
			wantFact:  "covered by PR",
			wantWhy:   "open PR #43 addresses part of it",
			wantNext:  ActionWait,
			wantWait:  "covering-pr",
		},
		{
			name:      "claimed umbrella is excluded",
			facts:     issue(EvalIssueFacts{Claimed: true, UmbrellaLabel: "epic"}),
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "umbrella",
			wantWhy:   "umbrella issue: epic",
			wantNext:  ActionNone,
		},
		{
			name:      "filtered out of the pipeline",
			facts:     issue(EvalIssueFacts{Bucket: BucketFiltered, FilteredReason: "out of scope"}),
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "filtered",
			wantWhy:   "outside the pipeline: out of scope",
			wantNext:  ActionNone,
		},
		{
			name:      "reporter triage asks the maintainer",
			facts:     issue(EvalIssueFacts{TriagePending: true, TriageReason: "reporter unknown"}),
			cap:       cap6,
			wantStage: stagelabels.TriageNeeded,
			wantFact:  "triage needed",
			wantWhy:   "triage needed: reporter unknown",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskIssueTriage,
		},
		{
			name:      "open for discussion",
			facts:     issue(EvalIssueFacts{DiscussionLabel: "design"}),
			cap:       cap6,
			wantStage: stagelabels.OpenForDiscussion,
			wantFact:  "open for discussion",
			wantWhy:   reasonIssueOpenForDiscussion + "design",
			wantNext:  ActionWait,
			wantWait:  "discussion",
		},
		{
			name:      "likely done waits for confirmation",
			facts:     issue(EvalIssueFacts{LikelyDone: true}),
			cap:       cap6,
			wantStage: stagelabels.None,
			wantFact:  "likely done",
			wantWhy:   reasonIssueLikelyDone,
			wantNext:  ActionWait,
			wantWait:  "confirmation",
		},
		{
			name:      "remainder covered by open PRs",
			facts:     issue(EvalIssueFacts{RemainderCovered: true}),
			cap:       cap6,
			wantStage: stagelabels.CoveredByPR,
			wantFact:  "remainder covered",
			wantWhy:   reasonIssueRemainderCovered,
			wantNext:  ActionWait,
			wantWait:  "remainder",
		},
		{
			name:      "umbrella without a claim is excluded",
			facts:     issue(EvalIssueFacts{UmbrellaLabel: "epic"}),
			cap:       cap6,
			wantStage: stagelabels.Excluded,
			wantFact:  "umbrella",
			wantWhy:   "umbrella issue: epic",
			wantNext:  ActionNone,
		},
		{
			name:      "owner direction given",
			facts:     issue(EvalIssueFacts{StandingDirection: true}),
			cap:       cap6,
			wantStage: stagelabels.Actionable,
			wantFact:  "actionable",
			wantWhy:   reasonIssueOwnerDirection,
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "operational alert stays actionable",
			facts:     issue(EvalIssueFacts{OperationalAlert: true}),
			cap:       cap6,
			wantStage: stagelabels.Actionable,
			wantFact:  "actionable",
			wantWhy:   reasonIssueOperationalAlert,
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "actionable with open children waits on them",
			facts:     issue(EvalIssueFacts{OpenChildren: 2}),
			cap:       cap6,
			wantStage: stagelabels.Actionable,
			wantFact:  "actionable",
			wantWhy:   "2 open child issue(s)",
			wantNext:  ActionWait,
			wantWait:  "child-issues",
		},
		{
			name:        "actionable below L3 waits for a person",
			facts:       issue(EvalIssueFacts{}),
			cap:         Cap{Level: 2},
			wantStage:   stagelabels.Actionable,
			wantFact:    "actionable",
			wantWhy:     reasonIssueActionable,
			wantNext:    ActionWait,
			wantWait:    "person",
			wantNextWhy: "agents do not open PRs",
		},
		{
			name:      "actionable at L6 is handed to a worker",
			facts:     issue(EvalIssueFacts{}),
			cap:       cap6,
			wantStage: stagelabels.Actionable,
			wantFact:  "actionable",
			wantWhy:   reasonIssueActionable,
			wantNext:  ActionHandToWorker,
		},
	})
}

// TestEvaluatePRVerdictPaths walks every branch of the pull request ladder
// in order, including the fixing-stage split by opener class.
func TestEvaluatePRVerdictPaths(t *testing.T) {
	b := evalTestBundle(t)
	hive6 := Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}}
	contrib6 := Cap{Level: 6, Opener: Opener{Class: OpenerContributor}}
	anon6 := Cap{Level: 6}
	pr := func(p EvalPRFacts) EvalFacts {
		return EvalFacts{Kind: stagelabels.PRItem, Open: true, PR: &p}
	}
	green := EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes}
	runVerdictCases(t, b, []verdictCase{
		{
			name:      "merged PR is done",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, Merged: true, PR: &EvalPRFacts{}},
			cap:       hive6,
			wantStage: stagelabels.None,
			wantFact:  "merged",
			wantWhy:   "merged",
			wantNext:  ActionDone,
		},
		{
			name:      "closed PR is done",
			facts:     EvalFacts{Kind: stagelabels.PRItem, PR: &EvalPRFacts{}},
			cap:       hive6,
			wantStage: stagelabels.None,
			wantFact:  "closed",
			wantNext:  ActionDone,
		},
		{
			name:    "open PR without PR facts abstains",
			facts:   EvalFacts{Kind: stagelabels.PRItem, Open: true},
			cap:     hive6,
			abstain: true,
			wantWhy: "not a pull request",
		},
		{
			name:      "superseded PR names its successor",
			facts:     pr(EvalPRFacts{Superseded: true, SupersededBy: 7}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "superseded",
			wantWhy:   "superseded by #7",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "PR held by a person with a reason",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, HeldByPerson: true, HoldReason: "maintainer hold", PR: &EvalPRFacts{}},
			cap:       hive6,
			wantStage: stagelabels.None,
			wantFact:  "held",
			wantWhy:   "maintainer hold",
			wantNext:  ActionWait,
			wantWait:  "unhold",
			wantHold:  "person",
		},
		{
			name:      "PR held by a person without a reason",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, HeldByPerson: true, PR: &EvalPRFacts{}},
			cap:       hive6,
			wantStage: stagelabels.None,
			wantFact:  "held",
			wantWhy:   "held by a person",
			wantNext:  ActionWait,
			wantWait:  "unhold",
			wantHold:  "person",
		},
		{
			name:      "draft PR waits for its author",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, Draft: true, PR: &EvalPRFacts{}},
			cap:       hive6,
			wantStage: stagelabels.None,
			wantFact:  "draft",
			wantWhy:   "draft",
			wantNext:  ActionWait,
			wantWait:  "author-ready",
		},
		{
			name:      "draft takeover keeps evaluating",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, Draft: true, PR: &EvalPRFacts{DraftTakeover: true}},
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "checks unknown",
			wantNext:  ActionWait,
			wantWait:  "checks",
		},
		{
			name:      "workflow run approval from an untrusted opener",
			facts:     pr(EvalPRFacts{WorkflowRunNeedsApproval: true}),
			cap:       contrib6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "CI approval needed",
			wantWhy:   askpolicy.ReasonRunApproval,
			wantNext:  ActionAsk,
			wantHold:  "hive",
			wantAsk:   askpolicy.AskPRUntrustedAuthor,
		},
		{
			name:      "workflow run approval on the person's own run",
			facts:     pr(EvalPRFacts{WorkflowRunNeedsApproval: true, WorkflowRunIsPersons: true}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "CI approval needed",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskPRSecurity,
		},
		{
			name:      "unreadable sentinel diff asks security",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, Unreadable: "the diff", SentinelFlag: true, PR: &green},
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "unreadable",
			wantWhy:   "could not read the diff",
			wantNext:  ActionAsk,
			wantHold:  "sentinel",
			wantAsk:   askpolicy.AskPRSecurity,
		},
		{
			name:      "filed for help is stuck",
			facts:     pr(EvalPRFacts{FiledForHelpReason: "help: claim conflict"}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "stuck",
			wantWhy:   "help: claim conflict",
			wantNext:  ActionStuck,
			wantHold:  "hive",
		},
		{
			name:      "author replied waits for the person",
			facts:     pr(EvalPRFacts{AuthorRepliedReason: "the author answered"}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "author replied",
			wantWhy:   "the author answered",
			wantNext:  ActionWait,
			wantWait:  "person",
		},
		{
			name:      "conflict with fix attempts exhausted is stuck",
			facts:     pr(EvalPRFacts{Conflicting: TriYes, FixExhausted: true}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "conflicting",
			wantWhy:   "merge conflict: fix attempts exhausted",
			wantNext:  ActionStuck,
			wantHold:  "hive",
		},
		{
			name:      "conflict on the hive's own PR goes to fixing",
			facts:     pr(EvalPRFacts{Conflicting: TriYes}),
			cap:       hive6,
			wantStage: stagelabels.Fixing,
			wantFact:  "conflicting",
			wantWhy:   "merge conflict",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "conflict on a contributor PR returns to the contributor",
			facts:     pr(EvalPRFacts{Conflicting: TriYes}),
			cap:       contrib6,
			wantStage: stagelabels.ReturnedToContributor,
			wantFact:  "conflicting",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "conflict on an unknown opener needs the author",
			facts:     pr(EvalPRFacts{Conflicting: TriYes}),
			cap:       anon6,
			wantStage: stagelabels.NeedsAuthor,
			wantFact:  "conflicting",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "fork guard waits for a person",
			facts:     pr(EvalPRFacts{ForkGuard: true}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "fork guard",
			wantWhy:   "fork guard",
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "hive",
		},
		{
			name:      "red base branch waits for base CI",
			facts:     pr(EvalPRFacts{BaseBranchRed: true}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "base red",
			wantWhy:   "base branch is red",
			wantNext:  ActionWait,
			wantWait:  "base-ci",
		},
		{
			name:      "shared CI incident waits it out",
			facts:     pr(EvalPRFacts{SharedCIIncident: true}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "CI incident",
			wantWhy:   "shared CI incident",
			wantNext:  ActionWait,
			wantWait:  "ci-incident",
		},
		{
			name:      "lapsed author update waits for a person",
			facts:     pr(EvalPRFacts{Checks: ChecksFailed, AuthorUpdateLapsed: true}),
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "update lapsed",
			wantWhy:   "author update lapsed",
			wantNext:  ActionWait,
			wantWait:  "person",
			wantHold:  "hive",
		},
		{
			name:      "cancelled checks go to fixing",
			facts:     pr(EvalPRFacts{Checks: ChecksCancelled}),
			cap:       hive6,
			wantStage: stagelabels.Fixing,
			wantFact:  "checks cancelled",
			wantWhy:   "checks cancelled",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "changes requested go to fixing",
			facts:     pr(EvalPRFacts{ChangesRequested: true}),
			cap:       hive6,
			wantStage: stagelabels.Fixing,
			wantFact:  "changes requested",
			wantWhy:   "changes requested",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "standing human change request goes to fixing",
			facts:     pr(EvalPRFacts{HumanChangesRequested: true}),
			cap:       hive6,
			wantStage: stagelabels.Fixing,
			wantFact:  "changes requested",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "pending checks wait",
			facts:     pr(EvalPRFacts{Checks: ChecksPending}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "checks pending",
			wantWhy:   "checks pending",
			wantNext:  ActionWait,
			wantWait:  "checks",
		},
		{
			name: "review question is asked",
			facts: EvalFacts{Kind: stagelabels.PRItem, Open: true, DecisionRequested: true, DecisionQuestion: "Which way?",
				PR: &EvalPRFacts{Checks: ChecksPassed, Approved: TriNo, Conflicting: TriNo, Mergeable: TriYes}},
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "review question",
			wantWhy:   "Which way?",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskIssueChoice,
		},
		{
			name: "security review wants a person",
			facts: EvalFacts{Kind: stagelabels.PRItem, Open: true, SecurityReviewRequiresPerson: true,
				PR: &EvalPRFacts{Checks: ChecksPassed, Approved: TriNo, Conflicting: TriNo, Mergeable: TriYes}},
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "security review",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskPRSecurity,
		},
		{
			name:      "unreviewed PR awaits review",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriNo, Conflicting: TriNo, Mergeable: TriYes}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "awaiting review",
			wantWhy:   "awaiting review",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "approved but not mergeable",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriNo}),
			cap:       hive6,
			wantStage: stagelabels.Reviewed,
			wantFact:  "not mergeable",
			wantWhy:   "not mergeable",
			wantNext:  ActionWait,
			wantWait:  "mergeability",
		},
		{
			name:      "unknown conflict state is mergeability unknown",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriUnknown, Mergeable: TriYes}),
			cap:       hive6,
			wantStage: stagelabels.Reviewed,
			wantFact:  "mergeability unknown",
			wantNext:  ActionWait,
			wantWait:  "mergeability",
		},
		{
			name: "behind base with a refresh reason",
			facts: pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes,
				BehindBase: TriYes, BaseRefresh: true, BaseRefreshReason: "base-refresh: rebase needed"}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "behind base",
			wantWhy:   "base-refresh: rebase needed",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "behind base without a refresh reason",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes, BehindBase: TriYes}),
			cap:       hive6,
			wantStage: stagelabels.ReviewPending,
			wantFact:  "behind base",
			wantWhy:   "behind base branch",
			wantNext:  ActionHandToWorker,
		},
		{
			name:      "soaking before merge",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes, SoakRemaining: true}),
			cap:       hive6,
			wantStage: stagelabels.Reviewed,
			wantFact:  "soaking",
			wantWhy:   "soaking before merge",
			wantNext:  ActionWait,
			wantWait:  "soak",
		},
		{
			name:      "sentinel flag on an otherwise ready PR asks security",
			facts:     EvalFacts{Kind: stagelabels.PRItem, Open: true, SentinelFlag: true, PR: &green},
			cap:       hive6,
			wantStage: stagelabels.NeedsDecision,
			wantFact:  "security gate",
			wantNext:  ActionAsk,
			wantHold:  "sentinel",
			wantAsk:   askpolicy.AskPRSecurity,
			wantReady: true,
		},
		{
			name:      "outreach opener is held at every level",
			facts:     pr(green),
			cap:       Cap{Level: 6, Opener: Opener{Class: OpenerHive, Agent: "outreach", Trusted: true}},
			wantStage: stagelabels.ReadyForHumanMerge,
			wantFact:  "ready for human merge",
			wantWhy:   "cross-repository outreach pull request",
			wantNext:  ActionAsk,
			wantHold:  "cap",
			wantAsk:   askpolicy.AskPRHiveMayNotMerge,
			wantReady: true,
		},
		{
			name:      "untrusted contributor PR ready for a person",
			facts:     pr(green),
			cap:       contrib6,
			wantStage: stagelabels.ReadyForHumanMerge,
			wantFact:  "ready for human merge",
			wantWhy:   "outside contributor wrote this",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskPRUntrustedAuthor,
			wantReady: true,
		},
		{
			name:      "human-only merge kind asks a person",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes, MergeKind: askpolicy.MergeKindWorkflowFiles}),
			cap:       hive6,
			wantStage: stagelabels.ReadyForHumanMerge,
			wantFact:  "ready for human merge",
			wantWhy:   "may not merge this kind",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskPRHiveMayNotMerge,
			wantReady: true,
		},
		{
			name:      "auto-merge off asks a person even at L6",
			facts:     pr(green),
			cap:       Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}, RepoAutoMergeKnown: true, RepoAutoMerge: false},
			wantStage: stagelabels.ReadyForHumanMerge,
			wantFact:  "ready for human merge",
			wantWhy:   "auto-merge is off for this repository",
			wantNext:  ActionAsk,
			wantAsk:   askpolicy.AskPRHiveMayNotMerge,
			wantReady: true,
		},
		{
			name:      "queued in the merge queue",
			facts:     pr(EvalPRFacts{Checks: ChecksPassed, Approved: TriYes, Conflicting: TriNo, Mergeable: TriYes, MergeQueued: true}),
			cap:       hive6,
			wantStage: stagelabels.MergeQueue,
			wantFact:  "merge queue",
			wantWhy:   "in merge queue",
			wantNext:  ActionWait,
			wantWait:  "merge-queue",
			wantReady: true,
		},
	})
}

// TestEvaluateAbstainsAtTheTop pins Evaluate's three top-level abstains:
// no bundle, a stopped bundle, and an unknown item kind.
func TestEvaluateAbstainsAtTheTop(t *testing.T) {
	cap6 := Cap{Level: 6, Opener: Opener{Class: OpenerHive, Trusted: true}}

	v := Evaluate(nil, EvalFacts{Kind: stagelabels.PRItem, Open: true}, cap6)
	if !v.Stage.Abstain || !strings.Contains(v.Stage.AbstainReason, "no workflow bundle") {
		t.Fatalf("nil bundle: got abstain=%v reason=%q", v.Stage.Abstain, v.Stage.AbstainReason)
	}

	stopped := workflowmodel.StoppedProfile("broken", "1", errors.New("does not compile"))
	v = Evaluate(stopped, EvalFacts{Kind: stagelabels.PRItem, Open: true}, cap6)
	if !v.Stage.Abstain || !strings.Contains(v.Stage.AbstainReason, "is stopped") {
		t.Fatalf("stopped bundle: got abstain=%v reason=%q", v.Stage.Abstain, v.Stage.AbstainReason)
	}

	v = Evaluate(evalTestBundle(t), EvalFacts{Kind: stagelabels.Item(99), Open: true}, cap6)
	if !v.Stage.Abstain || !strings.Contains(v.Stage.AbstainReason, "unknown item kind") {
		t.Fatalf("unknown kind: got abstain=%v reason=%q", v.Stage.Abstain, v.Stage.AbstainReason)
	}
}
