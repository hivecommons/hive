package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// hivecommons/hive#26254: a release to the fix queue and what became of it
// are kept on the stage record, so both outlive the in-memory queue.
func TestQueueReleaseRecordsFollowThroughAndSurvivesReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	store := NewStore(path, nil)
	key := Key("org/r", 7)
	now := time.Now()

	if store.NoteQueueRelease(key, QueueRelease{Head: "aaa", By: "op", At: now}) {
		t.Fatal("a release was recorded for a PR the store has no record of")
	}
	store.Observe(key, ReturnedToContributor, "conflicting")
	if !store.NoteQueueRelease(key, QueueRelease{Head: "aaa", By: "op", At: now, Reason: "conflicting", TakenBy: "stale", Task: "stale"}) {
		t.Fatal("release not recorded")
	}
	rec, _ := store.Get(key)
	rel, ok := rec.QueueReleased("aaa")
	if !ok || rel.By != "op" || rel.Reason != "conflicting" || rel.TakenBy != "" || rel.Task != "" {
		t.Fatalf("fresh release = %+v ok=%v, want it standing with no hand-out", rel, ok)
	}
	if _, ok := rec.QueueReleased("bbb"); ok {
		t.Fatal("the release still stands after the head moved")
	}
	if _, ok := rec.QueueReleased(""); !ok {
		t.Fatal("an unknown head must not hide the release")
	}

	// A report for a task that was never handed out is ignored.
	if store.NoteQueueReleaseEnded(key, "fix-1", QueueReleaseNotPushed, now) {
		t.Fatal("an end was recorded before any hand-out")
	}
	if !store.NoteQueueReleaseTaken(key, "bee2", "fix-1", now.Add(time.Second)) {
		t.Fatal("hand-out not recorded")
	}
	if store.NoteQueueReleaseEnded(key, "fix-0", QueueReleaseNotPushed, now) {
		t.Fatal("another task's end was recorded on this hand-out")
	}
	if !store.NoteQueueReleaseEnded(key, "fix-1", QueueReleaseNotPushed, now.Add(4*time.Minute)) {
		t.Fatal("end not recorded")
	}
	if err := store.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	reloaded := NewStore(path, nil)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	rec, _ = reloaded.Get(key)
	rel, ok = rec.QueueReleased("aaa")
	if !ok || rel.TakenBy != "bee2" || rel.Task != "fix-1" || rel.Outcome != QueueReleaseNotPushed || rel.EndedAt.IsZero() {
		t.Fatalf("release after reload = %+v ok=%v", rel, ok)
	}

	// A second hand-out starts clean; a second release drops the first's
	// follow-through; a clear removes it.
	reloaded.NoteQueueReleaseTaken(key, "bee3", "fix-2", now.Add(time.Hour))
	rec, _ = reloaded.Get(key)
	if rel, _ = rec.QueueReleased("aaa"); rel.TakenBy != "bee3" || rel.Outcome != "" || !rel.EndedAt.IsZero() {
		t.Fatalf("second hand-out kept the first one's end: %+v", rel)
	}
	reloaded.NoteQueueRelease(key, QueueRelease{Head: "aaa", By: "op2", At: now.Add(2 * time.Hour)})
	rec, _ = reloaded.Get(key)
	if rel, _ = rec.QueueReleased("aaa"); rel.By != "op2" || rel.TakenBy != "" {
		t.Fatalf("second release = %+v", rel)
	}
	reloaded.ClearQueueRelease(key)
	rec, _ = reloaded.Get(key)
	if _, ok := rec.QueueReleased(""); ok {
		t.Fatal("release still on record after the clear")
	}
}
