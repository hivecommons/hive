package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/taskworkflow"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Task workflow API (hivecommons/hive#20642, design
// src/docs/design/task-workflows.md "API"). Routes live under
// /api/task-workflows rather than /api/workflows/{id}/runs, because the
// workflow model already routes /api/workflows/{name}/{version}.
//
// Reads are open to any authenticated dashboard user. Cancelling and
// re-running a run, resuming one on its previous inputs, and starting one on
// the workflow's defaults, take the merger or owner role; starting with
// params, resuming with modified params and every other write (save,
// delete, approve, tokens) is owner-only. All writes are audited. The hooks routes accept only a run-trigger token
// and are the only routes that do. While the feature is off (no engine was
// handed over), every route answers 404.

// Hook refusal rate limit, per client address.
const (
	taskHookRefusalRate       = 0.2 // one refusal every five seconds, sustained
	taskHookRefusalBurst      = 5
	taskHookLimiterMaxClients = 4096
	taskTokenMaxTTLDays       = 366
)

// TaskWorkflows is what cmd/hive hands the dashboard when the feature is on.
type TaskWorkflows struct {
	Engine *taskworkflow.Engine
	Tokens *taskworkflow.TokenStore
	// TokensEnabled reports workflow.tasks.trigger_tokens_enabled.
	TokensEnabled func() bool
	// NotifySecrets holds the per-workflow notification signing secrets
	// (api_task_workflow_notify.go, #20647).
	NotifySecrets *taskworkflow.NotifySecretStore
	// NotifyConfig reports workflow.tasks.notify.
	NotifyConfig func() taskworkflow.NotifyConfig
}

type taskWorkflowsState struct {
	mu       sync.RWMutex
	tw       TaskWorkflows
	limitMu  sync.Mutex
	limiters map[string]*rate.Limiter
}

// SetTaskWorkflows installs the runner. Called once at boot when
// workflow.tasks.enabled is on.
func (s *Server) SetTaskWorkflows(tw TaskWorkflows) {
	s.taskWF.mu.Lock()
	s.taskWF.tw = tw
	s.taskWF.mu.Unlock()
}

func (s *Server) taskWorkflows() (TaskWorkflows, bool) {
	s.taskWF.mu.RLock()
	defer s.taskWF.mu.RUnlock()
	return s.taskWF.tw, s.taskWF.tw.Engine != nil
}

func (s *Server) taskWorkflowHooksOn() bool {
	tw, ok := s.taskWorkflows()
	return ok && tw.Tokens != nil && (tw.TokensEnabled == nil || tw.TokensEnabled())
}

// taskEngine answers 404 and returns false while the feature is off.
func (s *Server) taskEngine(w http.ResponseWriter) (*taskworkflow.Engine, bool) {
	tw, ok := s.taskWorkflows()
	if !ok {
		jsonError(w, "task workflows are not enabled on this hive (workflow.tasks.enabled)", http.StatusNotFound)
		return nil, false
	}
	return tw.Engine, true
}

func (s *Server) registerTaskWorkflowRoutes() {
	s.mux.HandleFunc("GET /api/task-workflows", s.handleTaskWorkflowList)
	s.mux.HandleFunc("GET /api/task-workflows/settings", s.handleTaskWorkflowSettingsGet)
	s.mux.HandleFunc("PUT /api/task-workflows/settings", s.handleTaskWorkflowSettingsPut)
	s.mux.HandleFunc("POST /api/task-workflows/validate", s.handleTaskWorkflowValidate)
	s.mux.HandleFunc("POST /api/task-workflows/import", s.handleTaskWorkflowImport)
	s.mux.HandleFunc("GET /api/task-workflows/{name}", s.handleTaskWorkflowGet)
	s.mux.HandleFunc("PUT /api/task-workflows/{name}", s.handleTaskWorkflowSave)
	s.mux.HandleFunc("DELETE /api/task-workflows/{name}", s.handleTaskWorkflowDelete)
	s.mux.HandleFunc("GET /api/task-workflows/{name}/runs", s.handleTaskWorkflowRuns)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/runs", s.handleTaskWorkflowStart)
	s.mux.HandleFunc("GET /api/task-workflows/{name}/runs/{run}", s.handleTaskWorkflowRun)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/runs/{run}/cancel", s.handleTaskWorkflowCancel)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/runs/{run}/rerun", s.handleTaskWorkflowRerun)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/runs/{run}/resume", s.handleTaskWorkflowResume)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/runs/{run}/steps/{step}/approve", s.handleTaskWorkflowApprove)
	s.mux.HandleFunc("GET /api/task-workflows/{name}/tokens", s.handleTaskWorkflowTokens)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/tokens", s.handleTaskWorkflowTokenCreate)
	s.mux.HandleFunc("DELETE /api/task-workflows/{name}/tokens/{id}", s.handleTaskWorkflowTokenRevoke)
	s.mux.HandleFunc("GET /api/task-workflows/{name}/notify", s.handleTaskWorkflowNotify)
	s.mux.HandleFunc("POST /api/task-workflows/{name}/notify/secret", s.handleTaskWorkflowNotifySecretCreate)
	s.mux.HandleFunc("DELETE /api/task-workflows/{name}/notify/secret", s.handleTaskWorkflowNotifySecretDelete)
	s.mux.HandleFunc("POST /api/task-workflows/hooks/{name}/runs", s.handleTaskWorkflowHookStart)
	s.mux.HandleFunc("GET /api/task-workflows/hooks/{name}/runs/{run}", s.handleTaskWorkflowHookRun)
	s.mux.HandleFunc("POST /api/task-workflows/hooks/{name}/runs/{run}/steps/{step}/complete", s.handleTaskWorkflowHookComplete)
}

// taskWorkflowSummary is one list entry.
type taskWorkflowSummary struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description,omitempty"`
	Revision    int                      `json:"revision"`
	Enabled     bool                     `json:"enabled"`
	Steps       int                      `json:"steps"`
	Schedule    *taskworkflow.Schedule   `json:"schedule,omitempty"`
	SavedBy     string                   `json:"saved_by,omitempty"`
	SavedAt     time.Time                `json:"saved_at"`
	LastRun     *taskWorkflowRunListItem `json:"last_run,omitempty"`
	// ActiveRuns lists every run that has not ended; a workflow with
	// max_active_runs above one can have several.
	ActiveRuns []*taskWorkflowRunListItem `json:"active_runs,omitempty"`
	// MaxActiveRuns is the workflow's own cap on active runs.
	MaxActiveRuns int `json:"max_active_runs"`
}

// taskWorkflowRunListItem is one run in a list.
type taskWorkflowRunListItem struct {
	ID         string                 `json:"id"`
	Status     taskworkflow.RunStatus `json:"status"`
	Trigger    taskworkflow.Trigger   `json:"trigger"`
	CreatedAt  time.Time              `json:"created_at"`
	FinishedAt *time.Time             `json:"finished_at,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	// Params let a list tell concurrent runs of one workflow apart.
	Params      map[string]string `json:"params,omitempty"`
	ResumedFrom string            `json:"resumed_from,omitempty"`
}

func runListItem(r *taskworkflow.Run) *taskWorkflowRunListItem {
	return &taskWorkflowRunListItem{ID: r.ID, Status: r.Status, Trigger: r.Trigger, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt, Reason: r.Reason, Params: r.Params, ResumedFrom: r.ResumedFrom}
}

func (s *Server) handleTaskWorkflowList(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return
	}
	defs, err := eng.Store().Definitions()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]taskWorkflowSummary, 0, len(defs))
	for _, d := range defs {
		sum := taskWorkflowSummary{Name: d.Name, Description: d.Workflow.Metadata.Description, Revision: d.Revision, Enabled: d.Enabled,
			Steps: len(d.Workflow.Spec.Steps), Schedule: d.Workflow.Spec.Schedule, SavedBy: d.SavedBy, SavedAt: d.SavedAt,
			MaxActiveRuns: d.Workflow.Spec.EffectiveMaxActiveRuns()}
		if runs, err := eng.Store().Runs(d.Name); err == nil && len(runs) > 0 {
			sum.LastRun = runListItem(runs[0])
			for _, run := range runs {
				if !run.Status.Terminal() {
					sum.ActiveRuns = append(sum.ActiveRuns, runListItem(run))
				}
			}
		}
		out = append(out, sum)
	}
	jsonResponse(w, map[string]any{"workflows": out})
}

// taskWorkflowBody is a save or validate request: the document as YAML (or
// JSON text) or as a JSON object.
type taskWorkflowBody struct {
	YAML     string                     `json:"yaml,omitempty"`
	Workflow *taskworkflow.TaskWorkflow `json:"workflow,omitempty"`
	Enabled  bool                       `json:"enabled"`
}

func (b taskWorkflowBody) parse() (*taskworkflow.TaskWorkflow, error) {
	if b.Workflow != nil {
		return b.Workflow, nil
	}
	if strings.TrimSpace(b.YAML) == "" {
		return nil, errors.New("set yaml or workflow")
	}
	return taskworkflow.Parse([]byte(b.YAML))
}

func taskWorkflowYAML(w *taskworkflow.TaskWorkflow) string {
	if text, err := workflowModelLikeToYAML(w); err == nil {
		return text
	}
	return ""
}

// workflowModelLikeToYAML renders any json-tagged document as block YAML,
// as the workflow model editor does.
func workflowModelLikeToYAML(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil {
		return "", err
	}
	workflowYAMLBlockStyle(&node)
	out, err := yaml.Marshal(&node)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (s *Server) handleTaskWorkflowValidate(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return
	}
	var body taskWorkflowBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	wf, err := body.parse()
	if err != nil {
		jsonResponse(w, map[string]any{"ok": false, "error": err.Error(), "diagnostics": []workflowmodel.Diagnostic{}})
		return
	}
	diags := taskworkflow.Validate(wf, eng.Env())
	jsonResponse(w, map[string]any{"ok": !taskworkflow.HasErrors(diags), "diagnostics": nonNilDiags(diags), "workflow": wf})
}

func nonNilDiags(d []workflowmodel.Diagnostic) []workflowmodel.Diagnostic {
	if d == nil {
		return []workflowmodel.Diagnostic{}
	}
	return d
}

func (s *Server) handleTaskWorkflowGet(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return
	}
	d, err := eng.Store().Definition(r.PathValue("name"))
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	diags := taskworkflow.Validate(&d.Workflow, eng.Env())
	jsonResponse(w, map[string]any{"definition": d, "yaml": taskWorkflowYAML(&d.Workflow), "diagnostics": nonNilDiags(diags)})
}

func taskWorkflowStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, taskworkflow.ErrNotFound), errors.Is(err, taskworkflow.ErrRunUnknown):
		jsonError(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, taskworkflow.ErrRunEnded), errors.Is(err, taskworkflow.ErrNotAwaiting), errors.Is(err, taskworkflow.ErrNotEnabled), errors.Is(err, taskworkflow.ErrRunActive),
		errors.Is(err, taskworkflow.ErrNotResumable), errors.Is(err, taskworkflow.ErrSpecChanged), errors.Is(err, taskworkflow.ErrStepNotWaiting):
		jsonError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, taskworkflow.ErrTooManyRuns):
		jsonError(w, err.Error(), http.StatusTooManyRequests)
	case errors.Is(err, taskworkflow.ErrInvalid):
		jsonError(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		jsonError(w, err.Error(), http.StatusBadRequest)
	}
}

func (s *Server) handleTaskWorkflowSave(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireOwnerRole(w, r) {
		return
	}
	name := r.PathValue("name")
	var body taskWorkflowBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	wf, err := body.parse()
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wf.Metadata.Name != name {
		jsonError(w, "metadata.name must match the path", http.StatusBadRequest)
		return
	}
	diags := taskworkflow.Validate(wf, eng.Env())
	if body.Enabled && taskworkflow.HasErrors(diags) {
		jsonStatusResponse(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": "a workflow with errors can be saved only disabled", "diagnostics": diags})
		return
	}
	user := requestUser(r)
	d := &taskworkflow.Definition{Name: name, Enabled: body.Enabled, Workflow: *wf, SavedBy: user, SavedAt: time.Now().UTC()}
	if err := eng.Store().SaveDefinition(d); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "task_workflow_saved", auditDetail("workflow", name, "revision", strconv.Itoa(d.Revision), "enabled", strconv.FormatBool(d.Enabled), "hash", d.Hash), "")
	jsonResponse(w, map[string]any{"ok": true, "definition": d, "diagnostics": nonNilDiags(diags)})
}

func (s *Server) handleTaskWorkflowDelete(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireOwnerRole(w, r) {
		return
	}
	name := r.PathValue("name")
	if eng.ActiveRun(name) {
		jsonError(w, "cancel the workflow's active run before deleting it", http.StatusConflict)
		return
	}
	if _, err := eng.Store().Definition(name); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	// Revoke first: a token that outlived its workflow would start runs of
	// a later workflow saved under the same name.
	if tw, _ := s.taskWorkflows(); tw.Tokens != nil {
		if err := tw.Tokens.RevokeWorkflow(name, requestUser(r)); err != nil {
			jsonError(w, "could not revoke the workflow's run-trigger tokens; nothing was deleted: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	// A start may have slipped in while the tokens were being revoked.
	if eng.ActiveRun(name) {
		jsonError(w, "a run started meanwhile; cancel it before deleting the workflow", http.StatusConflict)
		return
	}
	if err := eng.Store().DeleteDefinition(name); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	if tw, _ := s.taskWorkflows(); tw.NotifySecrets != nil {
		if err := tw.NotifySecrets.Delete(name); err != nil {
			// The workflow is gone either way; say so rather than let a
			// workflow re-created under this name inherit the old secret.
			s.auditFromRequest(r, "task_workflow_notify_secret_delete_failed", auditDetail("workflow", name), "")
		}
	}
	s.auditFromRequest(r, "task_workflow_deleted", auditDetail("workflow", name), "")
	jsonResponse(w, map[string]any{"ok": true})
}

func (s *Server) handleTaskWorkflowRuns(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return
	}
	runs, err := eng.Store().Runs(r.PathValue("name"))
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	out := make([]*taskWorkflowRunListItem, 0, len(runs))
	for _, run := range runs {
		out = append(out, runListItem(run))
	}
	jsonResponse(w, map[string]any{"runs": out})
}

func (s *Server) handleTaskWorkflowRun(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return
	}
	run, err := eng.Snapshot(r.PathValue("name"), r.PathValue("run"))
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	redactTaskRun(run)
	jsonResponse(w, map[string]any{"run": run})
}

type taskRunStartBody struct {
	Params map[string]string `json:"params"`
}

func (s *Server) handleTaskWorkflowStart(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireMergerOrOwnerRole(w, r) {
		return
	}
	var body taskRunStartBody
	if r.ContentLength != 0 {
		if err := decodeBody(r, &body); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	// Params are substituted verbatim into owner-authored prompts, as the
	// owner-only kick API's text is. A merger may start a run on the
	// workflow's defaults, but only an owner may supply params.
	if len(body.Params) > 0 && !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "only an owner may start a run with params; a merger may start one on the workflow's defaults", http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	run, err := eng.Start(name, body.Params, taskworkflow.Trigger{Kind: taskworkflow.TriggerManual, By: requestUser(r)})
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "task_workflow_run_requested", auditDetail("workflow", name, "run", run.ID), "")
	jsonStatusResponse(w, http.StatusAccepted, map[string]any{"ok": true, "run_id": run.ID, "status": run.Status})
}

func (s *Server) handleTaskWorkflowCancel(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireMergerOrOwnerRole(w, r) {
		return
	}
	name, id := r.PathValue("name"), r.PathValue("run")
	if err := eng.Cancel(name, id, requestUser(r)); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "task_workflow_run_cancel", auditDetail("workflow", name, "run", id), "")
	jsonResponse(w, map[string]any{"ok": true})
}

func (s *Server) handleTaskWorkflowRerun(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireMergerOrOwnerRole(w, r) {
		return
	}
	name, id := r.PathValue("name"), r.PathValue("run")
	prev, err := eng.Snapshot(name, id)
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	run, err := eng.Start(name, prev.Params, taskworkflow.Trigger{Kind: taskworkflow.TriggerRerun, By: requestUser(r), RerunOf: id})
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "task_workflow_run_rerun", auditDetail("workflow", name, "run", run.ID, "rerun_of", id), "")
	jsonStatusResponse(w, http.StatusAccepted, map[string]any{"ok": true, "run_id": run.ID, "status": run.Status})
}

func (s *Server) handleTaskWorkflowResume(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireMergerOrOwnerRole(w, r) {
		return
	}
	var body taskRunStartBody
	if r.ContentLength != 0 {
		if err := decodeBody(r, &body); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	// Params are substituted verbatim into owner-authored prompts, exactly as
	// on start: a merger may resume on the previous run's inputs, but only an
	// owner may change them (hivecommons/hive#28787).
	if len(body.Params) > 0 && !isOwnerRole(r.Header.Get("X-Hive-Role")) {
		jsonError(w, "only an owner may resume a run with modified params; a merger resumes on the previous run's params", http.StatusForbidden)
		return
	}
	name, id := r.PathValue("name"), r.PathValue("run")
	var run *taskworkflow.Run
	var err error
	if len(body.Params) > 0 {
		run, err = eng.ResumeWithParams(name, id, body.Params, requestUser(r))
	} else {
		run, err = eng.Resume(name, id, requestUser(r))
	}
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "task_workflow_run_resume", auditDetail("workflow", name, "run", run.ID, "resumed_from", id, "params_overridden", strconv.FormatBool(len(body.Params) > 0)), "")
	jsonStatusResponse(w, http.StatusAccepted, map[string]any{"ok": true, "run_id": run.ID, "resumed_from": id, "status": run.Status})
}

func (s *Server) handleTaskWorkflowApprove(w http.ResponseWriter, r *http.Request) {
	eng, ok := s.taskEngine(w)
	if !ok || !requireOwnerRole(w, r) {
		return
	}
	name, id, step := r.PathValue("name"), r.PathValue("run"), r.PathValue("step")
	if err := eng.Approve(name, id, step, requestUser(r)); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.auditFromRequest(r, "task_workflow_step_approve", auditDetail("workflow", name, "run", id, "step", step), "")
	jsonResponse(w, map[string]any{"ok": true})
}

// taskTokens returns the token store, answering 404 when the feature or
// tokens are off.
func (s *Server) taskTokens(w http.ResponseWriter) (*taskworkflow.Engine, *taskworkflow.TokenStore, bool) {
	eng, ok := s.taskEngine(w)
	if !ok {
		return nil, nil, false
	}
	tw, _ := s.taskWorkflows()
	if tw.Tokens == nil || (tw.TokensEnabled != nil && !tw.TokensEnabled()) {
		jsonError(w, "run-trigger tokens are turned off (workflow.tasks.trigger_tokens_enabled)", http.StatusNotFound)
		return nil, nil, false
	}
	return eng, tw.Tokens, true
}

func (s *Server) handleTaskWorkflowTokens(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	_, ts, ok := s.taskTokens(w)
	if !ok {
		return
	}
	list, err := ts.List(r.PathValue("name"))
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []taskworkflow.Token{}
	}
	jsonResponse(w, map[string]any{"tokens": list})
}

type taskTokenCreateBody struct {
	Name    string `json:"name"`
	TTLDays int    `json:"ttl_days,omitempty"`
}

func (s *Server) handleTaskWorkflowTokenCreate(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	eng, ts, ok := s.taskTokens(w)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if _, err := eng.Store().Definition(name); err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	var body taskTokenCreateBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.TTLDays < 0 || body.TTLDays > taskTokenMaxTTLDays {
		jsonError(w, "ttl_days must be between 0 (no expiry) and 366", http.StatusBadRequest)
		return
	}
	secret, tok, err := ts.Create(name, body.Name, requestUser(r), time.Duration(body.TTLDays)*hoursPerDay*time.Hour)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.auditFromRequest(r, "task_workflow_token_created", auditDetail("workflow", name, "token", tok.ID, "name", tok.Name), "")
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{"ok": true, "token": secret, "info": tok, "note": "This token is shown once. Store it in your scheduler's secret store."})
}

func (s *Server) handleTaskWorkflowTokenRevoke(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	_, ts, ok := s.taskTokens(w)
	if !ok {
		return
	}
	name, id := r.PathValue("name"), r.PathValue("id")
	if err := ts.Revoke(name, id, requestUser(r)); err != nil {
		if errors.Is(err, taskworkflow.ErrTokenUnknown) {
			jsonError(w, err.Error(), http.StatusNotFound)
			return
		}
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "task_workflow_token_revoked", auditDetail("workflow", name, "token", id), "")
	jsonResponse(w, map[string]any{"ok": true})
}

// hookToken authenticates a hooks request. It returns the token on success;
// on failure it has written the answer and audited the refusal.
func (s *Server) hookToken(w http.ResponseWriter, r *http.Request) (*taskworkflow.Engine, taskworkflow.Token, bool) {
	if !s.taskWorkflowHooksOn() {
		jsonError(w, "not found", http.StatusNotFound)
		return nil, taskworkflow.Token{}, false
	}
	tw, _ := s.taskWorkflows()
	name := r.PathValue("name")
	client := clientAddress(r)
	// A valid token is always accepted: only refusals spend the client's
	// budget, and a client whose budget is spent is refused without a
	// token check until it refills. Behind a shared ingress address, bogus
	// requests therefore cannot lock out a scheduler holding a real token.
	limiter := s.taskHookLimiter(client)
	refuse := func(reason string, code int) {
		limiter.Allow()
		s.audit.Log("token:"+client, "task_workflow_token_refused", auditDetail("workflow", name, "reason", reason), "")
		jsonError(w, "run-trigger token refused", code)
	}
	secret, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	secret = strings.TrimSpace(secret)
	if found && secret != "" {
		tok, err := tw.Tokens.Verify(name, secret)
		if err == nil {
			return tw.Engine, tok, true
		}
		if !taskTokenRefusal(err) {
			// The token store could not be read: not the caller's fault,
			// so it does not spend their refusal budget.
			s.audit.Log("token:"+client, "task_workflow_token_refused", auditDetail("workflow", name, "reason", "token store unavailable"), "")
			jsonError(w, "run-trigger tokens are unavailable", http.StatusInternalServerError)
			return nil, taskworkflow.Token{}, false
		}
		if limiter.Tokens() < 1 {
			jsonError(w, "too many refused run-trigger requests", http.StatusTooManyRequests)
			return nil, taskworkflow.Token{}, false
		}
		refuse(err.Error(), http.StatusUnauthorized)
		return nil, taskworkflow.Token{}, false
	}
	if limiter.Tokens() < 1 {
		jsonError(w, "too many refused run-trigger requests", http.StatusTooManyRequests)
		return nil, taskworkflow.Token{}, false
	}
	refuse("missing bearer token", http.StatusUnauthorized)
	return nil, taskworkflow.Token{}, false
}

// taskTokenRefusal reports whether err is the caller presenting a bad token
// (as opposed to the token store failing).
func taskTokenRefusal(err error) bool {
	return errors.Is(err, taskworkflow.ErrTokenUnknown) || errors.Is(err, taskworkflow.ErrTokenRevoked) ||
		errors.Is(err, taskworkflow.ErrTokenExpired) || errors.Is(err, taskworkflow.ErrTokenWrongWorkflow)
}

// taskWorkflowHookPathRe is the exact shape of the three hook routes. Only
// these are public; any other path under the hooks prefix stays behind the
// dashboard's own authentication.
var taskWorkflowHookPathRe = regexp.MustCompile(`^/api/task-workflows/hooks/[a-z0-9][a-z0-9-]{0,62}/runs(/[A-Za-z0-9-]{1,64}(/steps/[a-z0-9][a-z0-9-]{0,62}/complete)?)?$`)

// isTaskWorkflowHookPath reports whether path is one of the hook routes.
func isTaskWorkflowHookPath(path string) bool { return taskWorkflowHookPathRe.MatchString(path) }

// taskHookLimiter is the client's refusal limiter.
func (s *Server) taskHookLimiter(client string) *rate.Limiter {
	s.taskWF.limitMu.Lock()
	defer s.taskWF.limitMu.Unlock()
	if s.taskWF.limiters == nil || len(s.taskWF.limiters) >= taskHookLimiterMaxClients {
		s.taskWF.limiters = map[string]*rate.Limiter{}
	}
	l, ok := s.taskWF.limiters[client]
	if !ok {
		l = rate.NewLimiter(rate.Limit(taskHookRefusalRate), taskHookRefusalBurst)
		s.taskWF.limiters[client] = l
	}
	return l
}

func (s *Server) handleTaskWorkflowHookStart(w http.ResponseWriter, r *http.Request) {
	eng, tok, ok := s.hookToken(w, r)
	if !ok {
		return
	}
	var body taskRunStartBody
	if r.ContentLength != 0 {
		if err := decodeBody(r, &body); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	name := r.PathValue("name")
	run, err := eng.Start(name, body.Params, taskworkflow.Trigger{Kind: taskworkflow.TriggerToken, By: "token:" + tok.Name, TokenID: tok.ID})
	if err != nil {
		s.audit.Log("token:"+tok.ID, "task_workflow_token_used", auditDetail("workflow", name, "token", tok.ID, "result", "start refused", "error", err.Error()), "")
		taskWorkflowStoreError(w, err)
		return
	}
	s.audit.Log("token:"+tok.ID, "task_workflow_token_used", auditDetail("workflow", name, "token", tok.ID, "run", run.ID), "")
	jsonStatusResponse(w, http.StatusAccepted, map[string]any{"ok": true, "run_id": run.ID, "status": run.Status})
}

// taskCallbackBody is a callback step completion.
type taskCallbackBody struct {
	Status string `json:"status"`
	Result string `json:"result"`
}

// handleTaskWorkflowHookComplete lets an external system (Jenkins, Tekton)
// complete a wait: callback step with a run-trigger token. The first call
// decides the step; repeating it with the same status is acknowledged and
// changes nothing.
func (s *Server) handleTaskWorkflowHookComplete(w http.ResponseWriter, r *http.Request) {
	eng, tok, ok := s.hookToken(w, r)
	if !ok {
		return
	}
	var body taskCallbackBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	var succeeded bool
	switch body.Status {
	case "succeeded":
		succeeded = true
	case "failed":
	default:
		jsonError(w, `status must be "succeeded" or "failed"`, http.StatusBadRequest)
		return
	}
	name, id, step := r.PathValue("name"), r.PathValue("run"), r.PathValue("step")
	replayed, err := eng.CompleteWait(name, id, step, succeeded, body.Result, "token:"+tok.Name)
	if err != nil {
		s.audit.Log("token:"+tok.ID, "task_workflow_token_used", auditDetail("workflow", name, "token", tok.ID, "run", id, "step", step, "result", "complete refused", "error", err.Error()), "")
		taskWorkflowStoreError(w, err)
		return
	}
	s.audit.Log("token:"+tok.ID, "task_workflow_token_used", auditDetail("workflow", name, "token", tok.ID, "run", id, "step", step, "complete", body.Status, "replayed", strconv.FormatBool(replayed)), "")
	jsonResponse(w, map[string]any{"ok": true, "replayed": replayed})
}

func (s *Server) handleTaskWorkflowHookRun(w http.ResponseWriter, r *http.Request) {
	eng, tok, ok := s.hookToken(w, r)
	if !ok {
		return
	}
	name, id := r.PathValue("name"), r.PathValue("run")
	run, err := eng.Snapshot(name, id)
	if err != nil {
		taskWorkflowStoreError(w, err)
		return
	}
	s.audit.Log("token:"+tok.ID, "task_workflow_token_used", auditDetail("workflow", name, "token", tok.ID, "read_run", id), "")
	// A token reads status, not the spec or params.
	redactTaskRun(run)
	steps := make([]map[string]any, 0, len(run.Steps))
	for _, st := range run.Steps {
		steps = append(steps, map[string]any{"id": st.ID, "status": st.Status, "attempts": len(st.Attempts), "result": st.Result, "reason": st.Reason})
	}
	jsonResponse(w, map[string]any{"run_id": run.ID, "workflow": run.Workflow, "status": run.Status, "created_at": run.CreatedAt, "finished_at": run.FinishedAt, "steps": steps})
}

// redactTaskRun masks secret-shaped text (tokens, keys, Bearer credentials)
// in the agent-reported results and reasons of a run copy before it is
// shown, with the same seam the agent log pane uses. Results are agent
// text and every dashboard reader, and a run-trigger token, can read them.
func redactTaskRun(run *taskworkflow.Run) {
	if run == nil {
		return
	}
	run.Reason = logscrub.RedactPaneTokens(run.Reason)
	for i := range run.Steps {
		st := &run.Steps[i]
		st.Result = logscrub.RedactPaneTokens(st.Result)
		st.Reason = logscrub.RedactPaneTokens(st.Reason)
		for j := range st.Attempts {
			a := &st.Attempts[j]
			a.Result = logscrub.RedactPaneTokens(a.Result)
			a.Reason = logscrub.RedactPaneTokens(a.Reason)
		}
	}
}
