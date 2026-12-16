package dashboard

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Contributor work for an archived repository (hivecommons/hive#24291).
// Observed 2026-12-16 on knuckle: projectbluefin/media-writer was archived at
// 00:24Z, and the hub requeued stage-072 rework for its #565 and dispatched
// it as fix-pr three times in the next 40 minutes. None could push.

const archivedSkipLog = "repository is archived and read-only"

func archivedLogHub(t *testing.T) (*ContributeWSHub, *stagelabels.Store, *lockedBuffer) {
	t.Helper()
	hub, _, store := reworkHub(t)
	logs := &lockedBuffer{}
	hub.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return hub, store, logs
}

// An open stage-072 PR in an archived repository is never requeued nor
// dispatched, and the skip is logged once however many times the relay asks.
func TestArchivedRepoReworkIsNotRequeued(t *testing.T) {
	hub, store, logs := archivedLogHub(t)
	got := captureFixDispatch(hub)
	noteRework(store, "org/r", 565, stagelabels.ReturnedToContributor, "alice")
	store.MarkNudged(stagelabels.Key("org/r", 565), "d6719d5c4fb3", 1, true, time.Now().Add(-time.Hour))
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	hub.noteRepoArchived("org/r")
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())

	for i := 0; i < 3; i++ {
		if n := hub.requeueLostRework("alice", hub.fixQueue()); n != 0 {
			t.Fatalf("pass %d: requeued %d, want 0", i, n)
		}
		if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
			t.Fatalf("pass %d: dispatched a fix in an archived repository: %+v", i, msg)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("dispatches = %+v, want none", *got)
	}
	if q := hub.fixQueue().Queued("alice"); len(q) != 0 {
		t.Fatalf("queued = %+v, want none", q)
	}
	if n := strings.Count(logs.String(), archivedSkipLog); n != 1 {
		t.Fatalf("archived skip logged %d times, want 1:\n%s", n, logs.String())
	}
}

// A fix queued before its repository was archived is dropped at dispatch.
func TestArchivedRepoQueuedFixIsDropped(t *testing.T) {
	hub, _, logs := archivedLogHub(t)
	got := captureFixDispatch(hub)
	fixPRStates(hub, nil)
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	item := fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc123", OpenedAt: time.Now()}
	if !hub.fixQueue().Enqueue("alice", item) {
		t.Fatal("enqueue refused")
	}
	hub.rememberFixOwner("alice", item.Key())

	hub.noteRepoArchived("org/r")
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched a fix in an archived repository: %+v", msg)
	}
	if len(*got) != 0 {
		t.Fatalf("dispatches = %+v, want none", *got)
	}
	if q := hub.fixQueue().Queued("alice"); len(q) != 0 {
		t.Fatalf("queued = %+v, want the archived fix dropped", q)
	}
	if !strings.Contains(logs.String(), "dropped a fix in an archived repository") {
		t.Fatalf("no drop log:\n%s", logs.String())
	}
}

// The dispatch check's PR read reports the base repository archived: the fix
// is dropped and the repository remembered, so the next requeue skips it.
func TestArchivedRepoLearnedFromPRReadDropsFix(t *testing.T) {
	hub, store, _ := archivedLogHub(t)
	got := captureFixDispatch(hub)
	fixPRStates(hub, map[string]fixPRState{"org/r#9": fixPRStateArchived})
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if !hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 9, HeadSHA: "abc123", OpenedAt: time.Now()}) {
		t.Fatal("enqueue refused")
	}
	if msg := hub.selectFixTask(c); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("dispatched a fix in an archived repository: %+v", msg)
	}
	if len(*got) != 0 || len(hub.fixQueue().Queued("alice")) != 0 {
		t.Fatalf("dispatches = %+v, queued = %+v, want none", *got, hub.fixQueue().Queued("alice"))
	}
	if !hub.repoArchived("org/r") {
		t.Fatal("repository not remembered as archived after the PR read")
	}

	noteRework(store, "org/r", 10, stagelabels.ReturnedToContributor, "alice")
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	if n := hub.requeueLostRework("alice", hub.fixQueue()); n != 0 {
		t.Fatalf("requeued %d after the repository was found archived, want 0", n)
	}
}

// No issue task is assigned in an archived repository; the negative-ack
// names the archived_repo filter.
func TestArchivedRepoIssueIsNotAssigned(t *testing.T) {
	hub, s := covK2Hub(t)
	oneActionableIssue(s)
	hub.repoArchivedHook = func(repo string) bool { return repo == "myorg/repo1" }

	msg := hub.selectTask(lockScopeConn(hub, "dave", "c-dave"))
	if msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("expected task_unavailable, got %+v", msg)
	}
	if msg.Filtered[filterArchivedRepo] != 1 {
		t.Fatalf("filtered[%s] = %d, want 1 (%v)", filterArchivedRepo, msg.Filtered[filterArchivedRepo], msg.Filtered)
	}
}

// Unrelated repositories are unaffected.
func TestRepoArchivedOnlyMatchesMarkedRepo(t *testing.T) {
	hub, _ := covK2Hub(t)
	hub.noteRepoArchived("org/archived")
	if !hub.repoArchived("ORG/Archived") {
		t.Fatal("marked repo not archived (case-insensitive)")
	}
	if hub.repoArchived("org/live") {
		t.Fatal("unmarked repo reported archived")
	}
}
