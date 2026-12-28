package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// queuedHandoutSweep sets up oneFixerPR with every worker turn booked and
// returns a function that runs one stall-fallback pass with the given clock and
// answers every write it has made to the forge so far.
func queuedHandoutSweep(t *testing.T) (*ContributeWSHub, func(now time.Time) []string) {
	t.Helper()
	s, hub := oneFixerTestServer(t)
	simpleMode(s, true)
	if !s.stageStore.SetReworkRequeue(stagelabels.Key(oneFixerRepo, oneFixerPR), stagelabels.ReworkRequeue{
		Head: "aaa", Count: config.SimpleWorkflowMaxUnmovedTurns, At: time.Now(), PushChecked: true,
	}) {
		t.Fatal("no stage record")
	}
	var mu sync.Mutex
	var writes []string
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			_, _ = w.Write([]byte("{}"))
			return
		}
		kind := path.Base(r.URL.Path)
		mu.Lock()
		writes = append(writes, kind)
		mu.Unlock()
		if kind == "labels" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	t.Cleanup(forge.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(forge.URL, "hivecommons", []string{"hive"}, covBLogger())
	return hub, func(now time.Time) []string {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{simplePR(nil)}, s.stageStore, now)
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

// The fifth turn is booked when the pull request goes into the fix queue, before
// a relay has it. On hivecommons/forager on 2026-12-27 the loop guard ran in that
// moment and asked a person, one second before the relay got the pull request it
// then fixed.
func TestSimpleWorkflowDoesNotParkAQueuedHandout(t *testing.T) {
	hub, sweep := queuedHandoutSweep(t)
	oneFixerEnqueue(t, hub, oneFixerPR)
	if got := sweep(time.Now()); len(got) != 0 {
		t.Fatalf("writes while the last hand-out waits in the fix queue = %v, want none: no worker has had that turn yet", got)
	}

	// Nobody took it: the owner is asked after all.
	if got := sweep(time.Now().Add(11 * time.Minute)); !slices.Equal(got, []string{"labels", "comments"}) {
		t.Fatalf("writes 11 minutes after it was queued = %v, want the needs-human label and one comment", got)
	}
}

// A pass keeps the clock it started with. A relay that is handed the pull request
// while the pass runs has it, although the hand-out is newer than that clock.
func TestSimpleWorkflowDoesNotParkAHandoutNewerThanThePass(t *testing.T) {
	hub, sweep := queuedHandoutSweep(t)
	started := time.Now().Add(-time.Second)
	fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if d := hub.fixQueue().DispatchAtBoundary("", fixqueue.Capacity{Parallel: true, Max: 1, Holder: oneFixerRelay}); d == nil {
		t.Fatal("the fix queue handed nothing out")
	}
	if got := sweep(started); len(got) != 0 {
		t.Fatalf("writes for a hand-out newer than the pass = %v, want none: the relay has just been given it", got)
	}
}
