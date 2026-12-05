package dashboard

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// refuseReplicaTarget answers 400 when name is a derived agent (a replica or a
// review head) and reports whether it did. A derived agent is rebuilt from its
// base on every expansion, and SaveAgentFile routes a replica's overlay to the
// base, so a change aimed at one would not stay on it (#21721).
func (s *Server) refuseReplicaTarget(w http.ResponseWriter, name, field string) bool {
	ac, ok := s.configuredAgent(name)
	if !ok || ac.ReplicaOf == "" {
		return false
	}
	kind := "a replica"
	if ac.ReviewHead != "" {
		kind = "a review head"
	}
	jsonError(w, fmt.Sprintf("%s is %s of %s; change the %s on the base agent %s", name, kind, ac.ReplicaOf, field, ac.ReplicaOf), http.StatusBadRequest)
	return true
}

// propagateModelsUpdate carries a models-endpoint change of base's model or
// reasoning effort to its replicas.
func (s *Server) propagateModelsUpdate(base string, baseCfg config.AgentConfig, u agentModelsUpdate) {
	if !u.ModelChanged && !u.EffortChanged {
		return
	}
	model := ""
	if u.ModelChanged {
		model = baseCfg.Model
	}
	s.propagateToReplicas(base, model)
}

// propagateToReplicas re-derives base's replicas and review heads after a model
// or effort change was saved on base, and restarts the ones holding a session.
// model is the new model, or "" when only the effort changed.
//
// An unpinned replica also gets the runtime model override base gets: an older
// override on it would otherwise win at launch. The override carries no record
// of who set it, so only a model pin marks a replica's model as its own: a
// pinned replica keeps its pin and override, and a model change alone does not
// restart it. Review heads keep the model review_heads declares, so one is
// restarted only when the expansion changed its launch settings. Paused and
// stopped agents are never woken.
func (s *Server) propagateToReplicas(base, model string) {
	cfg := s.deps.Config
	baseCfg, ok := cfg.Agents[base]
	if !ok {
		return
	}
	expands := baseCfg.Replicas > 1 || len(baseCfg.ReviewHeads) > 0
	prevDerived := map[string]bool{}
	prevPaused := map[string]bool{}
	prevLaunch := map[string]string{}
	prevEffort := map[string]string{}
	launchSettings := func(name string) string {
		ac := cfg.Agents[name]
		return fmt.Sprintf("%q %q %d %d", ac.Model, ac.ReasoningEffort, ac.MaxContextTokens, ac.AutoCompactWindowTokens)
	}
	for name, ac := range cfg.Agents {
		if ac.ReplicaOf == "" {
			continue
		}
		// Expansion rebuilds every base's derived agents, not only this one's.
		prevPaused[name] = ac.Paused
		if ac.ReplicaOf != base {
			continue
		}
		prevDerived[name] = true
		prevLaunch[name] = launchSettings(name)
		prevEffort[name] = ac.ReasoningEffort
	}
	if !expands && len(prevDerived) == 0 {
		return
	}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		s.logger.Error("failed to apply change to replicas", "agent", base, "error", err)
		return
	}

	var derived []string
	for name, ac := range cfg.Agents {
		if ac.ReplicaOf == "" {
			continue
		}
		// A replica's pause is its own; expansion copies the base's.
		if paused, ok := prevPaused[name]; ok {
			ac.Paused = paused
			cfg.Agents[name] = ac
		}
		if ac.ReplicaOf == base {
			derived = append(derived, name)
		}
	}
	sort.Strings(derived)
	if s.deps.Governor != nil {
		s.deps.Governor.UpdateAgents(cfg.EnabledAgents())
	}

	for _, name := range derived {
		proc := s.runningAgentProcess(name)
		if proc == nil {
			continue
		}
		ac := cfg.Agents[name]
		if err := s.updateAgentProcessConfig(name, ac); err != nil {
			s.logger.Warn("failed to sync agent config to process", "agent", name, "error", err)
		}
		if ac.ReviewHead != "" {
			if prevLaunch[name] == launchSettings(name) {
				continue
			}
		} else if model != "" && !s.applyBaseModel(proc, name, base, model) && prevEffort[name] == ac.ReasoningEffort {
			continue
		}
		if agentHoldsNoSession(proc) {
			continue
		}
		if err := s.deps.AgentMgr.Restart(s.deps.Ctx, name); err != nil {
			s.logger.Warn("restart after base agent change failed", "agent", name, "base", base, "error", err)
		}
	}
}

// applyBaseModel applies the base agent's new model to one replica unless the
// replica pins its own. It reports whether the model was applied.
func (s *Server) applyBaseModel(proc *crux.Process, name, base, model string) bool {
	if proc.PinnedModel != "" {
		s.logger.Info("replica keeps its pinned model", "agent", name, "base", base, "pinned_model", proc.PinnedModel)
		return false
	}
	return s.setReplicaModel(name, model)
}

// setReplicaModel applies the base agent's new model to one replica, spelled
// and validated for the replica's own effective backend (which a runtime
// backend override can make differ from the base's). It reports whether the
// model was applied.
func (s *Server) setReplicaModel(name, model string) bool {
	backend, _ := s.agentEffectiveBackendAndModel(name)
	model, warning := canonicalizeModelForBackend(name, backend, model)
	if err := s.validateModelForAgent(name, model); err != nil {
		s.logger.Warn("base agent model not applied to replica", "agent", name, "error", err)
		return false
	}
	if err := s.deps.AgentMgr.SetModelOverride(name, model); err != nil {
		s.logger.Warn("failed to apply base agent model to replica", "agent", name, "error", err)
		return false
	}
	s.noteModelIDNormalization(name, warning)
	return true
}
