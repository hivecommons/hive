package toolapprove

// Two Inbox instances over one file are the two hive processes of a hosted-
// spoke rolling update (maxSurge=1/maxUnavailable=0 on a ReadWriteMany
// /data, hivecommons/hive#28116): each holds an independent in-memory
// snapshot, and whichever wrote last used to replace the whole file with its
// own snapshot — putting an item the other pod's operator had already
// decided back to pending, and dropping the decision (who, why, and whether
// the granted action ran) from the journal.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// xprocPods returns two inboxes over one path plus a pod constructor for
// third instances, all sharing one mutable clock so a test can order the
// pods' writes like two pods' sweeps.
func xprocPods(t *testing.T) (a, b *Inbox, pod func() *Inbox, clock *time.Time) {
	t.Helper()
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clock = &base
	path := filepath.Join(t.TempDir(), "approvals", "inbox.json")
	pod = func() *Inbox {
		in := NewInbox(path)
		in.now = func() time.Time { return base }
		return in
	}
	return pod(), pod(), pod, clock
}

// TestPeerWriteKeepsOperatorDecision is the reproduction from #28116: pod B
// holds the item as pending, the operator decides it through pod A, and pod
// B then writes the inbox. Before the cross-process merge, B's write put the
// item back to pending and dropped the decision from the journal.
func TestPeerWriteKeepsOperatorDecision(t *testing.T) {
	a, b, pod, _ := xprocPods(t)

	id, err := a.Enqueue(pendingRequest(1), operatorVerdict())
	if err != nil {
		t.Fatalf("pod A Enqueue: %v", err)
	}

	// Pod B reads the inbox, so it holds the item as pending.
	if _, ok := b.Get(id); !ok {
		t.Fatal("pod B does not see the pending item")
	}

	// The operator approves through pod A.
	if _, err := a.Resolve(id, true, "operator", "looks good"); err != nil {
		t.Fatalf("pod A Resolve: %v", err)
	}

	// Pod B writes the inbox — another request arrives on its side.
	if _, err := b.Enqueue(pendingRequest(2), operatorVerdict()); err != nil {
		t.Fatalf("pod B Enqueue: %v", err)
	}

	// The decision survived pod B's write…
	rec, ok := b.ResolvedRecordFor(id)
	if !ok {
		t.Fatal("the operator's decision was dropped from the journal by pod B's write")
	}
	if !rec.Approved || rec.Operator != "operator" || rec.Rationale != "looks good" {
		t.Errorf("journal record = %+v, want the approval pod A recorded", rec)
	}
	// …and the item is not back to pending, in pod B's memory or on disk.
	if _, ok := b.Get(id); ok {
		t.Error("a decided item shows as pending again on pod B")
	}
	if got := pod().Count(); got != 1 {
		t.Errorf("post-roll count = %d, want 1 (only the undecided request)", got)
	}

	// Asked to resolve the same item, pod B returns pod A's record instead
	// of journalling a divergent decision.
	again, err := b.Resolve(id, false, "other", "too late")
	if !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("pod B Resolve of a peer-decided item: err = %v, want ErrAlreadyResolved", err)
	}
	if !again.Approved || again.Operator != "operator" {
		t.Errorf("ErrAlreadyResolved record = %+v, want pod A's approval", again)
	}
}

// A decision recorded by one pod must be visible to the other pod's reads,
// not only to its writes: a stale pod must not keep offering an already
// decided item to its operator (#28116 maintainer check).
func TestReadsNoticePeerDecision(t *testing.T) {
	a, b, _, _ := xprocPods(t)

	id, err := a.Enqueue(pendingRequest(1), operatorVerdict())
	if err != nil {
		t.Fatalf("pod A Enqueue: %v", err)
	}
	if got := len(b.List()); got != 1 {
		t.Fatalf("pod B List = %d items, want 1", got)
	}

	if _, err := a.Resolve(id, false, "operator", "no"); err != nil {
		t.Fatalf("pod A Resolve: %v", err)
	}

	if got := len(b.List()); got != 0 {
		t.Errorf("pod B still lists %d item(s) another pod denied", got)
	}
	if _, ok := b.Get(id); ok {
		t.Error("pod B still serves an item another pod denied")
	}
	if n := b.Count(); n != 0 {
		t.Errorf("pod B Count = %d, want 0", n)
	}
}

// A lost executed flag leaves the journal saying a granted action never ran.
// The merge ORs Executed, so a grant either pod carried out stays carried
// out even when the other pod writes from a stale snapshot.
func TestExecutedFlagSurvivesPeerWrite(t *testing.T) {
	a, b, pod, _ := xprocPods(t)

	id, err := a.Enqueue(pendingRequest(1), operatorVerdict())
	if err != nil {
		t.Fatalf("pod A Enqueue: %v", err)
	}
	if _, ok := b.Get(id); !ok {
		t.Fatal("pod B does not see the pending item")
	}
	if _, err := a.Resolve(id, true, "operator", "ok"); err != nil {
		t.Fatalf("pod A Resolve: %v", err)
	}
	// Pod B adopts the journal record before the grant has run.
	if rec, ok := b.ResolvedRecordFor(id); !ok || rec.Executed {
		t.Fatalf("pod B journal record = %+v, ok = %v, want un-executed", rec, ok)
	}

	if err := a.MarkExecuted(id); err != nil {
		t.Fatalf("pod A MarkExecuted: %v", err)
	}
	// Pod B writes from its stale, un-executed copy of the record.
	if _, err := b.Enqueue(pendingRequest(2), operatorVerdict()); err != nil {
		t.Fatalf("pod B Enqueue: %v", err)
	}

	rec, ok := pod().ResolvedRecordFor(id)
	if !ok {
		t.Fatal("the journal record was dropped by pod B's write")
	}
	if !rec.Executed {
		t.Error("the executed flag was lost across pod B's write; the journal says a granted action never ran")
	}
}

// An item dropped on purpose must not come back through the other pod's
// write: here an expired pending row, swept off disk by pod A while pod B
// still holds it in memory (#28116 maintainer check). Pod B's write is a
// MarkExecuted, the one pre-fix path that persisted without sweeping.
func TestExpiredPendingNotResurrectedByPeerWrite(t *testing.T) {
	a, b, pod, clock := xprocPods(t)
	const ttl = time.Hour
	a.SetPendingTTL(ttl)
	b.SetPendingTTL(ttl)

	id1, err := a.Enqueue(pendingRequest(1), operatorVerdict())
	if err != nil {
		t.Fatalf("pod A Enqueue #1: %v", err)
	}
	if _, err := a.Resolve(id1, true, "operator", "ok"); err != nil {
		t.Fatalf("pod A Resolve: %v", err)
	}
	if _, err := a.Enqueue(pendingRequest(2), operatorVerdict()); err != nil {
		t.Fatalf("pod A Enqueue #2: %v", err)
	}
	// Pod B loads both rows, then the item expires and pod A sweeps it off.
	if got := b.Count(); got != 1 {
		t.Fatalf("pod B Count = %d, want 1 pending", got)
	}
	*clock = clock.Add(2 * ttl)
	if n, err := a.Sweep(); err != nil || n != 1 {
		t.Fatalf("pod A Sweep = (%d, %v), want (1, nil)", n, err)
	}

	// Pod B, which still holds the expired row in memory, writes the inbox.
	if err := b.MarkExecuted(id1); err != nil {
		t.Fatalf("pod B MarkExecuted: %v", err)
	}

	// A third pod with no TTL would adopt the row if it were still on disk.
	fresh := pod()
	fresh.SetPendingTTL(0)
	if got := fresh.Count(); got != 0 {
		t.Errorf("post-roll count = %d, want 0 — an expired row came back through pod B's write", got)
	}
	if rec, ok := fresh.ResolvedRecordFor(id1); !ok || !rec.Executed {
		t.Errorf("journal record for the decided item = %+v, ok = %v, want executed", rec, ok)
	}
}

// A journal record pruned on purpose must not come back through the other
// pod's write: pod B holds the record in memory, pod A's write prunes it
// under the 30-day retention, and pod B's own write must prune it too rather
// than persist it again.
func TestPrunedJournalRecordNotResurrectedByPeerWrite(t *testing.T) {
	a, b, pod, clock := xprocPods(t)

	id, err := a.Enqueue(pendingRequest(1), operatorVerdict())
	if err != nil {
		t.Fatalf("pod A Enqueue: %v", err)
	}
	if _, err := a.Resolve(id, true, "operator", "ok"); err != nil {
		t.Fatalf("pod A Resolve: %v", err)
	}
	if got := b.Count(); got != 0 {
		t.Fatalf("pod B Count = %d, want 0", got)
	}

	*clock = clock.Add(31 * 24 * time.Hour)
	// Pod A's write prunes the record; pod B's later write still holds it.
	if _, err := a.Enqueue(pendingRequest(2), operatorVerdict()); err != nil {
		t.Fatalf("pod A Enqueue #2: %v", err)
	}
	if _, err := b.Enqueue(pendingRequest(3), operatorVerdict()); err != nil {
		t.Fatalf("pod B Enqueue: %v", err)
	}

	if _, ok := pod().ResolvedRecordFor(id); ok {
		t.Error("a journal record past retention came back through pod B's write")
	}
}

// A record past retention that an older writer left on disk is not adopted
// by a fresh pod either: the merge applies the pruning rule, not only the
// write path.
func TestMergeDoesNotAdoptPrunedRecordFromDisk(t *testing.T) {
	_, _, pod, clock := xprocPods(t)
	in := pod()
	*clock = clock.Add(31 * 24 * time.Hour)

	old := inboxState{Resolved: []ResolvedRecord{{
		ID:         "pruned-long-ago",
		Approved:   true,
		ResolvedAt: clock.Add(-31 * 24 * time.Hour),
	}}}
	data, err := json.MarshalIndent(old, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// NewInbox does not touch the file until first use, and nothing else in
	// this test persists, so the approvals dir the seed file lives in is not
	// there yet — unlike the other pods' tests, whose Enqueue creates it.
	if err := os.MkdirAll(filepath.Dir(in.path), inboxDirMode); err != nil {
		t.Fatalf("seed dir: %v", err)
	}
	if err := os.WriteFile(in.path, data, 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if _, ok := in.ResolvedRecordFor("pruned-long-ago"); ok {
		t.Error("a journal record past retention was adopted from disk")
	}
}

// Two pods that resolved the same item without seeing each other — possible
// only where the cross-process lock is not dependable — converge on the
// first operator decision, with Executed ORed.
func TestMergeKeepsFirstDecisionAndExecutedFlag(t *testing.T) {
	_, _, pod, clock := xprocPods(t)
	in := pod()
	base := *clock

	in.state.Resolved = []ResolvedRecord{{
		ID:         "x",
		Approved:   false,
		ResolvedAt: base.Add(time.Hour), // pod B decided later
		Executed:   true,
	}}
	in.mergeStateLocked(inboxState{Resolved: []ResolvedRecord{{
		ID:         "x",
		Approved:   true,
		ResolvedAt: base, // pod A decided first
	}}})

	if len(in.state.Resolved) != 1 {
		t.Fatalf("journal = %d records, want 1", len(in.state.Resolved))
	}
	rec := in.state.Resolved[0]
	if !rec.Approved {
		t.Error("the later decision won; the first operator decision must survive")
	}
	if !rec.Executed {
		t.Error("Executed was lost in the merge; a grant either pod carried out must stay carried out")
	}
}

// The lock a write cycle holds is a real cross-writer lock: a second taker
// on the same path is refused while it is held, and succeeds after release.
func TestInboxLockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals", "inbox.json")
	unlock := lockPath(path+".lock", time.Second)
	if unlock == nil {
		t.Fatal("first writer could not take the lock")
	}
	if lockPath(path+".lock", 0) != nil {
		t.Error("a second writer took the lock while it was held")
	}
	unlock()
	if again := lockPath(path+".lock", time.Second); again == nil {
		t.Fatal("lock not retaken after release")
	} else {
		again()
	}
}
