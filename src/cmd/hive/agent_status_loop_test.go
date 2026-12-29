package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard"
)

// agentStatusTestWait bounds a wait that ends at once unless the refresh is
// stuck; building the first status takes seconds on a loaded race runner.
const agentStatusTestWait = time.Minute

// servedAgent is one agent as GET /api/status answers it.
type servedAgent struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	Starting    bool   `json:"starting"`
	Description string `json:"description"`
}

func servedAgents(t *testing.T, srv *dashboard.Server) []servedAgent {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var out struct {
		Agents []servedAgent `json:"agents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("status body is not JSON: %v", err)
	}
	return out.Agents
}

// While the first governor cycle runs, the served agent states follow the
// agent manager, and nothing else about the agents changes
// (hivecommons/hive#27873).
func TestAgentStatusFollowsTheManagerDuringACycle(t *testing.T) {
	b, _, cancel := newLoopBoot(t, 60, 5)
	b.dashSrv.UpdateStatus(&dashboard.StatusPayload{Agents: []dashboard.FrontendAgent{
		{Name: "alpha", State: "stopped", Description: "as published"},
	}})
	gov, agentTick := newFakeTicker(), newFakeTicker()
	h := &loopHarness{startupOK: true, pending: []*fakeTicker{gov, agentTick}, persisted: make(chan struct{}, 8)}
	deps := h.deps()
	inCycle, endCycle := make(chan struct{}), make(chan struct{})
	deps.runEval = func(*boot, []string, evalCycleSource) {
		close(inCycle)
		<-endCycle
	}
	done := runLoopAsync(b, deps)
	<-inCycle
	b.agentMgr.MarkStartupLaunchQueued([]string{"alpha"})
	for range 2 { // the second send is taken once the first refresh is served
		select {
		case agentTick.ch <- time.Now():
		case <-time.After(agentStatusTestWait):
			t.Fatal("the agent status tick waits for the governor cycle")
		}
	}
	got := servedAgents(t, b.dashSrv)
	if len(got) != 1 || !got[0].Starting || got[0].Description != "as published" {
		t.Fatalf("agents during the cycle = %+v, want alpha starting and otherwise as published", got)
	}
	close(endCycle)
	<-h.persisted
	cancel()
	waitDone(t, done)
}

func TestAgentStatusLoopEndsWithItsContext(t *testing.T) {
	b, _, _ := newLoopBoot(t, 60, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.runAgentStatusLoop(ctx, nil)
	}()
	cancel()
	waitDone(t, done)
}

// The time between listing starts is measured; cached cycles list nothing.
func TestEvalLoopMeasuresTheListingGap(t *testing.T) {
	s := &evalLoopState{}
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s.noteListing(at)
	if got := s.snapshot(); got.ListingGap != 0 || !got.ListingStartedAt.Equal(at) {
		t.Fatalf("after one listing: %+v", got)
	}
	s.noteListing(at.Add(11 * time.Minute))
	s.noteCycle(evalSourceCached)
	if got := s.snapshot(); got.ListingGap != 11*time.Minute || !got.ListingStartedAt.Equal(at.Add(11*time.Minute)) {
		t.Fatalf("after two listings: %+v", got)
	}
}
