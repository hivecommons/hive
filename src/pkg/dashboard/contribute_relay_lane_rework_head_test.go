package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A row the lane rework queued describes one commit. Observed 2026-12-29 on
// hivecommons/hive#27877 (hive v6): the row waited twenty minutes, the branch
// was rebuilt, and twelve seconds later a relay was handed the old commit; the
// rebuild was then credited to it as its push (hivecommons/hive#27972).
func TestLaneReworkRowIsDroppedWhenItsHeadMoves(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	for _, number := range []int{oneFixerPR, oneFixerOther} {
		s.stageStore.Observe(stagelabels.Key(oneFixerRepo, number), stagelabels.ReturnedToContributor, "label:needs-rebase")
	}
	// The fixture's other rows stay out of this test.
	s.deps.Config.Hub.ContributeQueueHold = []string{
		"hivecommons/hive#25460", "hivecommons/hive#25500", "hivecommons/hive#25600",
	}
	simpleMode(s, true)

	// The first read of the PR's state fails, so the row stays queued.
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateUnchecked, "", errors.New("read deferred")
	}
	if msg, filtered := hub.selectLaneReworkTask(laneReworkScanner(hub, laneReworkAuthor), laneReworkLate); msg != nil {
		t.Fatalf("setup: handed %+v (filtered %v), want the row held in the queue", msg, filtered)
	}
	queued := hub.fixQueue().Queued("")
	if len(queued) == 0 || queued[0].HeadSHA == "" {
		t.Fatalf("setup: queued = %+v, want a lane rework row with a head", queued)
	}

	// The branch then moves, and the next read reaches the forge.
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"state":"open","head":{"sha":"ffffffffffffffffffffffffffffffffffffffff"}}`))
	}))
	defer api.Close()
	hub.fixPRStateHook = nil
	s.deps.GHClient = github.NewClientForTest(api.URL, "hivecommons", []string{"hive"}, hub.logger)

	state, _, err := hub.fixPRStateOf(context.Background(), queued[0])
	if err != nil {
		t.Fatalf("fixPRStateOf: %v", err)
	}
	if state != fixPRStateHeadMoved {
		t.Fatalf("fixPRStateOf = %d for a row whose head moved, want %d", state, fixPRStateHeadMoved)
	}
}
