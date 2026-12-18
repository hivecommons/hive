package planning

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25156: the daemon requested decompositions but only the
// `bd decompose` CLI ever ingested a plan. These tests drive the daemon path
// with no CLI call: request -> plan file -> IngestPendingPlans -> children.

const ingestTestPlan = "1. [T1] Add the parser [agent_suitable]\n2. [T2] Wire the parser (depends: T1) [agent_suitable]\n"

func pendingIssueEpic(t *testing.T, store *beads.Store, number int) *beads.Bead {
	t.Helper()
	epic, err := EpicFromIssue(store, github.Issue{Repo: "a/b", Number: number, Title: "Plan me", URL: "https://github.com/a/b/issues/1", Labels: []string{"hive-plan"}}, "")
	if err != nil {
		t.Fatalf("EpicFromIssue: %v", err)
	}
	if !DecomposePending(epic) {
		t.Fatal("minted epic is not decompose_pending")
	}
	return epic
}

func writePlanFile(t *testing.T, store *beads.Store, epicID, content string) string {
	t.Helper()
	path := PlanFilePath(store, epicID)
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func childrenOf(store *beads.Store, epicID string) []*beads.Bead {
	var out []*beads.Bead
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Meta(MetaParentEpic) == epicID {
			out = append(out, b)
		}
	}
	return out
}

func reload(t *testing.T, store *beads.Store, id string) *beads.Bead {
	t.Helper()
	b, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIngestPendingPlans_DaemonPathEndToEnd(t *testing.T) {
	store := newStore(t)
	withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 1)

	kicker := &fakeDecomposeKicker{}
	if got := RequestDecomposeThrottled(store, kicker, epic); got != DecomposeKicked {
		t.Fatalf("request state = %q, want kicked", got)
	}
	if !strings.Contains(kicker.lastMsg, PlanFilePrompt(epic.ID)) {
		t.Fatalf("kick prompt does not name the plan file %q:\n%s", PlanFilePrompt(epic.ID), kicker.lastMsg)
	}

	// Before the architect writes anything the ingest is a no-op.
	if res := IngestPendingPlans(store, Options{}); len(res.Ingested)+len(res.Rejected) != 0 {
		t.Fatalf("ingest with no plan file = %+v, want nothing", res)
	}
	if !DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("epic lost decompose_pending with no plan")
	}

	// The architect writes the plan to the prompted path and stops: no CLI.
	path := writePlanFile(t, store, epic.ID, ingestTestPlan)

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 1 || res.Ingested[0] != epic.ID {
		t.Fatalf("ingest result = %+v, want epic %s ingested", res, epic.ID)
	}
	kids := childrenOf(store, epic.ID)
	if len(kids) != 2 {
		t.Fatalf("children = %d, want 2", len(kids))
	}
	var t1, t2 *beads.Bead
	for _, k := range kids {
		switch k.Meta(MetaPlanRef) {
		case "T1":
			t1 = k
		case "T2":
			t2 = k
		}
	}
	if t1 == nil || t2 == nil || len(t2.DependsOn) != 1 || t2.DependsOn[0] != t1.ID {
		t.Fatalf("dependency edge T2 -> T1 not preserved: %+v", kids)
	}
	got := reload(t, store, epic.ID)
	if DecomposePending(got) {
		t.Fatal("decompose_pending still set after ingest")
	}
	if got.Meta(MetaPlanStatus) != PlanStatusDraft {
		t.Fatalf("plan_status = %q, want draft", got.Meta(MetaPlanStatus))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plan file still in place after ingest (err=%v)", err)
	}
	if _, err := os.Stat(path + planIngestedSuffix); err != nil {
		t.Fatalf("ingested plan file not kept for audit: %v", err)
	}

	// Idempotent: the same plan written again, and another pass, add nothing.
	writePlanFile(t, store, epic.ID, ingestTestPlan)
	if again := IngestPendingPlans(store, Options{}); len(again.Ingested)+len(again.AlreadyDecomposed)+len(again.Rejected) != 0 {
		t.Fatalf("second ingest = %+v, want nothing", again)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children after second ingest = %d, want 2", n)
	}
}

func TestIngestPendingPlans_PendingEpicWithChildrenIsNotDuplicated(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 2)
	if _, err := DecomposeFromOutput(store, epic, ingestTestPlan, Options{}); err != nil {
		t.Fatal(err)
	}
	// A CLI run whose best-effort marker clear failed: children exist, marker set.
	if err := store.SetMetadata(epic.ID, MetaDecomposePending, "true"); err != nil {
		t.Fatal(err)
	}
	writePlanFile(t, store, epic.ID, ingestTestPlan)

	res := IngestPendingPlans(store, Options{})
	if len(res.AlreadyDecomposed) != 1 || len(res.Ingested) != 0 {
		t.Fatalf("ingest result = %+v, want already-decomposed only", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2 (no duplicates)", n)
	}
	if DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("pending marker not cleared")
	}
}

func TestIngestPendingPlans_PlanNeverArrivesFailsWithReason(t *testing.T) {
	store := newStore(t)
	now := withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 3)
	kicker := &fakeDecomposeKicker{}

	var state DecomposeState
	for i := 0; i <= DecomposeMaxAttempts; i++ {
		IngestPendingPlans(store, Options{})
		state = RequestDecomposeThrottled(store, kicker, reload(t, store, epic.ID))
		*now = now.Add(DecomposeRekickAfter)
	}
	if state != DecomposeFailedState {
		t.Fatalf("final state = %q, want failed", state)
	}
	if kicker.kicks != DecomposeMaxAttempts {
		t.Fatalf("kicks = %d, want bounded at %d", kicker.kicks, DecomposeMaxAttempts)
	}
	got := reload(t, store, epic.ID)
	if !DecomposeFailed(got) {
		t.Fatal("epic not marked decompose_failed")
	}
	if reason := DecomposeFailedReason(got); !strings.Contains(reason, "no plan arrived") {
		t.Fatalf("failure reason = %q, want it to say no plan arrived", reason)
	}
	if len(childrenOf(store, epic.ID)) != 0 {
		t.Fatal("children appeared with no plan")
	}

	// A human re-request clears the failure and its reason.
	if err := ResetDecomposeAttempts(store, epic.ID); err != nil {
		t.Fatal(err)
	}
	if r := DecomposeFailedReason(reload(t, store, epic.ID)); r != "" {
		t.Fatalf("reason survived reset: %q", r)
	}
}

func TestIngestPendingPlans_UnparseablePlanRecordsReason(t *testing.T) {
	store := newStore(t)
	now := withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 4)
	path := writePlanFile(t, store, epic.ID, "I thought about it and here is my plan: do the work.\n")

	res := IngestPendingPlans(store, Options{})
	if len(res.Rejected) != 1 {
		t.Fatalf("ingest result = %+v, want one rejection", res)
	}
	got := reload(t, store, epic.ID)
	if !DecomposePending(got) {
		t.Fatal("rejected plan cleared decompose_pending")
	}
	if reason := DecomposeFailedReason(got); !strings.Contains(reason, "no tasks") {
		t.Fatalf("reason = %q, want the parser error", reason)
	}
	if _, err := os.Stat(path + planRejectedSuffix); err != nil {
		t.Fatalf("rejected plan not moved aside: %v", err)
	}
	// Not retried every cycle.
	if again := IngestPendingPlans(store, Options{}); len(again.Rejected) != 0 {
		t.Fatalf("rejected plan re-read: %+v", again)
	}

	// When the attempt cap trips, the rejection stays the recorded cause.
	if err := store.SetMetadata(epic.ID, MetaDecomposeAttempts, "3"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(DecomposeRekickAfter)
	if st := RequestDecomposeThrottled(store, &fakeDecomposeKicker{}, reload(t, store, epic.ID)); st != DecomposeFailedState {
		t.Fatalf("state = %q, want failed", st)
	}
	if reason := DecomposeFailedReason(reload(t, store, epic.ID)); !strings.Contains(reason, "rejected") {
		t.Fatalf("cap overwrote the rejection reason: %q", reason)
	}
}

func TestIngestPendingPlans_SkipsSymlinkAndDesignGated(t *testing.T) {
	store := newStore(t)
	linked := pendingIssueEpic(t, store, 5)
	target := filepath.Join(t.TempDir(), "elsewhere.txt")
	if err := os.WriteFile(target, []byte(ingestTestPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	path := PlanFilePath(store, linked.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	gated := pendingIssueEpic(t, store, 6)
	if err := store.SetMetadata(gated.ID, MetaDesignStatus, DesignStatusRequested); err != nil {
		t.Fatal(err)
	}
	writePlanFile(t, store, gated.ID, ingestTestPlan)

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 0 {
		t.Fatalf("ingested %v, want none (symlink refused, design gate held)", res.Ingested)
	}
	if len(childrenOf(store, linked.ID))+len(childrenOf(store, gated.ID)) != 0 {
		t.Fatal("children created from a symlinked or design-gated plan")
	}
	if len(res.Rejected) != 1 || res.Rejected[0] != linked.ID {
		t.Fatalf("rejected = %v, want the symlinked epic only", res.Rejected)
	}
}

func TestBuildPrompt_NamesDaemonPlanFile(t *testing.T) {
	p := BuildPrompt(&beads.Bead{ID: "e9", Title: "Local epic", Type: beads.TypeEpic})
	if !strings.Contains(p, "$BD_DIR/plans/e9.plan") {
		t.Fatalf("prompt does not name the plan file:\n%s", p)
	}
	store := newStore(t)
	if got, want := PlanFilePath(store, "e9"), filepath.Join(store.Dir(), "plans", "e9.plan"); got != want {
		t.Fatalf("PlanFilePath = %q, want %q", got, want)
	}
}
