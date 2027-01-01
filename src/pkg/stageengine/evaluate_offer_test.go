package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

func actionableIssueFacts() EvalFacts {
	return EvalFacts{
		Kind:  stagelabels.IssueItem,
		Open:  true,
		Issue: &EvalIssueFacts{Bucket: BucketActionable},
	}
}

func TestWorkerOfferOf_ActionableIssueGoesToContributor(t *testing.T) {
	bundle := evalTestBundle(t)
	v := Evaluate(bundle, actionableIssueFacts(), Cap{Level: 4})
	got := WorkerOfferOf(bundle, stagelabels.IssueItem, v)
	if !got.ToContributor() || got.Workflow {
		t.Fatalf("WorkerOfferOf = %+v, want offered to a contributor", got)
	}
}

func TestWorkerOfferOf_LowLevelOffersNobody(t *testing.T) {
	bundle := evalTestBundle(t)
	v := Evaluate(bundle, actionableIssueFacts(), Cap{Level: 2})
	got := WorkerOfferOf(bundle, stagelabels.IssueItem, v)
	if !got.Known || got.Offered || got.ToContributor() || got.Reason == "" {
		t.Fatalf("WorkerOfferOf at L2 = %+v, want known, offered to nobody, with a reason", got)
	}
}

func TestWorkerOfferOf_ClaimedIssueOffersNobody(t *testing.T) {
	bundle := evalTestBundle(t)
	f := actionableIssueFacts()
	f.Issue.Bucket, f.Issue.Claimed = BucketClaimed, true
	got := WorkerOfferOf(bundle, stagelabels.IssueItem, Evaluate(bundle, f, Cap{Level: 4}))
	if !got.Known || got.Offered {
		t.Fatalf("WorkerOfferOf claimed = %+v, want offered to nobody", got)
	}
}

func TestWorkerOfferOf_WorkflowAgentTakesItsState(t *testing.T) {
	bundle := evalTestBundle(t)
	bundle.BuiltIn = false
	state := bundle.StateOfNumber[stagelabels.Actionable.Number()]
	bundle.Dispatch = map[string]workflowmodel.DispatchTarget{
		state: {Profile: "drafter", State: state, Kinds: []workflowmodel.ItemKind{workflowmodel.KindIssue}},
	}
	v := Evaluate(bundle, actionableIssueFacts(), Cap{Level: 4})
	got := WorkerOfferOf(bundle, stagelabels.IssueItem, v)
	if !got.Known || !got.Offered || !got.Workflow || got.Worker != "drafter" || got.ToContributor() {
		t.Fatalf("WorkerOfferOf = %+v, want handed to the workflow's drafter", got)
	}

	// A target for pull requests only does not take an issue.
	bundle.Dispatch[state] = workflowmodel.DispatchTarget{Profile: "drafter", State: state, Kinds: []workflowmodel.ItemKind{workflowmodel.KindPR}}
	if got := WorkerOfferOf(bundle, stagelabels.IssueItem, v); !got.ToContributor() {
		t.Fatalf("WorkerOfferOf with a PR-only target = %+v, want offered to a contributor", got)
	}
}

func TestWorkerOfferOf_BuiltInBundleNeverDispatches(t *testing.T) {
	bundle := evalTestBundle(t)
	state := bundle.StateOfNumber[stagelabels.Actionable.Number()]
	bundle.Dispatch = map[string]workflowmodel.DispatchTarget{state: {Profile: "drafter", State: state}}
	v := Evaluate(bundle, actionableIssueFacts(), Cap{Level: 4})
	v.Stage.State = state
	if got := WorkerOfferOf(bundle, stagelabels.IssueItem, v); !got.ToContributor() {
		t.Fatalf("WorkerOfferOf on a built-in bundle = %+v, want offered to a contributor", got)
	}
}

func TestWorkerOfferOf_AbstainIsUnknown(t *testing.T) {
	got := WorkerOfferOf(nil, stagelabels.IssueItem, Evaluate(nil, actionableIssueFacts(), Cap{Level: 4}))
	if got.Known || got.Offered || got.Reason == "" {
		t.Fatalf("WorkerOfferOf abstain = %+v, want unknown with the abstain reason", got)
	}
}

func TestWorkerOfferOf_HeldItemOffersNobodyEvenWhenDispatched(t *testing.T) {
	bundle := evalTestBundle(t)
	bundle.BuiltIn = false
	state := bundle.StateOfNumber[stagelabels.Actionable.Number()]
	bundle.Dispatch = map[string]workflowmodel.DispatchTarget{state: {Profile: "drafter", State: state}}
	v := Evaluate(bundle, actionableIssueFacts(), Cap{Level: 4})
	v.Hold = &EvalHold{By: "person", Reason: "held: hold"}
	got := WorkerOfferOf(bundle, stagelabels.IssueItem, v)
	if !got.Known || got.Offered || got.Reason != "held: hold" {
		t.Fatalf("WorkerOfferOf held = %+v, want offered to nobody for the hold", got)
	}
}
