package main

import (
	"os"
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
