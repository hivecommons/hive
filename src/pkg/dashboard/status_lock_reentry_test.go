package dashboard

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// statusLockReentryTimeout is how long a status read or hold may take before
// the test calls it a deadlock. The work itself takes milliseconds.
const statusLockReentryTimeout = 20 * time.Second

// statusLockReentryServer grants the scanner role to a contributor with no
// live runner, so building the served status counts the scanner lane's work,
// which reads the published status.
func statusLockReentryServer(t *testing.T) *Server {
	t.Helper()
	s := presenceTestServer(t,
		[]string{"scanner"},
		[]config.ClankerAgentGrant{{Login: "alice", Role: "scanner"}})
	setStatusIssues(s,
		map[string]any{"number": float64(1), "title": "first", "author": "bob", "labels": []any{"stage/010-actionable"}},
		map[string]any{"number": float64(2), "title": "second", "author": "bob", "labels": []any{"stage/010-actionable"}})
	return s
}

// A hold moves the item and builds the SSE frame under the status write lock.
// Counting the lane's work there took the same lock again and never returned,
// so every later status read, and the liveness probe, hung with it.
func TestRepoHoldDoesNotDeadlockWithUnregisteredRole(t *testing.T) {
	s := statusLockReentryServer(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.applyRepoHoldToStatus("myorg/repo1", 1, "issue", true, "hold", nil)
	}()
	select {
	case <-done:
	case <-time.After(statusLockReentryTimeout):
		t.Fatal("holding an item deadlocked on statusMu")
	}
}

// A status poll that takes the read lock twice deadlocks as soon as a writer
// queues between the two reads. This is the liveness restart loop seen on a
// busy hive: polls and mutations overlap all the time.
func TestStatusPollDoesNotDeadlockWithConcurrentMutations(t *testing.T) {
	s := statusLockReentryServer(t)
	const pollers, pollsEach = 4, 50
	var polls, all sync.WaitGroup
	for i := 0; i < pollers; i++ {
		polls.Add(1)
		go func() {
			defer polls.Done()
			for j := 0; j < pollsEach; j++ {
				s.handleStatus(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/status", nil))
			}
		}()
	}
	// The mutator keeps queuing writers for as long as any poll runs, so a
	// writer is waiting between a poll's two read locks again and again.
	stop := make(chan struct{})
	all.Add(1)
	go func() {
		defer all.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			s.noteStatusMutation()
			runtime.Gosched()
		}
	}()
	done := make(chan struct{})
	go func() { polls.Wait(); close(stop); all.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(statusLockReentryTimeout):
		t.Fatal("status polls and mutations deadlocked on statusMu")
	}
}
