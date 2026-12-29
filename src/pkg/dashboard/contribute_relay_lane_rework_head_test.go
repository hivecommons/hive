package dashboard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A lane rework row is read from a snapshot, so its head can be older than the
// pull request's. Its recorded reason can be a wait (check-pending) that names
// no failing check, and the queue must still compare the head before it hands
// the row to a relay.
func TestLaneReworkRowForAReplacedHeadIsNotHandedOut(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	for _, number := range []int{oneFixerPR, oneFixerOther} {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, number), stagelabels.ReturnedToContributor, "check-pending")
	}
	// The fixture's other rows stay out of this test.
	s.deps.Config.Hub.ContributeQueueHold = []string{
		"hivecommons/hive#25460", "hivecommons/hive#25500", "hivecommons/hive#25600",
	}
	simpleMode(s, true)
	// GitHub has a newer head than the lane's rows ("aaa" and "bbb").
	var reads atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/pulls/") {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		_, _ = io.WriteString(w, `{"state":"open","head":{"sha":"newer-head"}}`)
	}))
	t.Cleanup(api.Close)
	s.deps.GHClient = github.NewClientForTest(api.URL, "hivecommons", []string{"hive"}, s.logger)
	hub.fixPRStateHook = nil // read the PR's state from the fake API
	relay := laneReworkScanner(hub, laneReworkAuthor)

	if msg, filtered := hub.selectLaneReworkTask(relay, laneReworkLate); msg != nil {
		t.Fatalf("a relay was handed a rework row for a replaced head: #%d (filtered %v)", msg.Number, filtered)
	}
	if reads.Load() == 0 {
		t.Fatal("no pull request was read: the lane offered no row")
	}
	for _, number := range []int{oneFixerPR, oneFixerOther} {
		if oneFixerQueued(hub, number) || oneFixerDispatchesFor(hub, number) != 0 {
			t.Fatalf("#%d stayed in the fix queue after its head moved", number)
		}
		if got := laneReworkRecord(t, s, number).ReworkRequeue.Count; got != 0 {
			t.Fatalf("#%d has %d worker turns booked, want 0: no worker had it", number, got)
		}
	}
}
