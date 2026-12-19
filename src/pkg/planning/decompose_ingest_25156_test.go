package planning

import (
	"errors"
	"fmt"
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

// writePlanFile writes a plan file and backdates its mtime past the settle
// window, as a file the architect finished writing a while ago.
func writePlanFile(t *testing.T, store *beads.Store, epicID, content string) string {
	t.Helper()
	path := writeFreshPlanFile(t, store, epicID, content)
	settlePlanFile(t, path)
	return path
}

// writeFreshPlanFile writes a plan file with the current mtime: one the
// architect may still be writing.
func writeFreshPlanFile(t *testing.T, store *beads.Store, epicID, content string) string {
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

func settlePlanFile(t *testing.T, path string) {
	t.Helper()
	// Relative to the clock the ingest reads, so tests that pin it agree.
	old := decomposeNow().Add(-2 * PlanFileSettleAfter)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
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

// A rejected plan whose move to .rejected fails is still reported (and so
// audited) as rejected the cycle its reason is recorded, and deferred for the
// move; the next cycle neither rewrites the reason nor reports it again.
func TestIngestPendingPlans_RejectedPlanMoveFailureStillReported(t *testing.T) {
	store := newStore(t)
	withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 45)
	path := writePlanFile(t, store, epic.ID, "no task lines here.\n")
	// A directory in the way makes the rename onto .rejected fail.
	if err := os.Mkdir(path+planRejectedSuffix, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+planRejectedSuffix, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	res := IngestPendingPlans(store, Options{})
	if len(res.Rejected) != 1 || res.Rejected[0].EpicID != epic.ID {
		t.Fatalf("rejected = %+v, want the epic reported once", res.Rejected)
	}
	if len(res.Deferred) != 1 || !strings.Contains(res.Deferred[0].Reason, "moving rejected plan aside") {
		t.Fatalf("deferred = %+v, want the failed move", res.Deferred)
	}
	again := IngestPendingPlans(store, Options{})
	if len(again.Rejected) != 0 || len(again.Deferred) != 1 {
		t.Fatalf("second pass = %+v, want only the move deferred again", again)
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
	if len(res.Rejected) != 1 || res.Rejected[0].EpicID != linked.ID {
		t.Fatalf("rejected = %v, want the symlinked epic only", res.Rejected)
	}
	if !strings.Contains(res.Rejected[0].Reason, "not a regular file") || DecomposeFailedReason(reload(t, store, linked.ID)) != res.Rejected[0].Reason {
		t.Fatalf("rejection reason %q not the one recorded on the epic (%q)", res.Rejected[0].Reason, DecomposeFailedReason(reload(t, store, linked.ID)))
	}
}

// hivecommons/hive#25168 finding 2: a file the architect is still writing is
// not a plan yet. The ingest waits until the mtime has stopped moving.
func TestIngestPendingPlans_WaitsForPlanFileToSettle(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 7)
	path := writeFreshPlanFile(t, store, epic.ID, "1. [T1] Only the first line landed so far [agent_suitable]\n")

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested)+len(res.Rejected)+len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("ingest of a fresh file = %+v, want nothing", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 0 {
		t.Fatalf("children from a settling file = %d, want 0", n)
	}
	if !DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("settling file changed decompose_pending")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("settling file moved aside: %v", err)
	}

	// The writer finishes; once the file has settled the complete plan lands.
	if err := os.WriteFile(path, []byte(ingestTestPlan), 0o640); err != nil {
		t.Fatal(err)
	}
	settlePlanFile(t, path)
	if res := IngestPendingPlans(store, Options{}); len(res.Ingested) != 1 {
		t.Fatalf("ingest after settle = %+v, want one ingest", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want the full plan (2)", n)
	}
}

// hivecommons/hive#25168 review: the settle wait must be visible, and a file
// dated ahead of the daemon's clock must not be deferred forever. A small
// skew waits like any fresh file and says so; a skew the daemon cannot age
// past is read as settled.
func TestIngestPendingPlans_FutureMtimeSettlesAndIsReported(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 7)
	path := writeFreshPlanFile(t, store, epic.ID, ingestTestPlan)

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 0 || len(res.Deferred) != 1 || res.Deferred[0].EpicID != epic.ID || !strings.Contains(res.Deferred[0].Reason, "settle") {
		t.Fatalf("fresh file: result = %+v, want one settling deferral naming the epic", res)
	}

	ahead := decomposeNow().Add(PlanFileFutureSkewTolerance / 2)
	if err := os.Chtimes(path, ahead, ahead); err != nil {
		t.Fatal(err)
	}
	res = IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 0 || len(res.Deferred) != 1 || !strings.Contains(res.Deferred[0].Reason, "ahead of the daemon clock") {
		t.Fatalf("slightly future file: result = %+v, want a deferral naming the clock skew", res)
	}

	ahead = decomposeNow().Add(2 * PlanFileFutureSkewTolerance)
	if err := os.Chtimes(path, ahead, ahead); err != nil {
		t.Fatal(err)
	}
	res = IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 1 || len(res.Deferred) != 0 {
		t.Fatalf("far-future file: result = %+v, want one ingest", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2", n)
	}
}

// hivecommons/hive#25168 finding 1: the architect writes the file, the daemon
// ingests it, then the architect runs `bd decompose` on its own copy. The
// second materialization must refuse, not double the children or reset
// plan_status.
func TestDecomposeFromOutput_RefusesAfterDaemonIngestedTheSameEpic(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 8)
	writePlanFile(t, store, epic.ID, ingestTestPlan)
	if res := IngestPendingPlans(store, Options{AutoApprove: true}); len(res.Ingested) != 1 {
		t.Fatalf("ingest = %+v", res)
	}
	if got := reload(t, store, epic.ID).Meta(MetaPlanStatus); got != PlanStatusApproved {
		t.Fatalf("plan_status after auto-approved ingest = %q", got)
	}

	// The CLI still holds the pre-ingest epic (decompose_pending=true); the
	// store says the request is done and the children exist.
	_, err := DecomposeFromOutput(store, epic, ingestTestPlan, Options{})
	if !errors.Is(err, ErrAlreadyDecomposed) {
		t.Fatalf("second decompose err = %v, want ErrAlreadyDecomposed", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children after refused decompose = %d, want 2", n)
	}
	got := reload(t, store, epic.ID)
	if got.Meta(MetaPlanStatus) != PlanStatusApproved {
		t.Fatalf("refused decompose reset plan_status to %q", got.Meta(MetaPlanStatus))
	}
	if DecomposePending(got) || DecomposeClaimed(got) {
		t.Fatalf("refused decompose touched the pending marker: %q", got.Meta(MetaDecomposePending))
	}
}

func TestDecomposeFromOutput_ClaimIsExclusiveAndReleasedOnFailure(t *testing.T) {
	store := newStore(t)
	withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 9)

	// Another writer holds the claim: this one must not build anything.
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatal(err)
	}
	if !DecomposeClaimed(reload(t, store, epic.ID)) {
		t.Fatal("claim not recorded")
	}
	if err := ClaimDecompose(store, epic.ID); !errors.Is(err, ErrDecomposeNotPending) {
		t.Fatalf("second claim err = %v, want ErrDecomposeNotPending", err)
	}
	if _, err := DecomposeFromOutput(store, epic, ingestTestPlan, Options{}); !errors.Is(err, ErrDecomposeNotPending) {
		t.Fatalf("decompose under a foreign claim err = %v, want ErrDecomposeNotPending", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 0 {
		t.Fatalf("children under a foreign claim = %d, want 0", n)
	}
	// The ingest sees a claimed epic as not pending and leaves it alone.
	writePlanFile(t, store, epic.ID, ingestTestPlan)
	if res := IngestPendingPlans(store, Options{}); len(res.Ingested)+len(res.Rejected)+len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("ingest during a claim = %+v, want nothing", res)
	}

	// The other writer failed and handed the epic back: pending again.
	if err := ReleaseDecomposeClaim(store, epic.ID); err != nil {
		t.Fatal(err)
	}
	if !DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("release did not restore decompose_pending=true")
	}

	// A claim abandoned by a dead writer is taken over.
	stale := decomposeNow().Add(-DecomposeClaimStaleAfter - time.Minute).Format(time.RFC3339)
	if err := store.SetMetadata(epic.ID, MetaDecomposePending, decomposeClaimPrefix+stale); err != nil {
		t.Fatal(err)
	}
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{}); err != nil {
		t.Fatalf("decompose over a stale claim: %v", err)
	}
	got := reload(t, store, epic.ID)
	if DecomposePending(got) || DecomposeClaimed(got) {
		t.Fatalf("pending marker not cleared after decompose: %q", got.Meta(MetaDecomposePending))
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2", n)
	}

	// A pending epic that already has children (a marker clear that failed)
	// is refused rather than doubled.
	if err := store.SetMetadata(epic.ID, MetaDecomposePending, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{}); !errors.Is(err, ErrAlreadyDecomposed) {
		t.Fatalf("decompose of a pending epic with children err = %v, want ErrAlreadyDecomposed", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children after refused decompose = %d, want 2", n)
	}
	if !DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("refused decompose did not hand the pending marker back")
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

// A writer that died holding the materialization claim (a panic in
// materializeTasks, or a failed ReleaseDecomposeClaim) must not leave the epic
// stuck: once the claim is stale the ingest hands it back to pending and
// ingests the plan.
func TestIngestPendingPlans_ReclaimsStaleClaim(t *testing.T) {
	store := newStore(t)
	now := withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 1)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	writePlanFile(t, store, epic.ID, ingestTestPlan)

	// A fresh claim is honoured: the epic is being materialized right now.
	if res := IngestPendingPlans(store, Options{}); len(res.Ingested)+len(res.Rejected) != 0 {
		t.Fatalf("ingest under a fresh claim = %+v, want nothing", res)
	}
	if !DecomposeClaimed(reload(t, store, epic.ID)) {
		t.Fatal("fresh claim was taken back")
	}

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 1 || res.Ingested[0] != epic.ID {
		t.Fatalf("ingest after the claim went stale = %+v, want epic %s ingested", res, epic.ID)
	}
	if got := len(childrenOf(store, epic.ID)); got != 2 {
		t.Fatalf("children = %d, want 2", got)
	}
	if got := reload(t, store, epic.ID); DecomposePending(got) || DecomposeClaimed(got) {
		t.Fatalf("decompose_pending = %q after ingest, want cleared", got.Meta(MetaDecomposePending))
	}
}

// abandonedFragmentChild stands in for a child a writer created before it
// died holding the claim: tagged to the epic, created at createdAt.
func abandonedFragmentChild(t *testing.T, store *beads.Store, epicID string, createdAt time.Time) *beads.Bead {
	t.Helper()
	child, err := store.Create("fragment", beads.TypeTask, 2, "hive", "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Update(child.ID, func(b *beads.Bead) {
		if b.Metadata == nil {
			b.Metadata = map[string]interface{}{}
		}
		b.Metadata[MetaParentEpic] = epicID
		b.CreatedAt.Time = createdAt
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	return child
}

// A writer killed inside materializeTasks leaves its claim and the children
// it had built. When the claim goes stale those children must not be adopted
// as the decomposition: they are rolled back and the whole plan is ingested.
func TestIngestPendingPlans_StaleClaimWithFragmentRollsBackAndReingests(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 40)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))
	path := writePlanFile(t, store, epic.ID, ingestTestPlan)

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 1 || res.Ingested[0] != epic.ID || len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("ingest after a writer died mid-plan = %+v, want the epic ingested, not already-decomposed", res)
	}
	kids := childrenOf(store, epic.ID)
	if len(kids) != 2 {
		t.Fatalf("children = %d, want the full plan (2)", len(kids))
	}
	for _, k := range kids {
		if k.ID == fragment.ID {
			t.Fatal("the abandoned fragment child is still attached to the epic")
		}
	}
	gone := reload(t, store, fragment.ID)
	if gone.Status != beads.StatusClosed || gone.Meta(MetaRolledBackFrom) != epic.ID {
		t.Fatalf("fragment child: status=%s rolled_back_from=%q, want closed and tagged", gone.Status, gone.Meta(MetaRolledBackFrom))
	}
	if got := reload(t, store, epic.ID); DecomposePending(got) || !Decomposed(got) {
		t.Fatalf("epic: pending=%q decomposed_at=%q, want cleared and stamped", got.Meta(MetaDecomposePending), got.Meta(MetaDecomposedAt))
	}
	if _, err := os.Stat(path + planIngestedSuffix); err != nil {
		t.Fatalf("plan file not moved aside as ingested: %v", err)
	}
}

// A `bd decompose` that takes over a dead writer's stale claim before the
// daemon's reclaim rolls the fragment back and builds the whole plan, rather
// than refusing and leaving the fragment for the next ingest to adopt.
func TestDecomposeFromOutput_StaleClaimTakeoverRollsBackFragment(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 40)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{}); err != nil {
		t.Fatalf("DecomposeFromOutput over a stale claim = %v, want the full plan built", err)
	}
	kids := childrenOf(store, epic.ID)
	if len(kids) != 2 {
		t.Fatalf("children = %d, want the full plan (2)", len(kids))
	}
	for _, k := range kids {
		if k.ID == fragment.ID {
			t.Fatal("the abandoned fragment child is still attached to the epic")
		}
	}
	if gone := reload(t, store, fragment.ID); gone.Status != beads.StatusClosed || gone.Meta(MetaRolledBackFrom) != epic.ID {
		t.Fatalf("fragment child: status=%s rolled_back_from=%q, want closed and tagged", gone.Status, gone.Meta(MetaRolledBackFrom))
	}
	if got := reload(t, store, epic.ID); DecomposePending(got) || !Decomposed(got) {
		t.Fatalf("epic: pending=%q decomposed_at=%q, want cleared and stamped", got.Meta(MetaDecomposePending), got.Meta(MetaDecomposedAt))
	}
}

// A takeover whose fragment rollback cannot be persisted must not build the
// plan on top of a fragment that may still be attached on disk: it returns
// the error and puts the abandoned claim back, so the epic stays stale and
// the next reclaimer retries from the same claim time.
func TestDecomposeFromOutput_StaleClaimRollbackFailureRestoresClaim(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 43)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	abandoned := reload(t, store, epic.ID).Meta(MetaDecomposePending)
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))

	orig := rollbackFragment
	rollbackFragment = func(*beads.Store, string, *Result) error { return errors.New("disk full") }
	t.Cleanup(func() { rollbackFragment = orig })

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{}); !errors.Is(err, errAbandonedRollbackFailed) {
		t.Fatalf("DecomposeFromOutput with a failed rollback = %v, want errAbandonedRollbackFailed", err)
	}
	if kids := childrenOf(store, epic.ID); len(kids) != 1 || kids[0].ID != fragment.ID {
		t.Fatalf("children = %v, want only the untouched fragment (nothing built on top)", kids)
	}
	if got := reload(t, store, epic.ID).Meta(MetaDecomposePending); got != abandoned {
		t.Fatalf("decompose_pending = %q, want the abandoned claim %q restored", got, abandoned)
	}

	// The ingest's reclaim hits the same failure and says so.
	res := IngestPendingPlans(store, Options{})
	if len(res.Deferred) != 1 || res.Deferred[0].EpicID != epic.ID || !strings.Contains(res.Deferred[0].Reason, "reclaiming abandoned claim") {
		t.Fatalf("ingest = %+v, want the epic deferred with the reclaim failure", res)
	}
	if len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("ingest adopted the fragment: %+v", res)
	}
}

// The exported claim honours the takeover itself: a caller of ClaimDecompose
// that takes over a stale claim never sees the dead writer's fragment.
func TestClaimDecompose_StaleTakeoverRollsBackFragment(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 44)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose over a stale claim: %v", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 0 {
		t.Fatalf("children after takeover = %d, want the fragment rolled back", n)
	}
	if gone := reload(t, store, fragment.ID); gone.Status != beads.StatusClosed || gone.Meta(MetaRolledBackFrom) != epic.ID {
		t.Fatalf("fragment child: status=%s rolled_back_from=%q, want closed and tagged", gone.Status, gone.Meta(MetaRolledBackFrom))
	}
}

// Children that predate the abandoned claim were not built by the writer that
// died, so the reclaim keeps them and only clears the marker.
func TestIngestPendingPlans_StaleClaimKeepsChildrenOlderThanClaim(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 41)
	older := abandonedFragmentChild(t, store, epic.ID, start.Add(-time.Hour))
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	res := IngestPendingPlans(store, Options{})
	if len(res.AlreadyDecomposed) != 1 || len(res.Ingested) != 0 {
		t.Fatalf("ingest = %+v, want the epic already decomposed", res)
	}
	if kids := childrenOf(store, epic.ID); len(kids) != 1 || kids[0].ID != older.ID {
		t.Fatalf("children = %v, want the pre-claim child kept", kids)
	}
}

// With no plan file yet, a stale claim still goes back to plain pending, so
// the label trigger can re-kick it and the stuck view can report it.
func TestReclaimStaleDecomposeClaim_ReturnsEpicToPending(t *testing.T) {
	store := newStore(t)
	now := withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 1)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	if ok, err := ReclaimStaleDecomposeClaim(store, epic.ID); ok || err != nil {
		t.Fatalf("reclaim of a fresh claim = (%v, %v), want (false, nil)", ok, err)
	}
	*now = now.Add(DecomposeClaimStaleAfter)
	IngestPendingPlans(store, Options{})
	if !DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("stale claim was not returned to decompose_pending")
	}
}

// The eval cycle ingests before it mints and kicks, so the plan directory must
// exist after an ingest pass that found nothing pending: a store's first kick
// tells the architect to write there.
func TestIngestPendingPlans_CreatesPlanDirWithNothingPending(t *testing.T) {
	store := newStore(t)
	IngestPendingPlans(store, Options{})
	info, err := os.Stat(filepath.Join(store.Dir(), PlanFileDirName))
	if err != nil || !info.IsDir() {
		t.Fatalf("plan directory missing after an empty ingest pass (err=%v)", err)
	}
}

// A pending epic that already has children only needs its marker cleared;
// that repair must not wait for a plan file that may never be written.
func TestIngestPendingPlans_ClearsMarkerWithChildrenAndNoPlanFile(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 20)
	if _, err := DecomposeFromOutput(store, epic, ingestTestPlan, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMetadata(epic.ID, MetaDecomposePending, "true"); err != nil {
		t.Fatal(err)
	}
	res := IngestPendingPlans(store, Options{})
	if len(res.AlreadyDecomposed) != 1 || res.AlreadyDecomposed[0] != epic.ID {
		t.Fatalf("ingest result = %+v, want the epic already-decomposed", res)
	}
	if DecomposePending(reload(t, store, epic.ID)) {
		t.Fatal("pending marker not cleared without a plan file")
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2", n)
	}
}

// A store write that fails is not the plan's fault: the file stays in place
// for the next pass and the epic records no rejection.
func TestIngestPendingPlans_StoreWriteErrorKeepsPlan(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root; filesystem permission enforcement is bypassed")
	}
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 21)
	path := writePlanFile(t, store, epic.ID, ingestTestPlan)
	if err := os.Chmod(store.Dir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(store.Dir(), 0o700) })

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested)+len(res.Rejected) != 0 || len(res.Deferred) != 1 || res.Deferred[0].EpicID != epic.ID {
		t.Fatalf("ingest with a read-only store = %+v, want the epic deferred", res)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("plan file moved aside on a store write error: %v", err)
	}
	if _, err := os.Stat(path + planRejectedSuffix); !os.IsNotExist(err) {
		t.Fatalf("plan file rejected on a store write error (err=%v)", err)
	}
	if r := DecomposeFailedReason(reload(t, store, epic.ID)); strings.Contains(r, "rejected") {
		t.Fatalf("store write error recorded as a plan rejection: %q", r)
	}
}

// plans/ lives in an agent-writable directory. A symlink planted in its place
// must be refused, not followed: the daemon would otherwise re-permission the
// target and read plans from it.
func TestIngestPendingPlans_RefusesSymlinkedPlanDir(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 22)
	target := t.TempDir()
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, epic.ID+planFileExt), []byte(ingestTestPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	old := decomposeNow().Add(-2 * PlanFileSettleAfter)
	_ = os.Chtimes(filepath.Join(target, epic.ID+planFileExt), old, old)
	if err := os.Symlink(target, filepath.Join(store.Dir(), PlanFileDirName)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	res := IngestPendingPlans(store, Options{})
	if res.DirErr == nil {
		t.Fatal("symlinked plans/ accepted, want DirErr")
	}
	if len(res.Ingested)+len(res.Rejected)+len(res.AlreadyDecomposed) != 0 || len(childrenOf(store, epic.ID)) != 0 {
		t.Fatalf("ingest through a symlinked plans/ = %+v", res)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (os.ModePerm | os.ModeSetgid); got != 0o700 {
		t.Fatalf("symlink target re-permissioned to %v", got)
	}
}

func TestPlanFilePath_RefusesIDsThatLeavePlanDir(t *testing.T) {
	store := newStore(t)
	for _, id := range []string{"", ".", "..", "../x", "a/b", `a\b`, "x\x00y"} {
		if got := PlanFilePath(store, id); got != "" {
			t.Errorf("PlanFilePath(%q) = %q, want refused", id, got)
		}
	}
	if got := PlanFilePath(store, "hive-1a2b.c_d"); got == "" {
		t.Error("plain ID refused")
	}
}

// withMaterializeFailure makes materializeTasks fail once the given number of
// children exist, standing in for a store write that fails part-way through
// a plan.
func withMaterializeFailure(t *testing.T, after int, err error) {
	t.Helper()
	prev := materializeAfterChild
	materializeAfterChild = func(created int) error {
		if created == after {
			return err
		}
		return nil
	}
	t.Cleanup(func() { materializeAfterChild = prev })
}

// A store write that fails after some children exist must not leave those
// children behind: the next pass would see them, clear the marker and treat
// the truncated plan as decomposed, with the remaining tasks never created.
func TestIngestPendingPlans_PartialMaterializationIsRolledBackAndRetried(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 30)
	path := writePlanFile(t, store, epic.ID, ingestTestPlan)
	diskFull := errors.New("write beads.json: no space left on device")
	withMaterializeFailure(t, 1, diskFull)

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested)+len(res.Rejected)+len(res.AlreadyDecomposed) != 0 || len(res.Deferred) != 1 || !strings.Contains(res.Deferred[0].Reason, "no space left") {
		t.Fatalf("ingest with a mid-plan write failure = %+v, want the epic deferred with the write error", res)
	}
	if kids := childrenOf(store, epic.ID); len(kids) != 0 {
		t.Fatalf("partial children left attached to the epic: %d", len(kids))
	}
	rolledBack := 0
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if b.Meta(MetaRolledBackFrom) == epic.ID {
			rolledBack++
			if b.Status != beads.StatusClosed {
				t.Errorf("rolled-back child %s left %s, want closed", b.ID, b.Status)
			}
		}
	})
	if rolledBack != 1 {
		t.Fatalf("rolled-back children = %d, want the one that was created", rolledBack)
	}
	got := reload(t, store, epic.ID)
	if !DecomposePending(got) || Decomposed(got) {
		t.Fatalf("epic after a failed materialization: pending=%q decomposed_at=%q, want pending and not decomposed", got.Meta(MetaDecomposePending), got.Meta(MetaDecomposedAt))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("plan file moved aside after a failed materialization: %v", err)
	}

	// The write succeeds on the next pass: the whole plan lands, not just
	// the tasks after the one that had been created.
	materializeAfterChild = nil
	res = IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 1 || len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("retry pass = %+v, want the epic ingested (not already-decomposed)", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children after retry = %d, want the full plan (2)", n)
	}
	got = reload(t, store, epic.ID)
	if DecomposePending(got) || !Decomposed(got) {
		t.Fatalf("epic after retry: pending=%q decomposed_at=%q", got.Meta(MetaDecomposePending), got.Meta(MetaDecomposedAt))
	}
}

// After the daemon ingested the plan, `bd decompose` reloads the epic freshly
// (no decompose_pending any more) and runs on its own copy of the plan. That
// must be refused too, not only the stale-snapshot case.
func TestDecomposeFromOutput_RefusesFreshEpicAfterDaemonIngest(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 31)
	writePlanFile(t, store, epic.ID, ingestTestPlan)
	if res := IngestPendingPlans(store, Options{AutoApprove: true}); len(res.Ingested) != 1 {
		t.Fatalf("ingest = %+v", res)
	}
	fresh := reload(t, store, epic.ID)
	if DecomposePending(fresh) || !Decomposed(fresh) {
		t.Fatalf("ingested epic: pending=%q decomposed_at=%q", fresh.Meta(MetaDecomposePending), fresh.Meta(MetaDecomposedAt))
	}

	// The CLI path: a fresh store.Get, stdin copy of the same plan.
	if _, err := DecomposeFromOutput(store, fresh, ingestTestPlan, Options{}); !errors.Is(err, ErrAlreadyDecomposed) {
		t.Fatalf("bd decompose after ingest err = %v, want ErrAlreadyDecomposed", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children after refused decompose = %d, want 2", n)
	}
	if got := reload(t, store, epic.ID).Meta(MetaPlanStatus); got != PlanStatusApproved {
		t.Fatalf("refused decompose reset plan_status to %q", got)
	}

	// An epic never requested through decompose_pending (a run-plan import)
	// carries no decomposed_at and keeps its re-import behaviour.
	local, err := store.Create("Local epic", beads.TypeEpic, beads.PriorityMedium, "architect", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := DecomposeFromOutput(store, local, ingestTestPlan, Options{}); err != nil {
			t.Fatalf("re-import %d of a never-requested epic: %v", i+1, err)
		}
	}
	if n := len(childrenOf(store, local.ID)); n != 4 {
		t.Fatalf("re-imported children = %d, want 4", n)
	}
}

// The claim decides from the refreshed store, not from the caller's pointer:
// a snapshot taken before the marker was set (or a Get that returned a copy
// refreshed by another writer) must still claim and clear it.
func TestDecomposeFromOutput_ClaimsFromStoreStateNotCallerSnapshot(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 32)
	snapshot := *epic
	snapshot.Metadata = map[string]interface{}{}
	for k, v := range epic.Metadata {
		if k != MetaDecomposePending {
			snapshot.Metadata[k] = v
		}
	}

	if _, err := DecomposeFromOutput(store, &snapshot, ingestTestPlan, Options{}); err != nil {
		t.Fatalf("decompose from a snapshot without the marker: %v", err)
	}
	got := reload(t, store, epic.ID)
	if DecomposePending(got) || DecomposeClaimed(got) || !Decomposed(got) {
		t.Fatalf("store marker not claimed and cleared: pending=%q decomposed_at=%q", got.Meta(MetaDecomposePending), got.Meta(MetaDecomposedAt))
	}
	// The same snapshot again is now the post-ingest CLI case.
	if _, err := DecomposeFromOutput(store, &snapshot, ingestTestPlan, Options{}); !errors.Is(err, ErrAlreadyDecomposed) {
		t.Fatalf("second decompose err = %v, want ErrAlreadyDecomposed", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2", n)
	}
}

// The 1 MiB file cap does not bound the task count; a plan of tens of
// thousands of one-line tasks would turn one eval cycle into as many
// full-store persists. The plan is rejected, with the reason recorded.
func TestIngestPendingPlans_RejectsPlanWithTooManyTasks(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 33)
	var plan strings.Builder
	for i := 1; i <= MaxPlanTasks+1; i++ {
		fmt.Fprintf(&plan, "%d. [T%d] task %d [agent_suitable]\n", i, i, i)
	}
	path := writePlanFile(t, store, epic.ID, plan.String())

	res := IngestPendingPlans(store, Options{})
	if len(res.Rejected) != 1 || len(res.Ingested) != 0 {
		t.Fatalf("ingest of an oversized plan = %+v, want one rejection", res)
	}
	if n := len(childrenOf(store, epic.ID)); n != 0 {
		t.Fatalf("children from a rejected plan = %d, want 0", n)
	}
	if reason := DecomposeFailedReason(reload(t, store, epic.ID)); !strings.Contains(reason, "too many tasks") {
		t.Fatalf("reason = %q, want the task cap", reason)
	}
	if _, err := os.Stat(path + planRejectedSuffix); err != nil {
		t.Fatalf("oversized plan not moved aside: %v", err)
	}
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), plan.String(), Options{}); !errors.Is(err, ErrPlanTooManyTasks) {
		t.Fatalf("CLI decompose of an oversized plan err = %v, want ErrPlanTooManyTasks", err)
	}
}

// An epic whose ID cannot name a plan file is told to use the CLI, and the
// ingest says so every pass instead of letting the attempt cap report that
// no plan arrived.
func TestIngestPendingPlans_UnnameableEpicIDIsReportedAndPromptFallsBack(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 34)
	badID := "bad/" + epic.ID[4:]
	// Bead IDs are not validated on load: rewrite the store file so the epic
	// carries an ID with a path separator, as an imported store might.
	file := filepath.Join(store.Dir(), "beads.json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), epic.ID, badID)), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := beads.NewStore(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	bad := reload(t, reopened, badID)
	if !DecomposePending(bad) {
		t.Fatalf("rewritten epic lost decompose_pending: %+v", bad.Metadata)
	}

	prompt := BuildPrompt(bad)
	if strings.Contains(prompt, planFilePromptPrefix) || !strings.Contains(prompt, "bd decompose "+badID+" --plan") {
		t.Fatalf("prompt for an unnameable ID must send the architect to the CLI, not a plan file:\n%s", prompt)
	}

	res := IngestPendingPlans(reopened, Options{})
	if len(res.Deferred) != 1 || res.Deferred[0].EpicID != badID || !strings.Contains(res.Deferred[0].Reason, "cannot name a plan file") {
		t.Fatalf("ingest = %+v, want the unnameable epic deferred with a reason", res)
	}
	if len(res.Ingested)+len(res.Rejected)+len(res.AlreadyDecomposed) != 0 {
		t.Fatalf("ingest acted on an unnameable epic: %+v", res)
	}
}

// A Replace caller (ImportRunPlan replacing a regenerated plan) retires the
// previous children itself, so a finished requested decomposition does not
// refuse it, while a plain call still gets ErrAlreadyDecomposed.
func TestDecomposeFromOutput_ReplaceReimportsAfterRequestedDecomposition(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 41)
	if _, err := DecomposeFromOutput(store, epic, ingestTestPlan, Options{}); err != nil {
		t.Fatalf("first decompose: %v", err)
	}
	fresh := reload(t, store, epic.ID)
	if !Decomposed(fresh) {
		t.Fatal("requested decomposition did not stamp decomposed_at")
	}
	if _, err := DecomposeFromOutput(store, fresh, ingestTestPlan, Options{}); !errors.Is(err, ErrAlreadyDecomposed) {
		t.Fatalf("plain re-decompose err = %v, want ErrAlreadyDecomposed", err)
	}
	if _, err := DecomposeFromOutput(store, fresh, ingestTestPlan, Options{Replace: true}); err != nil {
		t.Fatalf("Replace re-import: %v", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 4 {
		t.Fatalf("children after Replace re-import = %d, want 4 (caller retires the old set)", n)
	}
}

// The claim reuses decompose_pending, so DecomposePending is false while it
// is held. A claimed epic must still count as queued, an abandoned claim must
// show as stuck, and the auto-approve sweep must not release its draft.
func TestDecomposeStuck_ClaimedEpicStaysVisible(t *testing.T) {
	store := newStore(t)
	now := withDecomposeClock(t, time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC))
	epic := pendingIssueEpic(t, store, 42)
	if err := store.SetMetadata(epic.ID, MetaPlanStatus, PlanStatusDraft); err != nil {
		t.Fatal(err)
	}
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	got := reload(t, store, epic.ID)
	if DecomposePending(got) || !DecomposeQueued(got) {
		t.Fatalf("claimed epic: pending=%v queued=%v, want false/true", DecomposePending(got), DecomposeQueued(got))
	}
	if DecomposeStuck(got) {
		t.Fatal("a live claim is reported stuck")
	}
	if approved := AutoApproveDrafts(store); len(approved) != 0 {
		t.Fatalf("auto-approve released a claimed draft: %v", approved)
	}

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	got = reload(t, store, epic.ID)
	if !DecomposeClaimAbandoned(got) || !DecomposeStuck(got) {
		t.Fatalf("abandoned claim: abandoned=%v stuck=%v, want both true", DecomposeClaimAbandoned(got), DecomposeStuck(got))
	}
}

// A failed decomposed-marker write after the children exist must not move the
// plan file aside: if only the claim reached disk, the next pass after a
// restart rolls those children back as a fragment and needs the file to
// rebuild them.
func TestIngestPendingPlans_MarkDecomposedFailureKeepsPlanFile(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 43)
	path := writePlanFile(t, store, epic.ID, ingestTestPlan)
	prev := markDecomposed
	markDecomposed = func(*beads.Store, string) error {
		return errors.New("write beads.json: no space left on device")
	}
	t.Cleanup(func() { markDecomposed = prev })

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 0 || len(res.Deferred) != 1 || !strings.Contains(res.Deferred[0].Reason, "no space left") {
		t.Fatalf("ingest with a failed marker write = %+v, want the epic deferred", res)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("plan file moved aside after a failed marker write: %v", err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 2 {
		t.Fatalf("children = %d, want 2 (they stand; the marker failed)", n)
	}

	// Other callers keep treating the marker as advisory.
	other := pendingIssueEpic(t, store, 44)
	if _, err := DecomposeFromOutput(store, other, ingestTestPlan, Options{}); err != nil {
		t.Fatalf("DecomposeFromOutput with a failed marker write: %v", err)
	}
}

// withClaimMarkerWriteFailure makes every follow-up write to the claim marker
// (the restore after a failed rollback, the reclaim's release) fail, as a
// store whose disk went bad after the claim itself was written.
func withClaimMarkerWriteFailure(t *testing.T) {
	t.Helper()
	orig := setClaimMarkerIfHeld
	setClaimMarkerIfHeld = func(*beads.Store, string, string, string) error { return errors.New("read-only file system") }
	t.Cleanup(func() { setClaimMarkerIfHeld = orig })
}

// hivecommons/hive#25168 review: restoring the abandoned claim after a failed
// rollback must not overwrite a claim a newer writer took meanwhile (a long
// rollback can outlive DecomposeClaimStaleAfter), or a third reclaimer would
// roll that writer's children back.
func TestRollbackAbandonedClaim_RestoreKeepsNewerWritersClaim(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 45)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))

	newer := decomposeClaimPrefix + start.Add(3*DecomposeClaimStaleAfter).UTC().Format(time.RFC3339)
	orig := rollbackFragment
	rollbackFragment = func(s *beads.Store, id string, _ *Result) error {
		// Another writer takes the claim over while this rollback runs.
		if err := s.SetMetadata(id, MetaDecomposePending, newer); err != nil {
			t.Fatal(err)
		}
		return errors.New("disk full")
	}
	t.Cleanup(func() { rollbackFragment = orig })

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	if _, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{}); !errors.Is(err, errAbandonedRollbackFailed) {
		t.Fatalf("DecomposeFromOutput with a failed rollback = %v, want errAbandonedRollbackFailed", err)
	}
	if got := reload(t, store, epic.ID).Meta(MetaDecomposePending); got != newer {
		t.Fatalf("decompose_pending = %q, want the newer writer's claim %q kept", got, newer)
	}
}

// Double fault: the rollback fails and putting the abandoned claim back fails
// too. The caller still refuses, and the error names both failures.
func TestRollbackAbandonedClaim_RestoreFailureIsReported(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 46)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))

	orig := rollbackFragment
	rollbackFragment = func(*beads.Store, string, *Result) error { return errors.New("disk full") }
	t.Cleanup(func() { rollbackFragment = orig })
	withClaimMarkerWriteFailure(t)

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	_, err := DecomposeFromOutput(store, reload(t, store, epic.ID), ingestTestPlan, Options{})
	if !errors.Is(err, errAbandonedRollbackFailed) || !strings.Contains(err.Error(), "restoring the abandoned claim also failed") {
		t.Fatalf("DecomposeFromOutput = %v, want errAbandonedRollbackFailed naming the failed restore", err)
	}
	if kids := childrenOf(store, epic.ID); len(kids) != 1 || kids[0].ID != fragment.ID {
		t.Fatalf("children = %v, want only the untouched fragment (nothing built on top)", kids)
	}
}

// The reclaim rolls the fragment back, then fails to hand the epic back to
// pending: it reports the error, and the epic keeps the reclaimer's own claim,
// which goes stale and is reclaimed again, rather than being marked pending.
func TestReclaimStaleDecomposeClaim_ReleaseFailureIsReported(t *testing.T) {
	store := newStore(t)
	start := time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC)
	now := withDecomposeClock(t, start)
	epic := pendingIssueEpic(t, store, 47)
	if err := ClaimDecompose(store, epic.ID); err != nil {
		t.Fatalf("ClaimDecompose: %v", err)
	}
	fragment := abandonedFragmentChild(t, store, epic.ID, start.Add(time.Second))
	withClaimMarkerWriteFailure(t)

	*now = now.Add(DecomposeClaimStaleAfter + time.Minute)
	ok, err := ReclaimStaleDecomposeClaim(store, epic.ID)
	if ok || err == nil {
		t.Fatalf("ReclaimStaleDecomposeClaim = (%v, %v), want (false, error)", ok, err)
	}
	if n := len(childrenOf(store, epic.ID)); n != 0 {
		t.Fatalf("children = %d, want the fragment rolled back before the release", n)
	}
	if gone := reload(t, store, fragment.ID); gone.Status != beads.StatusClosed {
		t.Fatalf("fragment child status = %s, want closed", gone.Status)
	}
	got := reload(t, store, epic.ID)
	if DecomposePending(got) || !DecomposeClaimed(got) || DecomposeClaimAbandoned(got) {
		t.Fatalf("decompose_pending = %q, want the reclaimer's fresh claim", got.Meta(MetaDecomposePending))
	}
}

// O_NOFOLLOW refuses a symlink but not a hard link; a plan file with more
// than one link is refused as well, since it can alias a file outside plans/.
func TestIngestPendingPlans_RefusesHardLinkedPlan(t *testing.T) {
	store := newStore(t)
	epic := pendingIssueEpic(t, store, 48)
	target := filepath.Join(store.Dir(), "elsewhere.txt")
	if err := os.WriteFile(target, []byte(ingestTestPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	path := PlanFilePath(store, epic.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, path); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	settlePlanFile(t, path)

	res := IngestPendingPlans(store, Options{})
	if len(res.Ingested) != 0 || len(childrenOf(store, epic.ID)) != 0 {
		t.Fatalf("ingested a hard-linked plan: %+v", res)
	}
	if len(res.Rejected) != 1 || res.Rejected[0].EpicID != epic.ID || !strings.Contains(res.Rejected[0].Reason, "hard links") {
		t.Fatalf("rejected = %v, want the hard-linked epic refused", res.Rejected)
	}
}
