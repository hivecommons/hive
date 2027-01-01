package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// The Flow panel's Apply with one click, its change log and undo
// (hivecommons/hive#28692, plan step 2). The board that makes the advice
// slower is the one TestFlowControlReadsTheBoard builds.

// flowAdviceReady builds the board once and returns the advice the panel
// would show with its button.
func flowAdviceReady(t *testing.T) (*Server, *config.GovernorConfig, *autobalance.FlowAdvice) {
	t.Helper()
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	// A producer opened an issue in the last hour, or the rules read the queue
	// as not the producers' doing and suggest nothing.
	opened := flowIssue(1, now.Add(-10*time.Minute))
	opened.By = flowByProducer
	s.flowHistory().RecordOpened([]flowOpenedIssue{opened}, now)
	resp := &StageTrackerResponse{OpenPRs: 8, Health: &askpolicy.Health{Moving: 8}}
	status := minimalPayload()
	status.Governor.Mode = "busy"
	got := s.flowControl(resp, status, nil, now)
	if got.Advice == nil || got.Advice.ID == "" || len(got.Advice.Changes) == 0 {
		t.Fatalf("advice = %+v: want a plan with an id", got.Advice)
	}
	return s, g, got.Advice
}

func flowApplyBody(rec *httptest.ResponseRecorder) map[string]any {
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		return map[string]any{}
	}
	return body
}

func TestFlowApplyRecordsTheChangeAndUndoPutsItBack(t *testing.T) {
	s, g, advice := flowAdviceReady(t)

	rec := doPostOwner(s, "/api/flow-balance/apply", map[string]string{"id": advice.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: status %d body %s", rec.Code, rec.Body.String())
	}
	body := flowApplyBody(rec)
	if body["ok"] != true || body["applied"] != float64(1) {
		t.Fatalf("apply answer = %v", body)
	}
	if g.Modes["busy"].Cadences["strategist"] != "2h" {
		t.Fatalf("cadence after apply = %q, want 2h", g.Modes["busy"].Cadences["strategist"])
	}
	// The change log: who asked, what, from, to and why, on the same answer
	// the panel reads. The request carried no X-Hive-User, so the hive names
	// the caller the way its audit does.
	entry, ok := body["change"].(map[string]any)
	if !ok || entry["who"] != "local" || entry["why"] != advice.Line {
		t.Fatalf("change entry = %v, want who and the advice's why", entry)
	}
	changes, _ := entry["changes"].([]any)
	if len(changes) != 1 {
		t.Fatalf("change entry changes = %v", changes)
	}
	if got := s.flowControl(&StageTrackerResponse{Health: &askpolicy.Health{Moving: 8}}, minimalPayload(), nil, mergedTestNow); len(got.Changes) != 1 || got.Changes[0].ID != entry["id"] {
		t.Fatalf("the board's answer carries the change log: %+v", got.Changes)
	}

	// An id the hive no longer stands behind is refused: the advice is gone
	// with the cool-down its own apply started.
	rec = doPostOwner(s, "/api/flow-balance/apply", map[string]string{"id": advice.ID})
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply again: status %d, want 409", rec.Code)
	}

	rec = doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": entry["id"].(string)})
	if rec.Code != http.StatusOK {
		t.Fatalf("undo: status %d body %s", rec.Code, rec.Body.String())
	}
	if g.Modes["busy"].Cadences["strategist"] != "1h" {
		t.Fatalf("cadence after undo = %q, want 1h back", g.Modes["busy"].Cadences["strategist"])
	}
	if e, _ := s.flow.changes.Entry(entry["id"].(string)); !e.Undone || e.UndoneBy != "local" {
		t.Errorf("entry after undo = %+v", e)
	}

	// A second undo of the same entry changes nothing.
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": entry["id"].(string)}); rec.Code != http.StatusConflict {
		t.Fatalf("undo twice: status %d, want 409", rec.Code)
	}
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": "nope"}); rec.Code != http.StatusNotFound {
		t.Fatalf("undo unknown: status %d, want 404", rec.Code)
	}
}

func TestFlowUndoRefusedWhenAValueChangedSince(t *testing.T) {
	s, g, advice := flowAdviceReady(t)

	rec := doPostOwner(s, "/api/flow-balance/apply", map[string]string{"id": advice.ID})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: status %d body %s", rec.Code, rec.Body.String())
	}
	id := flowApplyBody(rec)["change"].(map[string]any)["id"].(string)

	// Somebody edits the cadence by hand after the apply: undo must not
	// quietly discard their value.
	mode := g.Modes["busy"]
	mode.Cadences["strategist"] = "4h"
	g.Modes["busy"] = mode
	rec = doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": id})
	if rec.Code != http.StatusConflict {
		t.Fatalf("undo over a hand edit: status %d, want 409", rec.Code)
	}
	if want := "strategist runs 4h in busy now, not 2h, so somebody changed it since"; flowApplyBody(rec)["error"] != want {
		t.Errorf("refusal = %v", flowApplyBody(rec)["error"])
	}
	if g.Modes["busy"].Cadences["strategist"] != "4h" {
		t.Errorf("a refused undo still changed the cadence: %q", g.Modes["busy"].Cadences["strategist"])
	}
	if e, _ := s.flow.changes.Entry(id); e.Undone {
		t.Error("a refused undo marked the entry undone")
	}

	// The mode losing the entry altogether is a change since too.
	delete(g.Modes["busy"].Cadences, "strategist")
	if rec := doPostOwner(s, "/api/flow-balance/undo", map[string]string{"id": id}); rec.Code != http.StatusConflict {
		t.Fatalf("undo over a removed entry: status %d, want 409", rec.Code)
	}
}

// doPostUnprivileged is doPost without the owner proof: the request carries a
// role but never went through authenticate, so it has no
// ownerRoleVerifiedHeader. requireOwnerRole must turn it away at the door.
func doPostUnprivileged(s *Server, path string, body interface{}) *httptest.ResponseRecorder {
	var b bytes.Buffer
	json.NewEncoder(&b).Encode(body)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, &b)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "read-write")
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestFlowApplyIsTheOwners(t *testing.T) {
	s, _, advice := flowAdviceReady(t)
	req := httptest.NewRequest(http.MethodGet, "/api/flow-balance", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("get without the owner role: status %d, want 403", rec.Code)
	}
	rec = doPostUnprivileged(s, "/api/flow-balance/apply", map[string]string{"id": advice.ID})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("apply without the owner role: status %d, want 403", rec.Code)
	}
	rec = doPostUnprivileged(s, "/api/flow-balance/undo", map[string]string{"id": "any"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("undo without the owner role: status %d, want 403", rec.Code)
	}
}
