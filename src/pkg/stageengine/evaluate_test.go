package stageengine

import (
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/claims"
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

func TestEvaluateFakeNonGitHubAdapterMatchesGitHubAdapter(t *testing.T) {
	b := evalTestBundle(t)

	// Scenario 1: Hive's own PR with failing commit status on a non-GitHub forge
	// (token identity, commit statuses only, no merge queue).
	ngFacts, ngCap := EvalFactsFromNonGitHubAdapter(NonGitHubForgeInput{
		TokenUser:      "hive-bot-token",
		AuthorLogin:    "hive-bot-token",
		AuthorTrusted:  true,
		Open:           true,
		TargetBranch:   "main",
		HeadCommit:     "abc123",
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
		TargetBranch:   "main",
		HeadCommit:     "def456",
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
