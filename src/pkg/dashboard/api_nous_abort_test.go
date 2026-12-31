package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

// POST /api/nous/abort (#28844): the Experiment Lab's Reject and Stop
// buttons must stop the experiment — pause the active campaign and answer a
// pending gate with abort — not just write an audit entry that says they
// did.

// TestNousAbortPausesActiveCampaign: the abort stops the running campaign,
// and the status read shows it paused.
func TestNousAbortPausesActiveCampaign(t *testing.T) {
	s, _, _ := nousCampaignServer(t, 12)

	rec := doPost(s, "/api/nous/abort", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode abort response: %v", err)
	}
	if body["ok"] != true || body["status"] != "aborted" {
		t.Fatalf("abort response = %v", body)
	}
	if body["paused"] != true {
		t.Fatalf("paused = %v, want true: an active campaign was running", body["paused"])
	}
	camp, _ := body["campaign"].(map[string]interface{})
	if camp == nil || camp["status"] != "paused" || camp["id"] != float64(1) {
		t.Fatalf("campaign in abort response = %v, want campaign 1 paused", body["campaign"])
	}

	// The status read shows the pause the same way PATCH action=pause does:
	// the campaign is listed in "campaigns" as paused, and the single
	// "campaign" block is gone because a paused campaign is not active —
	// the lab stops observing it (#28844).
	st := nousStatusJSON(t, s)
	if st["campaign"] != nil {
		t.Fatalf("campaign block after abort = %v, want none: a paused campaign is not active", st["campaign"])
	}
	all, _ := st["campaigns"].([]interface{})
	if len(all) != 1 {
		t.Fatalf("campaigns after abort = %v, want campaign 1", st["campaigns"])
	}
	live, _ := all[0].(map[string]interface{})
	if live["id"] != float64(1) || live["status"] != "paused" {
		t.Fatalf("campaign 1 after abort = %v, want paused", live)
	}
	if e := lastAudit(t, s, "nous_abort"); !strings.Contains(e.Detail, "campaign=paused") {
		t.Fatalf("nous_abort audit detail = %q, want campaign=paused", e.Detail)
	}
}

// TestNousAbortWithoutActiveCampaign: nothing to stop is not an error; the
// response says so instead of implying something was stopped.
func TestNousAbortWithoutActiveCampaign(t *testing.T) {
	store := &fakeGateStore{}
	s, _, _ := gateTestServer(t, store)

	rec := doPost(s, "/api/nous/abort", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode abort response: %v", err)
	}
	if body["paused"] != false || body["gateAborted"] != false {
		t.Fatalf("abort response = %v, want paused=false gateAborted=false", body)
	}
	if body["ok"] != true || body["status"] != "aborted" {
		t.Fatalf("abort response = %v", body)
	}
}

// TestNousAbortAnswersPendingGate: a gate the experiment agent is waiting
// on is answered with abort, the one channel the hive has to that agent.
func TestNousAbortAnswersPendingGate(t *testing.T) {
	store := &fakeGateStore{}
	store.publish(designGate("g-abort-1"))
	s, _, _ := gateTestServer(t, store)

	rec := doPost(s, "/api/nous/abort", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode abort response: %v", err)
	}
	if body["gateAborted"] != true {
		t.Fatalf("gateAborted = %v, want true: a gate was pending", body["gateAborted"])
	}
	if len(store.decided) != 1 || store.decided[0].Decision != NousGateAbort || store.decided[0].GateID != "g-abort-1" {
		t.Fatalf("gate decisions = %v, want one abort for g-abort-1", store.decided)
	}
	// The pending gate is cleared and the decision is served, exactly like
	// an explicit PUT /api/nous/gate-decision: gate-pending answers an
	// empty object once a gate has been served, never null.
	if rec := doGet(s, "/api/nous/gate-pending"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "{}" {
		t.Fatalf("gate-pending after abort = %d %s, want cleared", rec.Code, rec.Body.String())
	}
	if rec := doGet(s, "/api/nous/gate-response"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"abort"`) {
		t.Fatalf("gate-response after abort = %d %s, want the abort decision", rec.Code, rec.Body.String())
	}
}

// TestNousAbortGateRecordFailureIsBestEffort: the gate answer is best
// effort — a pending gate whose decision cannot be recorded is warned
// about and reported as not answered, and the stop itself still succeeds
// instead of failing with the gate store.
func TestNousAbortGateRecordFailureIsBestEffort(t *testing.T) {
	store := &fakeGateStore{writeErr: errors.New("gate store down")}
	store.publish(designGate("g-abort-err"))
	s, _, _ := gateTestServer(t, store)

	var logs bytes.Buffer
	s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	rec := doPost(s, "/api/nous/abort", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("abort = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode abort response: %v", err)
	}
	if body["ok"] != true || body["status"] != "aborted" {
		t.Fatalf("abort response = %v, want ok/aborted: a failed gate answer must not fail the stop", body)
	}
	if body["gateAborted"] != false {
		t.Fatalf("gateAborted = %v, want false: the decision was not recorded", body["gateAborted"])
	}
	if body["paused"] != false {
		t.Fatalf("paused = %v, want false: no campaign is active", body["paused"])
	}
	if !strings.Contains(logs.String(), "recording the abort gate decision failed") {
		t.Fatalf("warn log = %q, want the gate-record failure warning", logs.String())
	}
	if e := lastAudit(t, s, "nous_abort"); !strings.Contains(e.Detail, "campaign=none-active") {
		t.Fatalf("nous_abort audit detail = %q, want campaign=none-active", e.Detail)
	}
}

// TestNousAbortRequiresNous: with the lab not configured there is nothing
// to stop; the endpoint says so instead of answering "aborted".
func TestNousAbortRequiresNous(t *testing.T) {
	s, _ := apiServer(t)
	rec := doPost(s, "/api/nous/abort", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("abort without nous = %d, want 404", rec.Code)
	}
}
