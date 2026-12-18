package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/taskworkflow"
)

const apiNotifyYAML = `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: regression}
spec:
  notify: {url: "https://10.0.0.5/hooks/RECEIVER-TOKEN"}
  steps:
    - {id: deploy, agent: bob-1, prompt: "deploy"}
`

func newNotifyTestServer(t *testing.T, enabled bool) *Server {
	t.Helper()
	s := newTaskWorkflowTestServer(t, true)
	tw, _ := s.taskWorkflows()
	tw.NotifySecrets = taskworkflow.NewNotifySecretStore(t.TempDir(), nil)
	tw.NotifyConfig = func() taskworkflow.NotifyConfig { return taskworkflow.NotifyConfig{Enabled: enabled} }
	s.SetTaskWorkflows(tw)
	return s
}

func TestTaskWorkflowNotifySecretRoutes(t *testing.T) {
	s := newNotifyTestServer(t, true)
	rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiNotifyYAML, "enabled": true}, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/task-workflows/regression/notify"},
		{http.MethodPost, "/api/task-workflows/regression/notify/secret"},
		{http.MethodDelete, "/api/task-workflows/regression/notify/secret"},
	} {
		if rec, _ := taskReq(t, s, c.method, c.path, nil, false, nil); rec.Code != http.StatusForbidden {
			t.Errorf("non-owner %s %s = %d, want 403", c.method, c.path, rec.Code)
		}
	}

	rec, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/notify/secret", nil, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %v", rec.Code, out)
	}
	secret, _ := out["secret"].(string)
	if !strings.HasPrefix(secret, taskworkflow.NotifySecretPrefix) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create: secret %q, cache-control %q", secret, rec.Header().Get("Cache-Control"))
	}

	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression/notify", nil, true, nil)
	if rec.Code != http.StatusOK || out["secret_set"] != true || out["hive_enabled"] != true {
		t.Fatalf("status = %d %v", rec.Code, out)
	}
	body := rec.Body.String()
	if strings.Contains(body, secret) || strings.Contains(body, "RECEIVER-TOKEN") {
		t.Fatalf("status leaks the secret or the URL path: %s", body)
	}
	if out["host"] != "10.0.0.5" || out["target_error"] == nil || out["active"] != false {
		t.Fatalf("a private target must be reported refused: %v", out)
	}

	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/ghost/notify/secret", nil, true, nil); rec.Code != http.StatusNotFound {
		t.Errorf("secret for an unknown workflow = %d, want 404", rec.Code)
	}

	rec, _ = taskReq(t, s, http.MethodDelete, "/api/task-workflows/regression/notify/secret", nil, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
	_, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression/notify", nil, true, nil)
	if out["secret_set"] != false {
		t.Fatalf("after delete: %v", out)
	}

	// Deleting the workflow deletes its secret.
	taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/notify/secret", nil, true, nil)
	if rec, _ := taskReq(t, s, http.MethodDelete, "/api/task-workflows/regression", nil, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("workflow delete = %d", rec.Code)
	}
	tw, _ := s.taskWorkflows()
	if _, has, _ := tw.NotifySecrets.Info("regression"); has {
		t.Fatal("deleting a workflow must delete its notification secret")
	}
}

func TestTaskWorkflowNotifyRoutesOff(t *testing.T) {
	s := newTestServer()
	s.mux = http.NewServeMux()
	s.registerTaskWorkflowRoutes()
	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/notify/secret", nil, true, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("while the feature is off = %d, want 404", rec.Code)
	}
	// Feature on but no secret store handed over: still 404, never a panic.
	on := newTaskWorkflowTestServer(t, true)
	if rec, _ := taskReq(t, on, http.MethodGet, "/api/task-workflows/regression/notify", nil, true, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("without a secret store = %d, want 404", rec.Code)
	}
}
