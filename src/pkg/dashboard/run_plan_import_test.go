package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/planning"
)

// run_plan_import_test.go covers how a Spektacular plan lands on a run epic:
// design-mode epics minted as drafts still import (#10048), a regenerated plan
// replaces the old one, and an owner reset to plan re-opens review (#10064).

func openRunPlanChildCount(store *beads.Store, epicID string) int {
	n := 0
	for _, child := range runPlanChildren(store, epicID) {
		if child.Status != beads.StatusClosed {
			n++
		}
	}
	return n
}

func TestImportRunPlanEngineSource(t *testing.T) {
	for _, engine := range []string{"", "spektacular", "second-planner"} {
		t.Run("engine="+engine, func(t *testing.T) {
			_, s, store, _ := spekHub(t)
			var names []string
			want := "spektacular"
			if engine != "" {
				names = []string{engine}
				want = engine
			}
			taskList := "1. [T1] Add helpers [agent_suitable]"
			if err := s.ImportRunPlan(spekRunKey, spekRepo, taskList, names...); err != nil {
				t.Fatal(err)
			}
			_, epic := s.findRunEpic(spekRunKey)
			if epic == nil || epic.Meta(planning.MetaSource) != want || epic.Meta(planning.MetaPlanStatus) != planning.PlanStatusDraft {
				t.Fatalf("imported epic = %+v", epic)
			}
			tree, err := planning.GetPlanTree(store, epic.ID)
			if err != nil || len(tree.Children) != 1 {
				t.Fatalf("plan tree = %+v, err = %v", tree, err)
			}
			if err := s.ImportRunPlan(spekRunKey, spekRepo, taskList, names...); err != nil {
				t.Fatalf("repeat import: %v", err)
			}
			again, err := planning.GetPlanTree(store, epic.ID)
			if err != nil || !reflect.DeepEqual(tree, again) {
				t.Fatalf("repeat import changed plan: %+v, err = %v", again, err)
			}
		})
	}
}

// TestImportRunPlanStampsHiveFiled pins hivecommons/hive#20487: the run epic
// and children the hive writes under the architect actor carry filed_by=hive.
func TestImportRunPlanStampsHiveFiled(t *testing.T) {
	_, s, store, _ := spekHub(t)
	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] Add helpers [agent_suitable]\n2. [T2] Wire helpers [agent_suitable]"); err != nil {
		t.Fatal(err)
	}
	_, epic := s.findRunEpic(spekRunKey)
	if epic == nil || !epic.IsHiveFiled() {
		t.Fatalf("run epic not stamped filed_by=hive: %+v", epic)
	}
	tree, err := planning.GetPlanTree(store, epic.ID)
	if err != nil || len(tree.Children) == 0 {
		t.Fatalf("plan tree = %+v, err = %v", tree, err)
	}
	for _, c := range tree.Children {
		child, err := store.Get(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !child.IsHiveFiled() {
			t.Fatalf("plan child %s not stamped filed_by=hive: %+v", child.ID, child.Metadata)
		}
	}
}

func TestImportRunPlanLeavesOtherPlannerAlone(t *testing.T) {
	for _, owner := range []string{"spektacular", "another-planner"} {
		for _, hasPlan := range []bool{false, true} {
			t.Run(owner+"/planned="+map[bool]string{false: "false", true: "true"}[hasPlan], func(t *testing.T) {
				_, s, store, _ := spekHub(t)
				epic, err := store.Create("Existing run", beads.TypeEpic, beads.PriorityMedium, "architect", spekRunKey)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.SetMetadata(epic.ID, planning.MetaSource, owner); err != nil {
					t.Fatal(err)
				}
				if hasPlan {
					epic, _ = store.Get(epic.ID)
					if _, err := planning.DecomposeFromOutput(store, epic, "1. [T1] Original task [agent_suitable]", planning.Options{AutoApprove: false}); err != nil {
						t.Fatal(err)
					}
				}
				before, err := json.Marshal(store.List(beads.ListFilter{}))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T2] Replacement task [agent_suitable]", "second-planner"); err != nil {
					t.Fatal(err)
				}
				after, err := json.Marshal(store.List(beads.ListFilter{}))
				if err != nil {
					t.Fatal(err)
				}
				if string(before) != string(after) {
					t.Fatalf("foreign planner's beads changed: before=%+v after=%+v", before, after)
				}
			})
		}
	}
}

func TestImportRunPlanTagsReusedEpic(t *testing.T) {
	_, s, store, _ := spekHub(t)
	epic, err := store.Create("Bound run", beads.TypeEpic, beads.PriorityMedium, "architect", spekRunKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] Add helpers [agent_suitable]", "second-planner"); err != nil {
		t.Fatal(err)
	}
	_, got := s.findRunEpic(spekRunKey)
	if got == nil || got.ID != epic.ID || got.Meta(planning.MetaSource) != "second-planner" || got.Meta(planning.MetaPlanStatus) != planning.PlanStatusDraft {
		t.Fatalf("reused epic = %+v", got)
	}
}

func TestImportRunPlanRejectsInvalidEngineNames(t *testing.T) {
	for _, names := range [][]string{{""}, {" "}, {"one", "two"}} {
		_, s, store, _ := spekHub(t)
		if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] Add helpers [agent_suitable]", names...); err == nil {
			t.Fatalf("accepted engine names %q", names)
		}
		if got := store.List(beads.ListFilter{}); len(got) != 0 {
			t.Fatalf("invalid engine names created beads: %+v", got)
		}
	}
}

func TestImportRunPlanIntoDesignModeEpic(t *testing.T) {
	_, s, store, _ := spekHub(t)
	epic, err := planning.EpicFromIssue(store, github.Issue{Repo: spekRepo, Number: 42, Title: "design me"}, "")
	if err != nil {
		t.Fatalf("EpicFromIssue: %v", err)
	}
	if err := planning.RequestDesign(store, epic.ID); err != nil {
		t.Fatalf("RequestDesign: %v", err)
	}
	for key, value := range map[string]string{
		planning.MetaDesignVia: planning.DesignViaSpektacular,
		planning.MetaRunKey:    spekRunKey,
	} {
		if err := store.SetMetadata(epic.ID, key, value); err != nil {
			t.Fatalf("tag design epic: %v", err)
		}
	}
	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] x [agent_suitable]\n2. [T2] y [agent_suitable]"); err != nil {
		t.Fatalf("ImportRunPlan: %v", err)
	}
	if got := openRunPlanChildCount(store, epic.ID); got != 2 {
		t.Fatalf("children after import = %d, want 2", got)
	}
	got, _ := store.Get(epic.ID)
	if got.Meta(planning.MetaPlanStatus) != planning.PlanStatusDraft || planning.DecomposePending(got) {
		t.Fatalf("epic after import: plan_status=%q decompose_pending=%v", got.Meta(planning.MetaPlanStatus), planning.DecomposePending(got))
	}

	// The first import took the decompose_pending claim and stamped
	// decomposed_at; a regenerated plan must still replace the children
	// rather than be refused as already decomposed (hivecommons/hive#25168).
	if !planning.Decomposed(got) {
		t.Fatal("first import of a pending design epic did not stamp decomposed_at")
	}
	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] a [agent_suitable]\n2. [T2] b [agent_suitable]\n3. [T3] c [agent_suitable]"); err != nil {
		t.Fatalf("regenerated import into a design epic: %v", err)
	}
	if got := openRunPlanChildCount(store, epic.ID); got != 3 {
		t.Fatalf("open children after regenerated import = %d, want 3", got)
	}
}

func TestImportRunPlanReplacesRegeneratedPlan(t *testing.T) {
	_, s, store, _ := spekHub(t)
	first := "1. [T1] x [agent_suitable]"
	if err := s.ImportRunPlan(spekRunKey, spekRepo, first); err != nil {
		t.Fatalf("first import: %v", err)
	}
	_, epic := s.findRunEpic(spekRunKey)
	if epic == nil {
		t.Fatal("plan import did not create the epic")
	}
	old := runPlanChildren(store, epic.ID)
	if len(old) != 1 {
		t.Fatalf("children after first import = %d, want 1", len(old))
	}
	if err := planning.ApprovePlan(store, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	if err := s.ImportRunPlan(spekRunKey, spekRepo, first); err != nil {
		t.Fatalf("repeat import: %v", err)
	}
	if !s.runPlanApproved(spekRunKey) || len(runPlanChildren(store, epic.ID)) != 1 {
		t.Fatal("repeat import of the same plan was not a no-op")
	}

	if err := s.ImportRunPlan(spekRunKey, spekRepo, "not a task list"); err == nil {
		t.Fatal("import of an unparseable regenerated plan succeeded")
	}
	if got, _ := store.Get(old[0].ID); got.Status == beads.StatusClosed {
		t.Fatal("failed re-import retired the previous plan")
	}

	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] a [agent_suitable]\n2. [T2] b [agent_suitable]"); err != nil {
		t.Fatalf("regenerated import: %v", err)
	}
	if s.runPlanApproved(spekRunKey) {
		t.Fatal("regenerated plan kept the old approval")
	}
	if got, _ := store.Get(old[0].ID); got.Status != beads.StatusClosed {
		t.Fatalf("superseded child status = %q, want closed", got.Status)
	}
	if got := openRunPlanChildCount(store, epic.ID); got != 2 {
		t.Fatalf("open children after regenerated import = %d, want 2", got)
	}
}

func TestImportRunPlanLeavesForeignPlanAlone(t *testing.T) {
	_, s, store, _ := spekHub(t)
	epic := spekDraftEpic(t, store)
	child, err := store.Create("foreign", beads.TypeTask, beads.PriorityMedium, "architect", "")
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	if err := store.SetMetadata(child.ID, planning.MetaParentEpic, epic.ID); err != nil {
		t.Fatalf("tag child: %v", err)
	}
	if err := s.ImportRunPlan(spekRunKey, spekRepo, "1. [T1] x [agent_suitable]"); err != nil {
		t.Fatalf("ImportRunPlan: %v", err)
	}
	if got := runPlanChildren(store, epic.ID); len(got) != 1 || got[0].ID != child.ID {
		t.Fatalf("foreign plan was replaced: %+v", got)
	}
}

func TestRunResetToPlanReopensApprovedRunPlan(t *testing.T) {
	s, deps := runsTestServer(t)
	store, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("bead store: %v", err)
	}
	deps.BeadStores = map[string]*beads.Store{planning.ArchitectAgentName: store}
	if err := s.ImportRunPlan(runResetTestKey, "myorg/repo1", "1. [T1] x [agent_suitable]"); err != nil {
		t.Fatalf("ImportRunPlan: %v", err)
	}
	_, epic := s.findRunEpic(runResetTestKey)
	if epic == nil {
		t.Fatal("plan import did not create the epic")
	}
	if err := planning.ApprovePlan(store, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	recordRunResetLease(t, s, StageImplement, time.Now())

	rec := doOwnerPost(s, runResetTestPath, runResetRequest{To: StagePlan, Reason: "replan"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST reset = %d body=%s", rec.Code, rec.Body.String())
	}
	got, _ := store.Get(epic.ID)
	if got.Meta(planning.MetaPlanStatus) != planning.PlanStatusDraft {
		t.Fatalf("plan_status after reset = %q, want draft", got.Meta(planning.MetaPlanStatus))
	}
	if got.Meta(runPlanDigestMeta) != runPlanDigestReplan {
		t.Fatalf("import digest after reset = %q, want %q", got.Meta(runPlanDigestMeta), runPlanDigestReplan)
	}
	if !s.stageCheckpointHolds(runResetTestKey, StagePlan, StageImplement) {
		t.Fatal("re-run plan stage is not held at the checkpoint after reset")
	}
	old := runPlanChildren(store, epic.ID)
	if err := s.ImportRunPlan(runResetTestKey, "myorg/repo1", "1. [T1] x [agent_suitable]"); err != nil {
		t.Fatalf("re-import after reset: %v", err)
	}
	if got, _ := store.Get(old[0].ID); got.Status != beads.StatusClosed {
		t.Fatalf("pre-reset child status = %q, want closed", got.Status)
	}
	if got := openRunPlanChildCount(store, epic.ID); got != 1 {
		t.Fatalf("open children after re-import = %d, want 1", got)
	}
	if err := store.SetMetadata(epic.ID, runPlanDigestMeta, ""); err != nil {
		t.Fatalf("clear digest: %v", err)
	}
	if err := s.resetRunPlanForReplan(runResetTestKey); err != nil {
		t.Fatalf("replan reset without a digest: %v", err)
	}
	if err := s.resetRunPlanForReplan("unknown-run"); err != nil {
		t.Fatalf("replan reset of an unknown run: %v", err)
	}
}

func TestPopulateRunBurndownWithoutRequest(t *testing.T) {
	s, deps := runsTestServer(t)
	deps.RunBurndown = func(ctx context.Context, key string) (*RunBurndown, error) {
		if ctx == nil {
			t.Fatal("nil context")
		}
		return &RunBurndown{Source: "wavefront", Scope: 3}, nil
	}
	run := Run{Key: spekRunKey}
	if err := s.populateRunBurndown(nil, &run); err != nil {
		t.Fatalf("populateRunBurndown: %v", err)
	}
	if run.Burndown == nil || run.Burndown.Scope != 3 {
		t.Fatalf("burndown = %+v", run.Burndown)
	}
}

func TestSpecCheckpointPayloadWithRunBurndown(t *testing.T) {
	hub, s, store, _ := spekHub(t)
	now := time.Now()
	spekLease(t, hub, StageSpec, now)
	spekDesignEpic(t, store)
	if err := s.AdvanceStageLease(spekIdentity, spekTaskID, StagePlan, now, []byte(`{}`), map[string]string{stageAttrRunKey: spekRunKey}); err != nil {
		t.Fatalf("held spec advance: %v", err)
	}
	s.deps.RunBurndown = func(context.Context, string) (*RunBurndown, error) { return nil, nil }
	payload, err := s.RunCheckpointPayload(spekRepo + "!" + spekRunKey + ":" + StageSpec)
	if err != nil {
		t.Fatalf("spec checkpoint payload: %v", err)
	}
	if payload.Stage != StageSpec {
		t.Fatalf("checkpoint stage = %s, want spec", payload.Stage)
	}
}
