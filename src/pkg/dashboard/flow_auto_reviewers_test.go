package dashboard

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Reviewer capacity under Auto (hivecommons/hive#28692, plan step 3): with
// its own bound on, Auto adds a reviewer above the autoscaler's maximum while
// review is the limit and the lane is full, records and audits it as the
// flow controller, waits, takes it back when nothing waits, and an undo puts
// it back. The rule itself is pkg/autobalance's TestAdviseFlowReviewers.

// flowReviewersBoard is a board where review is the limit and nothing else
// holds: three changes in review, the merge target low enough that the work
// is not "too little", and no producer to move.
func flowReviewersBoard(s *Server, g *config.GovernorConfig) (*StageTrackerResponse, *StatusPayload) {
	g.FlowBalance.Targets = config.FlowTargetsConfig{MergesPerHourMin: 1, MergesPerHourMax: 2, InWorkMax: 4}
	status := minimalPayload()
	status.Governor.Mode = "busy"
	return &StageTrackerResponse{OpenPRs: 3, Health: &askpolicy.Health{Moving: 3}, Items: []StageTrackerItem{
		flowRow(10, simpleStageReview, askpolicy.StateMoving), flowRow(11, simpleStageReview, askpolicy.StateMoving), flowRow(12, simpleStageReview, askpolicy.StateMoving),
	}}, status
}

// flowReviewersLane stubs the reviewer autoscaler: running reviewers and
// changes waiting for one.
func flowReviewersLane(s *Server, running, waiting *int) {
	s.deps.ReviewerAutoscaleStatus = func() autoscale.Status {
		a := s.deps.Config.Review.Reviewers.Autoscale
		return autoscale.Status{Enabled: true, Agent: "reviewer", Min: 1, Max: a.EffectiveMax(), Current: *running, Backlog: *waiting}
	}
}

func TestFlowAutoReviewersMoveOneAtATime(t *testing.T) {
	s, g, now := flowAutoServer(t)
	t.Cleanup(setAuditLogPathForTest(filepath.Join(t.TempDir(), "audit.jsonl")))
	s.audit = &AuditLog{}
	resp, status := flowReviewersBoard(s, g)
	a := &s.deps.Config.Review.Reviewers.Autoscale
	*a = config.ReviewerAutoscaleConfig{Enabled: true, Agent: "reviewer", Max: 3}
	running, waiting := 3, 4
	flowReviewersLane(s, &running, &waiting)

	// The bound is off by default: nothing moves.
	s.flowControl(resp, status, nil, now)
	if a.FlowAdded != 0 {
		t.Fatalf("flow_added = %d with the bound off", a.FlowAdded)
	}

	g.FlowBalance.Bounds.Reviewers = true
	s.flowControl(resp, status, nil, now)
	if a.FlowAdded != 1 || a.Max != 3 || a.EffectiveMax() != 4 {
		t.Fatalf("after the board: flow_added %d, max %d, effective %d; want one added above the owner's 3", a.FlowAdded, a.Max, a.EffectiveMax())
	}
	entries := s.flow.changes.Since(now.Add(-time.Hour))
	if len(entries) != 1 || entries[0].Who != flowAutoWho || entries[0].Changes[0].Mode != autobalance.FlowReviewersMode ||
		entries[0].Changes[0].From != "3" || entries[0].Changes[0].To != "4" {
		t.Fatalf("change log = %+v, want one move of the most reviewers from 3 to 4 by the flow controller", entries)
	}
	if got := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Hour), flowReviewersAudit); len(got) != 1 {
		t.Fatalf("audit = %d %s entries, want 1", len(got), flowReviewersAudit)
	}

	// The lane fills the new room, but the wait after a change holds the next.
	running = 4
	s.flowControl(resp, status, nil, now.Add(10*time.Minute))
	if a.FlowAdded != 1 {
		t.Fatalf("flow_added = %d inside the wait, want still 1", a.FlowAdded)
	}

	// Nothing waits an hour later: the reviewer Auto added goes back.
	waiting = 0
	s.flowControl(resp, status, nil, now.Add(61*time.Minute))
	if a.FlowAdded != 0 || a.EffectiveMax() != 3 {
		t.Fatalf("after nothing waited: flow_added %d, effective %d; want the owner's 3 back", a.FlowAdded, a.EffectiveMax())
	}
	// And never below what the owner set.
	s.flowControl(resp, status, nil, now.Add(3*time.Hour))
	if a.FlowAdded != 0 || a.Max != 3 {
		t.Fatalf("flow_added %d, max %d; Auto took more than it added", a.FlowAdded, a.Max)
	}
}

func TestFlowAutoReviewersHeldOutsideAuto(t *testing.T) {
	s, g, now := flowPanelServer(t) // Advise, level not set
	resp, status := flowReviewersBoard(s, g)
	g.FlowBalance.Bounds.Reviewers = true
	a := &s.deps.Config.Review.Reviewers.Autoscale
	*a = config.ReviewerAutoscaleConfig{Enabled: true, Agent: "reviewer", Max: 3}
	running, waiting := 3, 4
	flowReviewersLane(s, &running, &waiting)

	s.flowControl(resp, status, nil, now)
	g.FlowBalance.Mode = config.FlowModeAuto // below level 5: held to Advise
	s.flowControl(resp, status, nil, now)
	if a.FlowAdded != 0 {
		t.Fatalf("flow_added = %d outside Auto", a.FlowAdded)
	}
}

func TestFlowAutoReviewersUndo(t *testing.T) {
	s, g, now := flowAutoServer(t)
	resp, status := flowReviewersBoard(s, g)
	g.FlowBalance.Bounds.Reviewers = true
	a := &s.deps.Config.Review.Reviewers.Autoscale
	*a = config.ReviewerAutoscaleConfig{Enabled: true, Agent: "reviewer", Max: 3}
	running, waiting := 3, 4
	flowReviewersLane(s, &running, &waiting)
	s.flowControl(resp, status, nil, now)
	entries := s.flow.changes.Since(now.Add(-time.Hour))
	if len(entries) != 1 {
		t.Fatalf("change log = %+v", entries)
	}

	// Somebody set the maximum by hand since: the undo is refused.
	a.Max, a.FlowAdded = 2, 0
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": entries[0].ID}); rec.Code != http.StatusConflict {
		t.Fatalf("undo over a hand-set max = %d %s, want 409", rec.Code, rec.Body.String())
	}
	// Even when the hand-set maximum coincides with the moved value, Auto's
	// addition was cleared, so the undo must still be refused.
	a.Max, a.FlowAdded = 4, 0
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": entries[0].ID}); rec.Code != http.StatusConflict {
		t.Fatalf("undo over a coinciding hand-set max = %d %s, want 409", rec.Code, rec.Body.String())
	}
	a.Max, a.FlowAdded = 3, 1
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": entries[0].ID}); rec.Code != http.StatusOK {
		t.Fatalf("undo = %d %s", rec.Code, rec.Body.String())
	}
	if a.FlowAdded != 0 || a.Max != 3 {
		t.Fatalf("after undo: flow_added %d, max %d", a.FlowAdded, a.Max)
	}
	// The undo is a move too: the wait holds the next one.
	s.flowControl(resp, status, nil, now.Add(5*time.Minute))
	if a.FlowAdded != 0 {
		t.Fatalf("flow_added = %d right after an undo", a.FlowAdded)
	}
}

// A maximum set by hand wins over the reviewers Auto added above the old one.
func TestReviewConfigPut_HandSetMaxClearsFlowAdded(t *testing.T) {
	s := radReviewAutoscaleServer(t)
	a := &s.deps.Config.Review.Reviewers.Autoscale
	*a = config.ReviewerAutoscaleConfig{Enabled: true, Agent: "reviewer", Max: 3, FlowAdded: 1}
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_autoscale": map[string]any{"max": 3}}); rec.Code != http.StatusOK {
		t.Fatalf("same max = %d %s", rec.Code, rec.Body.String())
	}
	if a.FlowAdded != 1 {
		t.Fatalf("flow_added = %d after a save that kept the max, want 1", a.FlowAdded)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"reviewer_autoscale": map[string]any{"max": 2}}); rec.Code != http.StatusOK {
		t.Fatalf("new max = %d %s", rec.Code, rec.Body.String())
	}
	if a.FlowAdded != 0 || a.Max != 2 {
		t.Fatalf("after a hand-set max: flow_added %d, max %d", a.FlowAdded, a.Max)
	}
}
