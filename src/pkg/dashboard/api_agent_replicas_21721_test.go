package dashboard

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
)

// restartRecorder reports every instantiated agent as running (unless listed in
// stopped) and records restarts instead of launching sessions.
type restartRecorder struct {
	crux.Runtime
	stopped   map[string]bool
	restarted []string
}

func (r *restartRecorder) GetStatus(name string) (*crux.Process, error) {
	proc, err := r.Runtime.GetStatus(name)
	if err != nil || proc == nil {
		return proc, err
	}
	cp := *proc
	cp.Paused = false
	cp.State = crux.StateRunning
	if r.stopped[name] {
		cp.State = crux.StateStopped
	}
	return &cp, nil
}

func (r *restartRecorder) Restart(_ context.Context, name string) error {
	r.restarted = append(r.restarted, name)
	return nil
}

func replicaServer(t *testing.T) (*Server, *Dependencies, *restartRecorder) {
	t.Helper()
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	scanner := deps.Config.Agents["scanner"]
	scanner.Replicas = 3
	deps.Config.Agents["scanner"] = scanner
	if err := deps.Config.ExpandAgentReplicas(); err != nil {
		t.Fatalf("expand replicas: %v", err)
	}
	deps.AgentMgr.ReconcileAgents(deps.Config.EnabledAgents())
	rec := &restartRecorder{Runtime: deps.AgentMgr, stopped: map[string]bool{}}
	deps.AgentMgr = rec
	return s, deps, rec
}

func TestHandleModelSet_AppliesToReplicas(t *testing.T) {
	s, deps, mgr := replicaServer(t)
	// A stale override on a replica must not keep it on the old model.
	if err := mgr.SetModelOverride("scanner-2", "sonnet"); err != nil {
		t.Fatalf("seed override: %v", err)
	}
	if rec := doPost(s, "/api/model/scanner/opus", nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"scanner-2", "scanner-3"} {
		if got := deps.Config.Agents[name].Model; got != "opus" {
			t.Errorf("%s config model = %q, want opus", name, got)
		}
		proc, err := mgr.GetStatus(name)
		if err != nil {
			t.Fatalf("%s status: %v", name, err)
		}
		if proc.ModelOverride != "opus" {
			t.Errorf("%s model override = %q, want opus", name, proc.ModelOverride)
		}
		if !slices.Contains(mgr.restarted, name) {
			t.Errorf("%s not restarted; restarted = %v", name, mgr.restarted)
		}
	}
}

func TestHandleEffortSet_AppliesToReplicas(t *testing.T) {
	s, deps, mgr := replicaServer(t)
	mgr.stopped["scanner-3"] = true
	if rec := doPost(s, "/api/effort/scanner/high", nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"scanner-2", "scanner-3"} {
		if got := deps.Config.Agents[name].ReasoningEffort; got != "high" {
			t.Errorf("%s effort = %q, want high", name, got)
		}
	}
	if !slices.Contains(mgr.restarted, "scanner-2") {
		t.Errorf("scanner-2 not restarted; restarted = %v", mgr.restarted)
	}
	if slices.Contains(mgr.restarted, "scanner-3") {
		t.Errorf("stopped scanner-3 must not be woken; restarted = %v", mgr.restarted)
	}
}

func TestHandleModelAndEffortSet_RefuseReplica(t *testing.T) {
	s, deps, mgr := replicaServer(t)
	for _, path := range []string{"/api/model/scanner-2/opus", "/api/effort/scanner-2/high"} {
		rec := doPost(s, path, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (%s)", path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "base agent scanner") {
			t.Errorf("%s: body does not name the base agent: %s", path, rec.Body.String())
		}
	}
	if got := deps.Config.Agents["scanner"]; got.Model != "sonnet" || got.ReasoningEffort != "" {
		t.Errorf("base changed by a refused request: model=%q effort=%q", got.Model, got.ReasoningEffort)
	}
	if len(mgr.restarted) != 0 {
		t.Errorf("refused request restarted %v", mgr.restarted)
	}
}

func TestHandleModelSet_KeepsReplicaPin(t *testing.T) {
	s, _, mgr := replicaServer(t)
	if err := mgr.PinModel("scanner-2", "sonnet"); err != nil {
		t.Fatalf("seed pin: %v", err)
	}
	if rec := doPost(s, "/api/model/scanner/opus", nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	pinned, err := mgr.GetStatus("scanner-2")
	if err != nil {
		t.Fatalf("scanner-2 status: %v", err)
	}
	if pinned.PinnedModel != "sonnet" || pinned.ModelOverride != "sonnet" {
		t.Errorf("scanner-2 pin = %q override = %q, want sonnet for both", pinned.PinnedModel, pinned.ModelOverride)
	}
	if slices.Contains(mgr.restarted, "scanner-2") {
		t.Errorf("pinned scanner-2 restarted; restarted = %v", mgr.restarted)
	}
	other, err := mgr.GetStatus("scanner-3")
	if err != nil {
		t.Fatalf("scanner-3 status: %v", err)
	}
	if other.ModelOverride != "opus" || !slices.Contains(mgr.restarted, "scanner-3") {
		t.Errorf("unpinned scanner-3 override = %q, restarted = %v", other.ModelOverride, mgr.restarted)
	}
}
