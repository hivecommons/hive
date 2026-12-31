package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

// TestForgePRStageCompareWithEvaluate compares forgePRStage (Forgejo-only
// change-request stage function, src/cmd/hive/forge_issue_stages.go:375)
// against stageengine.Evaluate, including the AppAuthored-empty case on
// Forgejo where a red PR of the hive's own is staged as 071-author-update
// instead of 070-fixing.
func TestForgePRStageCompareWithEvaluate(t *testing.T) {
	bundle := hivedefault.Model()
	capHive := stageengine.Cap{Level: 6, Opener: stageengine.Opener{Class: stageengine.OpenerHive, Trusted: true}}
	capPerson := stageengine.Cap{Level: 6, Opener: stageengine.Opener{Class: stageengine.OpenerPerson, Trusted: true}}

	cases := []struct {
		name      string
		eligible  bool
		verdict   string
		ciState   string
		fixing    stagelabels.Stage
		evalFacts stageengine.EvalFacts
		evalCap   stageengine.Cap
		wantSame  bool
	}{
		{
			name:     "merge eligible -> 100-merge-queue vs 080/095",
			eligible: true,
			verdict:  forgePRVerdictAdmitted,
			ciState:  "success",
			fixing:   stagelabels.Fixing,
			evalFacts: stageengine.EvalFacts{
				Kind: stagelabels.PRItem,
				Open: true,
				PR: &stageengine.EvalPRFacts{
					Checks:      stageengine.ChecksPassed,
					Approved:    stageengine.TriYes,
					Conflicting: stageengine.TriNo,
					Mergeable:   stageengine.TriYes,
					MergeQueued: true,
				},
			},
			evalCap:  capHive,
			wantSame: true,
		},
		{
			name:     "admitted + green -> 080-awaiting-merge-admission",
			eligible: false,
			verdict:  forgePRVerdictAdmitted,
			ciState:  "success",
			fixing:   stagelabels.Fixing,
			evalFacts: stageengine.EvalFacts{
				Kind: stagelabels.PRItem,
				Open: true,
				PR: &stageengine.EvalPRFacts{
					Checks:      stageengine.ChecksPassed,
					Approved:    stageengine.TriYes,
					Conflicting: stageengine.TriNo,
					Mergeable:   stageengine.TriYes,
				},
			},
			evalCap:  capHive,
			wantSame: true,
		},
		{
			name:     "Forgejo AppAuthored empty bug: red hive PR staged as 071 instead of 070",
			eligible: false,
			verdict:  "",
			ciState:  "failure",
			fixing:   stagelabels.AuthorUpdate, // Forgejo leaves AppAuthored empty
			evalFacts: stageengine.EvalFacts{
				Kind: stagelabels.PRItem,
				Open: true,
				PR: &stageengine.EvalPRFacts{
					Checks:      stageengine.ChecksFailed,
					Approved:    stageengine.TriUnknown,
					Conflicting: stageengine.TriNo,
					Mergeable:   stageengine.TriYes,
				},
			},
			evalCap:  capHive,
			wantSame: false, // forgePRStage=071, Evaluate=070
		},
		{
			name:     "red person PR -> 071-author-update",
			eligible: false,
			verdict:  "",
			ciState:  "failure",
			fixing:   stagelabels.AuthorUpdate,
			evalFacts: stageengine.EvalFacts{
				Kind: stagelabels.PRItem,
				Open: true,
				PR: &stageengine.EvalPRFacts{
					Checks:      stageengine.ChecksFailed,
					Approved:    stageengine.TriUnknown,
					Conflicting: stageengine.TriNo,
					Mergeable:   stageengine.TriYes,
				},
			},
			evalCap:  capPerson,
			wantSame: true,
		},
		{
			name:     "pending review -> 050-review-pending",
			eligible: false,
			verdict:  "",
			ciState:  "success",
			fixing:   stagelabels.Fixing,
			evalFacts: stageengine.EvalFacts{
				Kind: stagelabels.PRItem,
				Open: true,
				PR: &stageengine.EvalPRFacts{
					Checks:      stageengine.ChecksPassed,
					Approved:    stageengine.TriUnknown,
					Conflicting: stageengine.TriNo,
					Mergeable:   stageengine.TriYes,
				},
			},
			evalCap:  capHive,
			wantSame: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotForge := forgePRStage(tc.eligible, tc.verdict, tc.ciState, tc.fixing)
			gotEval := stageengine.Evaluate(bundle, tc.evalFacts, tc.evalCap)
			same := gotForge == gotEval.Stage.Stage
			if same != tc.wantSame {
				t.Fatalf("forgePRStage=%s vs Evaluate=%s (wantSame=%v)", gotForge, gotEval.Stage.Stage, tc.wantSame)
			}
		})
	}
}
