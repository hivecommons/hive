package dashboard

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// validateDefinitionCadences checks the cadences an agent definition declares
// before anything is written (hivecommons/hive#20599). Each must name a
// configured governor mode and be a valid schedule; an interval must be a
// positive duration, "continuous", or a pause spelling. Values keep the form
// the definition wrote them in.
func validateDefinitionCadences(gov *config.GovernorConfig, cadences map[string]config.Cadence) error {
	for _, modeName := range slices.Sorted(maps.Keys(cadences)) {
		cadence := cadences[modeName]
		if _, ok := gov.Modes[modeName]; !ok {
			return fmt.Errorf("invalid cadences: unknown governor mode %q", modeName)
		}
		if err := cadence.Validate(); err != nil {
			return fmt.Errorf("invalid cadence for %s: %w", modeName, err)
		}
		if cadence.Mode() != config.CadenceModeInterval || cadence.IsPaused() {
			continue
		}
		if d, err := time.ParseDuration(cadence.Interval()); err != nil || d <= 0 {
			return fmt.Errorf("invalid cadence for %s: %q is not a positive duration, \"continuous\" or \"pause\"", modeName, cadence.Interval())
		}
	}
	return nil
}

// saveDefinedAgentWithCadences adds a new definition-created agent and its
// cadences to the live config and saves both in one config save, so every
// config layer that carries the agent also carries its schedules. The caller
// writes the agent's overlay file only after this succeeds: a restart between
// the two then loads the agent from the config with its cadences, never from
// a lone overlay file without them.
//
// Each cadence is claimed as operator-owned, as a dashboard cadence edit is,
// so the pack apply on every boot does not reset it. Operator-owned cadences
// an earlier agent of the same name left in other modes are dropped, so a
// re-import runs on the new definition's schedule only.
//
// On success it returns an undo for the caller to run if a later step fails;
// the undo reports a failed re-save. On failure it has already undone its
// changes. Callers hold agentConfigMu.
func (s *Server) saveDefinedAgentWithCadences(name string, agentCfg config.AgentConfig, cadences map[string]config.Cadence) (func() error, int, error) {
	cfg := s.deps.Config
	gov := &cfg.Governor
	prevRemoved := slices.Clone(cfg.RemovedAgents)
	prevOwners := cloneCadenceOwners(gov.CadenceOwners)
	prevModes := make(map[string]config.ModeConfig, len(gov.Modes))
	for modeName, mode := range gov.Modes {
		_, declared := cadences[modeName]
		stale := !declared && gov.CadenceIsOperatorOwned(modeName, name)
		if !declared && !stale {
			continue
		}
		// A fresh Cadences map per mode, so restoring prevModes undoes it.
		prevModes[modeName] = mode
		next := make(map[string]config.Cadence, len(mode.Cadences)+1)
		maps.Copy(next, mode.Cadences)
		if stale {
			delete(next, name)
			gov.ReleaseCadenceOwnership(modeName, name)
		} else {
			next[name] = cadences[modeName]
			mode.ReleaseCompiledCadence(name)
			gov.ClaimCadenceOwnership(modeName, name)
		}
		mode.Cadences = next
		gov.Modes[modeName] = mode
	}
	cfg.ClearAgentRemoved(name)
	cfg.Agents[name] = agentCfg
	cfg.ApplyAgentDefaults(name)

	undo := func() error {
		delete(cfg.Agents, name)
		cfg.RemovedAgents = prevRemoved
		maps.Copy(gov.Modes, prevModes)
		gov.CadenceOwners = prevOwners
		// A failed save can still have written some layers, so save the
		// restored config over them.
		if _, err := s.saveConfigStrict(); err != nil {
			s.logger.Error("failed to save config after undoing an agent import", "agent", name, "error", err)
			if s.deps.Governor != nil {
				s.deps.Governor.UpdateConfig(cfg.Governor)
			}
			return fmt.Errorf("the saved config may still list agent %s: %w", name, err)
		}
		return nil
	}
	if status, err := s.saveConfigStrict(); err != nil {
		s.logger.Error("failed to save imported agent cadences", "agent", name, "error", err)
		// The undo's own save is expected to fail the same way; the first
		// error is the one to report.
		_ = undo()
		return nil, status, fmt.Errorf("cadences not saved: %w", err)
	}
	return undo, http.StatusOK, nil
}
