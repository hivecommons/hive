package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestTaskWorkflowSettingsWorkWhileOff(t *testing.T) {
	for _, env := range taskWorkflowSettingsEnv {
		t.Setenv(env, "")
	}
	s := workflowTestServer(t, false)
	s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")

	rec := wfReq(s, http.MethodGet, "/api/task-workflows/settings", nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET while off: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Effective       taskWorkflowEffective `json:"effective"`
		Running         bool                  `json:"running"`
		RestartRequired bool                  `json:"restart_required"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Effective.Enabled || out.Running || out.RestartRequired || out.Effective.MaxConcurrentSteps != config.DefaultWorkflowTasksMaxConcurrentSteps {
		t.Fatalf("defaults: %+v", out)
	}

	on := true
	body := config.WorkflowTasksConfig{Enabled: &on, MaxConcurrentSteps: 2, ReportGrace: "45s"}
	if rec := wfReq(s, http.MethodPut, "/api/task-workflows/settings", body, false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT: %d", rec.Code)
	}
	for _, bad := range []config.WorkflowTasksConfig{{MaxConcurrentSteps: 1000}, {ReportGrace: "soon"}, {RetentionDays: -1}} {
		if rec := wfReq(s, http.MethodPut, "/api/task-workflows/settings", bad, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad %+v: %d", bad, rec.Code)
		}
	}
	rec = wfReq(s, http.MethodPut, "/api/task-workflows/settings", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.Effective.Enabled || !out.RestartRequired || out.Effective.ReportGrace != "45s" {
		t.Fatalf("after save: %+v", out)
	}
	if !s.deps.Config.Workflow.Tasks.IsEnabled() {
		t.Fatal("config not updated")
	}
}
