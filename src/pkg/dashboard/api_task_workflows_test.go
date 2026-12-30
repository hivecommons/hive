package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/taskworkflow"
)

// stubTaskRuntime is an agent runtime with idle agents that never deliver.
type stubTaskRuntime struct{}

func (stubTaskRuntime) Agent(name string) taskworkflow.AgentView {
	return taskworkflow.AgentView{Known: true, Available: true, DispatchPending: true}
}
func (stubTaskRuntime) Kick(string, string) (bool, error) { return true, nil }

const apiTaskYAML = `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: regression}
spec:
  params: [{name: build, required: true}]
  steps:
    - {id: deploy, agent: bob-1, prompt: "deploy {{params.build}}"}
`

func newTaskWorkflowTestServer(t *testing.T, tokensOn bool) *Server {
	t.Helper()
	s := newTestServer()
	s.mux = http.NewServeMux()
	s.registerTaskWorkflowRoutes()
	store := taskworkflow.OpenStore(t.TempDir())
	eng, err := taskworkflow.NewEngine(taskworkflow.EngineOptions{Store: store, Runtime: stubTaskRuntime{}, Env: func() taskworkflow.Env {
		return taskworkflow.Env{AgentExists: func(n string) bool { return n == "bob-1" }}
	}})
	if err != nil {
		t.Fatal(err)
	}
	s.SetTaskWorkflows(TaskWorkflows{Engine: eng, Tokens: taskworkflow.NewTokenStore(store.Dir(), nil), TokensEnabled: func() bool { return tokensOn }})
	return s
}

func taskReq(t *testing.T, s *Server, method, path string, body any, owner bool, header map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.ContentLength = int64(rd.Len())
	}
	if owner {
		req.Header.Set("X-Hive-Role", "owner")
		req.Header.Set(ownerRoleVerifiedHeader, "true")
		req.Header.Set("X-Hive-User", "owner")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestTaskWorkflowRoutesAre404WhenOff(t *testing.T) {
	s := newTestServer()
	s.mux = http.NewServeMux()
	s.registerTaskWorkflowRoutes()
	for _, p := range []string{"/api/task-workflows", "/api/task-workflows/x/runs"} {
		rec, _ := taskReq(t, s, http.MethodGet, p, nil, true, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404 while the feature is off", p, rec.Code)
		}
	}
	if s.isPublicPath("/api/task-workflows/hooks/x/runs") {
		t.Fatal("hooks must not be public while the feature is off")
	}
}

func TestTaskWorkflowSaveRunCancel(t *testing.T) {
	s := newTaskWorkflowTestServer(t, true)

	rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiTaskYAML, "enabled": true}, false, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner save = %d", rec.Code)
	}
	bad := strings.Replace(apiTaskYAML, "bob-1", "ghost", 1)
	rec, out := taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": bad, "enabled": true}, true, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("enabling an invalid workflow = %d %v", rec.Code, out)
	}
	rec, _ = taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": bad, "enabled": false}, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("saving an invalid draft disabled = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPut, "/api/task-workflows/other", map[string]any{"yaml": apiTaskYAML, "enabled": true}, true, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("name mismatch = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiTaskYAML, "enabled": true}, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d", rec.Code)
	}

	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows", nil, false, nil)
	if rec.Code != http.StatusOK || len(out["workflows"].([]any)) != 1 {
		t.Fatalf("list = %d %v", rec.Code, out)
	}
	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression", nil, false, nil)
	if rec.Code != http.StatusOK || !strings.Contains(out["yaml"].(string), "deploy") {
		t.Fatalf("get = %d %v", rec.Code, out)
	}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/validate", map[string]any{"yaml": bad}, false, nil)
	if rec.Code != http.StatusOK || out["ok"] != false {
		t.Fatalf("validate = %d %v", rec.Code, out)
	}

	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{}}, true, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("start without required param = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{"build": "1.0"}}, false, map[string]string{"X-Hive-Role": "read-write"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-write start = %d, want 403", rec.Code)
	}
	// A merger may cancel and re-run runs, and start one on the defaults,
	// but may not supply params (they land in prompts), save or approve.
	merger := map[string]string{"X-Hive-Role": "merger"}
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{"build": "1.0"}}, false, merger); rec.Code != http.StatusForbidden {
		t.Fatalf("merger start with params = %d, want 403", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{}, false, merger); rec.Code != http.StatusBadRequest {
		t.Fatalf("merger start on defaults, required param missing = %d, want 400 (the role check passed)", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiTaskYAML, "enabled": true}, false, merger); rec.Code != http.StatusForbidden {
		t.Fatalf("merger save = %d, want 403", rec.Code)
	}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{"build": "0.9"}}, true, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("owner start = %d %v", rec.Code, out)
	}
	first := out["run_id"].(string)
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{"build": "0.9"}}, true, nil); rec.Code != http.StatusConflict {
		t.Fatalf("second active run = %d, want 409", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+first+"/steps/deploy/approve", nil, false, merger); rec.Code != http.StatusForbidden {
		t.Fatalf("merger approve = %d, want 403", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+first+"/cancel", nil, false, merger); rec.Code != http.StatusOK {
		t.Fatalf("merger cancel = %d", rec.Code)
	}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs", map[string]any{"params": map[string]string{"build": "1.0"}}, true, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %v", rec.Code, out)
	}
	runID := out["run_id"].(string)
	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression/runs/"+runID, nil, false, nil)
	if rec.Code != http.StatusOK || out["run"] == nil {
		t.Fatalf("run = %d %v", rec.Code, out)
	}
	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression/runs", nil, false, nil)
	if rec.Code != http.StatusOK || len(out["runs"].([]any)) != 2 {
		t.Fatalf("runs = %d %v", rec.Code, out)
	}
	rec, _ = taskReq(t, s, http.MethodDelete, "/api/task-workflows/regression", nil, true, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete with an active run = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/cancel", nil, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/cancel", nil, true, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second cancel = %d", rec.Code)
	}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/rerun", nil, true, nil)
	if rec.Code != http.StatusAccepted || out["run_id"] == runID {
		t.Fatalf("rerun = %d %v", rec.Code, out)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/steps/deploy/approve", nil, true, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve on an ended run = %d", rec.Code)
	}
}

func TestTaskWorkflowTokensAndHooks(t *testing.T) {
	s := newTaskWorkflowTestServer(t, true)
	if rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiTaskYAML, "enabled": true}, true, nil); rec.Code != http.StatusOK {
		t.Fatal("save failed")
	}
	if !s.isPublicPath("/api/task-workflows/hooks/regression/runs") || s.isPublicPath("/api/task-workflows/regression/runs") {
		t.Fatal("only the hooks tree is public")
	}
	rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/tokens", map[string]any{"name": "ci"}, false, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner token create = %d", rec.Code)
	}
	rec, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/tokens", map[string]any{"name": "ci", "ttl_days": 30}, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("token create = %d %v", rec.Code, out)
	}
	secret := out["token"].(string)
	tokID := out["info"].(map[string]any)["id"].(string)

	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", map[string]any{"params": map[string]string{"build": "2"}}, false, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("hook without token = %d", rec.Code)
	}
	auth := map[string]string{"Authorization": "Bearer " + secret}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", map[string]any{"params": map[string]string{"build": "2"}}, false, auth)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("hook start = %d %v", rec.Code, out)
	}
	runID := out["run_id"].(string)
	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/hooks/regression/runs/"+runID, nil, false, auth)
	if rec.Code != http.StatusOK || out["status"] == nil || out["spec"] != nil {
		t.Fatalf("hook status = %d %v", rec.Code, out)
	}
	// The token is scoped to its workflow and cannot use owner routes.
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/cancel", nil, false, auth)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("token on an owner route = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodGet, "/api/task-workflows/hooks/other/runs/"+runID, nil, false, auth)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token for another workflow = %d", rec.Code)
	}

	rec, out = taskReq(t, s, http.MethodGet, "/api/task-workflows/regression/tokens", nil, true, nil)
	if rec.Code != http.StatusOK || len(out["tokens"].([]any)) != 1 || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("token list = %d %v", rec.Code, out)
	}
	rec, _ = taskReq(t, s, http.MethodDelete, "/api/task-workflows/regression/tokens/"+tokID, nil, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", map[string]any{"params": map[string]string{"build": "3"}}, false, auth)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d", rec.Code)
	}

	// Refusals are rate limited per client.
	limited := false
	for i := 0; i < taskHookRefusalBurst+2; i++ {
		rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", nil, false, map[string]string{"Authorization": "Bearer htw_bogus"})
		if rec.Code == http.StatusTooManyRequests {
			limited = true
		}
	}
	if !limited {
		t.Fatal("repeated refusals were not rate limited")
	}

	// Refusals from the same address (every caller behind a shared ingress)
	// never lock out a valid token: it reaches the engine, which refuses a
	// second active run of the workflow with 409.
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/tokens", map[string]any{"name": "ci2"}, true, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("token create = %d %v", rec.Code, out)
	}
	auth2 := map[string]string{"Authorization": "Bearer " + out["token"].(string)}
	rec, _ = taskReq(t, s, http.MethodGet, "/api/task-workflows/hooks/regression/runs/"+runID, nil, false, auth2)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token after a refusal flood = %d, want 200", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", map[string]any{"params": map[string]string{"build": "4"}}, false, auth2)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second active run through a token = %d, want 409", rec.Code)
	}

	// Deleting the workflow revokes its tokens, so a workflow saved again
	// under the same name does not inherit them.
	if rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/runs/"+runID+"/cancel", nil, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodDelete, "/api/task-workflows/regression", nil, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
	if rec, _ = taskReq(t, s, http.MethodPut, "/api/task-workflows/regression", map[string]any{"yaml": apiTaskYAML, "enabled": true}, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("re-save = %d", rec.Code)
	}
	s.taskWF.limiters = nil // a fresh refusal budget, so the answer is the token's
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", map[string]any{"params": map[string]string{"build": "5"}}, false, auth2)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token of a deleted workflow = %d, want 401", rec.Code)
	}
}

// Only the two hook routes are public; nothing else under the prefix is,
// and the reserved name "hooks" cannot be stored or read.
func TestTaskWorkflowHookPathsAreExact(t *testing.T) {
	s := newTaskWorkflowTestServer(t, true)
	for _, p := range []string{"/api/task-workflows/hooks/regression/runs", "/api/task-workflows/hooks/regression/runs/r-20261130-020000-0a1b2c3d",
		"/api/task-workflows/hooks/regression/runs/r-20261130-020000-0a1b2c3d/steps/build/complete"} {
		if !s.isPublicPath(p) {
			t.Errorf("%s must be public", p)
		}
	}
	for _, p := range []string{"/api/task-workflows/hooks/runs", "/api/task-workflows/hooks/runs/r-1", "/api/task-workflows/hooks/tokens",
		"/api/task-workflows/hooks/regression/tokens", "/api/task-workflows/hooks/regression/runs/r-1/cancel", "/api/task-workflows/hooks/regression/runs/r-1/steps/build/approve", "/api/task-workflows/hooks"} {
		if s.isPublicPath(p) {
			t.Errorf("%s must not be public", p)
		}
	}
	hooksYAML := strings.Replace(apiTaskYAML, "name: regression", "name: hooks", 1)
	if rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/hooks", map[string]any{"yaml": hooksYAML, "enabled": false}, true, nil); rec.Code == http.StatusOK {
		t.Fatal("a workflow named hooks was saved")
	}
	if rec, _ := taskReq(t, s, http.MethodGet, "/api/task-workflows/hooks/runs", nil, false, nil); rec.Code == http.StatusOK {
		t.Fatal("runs of a reserved name were listed")
	}
}

func TestTaskWorkflowHooksOffWhenTokensOff(t *testing.T) {
	s := newTaskWorkflowTestServer(t, false)
	if s.isPublicPath("/api/task-workflows/hooks/regression/runs") {
		t.Fatal("hooks public with tokens off")
	}
	rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/regression/runs", nil, false, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hook with tokens off = %d", rec.Code)
	}
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/regression/tokens", map[string]any{"name": "x"}, true, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("token create with tokens off = %d", rec.Code)
	}
}

// Engine refusals map to the status a caller can act on.
func TestTaskWorkflowStoreErrorStatus(t *testing.T) {
	for err, want := range map[error]int{
		taskworkflow.ErrRunActive:   http.StatusConflict,
		taskworkflow.ErrTooManyRuns: http.StatusTooManyRequests,
		taskworkflow.ErrNotFound:    http.StatusNotFound,
		taskworkflow.ErrNotEnabled:  http.StatusConflict,

		taskworkflow.ErrNotResumable:   http.StatusConflict,
		taskworkflow.ErrSpecChanged:    http.StatusConflict,
		taskworkflow.ErrStepNotWaiting: http.StatusConflict,
	} {
		rec := httptest.NewRecorder()
		taskWorkflowStoreError(rec, err)
		if rec.Code != want {
			t.Errorf("%v -> %d, want %d", err, rec.Code, want)
		}
	}
}

// Agent-reported results and reasons are shown redacted.
func TestRedactTaskRunMasksSecrets(t *testing.T) {
	secret := "ghp_" + strings.Repeat("A", 36)
	run := &taskworkflow.Run{Reason: "x " + secret, Steps: []taskworkflow.StepRun{{
		Result: "token " + secret, Reason: secret,
		Attempts: []taskworkflow.Attempt{{Result: "Authorization: Bearer " + secret, Reason: secret}},
	}}}
	redactTaskRun(run)
	for _, v := range []string{run.Reason, run.Steps[0].Result, run.Steps[0].Reason, run.Steps[0].Attempts[0].Result, run.Steps[0].Attempts[0].Reason} {
		if strings.Contains(v, secret) {
			t.Fatalf("secret not redacted: %q", v)
		}
	}
	redactTaskRun(nil)
}

const apiCallbackYAML = `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: ci}
spec:
  max_active_runs: 2
  params: [{name: connector, default: kafka}]
  steps:
    - {id: build, wait: callback, timeout: 1h}
`

// A token completes a callback step, a repeat is acknowledged without
// effect, a failed run resumes as a linked run, and two runs of one
// workflow are active at once.
func TestTaskWorkflowCallbackResumeAndConcurrentRuns(t *testing.T) {
	s := newTaskWorkflowTestServer(t, true)
	if rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/ci", map[string]any{"yaml": apiCallbackYAML, "enabled": true}, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("save = %d", rec.Code)
	}
	_, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/tokens", map[string]any{"name": "jenkins"}, true, nil)
	auth := map[string]string{"Authorization": "Bearer " + out["token"].(string)}
	tw, _ := s.taskWorkflows()

	start := func(connector string) string {
		rec, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/ci/runs", map[string]any{"params": map[string]string{"connector": connector}}, false, auth)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("start %s = %d %v", connector, rec.Code, out)
		}
		return out["run_id"].(string)
	}
	run1, run2 := start("kafka"), start("mq")
	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/ci/runs", nil, false, auth); rec.Code != http.StatusConflict {
		t.Fatalf("third start = %d, want 409", rec.Code)
	}
	tw.Engine.Tick()
	_, list := taskReq(t, s, http.MethodGet, "/api/task-workflows", nil, false, nil)
	wf := list["workflows"].([]any)[0].(map[string]any)
	if got := len(wf["active_runs"].([]any)); got != 2 {
		t.Fatalf("list shows %d active runs, want 2", got)
	}

	path := func(run string) string { return "/api/task-workflows/hooks/ci/runs/" + run + "/steps/build/complete" }
	if rec, _ := taskReq(t, s, http.MethodPost, path(run1), map[string]any{"status": "succeeded"}, false, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("callback without token = %d", rec.Code)
	}
	if rec, _ := taskReq(t, s, http.MethodPost, path(run1), map[string]any{"status": "maybe"}, false, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("callback with bad status = %d", rec.Code)
	}
	if rec, out := taskReq(t, s, http.MethodPost, path(run1), map[string]any{"status": "succeeded", "result": "#7"}, false, auth); rec.Code != http.StatusOK || out["replayed"] != false {
		t.Fatalf("callback = %d %v", rec.Code, out)
	}
	if rec, out := taskReq(t, s, http.MethodPost, path(run1), map[string]any{"status": "succeeded", "result": "#7"}, false, auth); rec.Code != http.StatusOK || out["replayed"] != true {
		t.Fatalf("replay = %d %v", rec.Code, out)
	}
	if rec, _ := taskReq(t, s, http.MethodPost, path(run1), map[string]any{"status": "failed"}, false, auth); rec.Code != http.StatusConflict {
		t.Fatalf("conflicting repeat = %d, want 409", rec.Code)
	}

	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+run2+"/resume", nil, true, nil); rec.Code != http.StatusConflict {
		t.Fatalf("resume of an active run = %d, want 409", rec.Code)
	}
	if rec, _ := taskReq(t, s, http.MethodPost, path(run2), map[string]any{"status": "failed", "result": "FAILURE"}, false, auth); rec.Code != http.StatusOK {
		t.Fatalf("failing callback = %d", rec.Code)
	}
	tw.Engine.Tick()
	rec, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+run2+"/resume", nil, true, nil)
	if rec.Code != http.StatusAccepted || out["resumed_from"] != run2 {
		t.Fatalf("resume = %d %v", rec.Code, out)
	}
	_, got := taskReq(t, s, http.MethodGet, "/api/task-workflows/ci/runs/"+out["run_id"].(string), nil, false, nil)
	if got["run"].(map[string]any)["resumed_from"] != run2 {
		t.Fatalf("resumed run not linked: %v", got)
	}
}

// A failed run resumes with modified params (hivecommons/hive#28787): an
// owner may override the inputs, a merger may not, and the overrides are
// validated against the spec exactly as a start's are.
func TestTaskWorkflowResumeWithModifiedParams(t *testing.T) {
	s := newTaskWorkflowTestServer(t, true)
	if rec, _ := taskReq(t, s, http.MethodPut, "/api/task-workflows/ci", map[string]any{"yaml": apiCallbackYAML, "enabled": true}, true, nil); rec.Code != http.StatusOK {
		t.Fatalf("save = %d", rec.Code)
	}
	_, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/tokens", map[string]any{"name": "jenkins"}, true, nil)
	auth := map[string]string{"Authorization": "Bearer " + out["token"].(string)}
	rec, out := taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/ci/runs", map[string]any{"params": map[string]string{"connector": "kafka"}}, false, auth)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %v", rec.Code, out)
	}
	run1 := out["run_id"].(string)
	tw, _ := s.taskWorkflows()
	tw.Engine.Tick()
	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/hooks/ci/runs/"+run1+"/steps/build/complete", map[string]any{"status": "failed", "result": "FAILURE"}, false, auth); rec.Code != http.StatusOK {
		t.Fatalf("failing callback = %d", rec.Code)
	}
	tw.Engine.Tick()

	merger := map[string]string{"X-Hive-Role": "merger"}
	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+run1+"/resume", map[string]any{"params": map[string]string{"connector": "mq"}}, false, merger); rec.Code != http.StatusForbidden {
		t.Fatalf("merger resume with params = %d, want 403", rec.Code)
	}
	if rec, _ := taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+run1+"/resume", map[string]any{"params": map[string]string{"bogus": "x"}}, true, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown param = %d, want 400", rec.Code)
	}
	rec, out = taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+run1+"/resume", map[string]any{"params": map[string]string{"connector": "mq"}}, true, nil)
	if rec.Code != http.StatusAccepted || out["resumed_from"] != run1 {
		t.Fatalf("resume with params = %d %v", rec.Code, out)
	}
	_, got := taskReq(t, s, http.MethodGet, "/api/task-workflows/ci/runs/"+out["run_id"].(string), nil, false, nil)
	run := got["run"].(map[string]any)
	if run["resumed_from"] != run1 || run["params"].(map[string]any)["connector"] != "mq" {
		t.Fatalf("resumed run not linked with the overridden params: %v", run)
	}
	// A merger may still resume on the previous run's inputs.
	rec, _ = taskReq(t, s, http.MethodPost, "/api/task-workflows/ci/runs/"+out["run_id"].(string)+"/resume", nil, false, merger)
	if rec.Code != http.StatusConflict {
		t.Fatalf("merger plain resume of an active run = %d, want 409 (the role check passed)", rec.Code)
	}
}
