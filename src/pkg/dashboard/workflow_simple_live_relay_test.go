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
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A turn is booked when it is handed out, so the fifth one spends the count
// while its worker is still on the pull request. On the reporting hive three
// pull requests asked the owner 15 to 36 seconds after a relay got the fix, and
// one of those relays pushed it ten minutes later.
func TestSimpleWorkflowDoesNotParkWhileARelayWorks(t *testing.T) {
	s, hub := oneFixerTestServer(t)
	relay := fixConn(hub, oneFixerRelay, fixCaps(capFixPRInterrupt), time.Now())
	oneFixerEnqueue(t, hub, oneFixerPR)
	if msg := hub.dispatchFixes([]*ContributorConnection{relay}, false); msg == nil || msg.Number != oneFixerPR {
		t.Fatalf("relay dispatch = %+v, want #%d", msg, oneFixerPR)
	}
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
	sweep := func() []string {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{simplePR(nil)}, s.stageStore, time.Now())
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}

	if got := sweep(); len(got) != 0 {
		t.Fatalf("writes while a relay works on the pull request = %v, want none: the last worker finishes first", got)
	}

	// The relay is gone and the head did not move: now the owner is asked.
	hub.mu.Lock()
	delete(hub.connections, relay.connID)
	hub.mu.Unlock()
	if got := sweep(); !slices.Equal(got, []string{"labels", "comments"}) {
		t.Fatalf("writes once nobody works on it = %v, want the needs-human label and one comment", got)
	}
}
