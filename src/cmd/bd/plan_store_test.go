package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/planning"
)

// TestReadyOffersApprovedPlanChildrenToOtherAgents reproduces
// hivecommons/hive#24362: an approved plan's children are written into the
// architect's store, and before the fix `bd ready` run by any other agent
// never saw them, so the plan stayed "executing" forever. Another agent must
// now see and claim an agent_suitable child, while human_required children
// stay out of its ready list.
func TestReadyOffersApprovedPlanChildrenToOtherAgents(t *testing.T) {
	root := filepath.Join(t.TempDir(), "beads")
	archDir := filepath.Join(root, planning.ArchitectAgentName)
	scannerDir := filepath.Join(root, "scanner")
	for _, d := range []string{archDir, scannerDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(planStoreDirEnv, "")

	arch, err := beads.NewStore(archDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	epic, err := arch.Create("Build the widget subsystem", beads.TypeEpic, beads.PriorityHigh, planning.ArchitectAgentName, "")
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	plan := "1. [T1] Design the data model [agent_suitable]\n2. [T2] Get security sign-off [human_required]\n"
	res, err := planning.DecomposeFromOutput(arch, epic, plan, planning.Options{})
	if err != nil {
		t.Fatalf("DecomposeFromOutput: %v", err)
	}
	if err := planning.ApprovePlan(arch, epic.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	agentChild, humanChild := res.Children[0].ID, res.Children[1].ID

	t.Setenv("BD_DIR", scannerDir)
	out := captureStdout(t, func() { cmdReady([]string{"--json"}) })
	if !strings.Contains(out, agentChild) {
		t.Fatalf("bd ready as scanner does not offer approved agent_suitable child %s:\n%s", agentChild, out)
	}
	if strings.Contains(out, humanChild) {
		t.Errorf("bd ready as scanner offers human_required child %s:\n%s", humanChild, out)
	}

	captureStdout(t, func() { cmdUpdate([]string{agentChild, "--claim"}) })
	got, err := reloadStore(t, archDir).Get(agentChild)
	if err != nil {
		t.Fatalf("Get %s: %v", agentChild, err)
	}
	if got.Status != beads.StatusInProgress {
		t.Errorf("child %s status = %s after scanner claim; want %s", agentChild, got.Status, beads.StatusInProgress)
	}
}

// TestPlanStoreDirSkipsOwnStore keeps the architect from listing its own
// children twice and leaves stores outside /data/beads/<agent> alone.
func TestPlanStoreDirSkipsOwnStore(t *testing.T) {
	t.Setenv(planStoreDirEnv, "")
	root := filepath.Join(t.TempDir(), "beads")
	archDir := filepath.Join(root, planning.ArchitectAgentName)
	if err := os.MkdirAll(archDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := planStoreDir(archDir); got != "" {
		t.Errorf("planStoreDir(architect) = %q; want \"\"", got)
	}
	if got := planStoreDir(filepath.Join(root, "scanner")); got != archDir {
		t.Errorf("planStoreDir(scanner) = %q; want %q", got, archDir)
	}
	if got := planStoreDir(t.TempDir()); got != "" {
		t.Errorf("planStoreDir(non-beads dir) = %q; want \"\"", got)
	}
}

// planFixture builds an architect store with an approved plan (one
// agent_suitable and one human_required child) and a draft plan, plus the
// scanner and reviewer agent dirs.
type planFixture struct {
	archDir, scannerDir, reviewerDir   string
	agentChild, humanChild, draftChild string
}

func newPlanFixture(t *testing.T) planFixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "beads")
	f := planFixture{
		archDir:     filepath.Join(root, planning.ArchitectAgentName),
		scannerDir:  filepath.Join(root, "scanner"),
		reviewerDir: filepath.Join(root, "reviewer"),
	}
	for _, d := range []string{f.archDir, f.scannerDir, f.reviewerDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(planStoreDirEnv, "")
	arch, err := beads.NewStore(f.archDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	plan := "1. [T1] Design the data model [agent_suitable]\n2. [T2] Get security sign-off [human_required]\n"
	epic, err := arch.Create("Approved epic", beads.TypeEpic, beads.PriorityHigh, planning.ArchitectAgentName, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := planning.DecomposeFromOutput(arch, epic, plan, planning.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := planning.ApprovePlan(arch, epic.ID); err != nil {
		t.Fatal(err)
	}
	f.agentChild, f.humanChild = res.Children[0].ID, res.Children[1].ID

	draftEpic, err := arch.Create("Draft epic", beads.TypeEpic, beads.PriorityHigh, planning.ArchitectAgentName, "")
	if err != nil {
		t.Fatal(err)
	}
	dres, err := planning.DecomposeFromOutput(arch, draftEpic, "1. [T1] Draft work [agent_suitable]\n", planning.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f.draftChild = dres.Children[0].ID
	return f
}

// claimFails runs `bd update <id> --claim` and reports whether it exited
// non-zero (cmdUpdate calls os.Exit on failure, so run it in a subprocess).
func claimFails(t *testing.T, dir, id string) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestClaimHelperProcess")
	cmd.Env = append(os.Environ(), "BD_CLAIM_HELPER=1", "BD_DIR="+dir, "BD_CLAIM_ID="+id, planStoreDirEnv+"=")
	return cmd.Run() != nil
}

func TestClaimHelperProcess(t *testing.T) {
	if os.Getenv("BD_CLAIM_HELPER") != "1" {
		t.Skip("helper process")
	}
	cmdUpdate([]string{os.Getenv("BD_CLAIM_ID"), "--claim"})
	os.Exit(0)
}

// TestSecondClaimantOfPlanChildFails: two agents that both saw the child in
// `bd ready` must not both win the claim.
func TestSecondClaimantOfPlanChildFails(t *testing.T) {
	f := newPlanFixture(t)
	if claimFails(t, f.scannerDir, f.agentChild) {
		t.Fatal("first claimant failed; want success")
	}
	if !claimFails(t, f.reviewerDir, f.agentChild) {
		t.Error("second claimant of an already claimed plan child succeeded; want failure")
	}
}

// TestFleetCannotClaimGatedPlanChildren: human_required children and children
// of a draft plan are not claimable by id from another agent's store.
func TestFleetCannotClaimGatedPlanChildren(t *testing.T) {
	f := newPlanFixture(t)
	for name, id := range map[string]string{"human_required": f.humanChild, "draft plan": f.draftChild} {
		if !claimFails(t, f.scannerDir, id) {
			t.Errorf("claim of %s child %s succeeded; want failure", name, id)
		}
		b, err := reloadStore(t, f.archDir).Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if b.Status != beads.StatusOpen {
			t.Errorf("%s child %s status = %s; want open", name, id, b.Status)
		}
	}
}

// TestWriteStoreForRefusesGatedPlanChildren covers the update/close write
// path; show (storeFor) stays readable.
func TestWriteStoreForRefusesGatedPlanChildren(t *testing.T) {
	f := newPlanFixture(t)
	t.Setenv("BD_DIR", f.scannerDir)
	own, err := beads.NewStore(f.scannerDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.humanChild, f.draftChild} {
		if got := writeStoreFor(own, id); got != own {
			t.Errorf("writeStoreFor(%s) routed to the plan store; want own", id)
		}
		if got := storeFor(own, id); got == own {
			t.Errorf("storeFor(%s) did not route reads to the plan store", id)
		}
	}
	if got := writeStoreFor(own, f.agentChild); got == own {
		t.Errorf("writeStoreFor(approved agent_suitable child) = own; want plan store")
	}
}

// TestReadyActorFilterKeepsPlanChildren: --actor must not hide plan children,
// which carry the decomposing actor.
func TestReadyActorFilterKeepsPlanChildren(t *testing.T) {
	f := newPlanFixture(t)
	t.Setenv("BD_DIR", f.scannerDir)
	out := captureStdout(t, func() { cmdReady([]string{"--json", "--actor=scanner"}) })
	if !strings.Contains(out, f.agentChild) {
		t.Errorf("bd ready --actor=scanner hides plan child %s:\n%s", f.agentChild, out)
	}
}
