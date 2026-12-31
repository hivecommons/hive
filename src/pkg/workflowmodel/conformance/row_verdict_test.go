package conformance

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// TestRowVerdictGolden pins the evaluator's presentation separately from the
// existing stage and workflow transcripts. Every shipped workflow runs the
// same scenarios so it cannot silently drop a human ask or reorder its buttons.
func TestRowVerdictGolden(t *testing.T) {
	// The scenarios/ and top-level golden slots are reserved for per-workflow
	// transcripts (each file must be named after a shipped workflow); this
	// golden spans every workflow, so it lives in its own rows/ slot.
	const path = "testdata/rows/row-verdicts.golden"
	update := os.Getenv(updateGoldenEnv) != ""
	var want string
	if !update {
		golden, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (set %s=1 to write it): %v", path, updateGoldenEnv, err)
		}
		want = string(golden)
	}

	readyPR := stageengine.EvalPRFacts{
		Checks: stageengine.ChecksPassed, Approved: stageengine.TriYes,
		Conflicting: stageengine.TriNo, Mergeable: stageengine.TriYes,
	}
	unreviewedPR := readyPR
	unreviewedPR.Approved = stageengine.TriUnknown

	ready := stageengine.EvalFacts{Kind: stagelabels.PRItem, Open: true, PR: &readyPR}
	sentinel := ready
	sentinel.SentinelFlag = true

	hive := stageengine.Opener{Class: stageengine.OpenerHive, Agent: "quality", Trusted: true}
	contributor := stageengine.Opener{Class: stageengine.OpenerContributor}
	person := stageengine.Opener{Class: stageengine.OpenerPerson, Trusted: true}
	scenarios := []struct {
		name   string
		level  int
		opener stageengine.Opener
		facts  stageengine.EvalFacts
	}{
		{name: "triage", level: 6, opener: contributor, facts: stageengine.EvalFacts{
			Kind: stagelabels.IssueItem, Open: true, Issue: &stageengine.EvalIssueFacts{TriagePending: true},
		}},
		{name: "pick a direction", level: 6, opener: person, facts: stageengine.EvalFacts{
			Kind: stagelabels.IssueItem, Open: true, Issue: &stageengine.EvalIssueFacts{},
			DecisionRequested: true, DecisionQuestion: "Which direction should the hive take?",
		}},
		{name: "work in progress", level: 6, opener: person, facts: stageengine.EvalFacts{
			Kind: stagelabels.IssueItem, Open: true, Issue: &stageengine.EvalIssueFacts{Claimed: true, PRStarted: true},
		}},
		{name: "review pending", level: 6, opener: contributor, facts: stageengine.EvalFacts{
			Kind: stagelabels.PRItem, Open: true, PR: &unreviewedPR,
		}},
		{name: "sentinel", level: 6, opener: hive, facts: sentinel},
		{name: "untrusted opener", level: 6, opener: contributor, facts: ready},
		{name: "repository cap", level: 5, opener: hive, facts: ready},
		{name: "automatic merge", level: 6, opener: hive, facts: ready},
	}

	for name, model := range registered(t) {
		t.Run(name, func(t *testing.T) {
			profile, _, err := workflowmodel.Compile(model)
			if err != nil {
				t.Fatal(err)
			}
			var got strings.Builder
			for _, scenario := range scenarios {
				cap := stageengine.Cap{
					Level: scenario.level, Opener: scenario.opener,
					RepoAutoMergeKnown: true, RepoAutoMerge: true,
				}
				// A workflow can omit a lifecycle stage. The evaluator's
				// row presentation is independent of that stage mapping.
				v := stageengine.Evaluate(profile, scenario.facts, cap)
				opener := string(scenario.opener.Class)
				if scenario.opener.Agent != "" {
					opener += "/" + scenario.opener.Agent
				}
				buttons := "none"
				if v.Ask != nil && len(v.Ask.Buttons) > 0 {
					buttons = strings.Join(v.Ask.Buttons, ", ")
				}
				fmt.Fprintf(&got, "%s (L%d, %s): %s | buttons %s\n",
					scenario.name, scenario.level, opener, verdictLine(v), buttons)
			}
			assertNoGitHubOnlyTokens(t, "row verdicts", got.String())
			// In update mode, use the first workflow's rows as the candidate
			// and require every remaining workflow to agree before writing.
			if update && want == "" {
				want = got.String()
			}
			if got.String() != want {
				t.Errorf("row verdicts differ from expected rows for %s\ngot:\n%swant:\n%s", path, got.String(), want)
			}
		})
	}

	if update && !t.Failed() {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
