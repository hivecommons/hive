package dashboard

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// fixOrphanReleaseLevels records the level of every "fix-pr dispatch
// orphaned by a dropped connection" log line.
type fixOrphanReleaseLevels struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (r *fixOrphanReleaseLevels) Enabled(context.Context, slog.Level) bool { return true }
func (r *fixOrphanReleaseLevels) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *fixOrphanReleaseLevels) WithGroup(string) slog.Handler            { return r }
func (r *fixOrphanReleaseLevels) Handle(_ context.Context, rec slog.Record) error {
	if rec.Message == "[contribute-ws] fix-pr dispatch orphaned by a dropped connection; requeued" {
		r.mu.Lock()
		r.levels = append(r.levels, rec.Level)
		r.mu.Unlock()
	}
	return nil
}

// A fix-pr dispatch whose relay's socket dropped is requeued for the next
// ready relay: the release is the connection churning, not a hub fault —
// #4260 established a dropped socket is not a failure of the work, and
// #23496 took the issue lane's disconnect release to Info for exactly this
// reason. The line must log below Warn: at Warn the fleet self-report feed
// filed every relay flap as unclassified_error_repeated (6 in 10m on one
// hive in surge mode, hivecommons/hive#25984). The requeue itself is
// unchanged.
func TestFixDispatchOrphanedReleaseLogsBelowWarn(t *testing.T) {
	hub, srv, _ := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	fixPRStates(hub, nil)
	sched := hub.fixQueue()
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		return &gh.PullRequest{
			Title: gh.Ptr("fix: thing"), HTMLURL: gh.Ptr("https://github.com/org/r/pull/1904"),
			Head: &gh.PullRequestBranch{SHA: gh.Ptr("abc123")},
		}, nil
	}

	lane := fixConn(hub, "alice", &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 4}, time.Now())
	sched.Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 1904, Cause: fixqueue.Cause{Signature: "fork-workflow-update"}})
	msg := hub.selectFixTask(lane)
	if msg == nil || msg.Kind != taskKindFixPR || len(msg.FixPRs) != 1 || msg.FixPRs[0].Number != 1904 {
		t.Fatalf("fix-pr assignment = %+v, want a fix-pr task for org/r#1904", msg)
	}

	levels := &fixOrphanReleaseLevels{}
	hub.logger = slog.New(levels)

	// The relay's socket drops: no live connection holds the dispatch any
	// more, so the orphan sweep releases it back to the queue.
	hub.mu.Lock()
	delete(hub.connections, lane.connID)
	hub.mu.Unlock()
	hub.releaseOrphanedFixes(sched)

	levels.mu.Lock()
	got := append([]slog.Level(nil), levels.levels...)
	levels.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("orphaned-dispatch release logged %d time(s) at %v, want exactly once", len(got), got)
	}
	if got[0] >= slog.LevelWarn {
		t.Fatalf("orphaned-dispatch release logged at %v, want below Warn so the self-report feed does not file it", got[0])
	}
}
