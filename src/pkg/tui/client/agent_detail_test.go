package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAgentPaneRequestsTheAgentsTail(t *testing.T) {
	var gotPath, gotLines string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		gotPath = r.URL.EscapedPath()
		gotLines = r.URL.Query().Get("lines")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agent":"scan ner","lines":["one","two"],"count":2}`))
	}))
	t.Cleanup(server.Close)

	out, err := newTestClient(t, server, "tok").AgentPane(context.Background(), "scan ner")
	if err != nil {
		t.Fatalf("AgentPane: %v", err)
	}
	if gotPath != "/api/pane/scan%20ner" {
		t.Errorf("path = %q, want the agent escaped into one segment", gotPath)
	}
	if gotLines != "200" {
		t.Errorf("lines = %q, want %d", gotLines, AgentPaneLines)
	}
	if out.Agent != "scan ner" || len(out.Lines) != 2 || out.Lines[1] != "two" {
		t.Errorf("decoded %+v", out)
	}
}

func TestAgentPaneRequiresAnAgent(t *testing.T) {
	if _, err := New().AgentPane(context.Background(), ""); err == nil {
		t.Fatal("AgentPane(\"\") succeeded; want an error without a request")
	}
}

func TestAgentPaneKeepsTheStatusOfAFailedRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
	}))
	t.Cleanup(server.Close)

	_, err := newTestClient(t, server, "tok").AgentPane(context.Background(), "scanner")
	if !IsForbidden(err) {
		t.Fatalf("err = %v, want a 403 APIError", err)
	}
}

func TestAgentKickOutcomesFiltersByAgent(t *testing.T) {
	var gotPath, gotAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAgent = r.URL.Query().Get("agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"detail":true,"agent":"scanner","kicks":[
			{"id":"k2","agent":"scanner","kind":"opened_pr","summary":"opened PR #7","at":"2026-12-12T10:00:00Z","trigger_kind":"governor","pr_number":7},
			{"id":"k1","agent":"scanner","kind":"stood_down","summary":"stood down","at":"2026-12-12T09:00:00Z"}]}`))
	}))
	t.Cleanup(server.Close)

	got, err := newTestClient(t, server, "tok").AgentKickOutcomes(context.Background(), "scanner")
	if err != nil {
		t.Fatalf("AgentKickOutcomes: %v", err)
	}
	if gotPath != "/api/kick-outcomes" || gotAgent != "scanner" {
		t.Errorf("request = %s?agent=%s, want the server-side agent filter", gotPath, gotAgent)
	}
	outcomes := got.Outcomes()
	if len(outcomes) != 2 || outcomes[0].PRNumber != 7 || outcomes[1].Summary != "stood down" {
		t.Errorf("Outcomes() = %+v", outcomes)
	}
}

func TestAgentKickOutcomesReadOnlyShapes(t *testing.T) {
	latest := AgentKickOutcomes{Agent: "scanner", Latest: &KickOutcome{Summary: "reviewed"}}
	if got := latest.Outcomes(); len(got) != 1 || got[0].Summary != "reviewed" {
		t.Errorf("read-only with latest: Outcomes() = %+v, want the latest summary", got)
	}
	if got := (AgentKickOutcomes{Agent: "scanner"}).Outcomes(); len(got) != 0 {
		t.Errorf("read-only without latest: Outcomes() = %+v, want none", got)
	}
	if got := (AgentKickOutcomes{Detail: true, Agent: "scanner", Kicks: []KickOutcome{}}).Outcomes(); len(got) != 0 {
		t.Errorf("detail with no kicks: Outcomes() = %+v, want none", got)
	}
}

func TestAgentKickOutcomesRequiresAnAgent(t *testing.T) {
	if _, err := New().AgentKickOutcomes(context.Background(), ""); err == nil {
		t.Fatal("AgentKickOutcomes(\"\") succeeded; want an error without a request")
	}
}
