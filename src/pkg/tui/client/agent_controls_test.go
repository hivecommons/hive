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

func TestBackendCatalogDecodesPerModelEfforts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config/backends" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"id":"omp","reasoning_efforts":{"opus":["low","high"]},"default_reasoning_efforts":{"opus":"high"}},{"id":"claude"}]`))
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	got, err := c.BackendCatalog(context.Background())
	if err != nil {
		t.Fatalf("BackendCatalog = %v", err)
	}
	if len(got) != 2 || got[0].ID != "omp" || got[1].ID != "claude" {
		t.Fatalf("catalog = %+v, want omp then claude", got)
	}
	if efforts := got[0].ReasoningEfforts["opus"]; len(efforts) != 2 || efforts[1] != "high" {
		t.Errorf("omp opus efforts = %v, want [low high]", efforts)
	}
	if def := got[0].DefaultReasoningEfforts["opus"]; def != "high" {
		t.Errorf("omp opus default effort = %q, want high", def)
	}
}

func TestGatewayNamesSkipsUnnamedGateways(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/config/governor/gateways" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"gateways":[{"name":"litellm"},{"name":""},{"name":"openrouter"}]}`))
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	got, err := c.GatewayNames(context.Background())
	if err != nil {
		t.Fatalf("GatewayNames = %v", err)
	}
	if strings.Join(got, ",") != "litellm,openrouter" {
		t.Errorf("gateways = %v, want [litellm openrouter]", got)
	}
}

func TestCatalogReadsSurfaceServerErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")
	ctx := context.Background()

	if got, err := c.BackendCatalog(ctx); err == nil || got != nil {
		t.Errorf("BackendCatalog on 500 = %v, %v; want nil, error", got, err)
	}
	if got, err := c.GatewayNames(ctx); err == nil || got != nil {
		t.Errorf("GatewayNames on 500 = %v, %v; want nil, error", got, err)
	}
	if _, err := c.AgentSettings(ctx, "scanner"); err == nil {
		t.Error("AgentSettings on 500 = nil error")
	}
	if _, err := c.RestartAgent(ctx, "scanner"); err == nil {
		t.Error("RestartAgent on 500 = nil error")
	}
	if _, err := c.AgentSettings(ctx, ""); err == nil {
		t.Error("AgentSettings(\"\") = nil error")
	}
}

func TestSwitchSavedForStoppedAgentReportsNotApplied(t *testing.T) {
	body := `{"ok":true,"agent":"scanner","backend":"llm-d","applied":false,"message":"applies on next start"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	c := newTestClient(t, server, "tok")

	got, err := c.SwitchAgentBackend(context.Background(), "scanner", "llm-d")
	if err != nil {
		t.Fatalf("SwitchAgentBackend = %v", err)
	}
	if !got.SavedNotApplied() {
		t.Errorf("applied:false must read as saved-not-applied, got %+v", got)
	}

	body = `{"ok":true,"agent":"scanner","backend":"llm-d","applied":true}`
	if got, _ = c.SwitchAgentBackend(context.Background(), "scanner", "llm-d"); got.SavedNotApplied() {
		t.Error("applied:true must not read as saved-not-applied")
	}
	body = `{"ok":true,"agent":"scanner"}`
	if got, _ = c.RestartAgent(context.Background(), "scanner"); got.SavedNotApplied() {
		t.Error("a response without applied must not read as saved-not-applied")
	}
}
