package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type bulkTestResp struct {
	OK      bool               `json:"ok"`
	Applied int                `json:"applied"`
	Failed  int                `json:"failed"`
	Results []bulkModelsResult `json:"results"`
}

func bulkFixture(t *testing.T) (*Server, *Dependencies) {
	t.Helper()
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	bulkModelsSnapshotPath = filepath.Join(t.TempDir(), "bulk-models-last.json")
	deps.Config.Agents["scribe"] = config.AgentConfig{Backend: "copilot", Model: "claude-sonnet-5.5", Enabled: true}
	deps.Config.Agents["gptbot"] = config.AgentConfig{Backend: "copilot", Model: "gpt-5-mini", Enabled: true}
	s.cliModels.set("claude", cliModelResult{models: []string{"claude-sonnet-5-5", "claude-opus-5"}})
	s.cliModels.set("copilot", cliModelResult{models: []string{"claude-sonnet-5.5", "gpt-5-mini"}})
	return s, deps
}

func bulkDo(t *testing.T, s *Server, body map[string]any) (bulkTestResp, int) {
	t.Helper()
	rec := doPost(s, "/api/config/agents/bulk-models", body)
	var out bulkTestResp
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, rec.Code
}

func bulkRow(t *testing.T, r bulkTestResp, name string) bulkModelsResult {
	t.Helper()
	for _, row := range r.Results {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("no result row for %s in %+v", name, r.Results)
	return bulkModelsResult{}
}

func TestBulkModels_SwitchValidAndPartialFailure(t *testing.T) {
	s, deps := bulkFixture(t)
	resp, code := bulkDo(t, s, map[string]any{"agents": []string{"scanner", "scribe", "gptbot", "ghost"}, "backend": "claude"})
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if resp.OK || resp.Applied != 2 || resp.Failed != 1 {
		t.Fatalf("ok=%v applied=%d failed=%d, want false/2/1: %+v", resp.OK, resp.Applied, resp.Failed, resp.Results)
	}
	if row := bulkRow(t, resp, "scribe"); !row.OK || row.To.Backend != "claude" || row.To.Model != "claude-sonnet-5-5" || row.Warning == "" {
		t.Errorf("scribe row = %+v, want claude with canonicalized claude-sonnet-5-5", row)
	}
	if row := bulkRow(t, resp, "gptbot"); !row.OK || row.To.Backend != "claude" || row.To.Model != "" || row.Warning == "" {
		t.Errorf("gptbot row = %+v, want claude with the foreign model cleared and a warning", row)
	}
	if row := bulkRow(t, resp, "ghost"); row.OK || row.Error != "agent not found" {
		t.Errorf("ghost row = %+v, want agent not found", row)
	}
	if got := deps.Config.Agents["scribe"]; got.Backend != "claude" || got.Model != "claude-sonnet-5-5" || got.BackendOwner != config.FieldOwnerOperator {
		t.Errorf("scribe config = %+v", got)
	}
	if got := deps.Config.Agents["gptbot"]; got.Backend != "claude" || got.Model != "" {
		t.Errorf("gptbot config = %+v, want claude with the model cleared", got)
	}
	if row := bulkRow(t, resp, "scanner"); !row.OK || row.Changed {
		t.Errorf("scanner already on claude must be an ok no-op: %+v", row)
	}
	if got := agentConfigAuditDetail(t, s, auditActionAgentModelsBulk); !strings.Contains(got, "before_backend") || !strings.Contains(got, "after_model") {
		t.Errorf("audit detail lacks before/after: %q", got)
	}
}

func TestBulkModels_DryRunWritesNothing(t *testing.T) {
	s, deps := bulkFixture(t)
	resp, code := bulkDo(t, s, map[string]any{"agents": []string{"scribe"}, "backend": "claude", "dry_run": true})
	if code != http.StatusOK || resp.Applied != 0 || !bulkRow(t, resp, "scribe").OK {
		t.Fatalf("dry run = %d %+v", code, resp)
	}
	if deps.Config.Agents["scribe"].Backend != "copilot" {
		t.Error("dry run changed config")
	}
	if _, ok := loadBulkModelsSnapshot(); ok {
		t.Error("dry run wrote an undo snapshot")
	}
	if rec := doGet(s, "/api/config/agents/bulk-models/last"); !strings.Contains(rec.Body.String(), `"available":false`) {
		t.Errorf("last = %s", rec.Body.String())
	}
}

func TestBulkModels_DeniedBackendRejectedPerAgent(t *testing.T) {
	s, deps := bulkFixture(t)
	deps.Config.Backends.Deny = []string{"claude"}
	resp, code := bulkDo(t, s, map[string]any{"agents": []string{"scribe"}, "backend": "claude"})
	if code != http.StatusOK || resp.OK {
		t.Fatalf("status=%d resp=%+v", code, resp)
	}
	if row := bulkRow(t, resp, "scribe"); row.OK || !strings.Contains(row.Error, "allow/deny") {
		t.Errorf("row = %+v, want allow/deny rejection", row)
	}
	if deps.Config.Agents["scribe"].Backend != "copilot" {
		t.Error("denied backend was applied")
	}
}

func TestBulkModels_ModelMissingFromBackendCatalogRejects(t *testing.T) {
	s, _ := bulkFixture(t)
	// A seat that cannot see a model (unauthenticated or unlicensed) serves a
	// catalog without it; the switch is refused per row.
	resp, _ := bulkDo(t, s, map[string]any{"agents": []string{"scribe"}, "backend": "claude", "model": "claude-opus-4-1"})
	if row := bulkRow(t, resp, "scribe"); row.OK || !strings.Contains(row.Error, "not available") {
		t.Errorf("row = %+v", row)
	}
}

func TestBulkModels_UndoRoundTrip(t *testing.T) {
	s, deps := bulkFixture(t)
	if _, code := bulkDo(t, s, map[string]any{"agents": []string{"scribe"}, "backend": "claude"}); code != http.StatusOK {
		t.Fatal(code)
	}
	rec := doGet(s, "/api/config/agents/bulk-models/last")
	if !strings.Contains(rec.Body.String(), `"available":true`) || !strings.Contains(rec.Body.String(), "scribe") {
		t.Fatalf("last = %s", rec.Body.String())
	}
	resp, code := bulkDo(t, s, map[string]any{"undo": true})
	if code != http.StatusOK || resp.Applied != 1 {
		t.Fatalf("undo = %d %+v", code, resp)
	}
	if got := deps.Config.Agents["scribe"]; got.Backend != "copilot" || got.Model != "claude-sonnet-5.5" {
		t.Fatalf("undo did not restore: %+v", got)
	}
	// Undo is itself snapshotted, so a second undo toggles forward again.
	if _, code := bulkDo(t, s, map[string]any{"undo": true}); code != http.StatusOK {
		t.Fatal(code)
	}
	if got := deps.Config.Agents["scribe"]; got.Backend != "claude" || got.Model != "claude-sonnet-5-5" {
		t.Fatalf("second undo = %+v", got)
	}
}

func TestBulkModels_UndoWithoutSnapshot(t *testing.T) {
	s, _ := bulkFixture(t)
	if _, code := bulkDo(t, s, map[string]any{"undo": true}); code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", code)
	}
}

func TestBulkModels_BadRequestsAndOwnerOnly(t *testing.T) {
	s, _ := bulkFixture(t)
	for name, body := range map[string]map[string]any{
		"no change":   {"agents": []string{"scribe"}},
		"no agents":   {"backend": "claude"},
		"bad backend": {"agents": []string{"scribe"}, "backend": "nope"},
	} {
		resp, code := bulkDo(t, s, body)
		if name == "bad backend" {
			if code != http.StatusOK || resp.OK {
				t.Errorf("%s: %d %+v, want per-row failure", name, code, resp)
			}
			continue
		}
		if code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/config/agents/bulk-models", strings.NewReader(`{"agents":["scribe"],"backend":"claude"}`))
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-owner status = %d, want 403", rec.Code)
	}
}

func TestBulkModels_PersistFailureRollsBack(t *testing.T) {
	s, deps := bulkFixture(t)
	deps.Config.SourcePath = ""
	_, code := bulkDo(t, s, map[string]any{"agents": []string{"scribe"}, "backend": "claude"})
	if code == http.StatusOK {
		t.Fatal("expected a persist failure status")
	}
	if got := deps.Config.Agents["scribe"]; got.Backend != "copilot" {
		t.Errorf("not rolled back: %+v", got)
	}
}
