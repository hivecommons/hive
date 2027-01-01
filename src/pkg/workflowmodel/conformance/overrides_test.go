package conformance

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

func TestShippedWorkflowsWithStageOverrides(t *testing.T) {
	const customLabel = "stage/200-workflow-follow-up"
	for name, shipped := range registered(t) {
		t.Run(name, func(t *testing.T) {
			model := *shipped
			model.Spec.Engine = workflowmodel.CurrentEngineContract
			model.Spec.States = append(append([]workflowmodel.State(nil), shipped.Spec.States...),
				workflowmodel.State{
					ID: "conformance-follow-up", Label: "Follow-up", Owner: shipped.Spec.States[0].Owner,
					Type: workflowmodel.StateFinal,
					Lifecycle: workflowmodel.StateLifecycle{
						Number: 200, StageLabel: customLabel,
						Kinds: []workflowmodel.ItemKind{workflowmodel.KindIssue, workflowmodel.KindPR},
					},
				})
			model.Spec.Columns = append(append([]workflowmodel.Column(nil), shipped.Spec.Columns...),
				workflowmodel.Column{
					ID: "conformance-follow-up", Label: "Follow-up", Terminal: true,
					States: []string{"conformance-follow-up"},
				})
			model.Spec.Derivation = workflowmodel.Derivation{
				Mode: workflowmodel.DerivationOverrides,
				Rules: []workflowmodel.Rule{
					{
						ID: "follow-up", Kind: workflowmodel.KindIssue, State: "conformance-follow-up",
						When: []workflowmodel.Predicate{{Fact: "labels", Op: workflowmodel.OpHas, Value: "needs-follow-up"}},
					},
					{
						ID: "merged-follow-up", Kind: workflowmodel.KindPR, State: "conformance-follow-up",
						When: []workflowmodel.Predicate{{Fact: "merged", Op: workflowmodel.OpTrue}},
					},
				},
			}
			profile, _, err := workflowmodel.Compile(&model)
			if err != nil {
				t.Fatal(err)
			}
			deriver := stageengine.DeriveFromModel(profile, stagelabels.IssueItem)
			for _, level := range []int{2, 6} {
				t.Run(fmt.Sprintf("L%d/scanner", level), func(t *testing.T) {
					facts := stageengine.Facts{
						Ref: stageengine.Ref{Kind: stagelabels.IssueItem}, Open: true,
						Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
						Author: stageengine.AuthorFacts{SelfAuthored: true, Role: stagelabels.RoleTrusted},
					}
					f, cap := stageengine.EvalFactsFromEngine(facts, level, nil)
					cap.Opener.Agent = "scanner"
					fallback := stageengine.Evaluate(profile, f, cap)
					if fallback.Row.Stage != stagelabels.Actionable.String() {
						t.Fatalf("unmatched issue did not use built-in actionable rule: %+v", fallback)
					}
					wantAction := stageengine.ActionHandToWorker
					if level < 3 {
						wantAction = stageengine.ActionWait
					}
					if fallback.Next.Kind != wantAction {
						t.Fatalf("L%d scanner action = %v, want %v", level, fallback.Next.Kind, wantAction)
					}
					f.Labels = []string{"needs-follow-up"}
					matched := stageengine.Evaluate(profile, f, cap)
					if matched.Stage.Label != customLabel || matched.Stage.State != "conformance-follow-up" ||
						matched.Stage.Stage.Number() != 200 || matched.Next != fallback.Next {
						t.Fatalf("override did not replace the actionable stage while preserving the cap: %+v", matched)
					}

					facts.Labels = f.Labels
					decision, trace := stageengine.Explain(profile, stagelabels.IssueItem, facts)
					add, remove := stagelabels.Plan([]string{stagelabels.Actionable.Label()}, decision.Desired())
					if written := decision.Label(); written != customLabel ||
						!slices.Contains(add, customLabel) || !slices.Contains(remove, stagelabels.Actionable.Label()) ||
						stagelabels.Current([]string{written}) != decision.Stage ||
						len(trace) != 2 || !trace[0].Matched {
						t.Fatalf("declared stage did not round-trip through the label and trace: %+v %+v", decision, trace)
					}
					merged := stageengine.Evaluate(profile, stageengine.EvalFacts{
						Kind: stagelabels.PRItem, Merged: true,
					}, cap)
					if merged.Stage.Label != customLabel || !merged.Stage.Terminal || merged.Next.Kind != stageengine.ActionDone {
						t.Fatalf("post-merge stage did not preserve the completed action: %+v", merged)
					}

					facts.Labels = nil
					unmatched, trace := stageengine.Explain(profile, stagelabels.IssueItem, facts)
					if unmatched.Label() == customLabel || len(trace) != 3 || !trace[2].Builtin {
						t.Fatalf("unmatched live rule did not fall back: %+v %+v", unmatched, trace)
					}
					facts.Labels = f.Labels
					// A held issue reaches the deriver with the hold in both
					// shapes the fact corpus carries it: Park.Holds (the raw
					// decision-class labels) and Issue.HoldLabel (the family
					// the enumeration resolves). The builtin derivation
					// excludes it and canOverrideStage keeps the override off.
					facts.Park.Holds = []string{"hold"}
					facts.Issue.HoldLabel = "hold"
					if held := deriver.Derive(facts); held.Stage != stagelabels.Excluded {
						t.Fatalf("override displaced a hold: %+v", held)
					}
				})
			}
		})
	}
}
