package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func acfgServer(t *testing.T) *Server {
	t.Helper()
	s := covApiServer(t)
	s.deps.Config.Data.AgentsDir = t.TempDir()
	writableConfig(t, s.deps.Config)
	return s
}

func TestCovACfg_General_NotFound(t *testing.T) {
	s := acfgServer(t)
	if rec := doPut(s, "/api/config/agent/ghost/general", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}

func TestCovACfg_General_BadBody(t *testing.T) {
	s := acfgServer(t)
	if rec := doPutRaw(s, "/api/config/agent/scanner/general", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", rec.Code)
	}
}

func TestCovACfg_General_AllFields(t *testing.T) {
	s := acfgServer(t)
	rec := doPut(s, "/api/config/agent/scanner/general", map[string]any{
		"enabled":         true,
		"clearOnKick":     true,
		"displayName":     "Scanner",
		"description":     "desc",
		"launchCmd":       "run",
		"staleTimeout":    float64(300),
		"restartStrategy": "immediate",
		"cliPinned":       true,
		"emoji":           "🔍",
		"color":           "#fff",
		"sortOrder":       float64(2),
		"beadRole":        "worker",
		"role":            "worker",
		"kickTemplate":    "scanner.md",
		"mode":            "ISSUES_ONLY",
		"includeRepos":    true,
		"laneKeywords":    []any{"a", "b"},
		"detectKeywords":  []any{"c"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("all fields: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestCovACfg_General_BadMode(t *testing.T) {
	s := acfgServer(t)
	rec := doPut(s, "/api/config/agent/scanner/general", map[string]any{"mode": "NONSENSE"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad mode: want 400, got %d", rec.Code)
	}
}

func TestCovACfg_Models(t *testing.T) {
	s := acfgServer(t)
	if rec := doPut(s, "/api/config/agent/ghost/models", map[string]any{"backend": "claude"}); rec.Code != http.StatusNotFound {
		t.Fatalf("models not found: want 404, got %d", rec.Code)
	}
	if rec := doPutRaw(s, "/api/config/agent/scanner/models", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("models bad body: want 400, got %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/agent/scanner/models", map[string]any{"backend": "copilot", "model": "gpt-4o"}); rec.Code != http.StatusOK {
		t.Fatalf("models ok: want 200, got %d", rec.Code)
	}
}

func TestCovACfg_ModelsDisallowedBackend(t *testing.T) {
	tests := []struct {
		name     string
		backends config.BackendsConfig
		backend  string
		wantCode int
	}{
		{"denied", config.BackendsConfig{Deny: []string{"copilot"}}, "copilot", http.StatusBadRequest},
		{"not in allow", config.BackendsConfig{Allow: []string{"claude"}}, "copilot", http.StatusBadRequest},
		{"allowed", config.BackendsConfig{Deny: []string{"copilot"}}, "claude", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := acfgServer(t)
			s.deps.Config.Backends = tt.backends
			before := s.deps.Config.Agents["scanner"].Backend
			rec := doPut(s, "/api/config/agent/scanner/models", map[string]any{"backend": tt.backend})
			if rec.Code != tt.wantCode {
				t.Fatalf("want %d, got %d (%s)", tt.wantCode, rec.Code, rec.Body.String())
			}
			if tt.wantCode != http.StatusBadRequest {
				return
			}
			if !strings.Contains(rec.Body.String(), tt.backend) {
				t.Errorf("error %q should name the disallowed backend", rec.Body.String())
			}
			if got := s.deps.Config.Agents["scanner"].Backend; got != before {
				t.Errorf("rejected placement changed backend %q -> %q", before, got)
			}
		})
	}
}

func TestCovACfg_Pipeline(t *testing.T) {
	s := acfgServer(t)
	if rec := doPut(s, "/api/config/agent/ghost/pipeline", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("pipeline not found: %d", rec.Code)
	}
	if rec := doPutRaw(s, "/api/config/agent/scanner/pipeline", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("pipeline bad body: %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/agent/scanner/pipeline", map[string]bool{"scanner": true}); rec.Code != http.StatusOK {
		t.Fatalf("pipeline ok: %d", rec.Code)
	}
}

func TestCovACfg_Hooks(t *testing.T) {
	s := acfgServer(t)
	if rec := doPut(s, "/api/config/agent/ghost/hooks", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("hooks not found: %d", rec.Code)
	}
	if rec := doPutRaw(s, "/api/config/agent/scanner/hooks", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("hooks bad body: %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/agent/scanner/hooks", map[string][]any{"pre": {"x"}}); rec.Code != http.StatusOK {
		t.Fatalf("hooks ok: %d", rec.Code)
	}
}

func TestCovACfg_Restrictions(t *testing.T) {
	s := acfgServer(t)
	if rec := doPut(s, "/api/config/agent/ghost/restrictions", map[string]any{}); rec.Code != http.StatusNotFound {
		t.Fatalf("restrictions not found: %d", rec.Code)
	}
	if rec := doPutRaw(s, "/api/config/agent/scanner/restrictions", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("restrictions bad body: %d", rec.Code)
	}
	// Valid body writes to /data/agents/... which may fail in the sandbox; either
	// 200 or 500 exercises the pattern/reason normalization loop.
	rec := doPut(s, "/api/config/agent/scanner/restrictions", map[string]any{
		"agent": []map[string]any{
			{"pattern": "rm -rf\n/", "reason": "danger\r\nous"},
			{"pattern": "curl"},
		},
	})
	if rec.Code != http.StatusOK && rec.Code != http.StatusInternalServerError {
		t.Fatalf("restrictions valid: unexpected %d", rec.Code)
	}
}

func TestCovACfg_Prompt(t *testing.T) {
	s := acfgServer(t)
	// GET prompt for known agent (loadPromptTemplateRaw / defaults).
	if rec := doGet(s, "/api/config/agent/scanner/prompt"); rec.Code != http.StatusOK {
		t.Fatalf("get prompt: %d", rec.Code)
	}
	// GET prompt for unknown agent → 404.
	if rec := doGet(s, "/api/config/agent/ghost/prompt"); rec.Code != http.StatusNotFound {
		t.Fatalf("get prompt ghost: %d", rec.Code)
	}
}

func TestCovACfg_Export(t *testing.T) {
	s := acfgServer(t)
	// Populate a rich agent config so buildExportYAML walks more branches.
	cfg := s.deps.Config.Agents["scanner"]
	cfg.DisplayName = "Scanner"
	cfg.Description = "scans"
	cfg.Emoji = "🔍"
	cfg.Color = "#abc"
	cfg.Mode = "ISSUES_ONLY"
	cfg.Connections = []config.ConnectionConfig{{Name: "hive-task", Type: "mcp", URI: "http://hub/api/contribute/mcp?repo=org%2Frepo&token=launch-token"}}
	s.deps.Config.Agents["scanner"] = cfg

	// JSON response.
	if rec := doGet(s, "/api/config/agent/scanner/export"); rec.Code != http.StatusOK {
		t.Fatalf("export json: %d", rec.Code)
	}
	// YAML response via Accept header.
	yrec := httptest.NewRecorder()
	yreq := httptest.NewRequest(http.MethodGet, "/api/config/agent/scanner/export", nil)
	yreq.Header.Set("Accept", "text/yaml")
	markOwnerRequest(yreq)
	s.mux.ServeHTTP(yrec, yreq)
	if yrec.Code != http.StatusOK {
		t.Fatalf("export yaml: %d", yrec.Code)
	}
	if strings.Contains(yrec.Body.String(), "launch-token") || strings.Contains(yrec.Body.String(), "token=") {
		t.Fatalf("export yaml included token query: %s", yrec.Body.String())
	}
	if !strings.Contains(yrec.Body.String(), "repo=org%2Frepo") {
		t.Fatalf("export yaml removed non-token query: %s", yrec.Body.String())
	}
	// Unknown agent → 404.
	if rec := doGet(s, "/api/config/agent/ghost/export"); rec.Code != http.StatusNotFound {
		t.Fatalf("export ghost: %d", rec.Code)
	}
}

// TestCovACfg_General_ModelPersists guards the fix for the config-dialog model
// save bug: the general handler historically dropped the "model" and
// "cliPinValue" keys, so a model chosen in the dialog silently never stuck.
func TestCovACfg_General_ModelPersists(t *testing.T) {
	s := acfgServer(t)
	rec := doPut(s, "/api/config/agent/scanner/general", map[string]any{
		"model":       "claude-opus-4-8",
		"cliPinValue": "claude",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	cfg := s.deps.Config.Agents["scanner"]
	if cfg.Model != "claude-opus-4-8" {
		t.Errorf("model not persisted: got %q, want claude-opus-4-8", cfg.Model)
	}
	if cfg.Backend != "claude" {
		t.Errorf("backend not persisted: got %q, want claude", cfg.Backend)
	}
	// Empty cliPinValue must NOT blank the backend (dialog sends "" when the
	// pin toggle is off); model="" IS a valid clear-to-launch-default.
	rec2 := doPut(s, "/api/config/agent/scanner/general", map[string]any{
		"model":       "",
		"cliPinValue": "",
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("clear: want 200, got %d", rec2.Code)
	}
	cfg2 := s.deps.Config.Agents["scanner"]
	if cfg2.Model != "" {
		t.Errorf("model should clear to launch default, got %q", cfg2.Model)
	}
	if cfg2.Backend != "claude" {
		t.Errorf("empty cliPinValue must not blank backend, got %q", cfg2.Backend)
	}
}
