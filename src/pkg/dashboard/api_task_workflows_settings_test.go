package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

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
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Effective.Enabled || out.Running || out.RestartRequired || out.Effective.MaxConcurrentSteps != config.DefaultWorkflowTasksMaxConcurrentSteps {
		t.Fatalf("defaults: %+v", out)
	}

	on := true
	body := config.WorkflowTasksConfig{Enabled: &on, MaxConcurrentSteps: 2, MaxActiveRuns: 3, ReportGrace: "45s"}
	if rec := wfReq(s, http.MethodPut, "/api/task-workflows/settings", body, false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT: %d", rec.Code)
	}
	for _, bad := range []config.WorkflowTasksConfig{{MaxConcurrentSteps: 1000}, {ReportGrace: "soon"}, {RetentionDays: -1},
		// Values the config would silently clamp are refused instead.
		{ReportGrace: "1h"}, {DefaultStepTimeout: "25h"}, {MaxActiveRuns: config.MaxWorkflowTasksMaxActiveRuns + 1}} {
		if rec := wfReq(s, http.MethodPut, "/api/task-workflows/settings", bad, true); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad %+v: %d", bad, rec.Code)
		}
	}
	rec = wfReq(s, http.MethodPut, "/api/task-workflows/settings", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Effective.Enabled || !out.RestartRequired || out.Effective.ReportGrace != "45s" {
		t.Fatalf("after save: %+v", out)
	}
	if !s.deps.Config.Workflow.Tasks.IsEnabled() || out.Effective.MaxActiveRuns != 3 {
		t.Fatalf("config not updated: %+v", out.Effective)
	}
	// Persisted to hive.yaml, not only in memory.
	data, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk config.Config
	if err := yaml.Unmarshal(data, &onDisk); err != nil {
		t.Fatal(err)
	}
	if !onDisk.Workflow.Tasks.IsEnabled() || onDisk.Workflow.Tasks.MaxActiveRuns != 3 || onDisk.Workflow.Tasks.ReportGrace != "45s" {
		t.Fatalf("hive.yaml workflow.tasks = %+v", onDisk.Workflow.Tasks)
	}
}

func TestTaskWorkflowSettingsNotifyKnobs(t *testing.T) {
	t.Setenv(config.EnvWorkflowTasksNotifyEnabled, "")
	on := true
	c := config.WorkflowTasksConfig{Notify: config.WorkflowTasksNotifyConfig{Enabled: &on, AllowedPrivateHosts: []string{"hooks.ci.svc", "10.0.0.5", "fd00::1"}}}
	if msg := validateTaskWorkflowSettings(c); msg != "" {
		t.Fatalf("valid notify settings refused: %s", msg)
	}
	if !taskWorkflowEffectiveOf(c).NotifyEnabled {
		t.Fatal("effective notify_enabled must follow the config")
	}
	for _, bad := range []string{"https://hooks.example/x", "user@host", "a b"} {
		c.Notify.AllowedPrivateHosts = []string{bad}
		if validateTaskWorkflowSettings(c) == "" {
			t.Errorf("%q must be refused as an allowed host", bad)
		}
	}
	c.Notify.AllowedPrivateHosts = make([]string, maxTaskNotifyAllowedHosts+1)
	for i := range c.Notify.AllowedPrivateHosts {
		c.Notify.AllowedPrivateHosts[i] = "h"
	}
	if validateTaskWorkflowSettings(c) == "" {
		t.Error("too many allowed hosts must be refused")
	}
}
