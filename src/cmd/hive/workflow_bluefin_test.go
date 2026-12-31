package main

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

const (
	bluefinName = "bluefin-default"
	bluefinPath = "../../examples/workflows/bluefin-default/1.json"
)

// bluefinDefault is the shipped file, or, with HIVE_UPDATE_GOLDEN=1, a fresh
// copy of hive-default made the way the dashboard's Duplicate makes one.
func bluefinDefault(t *testing.T, st *wfstore.Store) *workflowmodel.Model {
	t.Helper()
	if os.Getenv("HIVE_UPDATE_GOLDEN") != "" {
		m := isolationFork(t, st, bluefinName)
		m.Spec.Meta.Description += " (copy of hive-default@1)"
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bluefinPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(bluefinPath)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m workflowmodel.Model
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return &m
}

// bluefin-default starts as hive-default under its own name: nothing but the
// name and what the file says about itself differs. What it says about
// itself is the copy's record (#28760, #28642): a lineage block naming
// hive-default as its source — the fixture predates hive-default's own
// assumptions (#28654), so it inherits none; a duplicate made now inherits
// them — and the description's "(copy of hive-default@1)".
func TestBluefinDefaultStartsAsHiveDefault(t *testing.T) {
	m := bluefinDefault(t, wfstore.Open(t.TempDir()))
	want := hivedefault.Generate()
	want.Metadata.Name = bluefinName
	want.Spec.Meta.Provenance, want.Spec.Meta.Description = m.Spec.Meta.Provenance, m.Spec.Meta.Description
	want.Metadata.Lineage = &workflowmodel.Lineage{
		ForkedFrom: &workflowmodel.LineageFork{Name: hivedefault.Name, Version: hivedefault.Version},
		Made:       &workflowmodel.LineageMade{How: workflowmodel.LineageHowForked, Tool: "workflow-duplicate", Version: "1"},
	}
	if !reflect.DeepEqual(want, m) {
		t.Fatalf("bluefin-default differs from hive-default: %s", workflowmodel.Diff(want, m).Summary)
	}
}

// A repository bound to an unedited copy of hive-default behaves as one on
// hive-default: same stages and labels, same items offered to the hive's own
// agents, no comment verb of its own.
func TestUneditedCopyBehavesAsHiveDefault(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	isolationSave(t, st, bluefinDefault(t, st))
	cfg := isolationConfig(t, map[string]string{isolationForkRepo: bluefinName})
	lookup := stageEngineWorkflowFor(cfg, st, discardLogger())

	got := isolationRun(t, lookup, isolationForkRepo, isolationDefaultRepo)
	if !reflect.DeepEqual(got[isolationForkRepo], got[isolationDefaultRepo]) {
		t.Errorf("stages and labels\n copy         %v\n hive-default %v", got[isolationForkRepo], got[isolationDefaultRepo])
	}

	client := github.NewClient("", isolationOrg, []string{isolationForkRepo, isolationDefaultRepo}, discardLogger(), "")
	client.SetStageWorkflowFor(lookup)
	for _, stage := range []stagelabels.Stage{stagelabels.Actionable, stagelabels.TriageNeeded, stagelabels.Claimed} {
		offered := &github.ActionableResult{Issues: github.IssueResultFromItems([]github.Issue{
			{Repo: isolationForkRepo, Number: isolationItem, Labels: []string{stage.Label()}},
			{Repo: isolationDefaultRepo, Number: isolationItem, Labels: []string{stage.Label()}},
		})}
		if _, withheld := scheduler.WithholdWorkflowOwned(offered, client); withheld != 0 {
			t.Errorf("%s: %d issue(s) taken from the hive's own agents", stage, withheld)
		}
	}
	profile, err := st.Profile(bluefinName, isolationVersion)
	if err != nil {
		t.Fatal(err)
	}
	if verbs := github.WorkflowCommandsFor(profile, github.WorkflowDispatch{}, []string{stagelabels.IssueNeedsDecision.Label()}); len(verbs) != 0 {
		t.Errorf("comment verbs hive-default does not have: %+v", verbs)
	}
}

// What a copy of hive-default declares for itself takes effect on its own
// repositories, and hive-default's keep theirs. The values are fixtures.
func TestEditedCopyFollowsItsOwnEdits(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	m := bluefinDefault(t, st)
	const verb, agent, label = "fixture approve", "fixture-agent", "stage/050-fixture-review"
	isolationState(t, m, stagelabels.ReviewPending).Lifecycle.StageLabel = label
	decision := isolationState(t, m, stagelabels.IssueNeedsDecision)
	decision.Lifecycle.Replies = append(decision.Lifecycle.Replies, verb)
	entry := hivedefault.StateID(stagelabels.Actionable)
	m.Spec.Agents[0].Profile = agent
	m.Spec.Agents[0].Dispatch = &workflowmodel.AgentDispatch{States: []string{entry}}
	if e := isolationSave(t, st, m); !e.Compiled {
		t.Fatalf("%+v", e.Diagnostics)
	}
	cfg := isolationConfig(t, map[string]string{isolationForkRepo: bluefinName})
	lookup := stageEngineWorkflowFor(cfg, st, discardLogger())

	const event = "pr waiting for review"
	got, alone := isolationRun(t, lookup, isolationForkRepo, isolationDefaultRepo), isolationRun(t, nil, isolationDefaultRepo)
	if !strings.Contains(got[isolationForkRepo][event], label) {
		t.Errorf("the copy's stage label is not written: %s", got[isolationForkRepo][event])
	}
	if !reflect.DeepEqual(got[isolationDefaultRepo], alone[isolationDefaultRepo]) {
		t.Errorf("hive-default repository\n got %v\nwant %v", got[isolationDefaultRepo], alone[isolationDefaultRepo])
	}

	client := github.NewClient("", isolationOrg, []string{isolationForkRepo, isolationDefaultRepo}, discardLogger(), "")
	client.SetStageWorkflowFor(lookup)
	issue := github.Issue{Repo: isolationForkRepo, Number: isolationItem, Labels: []string{stagelabels.Actionable.Label()}}
	if d, ok := client.WorkflowDispatchForIssue(issue); !ok || d.Target.Profile != agent {
		t.Errorf("the copy's own dispatch = %+v %v", d, ok)
	}
	issue.Repo = isolationDefaultRepo
	if d, ok := client.WorkflowDispatchForIssue(issue); ok {
		t.Errorf("hive-default repository handed an issue to %s", d.Target.Profile)
	}
	p, err := st.Profile(bluefinName, isolationVersion)
	if err != nil {
		t.Fatal(err)
	}
	if verbs := p.RepliesForNumber(stagelabels.IssueNeedsDecision.Number()); !reflect.DeepEqual(verbs, []string{verb}) {
		t.Errorf("the copy's comment verbs = %v", verbs)
	}
}

// Every reply hive-default declares is a dashboard action, so neither it nor
// a copy ever answers one as a comment verb.
func TestHiveDefaultRepliesAreDashboardActions(t *testing.T) {
	for state, replies := range hivedefault.Profile().Replies {
		for _, r := range replies {
			if !workflowmodel.IsHiveAction(r) {
				t.Errorf("state %s: %q is not in workflowmodel's hive actions", state, r)
			}
		}
	}
}
