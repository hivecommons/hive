package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// These tests answer the two questions somebody asks before changing a
// workflow on a shared hive: does it leave hive-default alone, and does it
// apply only to the repositories bound to it. They run the real binding
// lookup (stageEngineWorkflowFor), the real store and the real reconciler;
// only the label writer is a recorder.

const (
	isolationOrg = "acme"
	// isolationWorkflow is a test fixture, not a shipped workflow.
	isolationWorkflow    = "isolation-fixture"
	isolationVersion     = "1"
	isolationDefaultRepo = "on-default"
	isolationForkRepo    = "on-fork"
	isolationItem        = 7
)

// isolationFork copies hive-default the way the dashboard's Duplicate does:
// a new name, version and provenance, and a lineage block naming the copy's
// source (#28760). The tool strings mirror the dashboard's duplicate route
// (api_workflows_lineage.go); hive-default carries no block of its own yet
// (#28654), so there is nothing to inherit beyond the fork itself.
func isolationFork(t *testing.T, st *wfstore.Store, name string) *workflowmodel.Model {
	t.Helper()
	m, _, err := st.Get(hivedefault.Name, hivedefault.Version)
	if err != nil {
		t.Fatal(err)
	}
	m.Metadata.Name = name
	m.Spec.Meta.Version = isolationVersion
	m.Spec.Meta.Provenance = workflowmodel.ProvenanceLocal
	lineage := workflowmodel.Lineage{}
	if m.Metadata.Lineage != nil {
		lineage = *m.Metadata.Lineage
	}
	lineage.ForkedFrom = &workflowmodel.LineageFork{Name: hivedefault.Name, Version: hivedefault.Version}
	lineage.Made = &workflowmodel.LineageMade{How: workflowmodel.LineageHowForked, Tool: "workflow-duplicate", Version: "1"}
	lineage.EditedSince = false
	m.Metadata.Lineage = &lineage
	return m
}

func isolationSave(t *testing.T, st *wfstore.Store, m *workflowmodel.Model) wfstore.Entry {
	t.Helper()
	e, err := st.Save(m, "test", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func isolationState(t *testing.T, m *workflowmodel.Model, stage stagelabels.Stage) *workflowmodel.State {
	t.Helper()
	s := m.FindState(hivedefault.StateID(stage))
	if s == nil {
		t.Fatalf("no state for %s", stage)
	}
	return s
}

// isolationWriter records the stage labels each item would end up with.
type isolationWriter struct{ labels map[string]string }

func (w *isolationWriter) Apply(_ context.Context, ref stageengine.Ref, hint []string, want stagelabels.Desired) (stagelabels.Outcome, error) {
	add, remove := stagelabels.Plan(hint, want)
	w.labels[ref.Key()] = fmt.Sprintf("+%s -%s", strings.Join(add, ","), strings.Join(remove, ","))
	return stagelabels.Outcome{Stage: want.Stage, Added: add, Removed: remove}, nil
}

// isolationFacts is one event as every repository sees it: the same pull
// request in the same condition.
func isolationFacts() map[string]stageengine.Facts {
	base := stageengine.Facts{Open: true, Author: stageengine.AuthorFacts{Login: "someone", Role: stagelabels.RoleTrusted}}
	pr := func(checks, verdict string) stageengine.Facts {
		f := base
		f.Ref.Kind = stagelabels.PRItem
		f.PR = &stageengine.PRFacts{HeadSHA: "abc123", Checks: stageengine.ParseChecks(checks), Review: stageengine.ReviewFacts{State: stageengine.ParseReview(verdict)}}
		f.PR.Lanes = []stageengine.LaneFact{stageengine.SimulatedLane(f)}
		return f
	}
	issue := base
	issue.Ref.Kind = stagelabels.IssueItem
	issue.Issue = &stageengine.IssueFacts{Bucket: stageengine.BucketActionable}
	moving := issue
	moving.Labels = []string{stagelabels.Actionable.Label(), stagelabels.StalledLabel}
	return map[string]stageengine.Facts{
		"pr checks pending":     pr("pending", "pending"),
		"pr waiting for review": pr("green", "pending"),
		"pr approved and green": pr("green", "approved"),
		"pr approved but red":   pr("red", "approved"),
		"issue open":            issue,
		"issue moves again":     moving,
	}
}

// isolationRun reconciles every event in isolationFacts for repo and returns
// what happened to it: the stage, the reason and the label write.
func isolationRun(t *testing.T, workflowFor func(owner, repo string) *workflowmodel.Profile, repos ...string) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, repo := range repos {
		out[repo] = map[string]string{}
	}
	for event, f := range isolationFacts() {
		w := &isolationWriter{labels: map[string]string{}}
		r := stageengine.New(stageengine.Options{
			Mode: stageengine.ModeEnforce, Store: stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil),
			Writer: w, WorkflowFor: workflowFor, Logger: discardLogger(),
			Now: func() time.Time { return time.Unix(0, 0) },
		})
		for _, repo := range repos {
			f.Ref.Owner, f.Ref.Repo, f.Ref.Number = isolationOrg, repo, isolationItem
			tr, err := r.Reconcile(context.Background(), f)
			if err != nil {
				t.Fatalf("%s in %s: %v", event, repo, err)
			}
			out[repo][event] = fmt.Sprintf("%s | %s | %s", tr.To, tr.Reason, w.labels[f.Ref.Key()])
		}
	}
	return out
}

func isolationConfig(t *testing.T, bindings map[string]string) *config.Config {
	t.Helper()
	cfg := &config.Config{Project: config.ProjectConfig{Org: isolationOrg}}
	cfg.Workflow.Enabled = true
	for repo, name := range bindings {
		if _, err := cfg.SetWorkflowBinding(repo, name, isolationVersion); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

// isolationSnapshot is a workflow's stored model and compiled profile, plus
// what it does to every event, as bytes.
func isolationSnapshot(t *testing.T, st *wfstore.Store, name, repo string) string {
	t.Helper()
	m, _, err := st.Get(name, isolationVersion)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.Profile(name, isolationVersion)
	if err != nil {
		t.Fatal(err)
	}
	cfg := isolationConfig(t, map[string]string{isolationForkRepo: isolationWorkflow})
	b, err := json.Marshal([]any{m, p, isolationRun(t, stageEngineWorkflowFor(cfg, st, discardLogger()), repo)[repo]})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// isolationEdits are the kinds of things somebody changes in a workflow of
// their own. The values are fixtures.
var isolationEdits = map[string]func(t *testing.T, m *workflowmodel.Model){
	"state name": func(t *testing.T, m *workflowmodel.Model) {
		isolationState(t, m, stagelabels.ReviewPending).Label = "Fixture review"
	},
	"column name": func(_ *testing.T, m *workflowmodel.Model) { m.Spec.Columns[0].Label = "Fixture inbox" },
	"gate": func(_ *testing.T, m *workflowmodel.Model) {
		m.Spec.Gates[0].ReleasedBy = hivedefault.RoleAuthor
	},
	"merge rule": func(t *testing.T, m *workflowmodel.Model) {
		for i := range m.Spec.Gates {
			if m.Spec.Gates[i].ID == hivedefault.GateMaintainerApprove {
				m.Spec.Gates[i].MinApprovals = 2
				m.Spec.Gates[i].Conditions = nil
				return
			}
		}
		t.Fatal("no merge gate")
	},
	"human reply": func(t *testing.T, m *workflowmodel.Model) {
		s := isolationState(t, m, stagelabels.NeedsDecision)
		s.Lifecycle.Replies = []string{"fixture approve"}
	},
	"agent prompt": func(_ *testing.T, m *workflowmodel.Model) {
		a := &m.Spec.Agents[0]
		a.Dispatch = &workflowmodel.AgentDispatch{States: a.States[:1], Instructions: "Fixture instructions."}
	},
	"agent role": func(_ *testing.T, m *workflowmodel.Model) { m.Spec.Agents[0].Profile = "fixture-agent" },
	"label": func(_ *testing.T, m *workflowmodel.Model) {
		m.Spec.Labels.Entries = append(m.Spec.Labels.Entries, workflowmodel.LabelEntry{Name: "fixture/reviewing", State: hivedefault.StateID(stagelabels.ReviewPending)})
	},
	"derivation": func(t *testing.T, m *workflowmodel.Model) { isolationHumanMerges(m) },
}

// isolationHumanMerges makes the workflow send every approved, green pull
// request to a person, where hive-default may queue it itself.
func isolationHumanMerges(m *workflowmodel.Model) {
	m.Spec.Derivation = workflowmodel.Derivation{Mode: workflowmodel.DerivationRules, Rules: []workflowmodel.Rule{{
		ID: "fixture-human-merge", Kind: workflowmodel.KindPR, State: hivedefault.StateID(stagelabels.ReadyForHumanMerge),
		When: []workflowmodel.Predicate{
			{Fact: "pr.checks", Op: workflowmodel.OpIs, Value: "green"},
			{Fact: "pr.review", Op: workflowmodel.OpIs, Value: "approved"},
		},
	}}}
	// Rules mode hands states to agents by convention; this fixture tests
	// derivation only.
	m.Spec.Agents = nil
}

// Editing one workflow leaves hive-default byte for byte as it was: its
// model, its compiled profile and what it does to every event.
func TestEditingAWorkflowLeavesHiveDefaultUnchanged(t *testing.T) {
	for name, edit := range isolationEdits {
		t.Run(name, func(t *testing.T) {
			st := wfstore.Open(t.TempDir())
			isolationSave(t, st, isolationFork(t, st, isolationWorkflow))
			before := isolationSnapshot(t, st, hivedefault.Name, isolationDefaultRepo)
			forkBefore, err := st.Profile(isolationWorkflow, isolationVersion)
			if err != nil {
				t.Fatal(err)
			}

			m := isolationFork(t, st, isolationWorkflow)
			edit(t, m)
			if e := isolationSave(t, st, m); !e.Compiled {
				t.Fatalf("fixture edit does not compile: %+v", e.Diagnostics)
			}
			forkAfter, err := st.Profile(isolationWorkflow, isolationVersion)
			if err != nil {
				t.Fatal(err)
			}
			if forkAfter.Hash == forkBefore.Hash {
				t.Fatal("the edit did not change the workflow it was made to")
			}
			if after := isolationSnapshot(t, st, hivedefault.Name, isolationDefaultRepo); after != before {
				t.Fatalf("hive-default changed\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// The other way round: whatever is done to a copy of hive-default's model in
// this process, a workflow already saved from it stays as saved.
func TestEditingHiveDefaultLeavesASavedWorkflowUnchanged(t *testing.T) {
	for name, edit := range isolationEdits {
		t.Run(name, func(t *testing.T) {
			st := wfstore.Open(t.TempDir())
			isolationSave(t, st, isolationFork(t, st, isolationWorkflow))
			before := isolationSnapshot(t, st, isolationWorkflow, isolationForkRepo)
			edited := hivedefault.Generate()
			edit(t, edited)
			if _, _, err := workflowmodel.Compile(edited); err != nil {
				t.Fatal(err)
			}
			if after := isolationSnapshot(t, st, isolationWorkflow, isolationForkRepo); after != before {
				t.Fatalf("%s changed\nbefore %s\nafter  %s", isolationWorkflow, before, after)
			}
		})
	}
}

// Two repositories on one hive, one engine and one stage store: the same
// event takes each to its own workflow's next step, and the hive-default
// repository does exactly what it does on a hive with no other workflow.
func TestSameEventFollowsEachRepositorysOwnWorkflow(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	m := isolationFork(t, st, isolationWorkflow)
	isolationHumanMerges(m)
	// A spelling of its own on the label shows whose rule wrote it.
	isolationState(t, m, stagelabels.ReadyForHumanMerge).Lifecycle.StageLabel = "stage/090-fixture-merge"
	isolationSave(t, st, m)

	alone := isolationRun(t, nil, isolationDefaultRepo)[isolationDefaultRepo]
	cfg := isolationConfig(t, map[string]string{isolationForkRepo: isolationWorkflow})
	lookup := stageEngineWorkflowFor(cfg, st, discardLogger())
	// Both orders: whichever repository reconciles first must not matter.
	for _, order := range [][]string{{isolationDefaultRepo, isolationForkRepo}, {isolationForkRepo, isolationDefaultRepo}} {
		got := isolationRun(t, lookup, order...)
		if !reflect.DeepEqual(got[isolationDefaultRepo], alone) {
			t.Fatalf("order %v: hive-default repository\n got %v\nwant %v", order, got[isolationDefaultRepo], alone)
		}
		const event = "pr approved and green"
		if fork := got[isolationForkRepo][event]; !strings.Contains(fork, "stage/090-fixture-merge") || fork == alone[event] {
			t.Fatalf("order %v: %s on the workflow's repository = %q, on hive-default %q", order, event, fork, alone[event])
		}
	}
}

// A workflow that does not compile, or is gone, changes nothing for a
// repository on hive-default.
func TestBrokenWorkflowDoesNotReachHiveDefault(t *testing.T) {
	st := wfstore.Open(t.TempDir())
	m := isolationFork(t, st, isolationWorkflow)
	m.Spec.Agents[0].States = []string{"no-such-state"}
	if e := isolationSave(t, st, m); e.Compiled {
		t.Fatal("the fixture must not compile")
	}
	alone := isolationRun(t, nil, isolationDefaultRepo)[isolationDefaultRepo]
	for _, bound := range []string{isolationWorkflow, "never-saved"} {
		cfg := isolationConfig(t, map[string]string{isolationForkRepo: bound})
		got := isolationRun(t, stageEngineWorkflowFor(cfg, st, discardLogger()), isolationForkRepo, isolationDefaultRepo)
		if !reflect.DeepEqual(got[isolationDefaultRepo], alone) {
			t.Fatalf("%s: hive-default repository\n got %v\nwant %v", bound, got[isolationDefaultRepo], alone)
		}
	}
	if _, err := st.Profile(hivedefault.Name, hivedefault.Version); err != nil {
		t.Fatal(err)
	}
}
