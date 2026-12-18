package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// bulkModelsMaxAgents bounds one request; each applied agent restarts.
	bulkModelsMaxAgents = 500
	// auditActionAgentModelsBulk is the audit action written once per agent
	// changed by a bulk switch, carrying its before and after.
	auditActionAgentModelsBulk = "agent_models_bulk"
	bulkModelsSnapshotMode     = 0o600
)

// bulkModelsSnapshotPath holds the previous assignment of the last bulk
// switch. A var so tests point it at a temp dir.
var bulkModelsSnapshotPath = "/data/bulk-models-last.json"

// bulkModelsBody is the POST /api/config/agents/bulk-models request. Backend
// and Model follow PUT /api/config/agent/{name}/models: empty means
// "unchanged". Undo replaces them with the last switch's previous assignment.
type bulkModelsBody struct {
	Agents  []string `json:"agents"`
	Backend string   `json:"backend"`
	Model   string   `json:"model"`
	DryRun  bool     `json:"dry_run"`
	Undo    bool     `json:"undo"`
}

type bulkAssignment struct {
	Backend string `json:"backend"`
	Model   string `json:"model"`
}

type bulkModelsResult struct {
	Name         string         `json:"name"`
	OK           bool           `json:"ok"`
	Changed      bool           `json:"changed"`
	Error        string         `json:"error,omitempty"`
	Warning      string         `json:"warning,omitempty"`
	RestartError string         `json:"restart_error,omitempty"`
	From         bulkAssignment `json:"from"`
	To           bulkAssignment `json:"to"`
}

// bulkModelsSnapshot is the persisted previous assignment of the last switch.
type bulkModelsSnapshot struct {
	At     time.Time                 `json:"at"`
	Agents map[string]bulkAssignment `json:"agents"`
}

type bulkRowPlan struct {
	result  bulkModelsResult
	prevCfg config.AgentConfig
	newCfg  config.AgentConfig
	update  agentModelsUpdate
}

// bulkModelAvailable reports whether model is offered by backend. A backend
// whose list cannot be enumerated, and the auto sentinels, are not refused:
// the single-agent validators make the same allowance.
func (s *Server) bulkModelAvailable(backend, model string) error {
	if model == "" || ((backend == "copilot" || backend == bobBackendID) && model == "auto") {
		return nil
	}
	known := s.modelIDsForBackend(backend)
	if len(known) == 0 {
		return nil
	}
	canonical, _ := config.CanonicalizeModelForBackend(backend, model)
	for _, id := range known {
		if id == model || id == canonical {
			return nil
		}
	}
	return fmt.Errorf("model %q is not available for backend %q (available: %s)", model, backend, strings.Join(known, ", "))
}

// planBulkRow validates one agent's change through validateModelsBody, the
// same validator PUT /api/config/agent/{name}/models uses, plus a check that
// the resulting model exists on the resulting backend. It changes nothing.
func (s *Server) planBulkRow(name string, body agentModelsBody) bulkRowPlan {
	p := bulkRowPlan{result: bulkModelsResult{Name: name}}
	cfg, ok := s.deps.Config.Agents[name]
	if !ok {
		p.result.Error = "agent not found"
		return p
	}
	u, err := s.validateModelsBody(name, cfg, body)
	p.result.From = bulkAssignment{Backend: u.PrevBackend, Model: u.PrevModel}
	if err != nil {
		p.result.To = p.result.From
		p.result.Error = err.Error()
		return p
	}
	p.result.To = bulkAssignment{Backend: u.EffectiveBackend, Model: u.EffectiveModel}
	if body.Model != "" || u.BackendChanged {
		if err := s.bulkModelAvailable(u.EffectiveBackend, u.EffectiveModel); err != nil {
			p.result.Error = err.Error()
			return p
		}
	}
	p.result.OK = true
	p.result.Warning = u.ModelWarning
	p.result.Changed = p.result.From != p.result.To
	p.prevCfg, p.newCfg, p.update = cfg, u.Cfg, u
	return p
}

// persistAgentModelsOverlay writes the agent's overlay file after a models
// change and raises or clears the save-failed alert.
func (s *Server) persistAgentModelsOverlay(name string, agentCfg config.AgentConfig) {
	if agentsDir := s.deps.Config.Data.AgentsDir; agentsDir != "" {
		if err := config.SaveAgentFile(agentsDir, name, agentCfg); err != nil {
			s.logger.Error("failed to persist agent overlay after model update", "agent", name, "error", err)
			s.AddSystemAlert("agent-field-save-failed", "error",
				"Could not save the model/method choice for "+name+" to its agent overlay — it will revert on the next config load: "+err.Error())
			return
		}
	}
	s.ClearSystemAlert("agent-field-save-failed")
}

// applyAgentModelsToRuntime applies the change to the LIVE launch
// configuration, exactly as handleAgentConfigGeneral and the card dropdowns
// (/api/model, /api/switch) do (#7374). UpdateConfig only refreshes
// agent.Config; a stale ModelOverride left by an earlier /api/model or the
// governor still wins at launch, so "persist, then restart" would respawn on
// the OLD model. Setting the override to the saved value keeps config, status
// and the next launch in agreement. Model, backend and effort are launch-time
// flags, so the change is applied by restarting — once, for however many of
// them moved. restarted is false when nothing launch-relevant changed.
func (s *Server) applyAgentModelsToRuntime(r *http.Request, name string, agentCfg config.AgentConfig, u agentModelsUpdate) (restarted bool, err error) {
	// The backend goes first: SetModelOverride spells the model for the
	// agent's effective backend, so it must already be the new one.
	if u.BackendChanged {
		if err := s.deps.AgentMgr.SetBackendOverride(name, agentCfg.Backend); err != nil {
			s.logger.Warn("failed to apply backend from config endpoint", "agent", name, "error", err)
		}
	}
	if u.ModelChanged {
		if err := s.deps.AgentMgr.SetModelOverride(name, agentCfg.Model); err != nil {
			s.logger.Warn("failed to apply model from config endpoint", "agent", name, "error", err)
		}
	}
	if !u.ModelChanged && !u.BackendChanged && !u.EffortChanged {
		return false, nil
	}
	if err := s.restartForAgentConfigChange(r, name, u.ModelChanged || u.BackendChanged); err != nil {
		// Persisted and applied to the launch configuration, but the running
		// session (if any) is still on the old flags; the caller says so.
		s.logRestartFailure(name, err)
		return false, err
	}
	s.deps.Logger.Info("audit: agent restarted to apply config change", "agent", name,
		"model_changed", u.ModelChanged, "backend_changed", u.BackendChanged, "effort_changed", u.EffortChanged, "trigger", "dashboard-api")
	return true, nil
}

// logRestartFailure logs a failed restart. A busy shared CLI session pool is
// transient capacity pressure, so it logs below Warn and does not feed the
// selfreport unclassified_error_repeated classifier.
func (s *Server) logRestartFailure(name string, err error) {
	if strings.Contains(err.Error(), "shared session pool is busy") {
		s.logger.Info("restart after config-endpoint change deferred: shared session pool busy", "agent", name, "error", err)
		return
	}
	s.logger.Warn("restart after config-endpoint model/backend/effort change failed", "agent", name, "error", err)
}

func loadBulkModelsSnapshot() (bulkModelsSnapshot, bool) {
	var snap bulkModelsSnapshot
	raw, err := os.ReadFile(bulkModelsSnapshotPath)
	if err != nil || json.Unmarshal(raw, &snap) != nil || len(snap.Agents) == 0 {
		return bulkModelsSnapshot{}, false
	}
	return snap, true
}

func saveBulkModelsSnapshot(snap bulkModelsSnapshot) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(bulkModelsSnapshotPath), 0o755); err != nil {
		return err
	}
	tmp := bulkModelsSnapshotPath + ".tmp"
	if err := os.WriteFile(tmp, raw, bulkModelsSnapshotMode); err != nil {
		return err
	}
	return os.Rename(tmp, bulkModelsSnapshotPath)
}

// handleBulkModelsLast serves the last bulk switch's previous assignment so
// the dashboard can offer "Undo last switch".
func (s *Server) handleBulkModelsLast(w http.ResponseWriter, r *http.Request) {
	snap, ok := loadBulkModelsSnapshot()
	if !ok {
		jsonResponse(w, map[string]any{"available": false})
		return
	}
	jsonResponse(w, map[string]any{"available": true, "at": snap.At, "agents": snap.Agents})
}

// handleAgentConfigBulkModels switches the backend and/or model of many
// agents at once. Each agent goes through the single-agent validators; the
// config is persisted once for all valid agents, and a failed agent never
// blocks the others.
func (s *Server) handleAgentConfigBulkModels(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body bulkModelsBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	type target struct {
		name string
		body agentModelsBody
	}
	var targets []target
	if body.Undo {
		snap, ok := loadBulkModelsSnapshot()
		if !ok {
			jsonError(w, "no previous bulk switch to undo", http.StatusNotFound)
			return
		}
		names := make([]string, 0, len(snap.Agents))
		for n := range snap.Agents {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			targets = append(targets, target{n, agentModelsBody{Backend: snap.Agents[n].Backend, Model: snap.Agents[n].Model}})
		}
	} else {
		if body.Backend == "" && body.Model == "" {
			jsonError(w, "backend or model required", http.StatusBadRequest)
			return
		}
		seen := map[string]bool{}
		for _, n := range body.Agents {
			if n != "" && !seen[n] {
				seen[n] = true
				targets = append(targets, target{n, agentModelsBody{Backend: body.Backend, Model: body.Model}})
			}
		}
	}
	if len(targets) == 0 {
		jsonError(w, "agents required", http.StatusBadRequest)
		return
	}
	if len(targets) > bulkModelsMaxAgents {
		jsonError(w, fmt.Sprintf("at most %d agents per request", bulkModelsMaxAgents), http.StatusBadRequest)
		return
	}

	// Held from validation through the save, like the single endpoint.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	plans := make([]bulkRowPlan, len(targets))
	var apply []int
	for i, t := range targets {
		plans[i] = s.planBulkRow(t.name, t.body)
		if plans[i].result.OK && plans[i].result.Changed {
			apply = append(apply, i)
		}
	}

	resp := map[string]any{"dry_run": body.DryRun, "undo": body.Undo}
	if !body.DryRun && len(apply) > 0 {
		for _, i := range apply {
			s.deps.Config.Agents[plans[i].result.Name] = plans[i].newCfg
		}
		if status, err := s.saveConfigStrict(); err != nil {
			for _, i := range apply {
				s.deps.Config.Agents[plans[i].result.Name] = plans[i].prevCfg
			}
			s.logger.Error("failed to persist config after bulk model update", "error", err)
			jsonError(w, "bulk model/backend switch not saved: "+err.Error(), status)
			return
		}
		snap := bulkModelsSnapshot{At: time.Now().UTC(), Agents: map[string]bulkAssignment{}}
		for _, i := range apply {
			p := &plans[i]
			name := p.result.Name
			s.persistAgentModelsOverlay(name, p.newCfg)
			if err := s.updateAgentProcessConfig(name, p.newCfg); err != nil {
				s.logger.Warn("failed to sync agent config to process", "agent", name, "error", err)
			}
			s.auditFromRequest(r, auditActionAgentModelsBulk, auditDetail(
				"before_backend", p.result.From.Backend, "before_model", p.result.From.Model,
				"after_backend", p.result.To.Backend, "after_model", p.result.To.Model), name)
			s.noteModelIDNormalization(name, p.update.ModelWarning)
			if _, err := s.applyAgentModelsToRuntime(r, name, p.newCfg, p.update); err != nil {
				p.result.RestartError = err.Error()
			}
			snap.Agents[name] = p.result.From
		}
		// After every row is applied, so a replica's own row cannot land on
		// top of what its base propagates.
		for _, i := range apply {
			s.propagateModelsUpdate(plans[i].result.Name, plans[i].newCfg, plans[i].update)
		}
		if err := saveBulkModelsSnapshot(snap); err != nil {
			s.logger.Warn("failed to persist bulk switch undo snapshot", "error", err)
			resp["snapshot_error"] = err.Error()
		}
		resp["minStatusSeq"] = s.refreshAndPersistSeq()
	}

	results := make([]bulkModelsResult, len(plans))
	failed := 0
	for i := range plans {
		results[i] = plans[i].result
		if !results[i].OK {
			failed++
		}
	}
	resp["results"] = results
	resp["ok"] = failed == 0
	resp["failed"] = failed
	resp["applied"] = len(apply)
	if body.DryRun {
		resp["applied"] = 0
	}
	jsonResponse(w, resp)
}
