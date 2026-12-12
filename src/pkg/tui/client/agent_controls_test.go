package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAgentControlWritesAddressTheWebCardEndpoints pins each write's method,
// path and empty body to the endpoint the web dashboard's agent card calls.
func TestAgentControlWritesAddressTheWebCardEndpoints(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"status":"done","agent":"scanner"}`))
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		call func() (AgentControlResult, error)
		want string
	}{
		{"restart", func() (AgentControlResult, error) { return c.RestartAgent(ctx, "scanner") }, "/api/restart/scanner"},
		{"reset", func() (AgentControlResult, error) { return c.ResetAgentRestarts(ctx, "scanner") }, "/api/reset-restarts/scanner"},
		{"effort", func() (AgentControlResult, error) { return c.SetAgentReasoningEffort(ctx, "scanner", "high") }, "/api/effort/scanner/high"},
		{"effort cleared", func() (AgentControlResult, error) { return c.SetAgentReasoningEffort(ctx, "scanner", "") }, "/api/effort/scanner/default"},
		{"switch", func() (AgentControlResult, error) { return c.SwitchAgentBackend(ctx, "scanner", "llm-d") }, "/api/switch/scanner/llm-d"},
		{"switch escapes", func() (AgentControlResult, error) { return c.SwitchAgentBackend(ctx, "scanner", "a/b") }, "/api/switch/scanner/a%2Fb"},
		{"pin", func() (AgentControlResult, error) { return c.PinAgent(ctx, "scanner", PinDimensionCLI) }, "/api/pin/scanner/cli"},
		{"unpin", func() (AgentControlResult, error) { return c.UnpinAgent(ctx, "scanner", PinDimensionModel) }, "/api/unpin/scanner/model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.call()
			if err != nil {
				t.Fatalf("call = %v", err)
			}
			if gotMethod != http.MethodPost || gotPath != tc.want {
				t.Errorf("request = %s %s, want POST %s", gotMethod, gotPath, tc.want)
			}
			if len(gotBody) != 0 {
				t.Errorf("body = %q, want none", gotBody)
			}
			if res.Agent != "scanner" || !res.OK {
				t.Errorf("result = %+v", res)
			}
		})
	}
}

func TestAgentControlWritesRefuseEmptyTargetsWithoutARequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("no request may be sent for an empty agent or argument")
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")
	if _, err := c.RestartAgent(context.Background(), ""); err == nil {
		t.Error("RestartAgent(\"\") = nil error")
	}
	if _, err := c.SwitchAgentBackend(context.Background(), "scanner", ""); err == nil {
		t.Error("SwitchAgentBackend with no backend = nil error")
	}
}

func TestAgentSettingsReadsTheAgentFromStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"agents":[
			{"name":"other","cli":"codex"},
			{"name":"scanner","cli":"claude","model":"opus","reasoningEffort":"high","pinnedCli":false,"pinnedModel":true,"pinnedBoth":false,"restarts":4}
		]}`))
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	got, err := c.AgentSettings(context.Background(), "scanner")
	if err != nil {
		t.Fatalf("AgentSettings = %v", err)
	}
	want := AgentSettings{Name: "scanner", CLI: "claude", Model: "opus", ReasoningEffort: "high", PinnedModel: true, Restarts: 4}
	if got != want {
		t.Errorf("settings = %+v, want %+v", got, want)
	}
	if got.BackendPinned() || !got.ModelPinned() {
		t.Errorf("pins = backend %v model %v, want false true", got.BackendPinned(), got.ModelPinned())
	}

	if _, err := c.AgentSettings(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("an agent absent from status must be an error, got %v", err)
	}
}
