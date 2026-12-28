package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/watchdog"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

func (s *Server) handlePacksList(w http.ResponseWriter, r *http.Request) {
	packs := config.ACMMPacks()

	currentLevel := s.detectCurrentLevel()

	type packSummary struct {
		Level       int                 `json:"level"`
		Name        string              `json:"name"`
		Description string              `json:"description"`
		AgentCount  int                 `json:"agentCount"`
		Governor    config.PackGovernor `json:"governor"`
		Current     bool                `json:"current"`
		Agents      []config.PackAgent  `json:"agents"`
	}

	result := make([]packSummary, 0, len(packs))
	for _, p := range packs {
		result = append(result, packSummary{
			Level:       p.Level,
			Name:        p.Name,
			Description: p.Description,
			AgentCount:  len(p.Agents),
			Governor:    p.Governor,
			Current:     p.Level == currentLevel,
			Agents:      p.Agents,
		})
	}
	jsonResponse(w, result)
}

// ApplyPackResult holds the outcome of applying an ACMM pack.
type ApplyPackResult struct {
	Name    string   `json:"name"`
	Created []string `json:"created"`
	Updated []string `json:"updated"`
	Skipped []string `json:"skipped"`
	// Preserved lists agents whose hand-set backend (no owner stamp, differing
	// from the pack default) was kept and stamped operator-owned (#13221).
	// Preserved agents are also counted in Skipped.
	Preserved       []string         `json:"preserved,omitempty"`
	Paused          []string         `json:"paused"`
	Resumed         []string         `json:"resumed"`
	GovernorChanges *GovernorChanges `json:"governor_changes,omitempty"`
	// Tombstoned lists pack agents deliberately deleted by the operator and
	// therefore NOT re-created. Surfaced so an under-full roster reads as an
	// honored choice rather than an apply that quietly dropped agents.
	Tombstoned []string `json:"tombstoned,omitempty"`
}

type levelChangeRepoAutoMerge struct {
	Repo      string `json:"repo"`
	AutoMerge bool   `json:"auto_merge"`
}

// GovernorChanges reports the governor settings a pack apply actually changed.
// It captures old values before reconciliation, because a running governor can
// retain its current ticker until the hive restarts.
type GovernorChanges struct {
	EvalIntervalS *GovernorIntervalChange `json:"eval_interval_s,omitempty"`
	Cadences      []GovernorCadenceChange `json:"cadences,omitempty"`
}

type GovernorIntervalChange struct {
	From int `json:"from"`
	To   int `json:"to"`
}

type GovernorCadenceChange struct {
	Mode  string `json:"mode"`
	Agent string `json:"agent"`
	From  string `json:"from"`
	To    string `json:"to"`
}

func (g *GovernorChanges) empty() bool {
	return g == nil || (g.EvalIntervalS == nil && len(g.Cadences) == 0)
}

// ApplyPack applies the ACMM pack for the given level. It creates agents,
// sets governor config (eval interval, cadences, thresholds, stale timeouts),
// syncs agent visibility, and persists state. Callable from both the HTTP
// handler and the startup bootstrap path.
// ApplyPack reconciles the roster and (on first apply / expansion) the governor
// config for a level. It preserves operator governor customizations on a pure
// merge — see ApplyPackForce for the explicit-level-change variant that must
// re-derive the cadences from the new pack.
func (s *Server) ApplyPack(level int) (*ApplyPackResult, error) {
	return s.applyPack(level, false)
}

// ApplyPackForce is ApplyPack for an EXPLICIT operator level change / pack
// apply: it re-derives the governor mode cadences and thresholds from the target
// pack even when the roster does not grow. Without this, switching to a level
// whose pack has different cadences for already-existing agents kept the OLD
// level's cadences — including a carried-over SURGE=pause — leaving agents_due
// empty and nothing kicked (the bug behind "switching ACMM level makes the hive
// stop creating anything"). Startup uses ApplyPack (preserve customizations);
// the /api/packs level-change and apply handlers use this.
func (s *Server) ApplyPackForce(level int) (*ApplyPackResult, error) {
	return s.applyPack(level, true)
}

func (s *Server) applyPack(level int, forceGovernor bool) (*ApplyPackResult, error) {
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		return nil, err
	}

	agentsDir := s.deps.Config.Data.AgentsDir
	if agentsDir == "" {
		return nil, fmt.Errorf("agents_dir not configured")
	}
	s.deps.AgentMgr.SetACMMLevel(level)
	removedByGate := s.removeAgentsUnavailableAtLevel(level, agentsDir)

	var created []string
	var skipped []string

	var updated []string
	var preserved []string
	// Collect per-agent create failures instead of aborting the whole apply on
	// the first one. Aborting mid-loop leaves a partially reconciled roster
	// (some of the level's agents added, the rest missing) that no longer
	// matches acmm_level — the exact "level says N, roster says fewer" drift we
	// are fixing. We reconcile every agent we can, then surface a combined
	// error so the caller does NOT record the level as cleanly applied.
	var createErrs []string
	// tombstoned collects pack agents skipped because the operator deleted
	// them. Reported back so the caller (and the apply-pack response) can say
	// so out loud instead of silently under-delivering the level's roster.
	var tombstoned []string
	// readded collects config-existing ENABLED agents that were missing from
	// the manager's process table and were re-registered. A repair, not a
	// creation — it never feeds `created` or isFirstApplyOrExpansion (#5632).
	var readded []string
	// gatewayModelFilled collects existing gateway-routed agents this apply
	// gave a model they had none of; see resumeGatewayModelCrashLoops.
	var gatewayModelFilled []string
	// Read once, before this apply creates or moves anything, so every pack
	// agent judges the hive's gateway on the same pre-apply roster rather
	// than on agents this apply already moved.
	hiveBackends := s.hiveAgentBackends()
	roster := make(map[string]bool, len(pack.Agents))
	for _, pa := range pack.Agents {
		roster[strings.ToLower(pa.Name)] = true
	}
	for _, pa := range pack.Agents {
		// A deliberately deleted agent is NOT re-created, at any level. The
		// pack listing it is exactly why deletion did not stick: ApplyPack
		// runs on every restart, so the pack re-added `brainstorm`/`guide` to
		// a hive whose operator had removed them, four times over.
		if s.deps.Config.IsAgentRemoved(pa.Name) {
			tombstoned = append(tombstoned, pa.Name)
			continue
		}
		if err := config.ValidateAgentNameNotReserved(pa.Name); err != nil {
			s.logger.Error("skipping pack agent with a reserved name", "agent", pa.Name, "error", err)
			continue
		}
		hiveGateway := s.hiveGatewayBackend(hiveBackends, pa.Name, roster)
		if existing, exists := s.deps.Config.Agents[pa.Name]; exists {
			changed := false
			// stamped records an ownership-only change that must be persisted
			// but is not a value update (so it never feeds `updated`).
			stamped := false

			// Pack-behavior fields define what an agent DOES at a given ACMM
			// level (which kick template it runs, its issue/PR mode, which model,
			// its role/description). These MUST be reconciled to the current pack
			// on every level change — otherwise a value written by a PREVIOUS
			// level's pack is indistinguishable from a user override and sticks
			// forever, so the agent keeps behaving at its old level. That is the
			// exact drift observed in the field: hives that climbed levels kept
			// scanner/ci-maintainer/quality on their lower-level advisory
			// templates and models even though acmm_level had moved up. Reconcile
			// these replace-on-diff (kick_template and mode already did; model,
			// description, role, bead_role, display_name did NOT — that gap is the
			// bug).
			//
			// Model/Backend are the exception: an operator sets them from the
			// Governor grid, so they carry an ownership marker and are reconciled
			// only while still pack-owned (see below). The in-memory
			// ModelOverride/BackendOverride on the agent process are NOT a
			// durable home for that choice — they are replayed from
			// /data/hive-state.json, while hive.yaml (which this writes) is what
			// the pack re-reads on the next restart.
			if pa.KickTemplate != "" && existing.KickTemplate != pa.KickTemplate {
				existing.KickTemplate = pa.KickTemplate
				changed = true
			}
			// An explicit level change (forceGovernor) hands mode back to the
			// pack, since mode is most of what a level means; a same-level
			// restart leaves an operator-owned mode alone.
			if forceGovernor && existing.ModeIsOperatorOwned() {
				existing.ModeOwner = config.FieldOwnerPack
				changed = true
			}
			if pa.Mode != "" && existing.Mode != pa.Mode && !existing.ModeIsOperatorOwned() {
				existing.Mode = pa.Mode
				existing.ModeOwner = config.FieldOwnerPack
				changed = true
			}
			// Model is reconciled to the pack ONLY while the pack still owns
			// it. Once an operator picks a model in the Governor grid the
			// field becomes operator-owned and the pack must leave it alone:
			// ApplyPack runs on every restart ("merging pack updates"), so an
			// unconditional replace-on-diff here silently reverted the
			// operator's choice on the next pod restart — repeatedly, which is
			// exactly the reported "they always come back".
			// A pack model names a model of the pack's backend; when the
			// spoke's backends list replaced that backend (#11310) the model is
			// not seeded, so the replacement backend launches its own default.
			// The same holds when the agent itself was moved onto a model
			// gateway (#9945): the pack's copilot id `claude-sonnet-4-6` was
			// re-seeded on every restart onto a `litellm` agent, outranked the
			// gateway's default_model, and 403'd as a model the team is not
			// entitled to — and deleting the `model:` line by hand did not
			// stick. A pack-owned model is cleared there instead, so the
			// gateway default applies.
			packBackend, backendReplaced := s.packAgentBackend(pa)
			// A pack agent whose backend the pack still owns follows the
			// hive's gateway (#14678): from the CLI the pack gave it, and
			// again from a gateway an earlier apply moved it onto when the
			// operator later moves the hive to another. Only a backend the
			// pack itself wrote moves — never an operator's pick, nor a
			// legacy unowned one.
			gw := gatewayPlacement(packBackend, backendReplaced, hiveGateway)
			if gw != "" && existing.BackendIsPackOwned() && !strings.EqualFold(existing.Backend, gw) {
				s.logger.Info("moving pack-owned agent onto the hive's inference gateway",
					"agent", pa.Name, "backend", existing.Backend, "gateway", gw)
				existing.Backend = gw
				if !existing.ModelIsOperatorOwned() {
					existing.Model = s.hiveGatewayModel(hiveBackends, pa.Name, gw)
					existing.ModelOwner = config.FieldOwnerPack
				}
				changed = true
			}
			onForeignGateway := s.agentOnForeignGatewayBackend(existing.Backend, packBackend)
			packModel := pa.Model
			// A hand-set backend other than the pack's (an operator-owned
			// CLI such as codex, #13288) does not understand the pack's model
			// id either. Only operator-owned backends qualify: a pack-owned
			// backend that merely differs still takes the pack model.
			onOtherBackend := existing.Backend != "" && existing.BackendIsOperatorOwned() &&
				!strings.EqualFold(existing.Backend, packBackend)
			if backendReplaced || onForeignGateway || onOtherBackend {
				packModel = ""
			}
			if packModel != "" && existing.Model != packModel && !existing.ModelIsOperatorOwned() {
				existing.Model = packModel
				existing.ModelOwner = config.FieldOwnerPack
				changed = true
			}
			// With no gateway default_model the agent takes the model the
			// operator's agents run there instead (hiveGatewayModel), so an
			// agent an earlier apply left with none is repaired too.
			// Retain a pack-placed gateway's model only when neither an
			// operator model nor a gateway default is available. Operator-placed
			// gateways must not retain an incompatible pack CLI model.
			if onForeignGateway && !existing.ModelIsOperatorOwned() {
				gwModel := s.hiveGatewayModel(hiveBackends, pa.Name, existing.Backend)
				retainGatewayModel := gwModel == "" && existing.BackendIsPackOwned() &&
					s.deps.Config.Governor.DefaultInferenceModel(existing.Backend) == ""
				if !retainGatewayModel && existing.Model != gwModel {
					s.logger.Info("setting pack model on gateway-routed agent to the gateway's model",
						"agent", pa.Name, "backend", existing.Backend, "old_model", existing.Model, "gateway_model", gwModel, "pack_backend", packBackend)
					if existing.Model == "" {
						gatewayModelFilled = append(gatewayModelFilled, pa.Name)
					}
					existing.Model = gwModel
					existing.ModelOwner = config.FieldOwnerPack
					changed = true
				}
			}
			if pa.Description != "" && existing.Description != pa.Description {
				existing.Description = pa.Description
				changed = true
			}
			if pa.Role != "" && existing.Role != pa.Role {
				existing.Role = pa.Role
				changed = true
			}
			if pa.BeadRole != "" && existing.BeadRole != pa.BeadRole {
				existing.BeadRole = pa.BeadRole
				changed = true
			}
			if pa.DisplayName != "" && existing.DisplayName != pa.DisplayName {
				existing.DisplayName = pa.DisplayName
				changed = true
			}

			// Converse is fill-if-UNSET, never replace-on-diff. It is an
			// orthogonal operator choice, not a pack-seeded tier (#7503), so
			// the pack may introduce it on an agent that has never had a
			// value — a hive that hand-created `reviewer` before it joined
			// the L5/L6 roster — but an explicit `converse: false` is a
			// revocation the pack must respect, and ApplyPack runs on every
			// restart. Pointer-nil is the only "no value yet".
			if existing.Converse == nil && pa.Converse != nil {
				converse := *pa.Converse
				existing.Converse = &converse
				changed = true
			}

			// on_demand is a pack-behavior field like kick_template: it says
			// whether the agent wakes on the governor's cadence at all. It was
			// missing from this list, so a flag written by a PREVIOUS pack
			// definition stuck forever — hives whose L5/L6 pack once shipped
			// an on-demand reviewer kept it on-demand after the pack moved to
			// the cadenced design (#8023): the new kick_template landed, and
			// nothing ever kicked it. Reconciled while pack-owned; an operator
			// who toggled it in the settings dialog (#7446) owns it from then.
			prevOnDemand := existing.OnDemand
			if existing.OnDemand != pa.OnDemand && !existing.OnDemandIsOperatorOwned() {
				existing.OnDemand = pa.OnDemand
				existing.OnDemandOwner = config.FieldOwnerPack
				changed = true
			}

			// Backend is fill-if-empty: it never varies by level (always the same
			// per agent across all packs), and users legitimately pin it, so the
			// pack must not stomp a user's choice. The spoke's backends
			// allow/deny list (#11310) replaces a denied pack backend and moves
			// any agent — stamped pack-owned or unstamped (hand-set) — off a
			// backend that has since been denied; an unstamped allowed backend
			// that differs from the pack is kept and stamped operator (#13221).
			//
			// moveToPackBackend is the shared fill/deny path: put the agent on
			// the pack backend as pack-owned and drop a non-operator model so
			// the new backend uses its own default (unless the caller says the
			// pack model still applies, i.e. the pack backend itself was kept).
			moveToPackBackend := func(clearModel bool) {
				existing.Backend = packBackend
				existing.BackendOwner = config.FieldOwnerPack
				if clearModel && !existing.ModelIsOperatorOwned() {
					existing.Model = ""
				}
				changed = true
			}
			if existing.Backend == "" && packBackend != "" && !existing.BackendIsOperatorOwned() {
				moveToPackBackend(backendReplaced)
			} else if existing.Backend != "" && existing.BackendOwner != "" && !existing.BackendIsOperatorOwned() && !s.deps.Config.BackendAllowed(existing.Backend) {
				s.logger.Info("moving pack-owned agent off backend denied by spoke backends config", "agent", pa.Name, "backend", existing.Backend, "replacement", packBackend)
				moveToPackBackend(true)
			} else if existing.Backend != "" && existing.BackendOwner == "" {
				// A backend with no owner stamp predates ownership tracking or
				// was written by hand in hive.yaml. A denied one is moved to the
				// pack backend like a pack-owned one, so the spoke-wide deny
				// (#11310) holds. An allowed one matching the pack default (or
				// the pack's own raw value) is adopted as pack-owned; an allowed
				// differing one is an operator choice and is stamped so it stays
				// put (#13221).
				switch {
				case !s.deps.Config.BackendAllowed(existing.Backend):
					s.logger.Warn("moving hand-set agent backend off backend denied by spoke backends config",
						"agent", pa.Name, "backend", existing.Backend, "replacement", packBackend)
					moveToPackBackend(true)
				case strings.EqualFold(existing.Backend, packBackend) || strings.EqualFold(existing.Backend, pa.Backend):
					existing.BackendOwner = config.FieldOwnerPack
				default:
					existing.BackendOwner = config.FieldOwnerOperator
					preserved = append(preserved, pa.Name)
					s.logger.Info("keeping hand-set agent backend that differs from the ACMM pack default",
						"agent", pa.Name, "backend", existing.Backend, "pack_backend", packBackend)
				}
				stamped = true
			}

			// Respect user's enabled: false — don't override it.
			if changed || stamped {
				// Any backend move above must not leave a launch_cmd that
				// launches the previous CLI behind.
				if changed {
					s.reconcileLaunchCmdForBackend(pa.Name, &existing)
				}
				s.deps.Config.Agents[pa.Name] = existing
				_ = s.deps.AgentMgr.UpdateConfig(pa.Name, existing)
				if agentsDir != "" {
					alertID := "pack-agent-overlay-save-failed-" + pa.Name
					if err := config.SaveAgentFile(agentsDir, pa.Name, existing); err != nil {
						s.logger.Error("failed to persist reconciled pack fields to agent overlay", "agent", pa.Name, "error", err)
						s.AddSystemAlert(alertID, "error",
							"Could not save the reconciled ACMM pack fields for "+pa.Name+" to its agent overlay — it will revert on the next config load: "+err.Error())
						createErrs = append(createErrs, fmt.Sprintf("%s: %v", pa.Name, err))
					} else {
						s.ClearSystemAlert(alertID)
					}
				}
				if changed {
					updated = append(updated, pa.Name)
				}
				// A flag flip is a statement about whether a process should
				// EXIST (#7446): leaving on-demand starts the agent — nothing
				// else will, it was skipped at launch for being on-demand —
				// and becoming on-demand stops the one the governor will
				// never kick again.
				switch onDemandTransition(prevOnDemand, existing.OnDemand, existing.Enabled) {
				case onDemandStart:
					if err := s.deps.AgentMgr.Start(s.deps.Ctx, pa.Name); err != nil {
						s.logger.Warn("could not start agent after pack took it off on-demand", "agent", pa.Name, "error", err)
					} else {
						s.logger.Info("started agent after pack took it off on-demand", "agent", pa.Name)
					}
				case onDemandStop:
					if err := s.deps.AgentMgr.Stop(pa.Name); err != nil {
						s.logger.Warn("could not stop agent after pack made it on-demand", "agent", pa.Name, "error", err)
					}
				}
			}
			if !changed {
				skipped = append(skipped, pa.Name)
			}
			// The manager's process table tracks ENABLED agents only — it is
			// built from EnabledAgents() at boot and re-filtered to it by
			// ReconcileAgents on every config reload. So a pack agent the
			// operator disabled is LEGITIMATELY absent here, forever: re-adding
			// it just queues it for eviction on the next reload, and counting
			// that re-add as "created" made every steady-state apply look like
			// a roster expansion — which authorized a full governor cadence
			// reset from the pack on every apply (#5632: disabled `brainstorm`
			// was "created:1" on every merge, silently reverting operator
			// cadences ~once a minute).
			//
			// Repairing the table for an ENABLED agent is kept, but it is a
			// repair, not a creation: the agent already exists in the config,
			// the level's roster did not grow, and its governor cadences were
			// seeded when it first joined — so it must not unlock a governor
			// reset either.
			if _, err := s.deps.AgentMgr.GetStatus(pa.Name); err != nil && existing.Enabled {
				s.deps.AgentMgr.AddAgent(pa.Name, existing)
				if !pa.OnDemand {
					if err := s.deps.AgentMgr.Start(s.deps.Ctx, pa.Name); err != nil {
						s.logger.Warn("failed to start reconciled agent", "agent", pa.Name, "error", err)
					}
				}
				readded = append(readded, pa.Name)
			}
			continue
		}

		includeRepos := pa.IncludeRepos
		var converse *bool
		if pa.Converse != nil {
			v := *pa.Converse
			converse = &v
		}
		packBackend, backendReplaced := s.packAgentBackend(pa)
		packModel := pa.Model
		if backendReplaced {
			packModel = ""
		}
		// The pack model is an id from the pack CLI's catalogue; on the
		// gateway it is replaced by the gateway's model (#9945, #14678).
		if gw := gatewayPlacement(packBackend, backendReplaced, hiveGateway); gw != "" {
			packBackend = gw
			packModel = s.hiveGatewayModel(hiveBackends, pa.Name, gw)
		}
		agentCfg := config.AgentConfig{
			Backend: packBackend,
			Model:   packModel,
			// A freshly created agent's model/backend come from the pack, so
			// the pack owns them until an operator overrides in the grid.
			ModelOwner:   config.FieldOwnerPack,
			BackendOwner: config.FieldOwnerPack,
			ModeOwner:    config.FieldOwnerPack,
			Enabled:      true,
			DisplayName:  pa.DisplayName,
			Description:  pa.Description,
			Role:         pa.Role,
			SortOrder:    pa.SortOrder,
			Emoji:        pa.Emoji,
			Color:        pa.Color,
			BeadRole:     pa.BeadRole,
			KickTemplate: pa.KickTemplate,
			IncludeRepos: &includeRepos,
			LaneKeywords: pa.LaneKeywords,
			Mode:         pa.Mode,
			Converse:     converse,
			OnDemand:     pa.OnDemand,
			Managed:      true,
		}

		// The Quorum pod mode's gate (#27251): a pack agent has no sandbox
		// block, so creating one here would start its CLI in the hive pod.
		if err := s.deps.Config.ValidateQuorumPodAgent(pa.Name, agentCfg); err != nil {
			s.logger.Error("pack agent not created (continuing)", "agent", pa.Name, "error", err)
			createErrs = append(createErrs, fmt.Sprintf("%s: %v", pa.Name, err))
			continue
		}

		if err := config.SaveAgentFile(agentsDir, pa.Name, agentCfg); err != nil {
			// Do not abort: keep reconciling the rest of the roster. The agent
			// is still added to the in-memory config below so it appears in
			// /api/status and is retried on the next apply; the combined error
			// returned at the end prevents the level from being recorded as
			// cleanly applied.
			s.logger.Error("failed to save agent overlay file from pack (continuing)", "agent", pa.Name, "error", err)
			createErrs = append(createErrs, fmt.Sprintf("%s: %v", pa.Name, err))
		}

		s.deps.Config.Agents[pa.Name] = agentCfg
		s.deps.Config.ApplyAgentDefaults(pa.Name)

		finalCfg := s.deps.Config.Agents[pa.Name]
		s.deps.AgentMgr.AddAgent(pa.Name, finalCfg)
		// On-demand agents are only triggered explicitly (e.g. by inception).
		// Also skip starting agents the user explicitly disabled.
		if !pa.OnDemand && finalCfg.Enabled {
			if err := s.deps.AgentMgr.Start(s.deps.Ctx, pa.Name); err != nil {
				s.logger.Warn("failed to start agent after pack create", "agent", pa.Name, "error", err)
			}
		}

		created = append(created, pa.Name)
	}

	s.resumeGatewayModelCrashLoops(gatewayModelFilled)

	s.deps.Config.ACMMLevel = &level
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to save ACMM level to hive.yaml", "error", err)
	}

	// Apply governor config (thresholds, cadences, eval interval) when new agents
	// are being created OR when this is an explicit operator level change / pack
	// apply (forceGovernor). On a plain startup merge with no roster growth,
	// preserve the operator's governor customizations. Without the forceGovernor
	// path, switching between levels whose packs differ only in cadences (no new
	// agent) kept the previous level's cadences — including a stale SURGE=pause —
	// so the hive stopped kicking agents after a level switch.
	isFirstApplyOrExpansion := len(created) > 0 || len(removedByGate) > 0 || forceGovernor
	governorChanges := &GovernorChanges{}

	if pack.Governor.EvalIntervalS > 0 && isFirstApplyOrExpansion {
		from := s.deps.Config.Governor.EvalIntervalS
		to := pack.Governor.EvalIntervalS
		if from != to {
			governorChanges.EvalIntervalS = &GovernorIntervalChange{From: from, To: to}
			s.deps.Config.Governor.EvalIntervalS = to
		}
	}

	if len(pack.Governor.Cadences) > 0 || len(pack.Governor.Thresholds) > 0 {
		if s.deps.Config.Governor.Modes == nil {
			s.deps.Config.Governor.Modes = make(map[string]config.ModeConfig)
		}
		for modeName, agentCadences := range pack.Governor.Cadences {
			mode := s.deps.Config.Governor.Modes[modeName]
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]config.Cadence)
			}
			for agent, interval := range agentCadences {
				// An operator-claimed cadence is NEVER reconciled back to the
				// pack — the same contract Model/Backend ownership provides
				// (#5558, #5632). This holds for the forced (explicit level
				// change) path too, exactly as an operator's model survives a
				// level change.
				if s.deps.Config.Governor.CadenceIsOperatorOwned(modeName, agent) {
					continue
				}
				if isFirstApplyOrExpansion {
					from := string(mode.Cadences[agent])
					// A cadence compiled from the mode's policies shorthand is
					// re-derived by CompileModePolicies below: it is not a pack
					// change to report. Writing the seed and releasing the
					// compiled record keeps the old level's seed from being
					// saved as if it were hand-written (#22460).
					compiled := mode.CompiledFromPolicy(agent)
					if from != interval && !compiled {
						governorChanges.Cadences = append(governorChanges.Cadences, GovernorCadenceChange{
							Mode: modeName, Agent: agent, From: from, To: interval,
						})
					}
					mode.ReleaseCompiledCadence(agent)
					mode.Cadences[agent] = config.Cadence(interval)
				} else if _, exists := mode.Cadences[agent]; !exists {
					mode.Cadences[agent] = config.Cadence(interval)
				}
			}
			s.deps.Config.Governor.Modes[modeName] = mode
		}
		// The pack just rewrote the seeds the policies shorthand compares
		// against: expand it again over the new seeds, or e.g. surge
		// {produces: pause} stops pausing producers until a restart (#22460).
		s.deps.Config.CompileModePolicies()
		for modeName, threshold := range pack.Governor.Thresholds {
			// On first apply / level expansion, seed the pack's threshold. On a
			// pure merge, only fill a mode that has NO existing entry — never
			// overwrite an operator-set value. The old `|| mode.Threshold == 0`
			// clause broke this: threshold 0 is a legitimate operator setting
			// (e.g. a low QUIET bound), not "unset", so re-applying a pack —
			// including the apply triggered by an ACMM level bounce — reset the
			// operator's tuning.
			mode, present := s.deps.Config.Governor.Modes[modeName]
			if isFirstApplyOrExpansion || !present {
				mode.Threshold = threshold
				s.deps.Config.Governor.Modes[modeName] = mode
				// #4037: mark the set as pack-seeded so EffectiveThreshold
				// treats these as per-repo BASES and scales them, instead of
				// reading them as hand-tuned absolutes and disabling scaling on
				// what is the normal path for a hive. Stamped only when a
				// threshold is actually written, so a pure merge that changed
				// nothing does not silently convert an operator's numbers.
				s.deps.Config.Governor.ThresholdsSource = config.ThresholdSourcePack
			}
		}
	}
	sort.Slice(governorChanges.Cadences, func(i, j int) bool {
		if governorChanges.Cadences[i].Mode == governorChanges.Cadences[j].Mode {
			return governorChanges.Cadences[i].Agent < governorChanges.Cadences[j].Agent
		}
		return governorChanges.Cadences[i].Mode < governorChanges.Cadences[j].Mode
	})

	for _, pa := range pack.Agents {
		if pa.StaleTimeout > 0 {
			if ac, ok := s.deps.Config.Agents[pa.Name]; ok {
				ac.StaleTimeout = pa.StaleTimeout
				s.deps.Config.Agents[pa.Name] = ac
			}
		}
	}

	if len(created) > 0 || len(removedByGate) > 0 {
		s.reInitSubsystems()
	}

	s.deps.AgentMgr.SetACMMLevel(level)
	// Only pack-managed agents have their mode re-derived from the level. An
	// agent no pack has ever listed (a dashboard-created `reviewer`, say) has
	// a mode that only the operator ever set, and this apply runs on every
	// restart — clearing it here silently promoted `mode: ADVISORY` to the L5
	// default ISSUES_AND_PRS on the projectbluefin spoke (#7503).
	s.deps.AgentMgr.ClearModeOverrides(config.ACMMPackManagedAgentNames())
	paused, resumed := s.syncAgentVisibilityWith(level, forceGovernor)
	s.deps.AgentMgr.SyncModeFiles(level)

	s.persistOnly()
	go s.refreshAsync()
	// The pod's compute is sized by level too. Run after the config/state
	// persist above so, if the patch rolls the pod, the new pod boots into
	// the level it was resized for. Non-fatal: the roster is already
	// reconciled; an under-sized pod is slow, not broken.
	go s.ensureCPUTier(level)
	if !governorChanges.empty() {
		logArgs := []any{"hive_id", s.deps.Config.HiveID, "level", level, "name", pack.Name}
		if interval := governorChanges.EvalIntervalS; interval != nil {
			logArgs = append(logArgs, "governor_eval_interval_s_from", interval.From, "governor_eval_interval_s_to", interval.To)
		}
		if len(governorChanges.Cadences) > 0 {
			logArgs = append(logArgs, "cadence_changes", governorChanges.Cadences)
		}
		s.logger.Warn("ACMM pack changed governor settings", logArgs...)
	}
	// Observability (#2439): the counts alone ("tombstoned":0) were the tell in the
	// field report, so also list WHICH agents were tombstoned (deleted by the operator
	// and NOT re-created) vs skipped (already present) — a grep by agent name against
	// this single line answers "did the pack try to re-add the agent I removed?".
	// created_agents is listed by NAME for the same reason #2439 added
	// tombstoned_agents and skipped_agents: the count alone is not actionable.
	// `created` is what sets isFirstApplyOrExpansion, which re-asserts the
	// pack's governor cadences over the operator's — so a steady-state apply
	// that unexpectedly reports created:1 silently resets every custom cadence,
	// and the log gives no way to tell WHICH agent authorized that reset. A
	// grep by agent name against this one line answers it. Since #5632 the
	// list holds genuinely NEW roster members only — manager-table repairs are
	// logged separately as readded_agents below.
	s.logger.Info("ACMM pack applied", "hive_id", s.deps.Config.HiveID, "level", level, "name", pack.Name, "created", len(created), "updated", len(updated), "skipped", len(skipped), "preserved", len(preserved), "paused", len(paused), "resumed", len(resumed), "tombstoned", len(tombstoned), "gate_removed", len(removedByGate), "created_agents", created, "tombstoned_agents", tombstoned, "skipped_agents", skipped, "preserved_agents", preserved)
	if len(readded) > 0 {
		// A repair worth naming, at INFO not buried in `created`: an ENABLED
		// agent missing from the manager's process table is unusual (the table
		// mirrors EnabledAgents), and before #5632 these re-adds were
		// mislabeled as creations.
		s.logger.Info("ACMM pack re-registered existing enabled agents missing from the manager",
			"hive_id", s.deps.Config.HiveID, "level", level, "readded_agents", readded)
	}
	if len(tombstoned) > 0 {
		// Say it plainly in the log too: an operator reading "this level has 6
		// agents but I see 4" needs the reason, not a silent gap.
		s.logger.Info("ACMM pack: agents NOT re-created because the operator deleted them",
			"agents", strings.Join(tombstoned, ", "),
			"hint", "re-add the agent from the Governor grid to undo the deletion")
	}
	result := &ApplyPackResult{
		Name:       pack.Name,
		Created:    created,
		Updated:    updated,
		Skipped:    skipped,
		Preserved:  preserved,
		Paused:     paused,
		Resumed:    resumed,
		Tombstoned: tombstoned,
	}
	if !governorChanges.empty() {
		result.GovernorChanges = governorChanges
	}
	if len(createErrs) > 0 {
		// Return the result alongside the error so callers can still see what
		// was reconciled, but the non-nil error signals the roster is not
		// fully persisted and the level must not be reported as cleanly set.
		return result, fmt.Errorf("failed to persist %d pack agent(s): %s", len(createErrs), strings.Join(createErrs, "; "))
	}
	return result, nil
}

func (s *Server) removeAgentsUnavailableAtLevel(level int, agentsDir string) []string {
	var removed []string
	for name := range s.deps.Config.Agents {
		if crux.AgentAvailableAtACMMLevel(name, level) {
			continue
		}
		delete(s.deps.Config.Agents, name)
		if agentsDir != "" {
			if err := config.RemoveAgentFile(agentsDir, name); err != nil {
				s.logger.Warn("failed to remove below-level agent overlay", "agent", name, "level", level, "error", err)
			}
		}
		if s.deps.AgentMgr != nil {
			s.deps.AgentMgr.RemoveAgent(name)
		}
		for modeName, mode := range s.deps.Config.Governor.Modes {
			if mode.Cadences != nil {
				delete(mode.Cadences, name)
				s.deps.Config.Governor.Modes[modeName] = mode
			}
			// The cadence entry is gone; drop any operator-ownership marker
			// with it so a stale claim cannot block a future pack seed.
			s.deps.Config.Governor.ReleaseCadenceOwnership(modeName, name)
		}
		removed = append(removed, name)
	}
	sort.Strings(removed)
	return removed
}

func (s *Server) handlePackApply(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	levelStr := r.PathValue("level")
	level, err := strconv.Atoi(levelStr)
	if err != nil {
		jsonError(w, "invalid level: "+levelStr, http.StatusBadRequest)
		return
	}
	if _, err := config.ACMMPackByLevel(level); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.levelMu.Lock()
	prevLevel := detectACMMLevel(s.deps.Config)

	// Explicit operator pack-apply: force the governor cadences to the target
	// pack (see ApplyPackForce) so a level switch that adds no new agent still
	// picks up the new level's cadences instead of keeping the old ones.
	result, err := s.ApplyPackForce(level)
	if err != nil {
		nextLevel := detectACMMLevel(s.deps.Config)
		s.levelMu.Unlock()
		s.notifyACMMLevelChanged(prevLevel, nextLevel)
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.auditFromRequest(r, "apply_pack", auditDetail("level", levelStr, "name", result.Name), "")

	// This path applied the pack — creating agents, pausing and resuming others
	// — but never asked for a status rebuild, so the dashboard kept rendering
	// the pre-apply snapshot until some unrelated broadcast happened to land.
	// Kick the rebuild and hand back the StatusSeq floor so the browser can
	// reject any snapshot built before this apply (#5492).
	floor := s.refreshAndPersistSeq()
	s.levelMu.Unlock()
	s.notifyACMMLevelChanged(prevLevel, level)

	// packAgents mirrors handlePackSetLevel: the dashboard reads it to scope
	// ACMM section visibility. It was absent here, so the client always fell
	// back to an empty list after an apply.
	var packAgentNames []string
	if pack, err := config.ACMMPackByLevel(level); err == nil {
		for _, a := range pack.Agents {
			if !a.Hidden {
				packAgentNames = append(packAgentNames, a.Name)
			}
		}
	}

	jsonResponse(w, map[string]interface{}{
		"ok":           true,
		"status":       "applied",
		"level":        level,
		"name":         result.Name,
		"created":      result.Created,
		"updated":      result.Updated,
		"skipped":      result.Skipped,
		"paused":       result.Paused,
		"resumed":      result.Resumed,
		"packAgents":   packAgentNames,
		"minStatusSeq": floor,
		// Exact before/after values let the dashboard warn before a restart
		// activates a different evaluation cadence.
		"governor_changes": result.GovernorChanges,
		// Empty unless the operator deleted one of this level's agents.
		"tombstoned": result.Tombstoned,
	})
}

func (s *Server) handlePackSetLevel(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Level             int  `json:"level"`
		ReleaseLevelHolds bool `json:"release_level_holds"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "level must be an integer between 1 and 6", http.StatusBadRequest)
		return
	}

	const maxACMMLevel = 6
	if body.Level < 1 || body.Level > maxACMMLevel {
		jsonError(w, "level must be 1-6", http.StatusBadRequest)
		return
	}

	s.levelMu.Lock()

	level := body.Level
	packAgents := config.ACMMPackManagedAgentNames()
	prevLevel := detectACMMLevel(s.deps.Config)
	s.deps.Config.ACMMLevel = &level
	// Clear pack-managed agents' mode from the persisted config so the
	// fsnotify watcher does not re-apply stale pack modes when it reloads the
	// file. Without this, Config.Save → fsnotify reload → old mode restored →
	// governor kick writes wrong mode file.
	//
	// Only pack-managed agents, and only Mode. An agent no pack has ever
	// listed has a mode that only the operator ever set — there is no stale
	// pack value to clear, and wiping it persisted the loss across every later
	// reload (#7503). Converse (#4492) is deliberately left alone on every
	// agent: it is an orthogonal, level-independent operator choice, not a
	// pack-seeded tier, so clearing it here would silently revoke an opt-in
	// every time the level moved.
	for _, name := range packAgents {
		if ac, ok := s.deps.Config.Agents[name]; ok {
			ac.Mode = ""
			s.deps.Config.Agents[name] = ac
		}
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to save ACMM level to hive.yaml", "error", err)
	}

	s.deps.AgentMgr.SetACMMLevel(level)
	s.deps.AgentMgr.ClearModeOverrides(packAgents)

	// ApplyPack cascades pack-defined agent fields (mode, kick_template,
	// description, etc.) into the live config AND reconciles the roster —
	// adding every agent the level introduces (e.g. strategist/architect at
	// L5) plus their governor cadences. Without this, the mode-clear above
	// leaves every agent with mode="" and the gh proxy blocks merges.
	//
	// If ApplyPack fails the roster is NOT reconciled to the level, so we must
	// NOT report success: acmm_level was already written above, and returning
	// 200 here is exactly what left kellyaa at "acmm_level: 5, 8 agents,
	// strategist missing". Surface the error so the operator sees the drift
	// and can retry instead of trusting a false success.
	packResult, packErr := s.ApplyPackForce(level)
	if packErr != nil {
		s.logger.Error("failed to reconcile roster after level change", "level", level, "error", packErr)
		nextLevel := detectACMMLevel(s.deps.Config)
		s.levelMu.Unlock()
		s.notifyACMMLevelChanged(prevLevel, nextLevel)
		jsonError(w, "level set but roster reconciliation failed: "+packErr.Error(), http.StatusInternalServerError)
		return
	}

	paused, resumed := s.syncAgentVisibility(level)
	s.deps.AgentMgr.SyncModeFiles(level)

	if level >= config.SelfMergeMinACMMLevel {
		s.enableAutoMergeForActiveRepos()
	}

	s.persistOnly()
	// refreshAfterMutationSeq (not the bare refreshAsync) so the mutation epoch
	// is bumped and the caller gets the StatusSeq floor. Without the floor, the
	// dashboard's post-write refetch can be served a snapshot built before this
	// level change and repaint the PREVIOUS level — the operator sees L4 after
	// moving to L5 and may re-apply, triggering a second fleet-wide reconcile
	// (#5492).
	floor := s.refreshAfterMutationSeq()

	pack, packLookupErr := config.ACMMPackByLevel(level)
	var packAgentNames []string
	if packLookupErr == nil {
		for _, a := range pack.Agents {
			if !a.Hidden {
				packAgentNames = append(packAgentNames, a.Name)
			}
		}
		if len(pack.Governor.Cadences) > 0 || len(pack.Governor.Thresholds) > 0 {
			if s.deps.Config.Governor.Modes == nil {
				s.deps.Config.Governor.Modes = make(map[string]config.ModeConfig)
			}
			for modeName, agentCadences := range pack.Governor.Cadences {
				mode := s.deps.Config.Governor.Modes[modeName]
				prev := mode.Cadences
				mode.Cadences = make(map[string]config.Cadence)
				// Operator-claimed cadences survive an explicit level change,
				// exactly as operator-claimed models do (#5632). Everything
				// else is re-derived from the new level's pack.
				for agent, cadence := range prev {
					if s.deps.Config.Governor.CadenceIsOperatorOwned(modeName, agent) {
						mode.Cadences[agent] = cadence
						continue
					}
					// Re-derived below: drop any record that the old value
					// came from the policies shorthand, and the old level's
					// seed it replaced (#22460).
					mode.ReleaseCompiledCadence(agent)
				}
				for agent, interval := range agentCadences {
					if _, operatorOwned := mode.Cadences[agent]; operatorOwned {
						continue
					}
					mode.Cadences[agent] = config.Cadence(interval)
				}
				s.deps.Config.Governor.Modes[modeName] = mode
			}
			for modeName, threshold := range pack.Governor.Thresholds {
				mode := s.deps.Config.Governor.Modes[modeName]
				mode.Threshold = threshold
				s.deps.Config.Governor.Modes[modeName] = mode
				// #4037: same provenance stamp as the apply path above.
				s.deps.Config.Governor.ThresholdsSource = config.ThresholdSourcePack
			}
			if pack.Governor.EvalIntervalS > 0 {
				s.deps.Config.Governor.EvalIntervalS = pack.Governor.EvalIntervalS
			}
			// Expand the policies shorthand over the new level's seeds
			// before the save below (#22460).
			s.deps.Config.CompileModePolicies()
		}
	}

	if packLookupErr == nil && (len(pack.Governor.Cadences) > 0 || len(pack.Governor.Thresholds) > 0 || pack.Governor.EvalIntervalS > 0) {
		if err := s.saveConfig(); err != nil {
			s.logger.Error("failed to persist config after pack cadence update", "error", err)
		}
	}

	var packUpdated []string
	if packResult != nil {
		packUpdated = packResult.Updated
	}
	s.auditFromRequest(r, "set_acmm_level", auditDetail("level", strconv.Itoa(body.Level)), "")
	if s.deps != nil && s.deps.HookFire != nil && prevLevel != level {
		s.deps.HookFire(context.Background(), hooks.Payload{
			Transition: hooks.TransitionACMMLevelChange,
			From:       strconv.Itoa(prevLevel),
			To:         strconv.Itoa(level),
			Actor:      requestUser(r),
		})
	}
	s.logger.Info("ACMM level set", "level", body.Level, "paused", len(paused), "resumed", len(resumed), "packUpdated", packUpdated)
	s.levelMu.Unlock()
	selfMergeSweepActive := crossesSelfMergeLevel(s.deps.Config, prevLevel, level)
	levelHoldsReleased, releaseErr := s.releaseLevelHoldsIfRequested(r, prevLevel, level, body.ReleaseLevelHolds)
	if releaseErr != nil {
		jsonError(w, "level set but level-hold release failed: "+releaseErr.Error(), http.StatusInternalServerError)
		s.notifyACMMLevelChanged(prevLevel, level)
		return
	}
	levelHoldsPending, repos, pendingErr := s.levelChangeSweepInfo(r.Context(), selfMergeSweepActive)
	levelHoldsWarning := ""
	if pendingErr != nil {
		levelHoldsWarning = "level-hold inspection failed: " + pendingErr.Error()
		s.logger.Warn("failed to inspect level-applied holds after ACMM level change", "from", prevLevel, "to", level, "error", pendingErr)
	}
	s.notifyACMMLevelChanged(prevLevel, level)
	response := map[string]interface{}{
		"ok":                   true,
		"level":                body.Level,
		"packAgents":           packAgentNames,
		"packUpdated":          packUpdated,
		"governor_changes":     packResult.GovernorChanges,
		"paused":               paused,
		"resumed":              resumed,
		"minStatusSeq":         floor,
		"level_holds_released": len(levelHoldsReleased),
		"release_level_holds":  body.ReleaseLevelHolds,
	}
	if selfMergeSweepActive {
		response["self_merge_sweep_active"] = true
		response["level_changed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		response["level_holds_pending"] = levelHoldsPending
		response["repos"] = repos
		if levelHoldsWarning != "" {
			response["level_holds_warning"] = levelHoldsWarning
		}
	}
	jsonResponse(w, response)
}

func (s *Server) enableAutoMergeForActiveRepos() {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	cfg := s.deps.Config
	enabled := true
	for _, repo := range cfg.ActiveRepos() {
		repo = strings.TrimSpace(repo)
		if repo == "" {
			continue
		}
		if _, err := cfg.SetRepoAutoMergeForRepoAndSave(repo, &enabled); err != nil && s.logger != nil {
			s.logger.Error("failed to enable repo auto-merge for ACMM L6", "repo", repo, "error", err)
		}
	}
}

func (s *Server) notifyACMMLevelChanged(prev, next int) {
	if prev == next || s == nil || s.deps == nil || s.deps.OnACMMLevelChanged == nil {
		return
	}
	s.deps.OnACMMLevelChanged(prev, next)
}

func (s *Server) releaseLevelHoldsIfRequested(r *http.Request, prev, next int, release bool) ([]ghpkg.LevelHoldPR, error) {
	if !release || s == nil || s.deps == nil || s.deps.Config == nil || s.deps.GHClient == nil || !crossesSelfMergeLevel(s.deps.Config, prev, next) {
		return nil, nil
	}
	released, err := s.deps.GHClient.ReleaseLevelHoldsOnce(r.Context(), next, requestUser(r))
	if err != nil {
		return released, err
	}
	return released, nil
}

func (s *Server) levelChangeSweepInfo(ctx context.Context, active bool) ([]ghpkg.LevelHoldPR, []levelChangeRepoAutoMerge, error) {
	if !active || s == nil || s.deps == nil || s.deps.Config == nil {
		return nil, nil, nil
	}
	repos := s.levelChangeRepoAutoMergeStates()
	if s.deps.GHClient == nil {
		return nil, repos, nil
	}
	pending, err := s.deps.GHClient.PendingLevelHolds(ctx)
	if err != nil {
		return nil, repos, err
	}
	return pending, repos, nil
}

func (s *Server) levelChangeRepoAutoMergeStates() []levelChangeRepoAutoMerge {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	repos := make([]levelChangeRepoAutoMerge, 0, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		repo = strings.TrimSpace(repo)
		if repo == "" {
			continue
		}
		display := config.QualifyRepo(cfg.Project.Org, repo)
		repos = append(repos, levelChangeRepoAutoMerge{Repo: display, AutoMerge: cfg.RepoAutoMergeEnabled(repo)})
	}
	return repos
}

func crossesSelfMergeLevel(cfg *config.Config, prev, next int) bool {
	if cfg == nil {
		return false
	}
	return !cfg.AutoMerge.SelfAuthoredAutoMergeAllowed(&prev) && cfg.AutoMerge.SelfAuthoredAutoMergeAllowed(&next)
}

// packVisibilityPauseReason is the PausedReason syncAgentVisibility stamps on
// an agent it pauses for not being in the level's pack. It records the level
// the pause was made AT, which is what lets a later non-explicit sweep tell
// "the level changed" apart from "the shipped pack definition changed".
func packVisibilityPauseReason(level int) string {
	return fmt.Sprintf("agent not in pack level %d", level)
}

// syncAgentVisibility is the explicit-operator sweep (level change / pack
// apply): pack-paused agents now in the level's roster are resumed.
func (s *Server) syncAgentVisibility(level int) (paused, resumed []string) {
	return s.syncAgentVisibilityWith(level, true)
}

// syncAgentVisibilityWith runs the sweep. explicit=false is the startup
// ApplyPack that runs on every pod roll: it does NOT resume an agent the pack
// paused at this SAME level. At an unchanged level the only way such an agent
// joins the roster is a pack definition shipped in a new image (e.g. reviewer
// joining the L2-L4 packs), and resuming it then silently undid a pause the
// operator had been living with — the agent came back running and was kicked
// after an unattended upgrade (#14368). The operator's explicit apply, or a
// resume from the dashboard, still brings it back.
func (s *Server) syncAgentVisibilityWith(level int, explicit bool) (paused, resumed []string) {
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		return nil, nil
	}

	packAgents := make(map[string]bool, len(pack.Agents))
	onDemandAgents := make(map[string]bool, len(pack.Agents))
	for _, a := range pack.Agents {
		if !a.Hidden {
			packAgents[a.Name] = true
		}
		if a.OnDemand {
			onDemandAgents[a.Name] = true
		}
	}

	// Collect agents to resume and agents to pause.
	var toResume []string
	var leftRunning []string
	var leftPaused []string
	for name, ac := range s.deps.Config.Agents {
		if packAgents[name] {
			// On-demand agents (e.g. brainstorm) should never auto-resume;
			// they are triggered explicitly by workflows like inception.
			if onDemandAgents[name] {
				continue
			}
			if s.deps.AgentMgr.IsPaused(name) {
				proc, err := s.deps.AgentMgr.GetStatus(name)
				if err == nil && proc.PausedTrigger == "acmm-pack" {
					if !explicit && proc.PausedReason == packVisibilityPauseReason(level) {
						leftPaused = append(leftPaused, name)
						continue
					}
					toResume = append(toResume, name)
				}
			}
		} else {
			// Pause sequentially — it's fast and order can matter.
			if s.deps.AgentMgr.IsPaused(name) {
				continue
			}
			// An agent whose pause state the operator owns — created by hand
			// via the dashboard API, or explicitly resumed after a pack pause
			// — is left running, not re-paused as "not in pack": it was never
			// a member of any pack's roster, so the roster says nothing about
			// whether it should run. Without this, the apply that runs on
			// EVERY restart re-paused such agents on every pod roll (#5706 —
			// the same pack-clobbers-operator-config family as #5632; models,
			// backends and cadences already carry this ownership marker).
			if ac.PauseIsOperatorOwned() {
				leftRunning = append(leftRunning, name)
				continue
			}
			if err := s.deps.AgentMgr.Pause(name, "acmm-pack", packVisibilityPauseReason(level)); err == nil {
				paused = append(paused, name)
			}
		}
	}
	if len(leftRunning) > 0 {
		sort.Strings(leftRunning)
		// Name the agents the sweep deliberately did NOT pause: a silent skip
		// is indistinguishable from a sweep that never considered them.
		s.logger.Info("ACMM pack: non-pack agents left running (operator owns their pause state)",
			"level", level, "agents", strings.Join(leftRunning, ", "))
	}
	if len(leftPaused) > 0 {
		sort.Strings(leftPaused)
		s.logger.Info("ACMM pack: agents now in the pack left paused (paused by the pack at this same level; resume from the dashboard or re-apply the pack)",
			"level", level, "agents", strings.Join(leftPaused, ", "))
	}

	// Resume agents in parallel — each Resume() call takes ~2s,
	// so sequential resume of N agents blocks the API for N*2s.
	var (
		wg sync.WaitGroup
		mu sync.Mutex
	)
	for _, name := range toResume {
		wg.Add(1)
		go func(agentName string) {
			defer wg.Done()
			if err := s.deps.AgentMgr.Resume(s.deps.Ctx, agentName, "acmm-pack", fmt.Sprintf("agent included in pack level %d", level)); err == nil {
				mu.Lock()
				resumed = append(resumed, agentName)
				mu.Unlock()
			}
		}(name)
	}
	wg.Wait()

	return paused, resumed
}

func (s *Server) detectCurrentLevel() int {
	return detectACMMLevel(s.deps.Config)
}

func detectACMMLevel(cfg *config.Config) int {
	if cfg.ACMMLevel != nil {
		return *cfg.ACMMLevel
	}
	return 1
}

// ensureCPUTier grows the spoke's own Deployment to the CPU tier for level
// (L5+ only; see hub.EnsureCPUTierSelf). A successful patch rolls the pod, so
// this is logged loudly: the operator will see agents restart once.
func (s *Server) ensureCPUTier(level int) {
	patched, err := spoke.EnsureCPUTierSelf(s.logger, level)
	if err != nil {
		s.logger.Warn("could not size pod CPU for ACMM level", "level", level, "error", err)
		return
	}
	if patched {
		s.AuditLog("system", "cpu_tier_grow", auditDetail("level", strconv.Itoa(level)), "")
	}
}

// agentOnForeignGatewayBackend reports whether an agent runs on an
// inference-routed backend (litellm/vllm/llm-d or a configured gateway name)
// other than the pack's backend, so a pack model — an id from the pack
// backend's catalogue — does not apply to it.
func (s *Server) agentOnForeignGatewayBackend(agentBackend, packBackend string) bool {
	if agentBackend == "" || strings.EqualFold(agentBackend, packBackend) {
		return false
	}
	return config.IsInferenceBackend(agentBackend) || s.deps.Config.Governor.ResolveGateway(agentBackend) != nil
}

// packAgentBackend is the backend a pack agent is placed on: the pack's own
// choice, unless the spoke's backends allow/deny list (#11310) disallows it,
// in which case the list's fallback ("" = hive default) is used instead and
// replaced reports true.
func (s *Server) packAgentBackend(pa config.PackAgent) (backend string, replaced bool) {
	if s.deps.Config.BackendAllowed(pa.Backend) {
		return pa.Backend, false
	}
	return s.deps.Config.Backends.Fallback(), true
}

// agentBackendVote is one enabled agent's backend as seen by
// hiveGatewayBackend: the backend and whether an operator picked it (or a
// previous pack apply retained that pick after the runtime overrides were lost).
type agentBackendVote struct {
	backend       string
	operatorOwned bool
	packCLI       bool
	// model is the model the agent runs on backend when an operator chose
	// it (a live ModelOverride, or a config model the pack did not write),
	// else "". A retained gateway pick also carries its pack-copied model when
	// no operator model remains on that gateway. hiveGatewayModel reads it.
	model string
}

// hiveAgentBackends snapshots the backend of every enabled agent, keyed by
// name, for hiveGatewayBackend.
//
// An agent's backend is the one it actually runs on: a live BackendOverride
// wins over its config backend, exactly as the dashboard's agent cards and
// config dialog show it (#14678). The override is replayed from
// /data/hive-state.json before the boot-time pack apply, so a hive whose
// operator moved scanner/quality/guide onto LiteLLM through an override saw
// LiteLLM on every card while this vote still read their pack-owned copilot
// config backend, found no gateway, and left the reviewer on copilot. An
// override differing from the config backend is an explicit placement, so it
// counts as an operator pick. So does a gateway override over a pack-owned
// config backend equal to it: an earlier apply moved the config onto the
// gateway the override already named, and the operator's pick must keep
// counting on the next restart.
//
// When no operator picks remain, pack-owned gateway placements retain the
// hive's earlier move (#16740). They are fallback votes only: an operator's
// new backend or model choice always takes precedence over a copied one.
func (s *Server) hiveAgentBackends() map[string]agentBackendVote {
	backends := map[string]agentBackendVote{}
	hasOperatorPick := false
	for name, agent := range s.deps.Config.Agents {
		if !agent.Enabled || s.deps.Config.IsAgentRemoved(name) {
			continue
		}
		backend := strings.TrimSpace(agent.Backend)
		vote := agentBackendVote{
			backend:       backend,
			operatorOwned: agent.BackendIsOperatorOwned() || s.unownedGatewayBackend(agent),
			packCLI:       agent.BackendIsPackOwned() && config.IsCLIBackend(backend),
		}
		if agent.ModelOwner != config.FieldOwnerPack {
			vote.model = strings.TrimSpace(agent.Model)
		}
		backendOverride, modelOverride := s.agentRuntimeOverrides(name)
		if backendOverride != "" && (!strings.EqualFold(backendOverride, backend) ||
			agent.BackendIsPackOwned() && s.agentOnForeignGatewayBackend(backendOverride, "")) {
			vote = agentBackendVote{backend: backendOverride, operatorOwned: true}
		}
		if modelOverride != "" {
			vote.model = modelOverride
		}
		backends[name] = vote
		hasOperatorPick = hasOperatorPick || vote.operatorOwned
	}
	if hasOperatorPick {
		return backends
	}
	operatorModels := map[string]bool{}
	for _, vote := range backends {
		if vote.model != "" {
			operatorModels[strings.ToLower(vote.backend)] = true
		}
	}
	for name, vote := range backends {
		agent := s.deps.Config.Agents[name]
		if !agent.BackendIsPackOwned() || !s.agentOnForeignGatewayBackend(vote.backend, "") {
			continue
		}
		// Keep the config pack-owned: this is evidence of the earlier gateway
		// move, not a new operator edit. The usual unanimity/count/majority
		// checks still apply to these retained votes.
		vote.operatorOwned = true
		if !operatorModels[strings.ToLower(vote.backend)] {
			vote.model = strings.TrimSpace(agent.Model)
		}
		backends[name] = vote
	}
	return backends
}

// agentRuntimeOverrides is name's live BackendOverride and ModelOverride, ""
// for each the agent has none of or when it is not in the manager's process
// table.
func (s *Server) agentRuntimeOverrides(name string) (backend, model string) {
	if s.deps.AgentMgr == nil {
		return "", ""
	}
	proc, err := s.deps.AgentMgr.GetStatus(name)
	if err != nil || proc == nil {
		return "", ""
	}
	return strings.TrimSpace(proc.BackendOverride), strings.TrimSpace(proc.ModelOverride)
}

// unownedGatewayBackend reports whether agent sits on an inference backend or
// configured gateway with no backend_owner stamp. A pack only ever writes a
// subscription CLI, and stamps a gateway it moved an agent onto as pack-owned,
// so an unowned gateway backend is the operator's own choice — set in hive.yaml,
// through an endpoint that does not stamp ownership, or before ownership
// stamping existed. It counts as an operator pick for hiveGatewayBackend
// (#14678): a hive whose operator moved every agent onto LiteLLM that way had
// no operator-owned picks, so no gateway was found and the reviewer stayed on
// copilot. An unowned CLI is not counted either way: it may be a legacy pack
// placement, which must not veto the move it is the subject of.
func (s *Server) unownedGatewayBackend(agent config.AgentConfig) bool {
	backend := strings.TrimSpace(agent.Backend)
	if agent.BackendOwner != "" || backend == "" {
		return false
	}
	return s.agentOnForeignGatewayBackend(backend, "")
}

// hiveGatewayBackend is the inference gateway the operator moved the hive
// onto, or "" when there is no such gateway. The agents considered are the
// enabled ones in backends other than except, the pack agent being placed, so
// its own placement is not counted against the move.
//
// The rule, in order:
//  1. Unanimity: the operator-owned backends among those agents (including an
//     unowned gateway backend, see unownedGatewayBackend) must all name
//     the same inference backend or configured gateway. Any operator pick of
//     a subscription CLI, of the hive default or of a different gateway
//     yields "". If no operator picks remain, retained pack-owned gateway
//     placements vote instead (see hiveAgentBackends); no votes yields "".
//  2. At least two picks (operator or retained): one agent on a gateway is not the
//     hive moving, so the pack's CLI agents are not migrated with it.
//  3. Majority: more than half of the agents NOT waiting on this apply run on
//     the chosen gateway, whoever placed them there. Roster peers still on
//     their pack CLI are excluded from that denominator (and from the
//     numerator): they are the agents this apply is about to move, and
//     counting them would make two late-added agents veto each other (#14721).
//
// Because roster peers on their pack CLI drop out, in a hive whose roster is
// all on the pack CLI except the operator's picks, rule 3 reduces to rules 1
// and 2: unanimous operator picks, at least two of them, move the pack agents.
// The bar only bites against agents outside the level's roster, such as an
// operator-owned subscription agent or a pack agent of another level.
//
// The answer therefore depends on the level being applied: ci-maintainer is in
// the L3 roster but not the L2 one, so under ApplyPack(2) a ci-maintainer on
// its pack CLI counts as a non-waiting agent and can hold the bar down, while
// under ApplyPack(3) it is waiting, is excluded, and cannot.
//
// A pack agent a level adds later is placed on this backend instead of its
// pack CLI (#14678): an operator who moved scanner/quality/guide onto a LiteLLM
// gateway found the L2 `reviewer`, added afterwards, on copilot. Only
// operator-owned backends choose the gateway, so the pack's own CLI
// placements (the L2 `supervisor`/`brainstorm`, or a reviewer the pack
// created before this fix) cannot veto the move they are the subject of.
// Every agent already on the chosen gateway counts toward the majority,
// whoever placed it there, so the pack agents an earlier level moved onto it
// do not dilute the bar for the agent the next level adds.
func (s *Server) hiveGatewayBackend(backends map[string]agentBackendVote, except string, roster map[string]bool) string {
	shared := ""
	for name, vote := range backends {
		if strings.EqualFold(name, except) || !vote.operatorOwned {
			continue
		}
		if !s.agentOnForeignGatewayBackend(vote.backend, "") {
			return ""
		}
		if shared != "" && !strings.EqualFold(shared, vote.backend) {
			return ""
		}
		shared = vote.backend
	}
	if shared == "" || !s.deps.Config.BackendAllowed(shared) {
		return ""
	}
	onGateway, others, operatorPicks := 0, 0, 0
	for name, vote := range backends {
		if strings.EqualFold(name, except) {
			continue
		}
		if vote.operatorOwned {
			operatorPicks++
		}
		// A roster peer still on its pack CLI is itself waiting to be placed,
		// as `except` is; counting it would let two late-added agents each
		// veto the other's move (#14721).
		if vote.packCLI && roster[strings.ToLower(name)] {
			continue
		}
		others++
		if strings.EqualFold(vote.backend, shared) {
			onGateway++
		}
	}
	if onGateway*2 <= others || operatorPicks < 2 {
		return ""
	}
	return shared
}

// hiveGatewayModel is the model a pack-owned agent on gateway is given in
// place of the pack's model, or "" to leave it unset so the gateway's
// default_model applies.
//
// When the gateway has no default_model, an agent with no model launches with
// none and cannot run (#14678): the operator's agents each ran on a model
// picked in the dashboard, while the L2 reviewer the pack moved onto the same
// LiteLLM gateway had its model cleared, crash-looped and was paused. It
// therefore takes the model the operator's agents on that gateway run (the
// most common, ties broken by name), excluding except, the agent being placed.
func (s *Server) hiveGatewayModel(backends map[string]agentBackendVote, except, gateway string) string {
	if gateway == "" || s.deps.Config.Governor.DefaultInferenceModel(gateway) != "" {
		return ""
	}
	counts := map[string]int{}
	for name, vote := range backends {
		if strings.EqualFold(name, except) || !vote.operatorOwned || vote.model == "" ||
			!strings.EqualFold(vote.backend, gateway) {
			continue
		}
		counts[vote.model]++
	}
	best := ""
	for model, n := range counts {
		if best == "" || n > counts[best] || (n == counts[best] && model < best) {
			best = model
		}
	}
	return best
}

// resumeGatewayModelCrashLoops resumes each of names the watchdog paused for
// crash-looping. These are gateway-routed agents this apply just gave a model
// they had none of: launched with no model they could not start, which is
// what the crash-loop pause was for (#14678), and nothing else would resume
// them now that the cause is fixed. Pauses with any other trigger are left
// alone. Should the agent still fail, the watchdog pauses it again.
func (s *Server) resumeGatewayModelCrashLoops(names []string) {
	if s.deps.AgentMgr == nil {
		return
	}
	for _, name := range names {
		proc, err := s.deps.AgentMgr.GetStatus(name)
		if err != nil || proc == nil || !proc.Paused || proc.PausedTrigger != watchdog.CrashLoopTrigger {
			continue
		}
		if err := s.deps.AgentMgr.Resume(s.deps.Ctx, name, "acmm-pack", "gateway model set for an agent paused for crash-looping without one"); err != nil {
			s.logger.Warn("could not resume crash-looped agent after giving it the gateway's model", "agent", name, "error", err)
			continue
		}
		s.logger.Info("resumed crash-looped agent after giving it the gateway's model", "agent", name)
	}
}

// gatewayPlacement is the backend a pack-owned agent is moved to so it follows
// the hive's gateway (hiveGatewayBackend), or "" to keep packBackend. Only a
// pack whose own placement is a CLI is redirected: a pack that itself names a
// gateway, or a placement the spoke's backends list already replaced, is left
// alone.
func gatewayPlacement(packBackend string, backendReplaced bool, hiveGateway string) string {
	if hiveGateway == "" || backendReplaced || !config.IsCLIBackend(packBackend) {
		return ""
	}
	return hiveGateway
}

// handlePackPreflight answers GET /api/packs/{level}/preflight: the settings
// the level's pack declares it needs (ACMMPack.Requires) that this hive does
// not have yet, each with a reason and where to set it. Read-only; the
// dashboard asks before POST /api/packs/{level}/apply so an operator learns
// what L5 needs before the apply, not from an alert afterwards
// (hivecommons/hive#20520). Owner-only like the apply it precedes.
func (s *Server) handlePackPreflight(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	levelStr := r.PathValue("level")
	level, err := strconv.Atoi(levelStr)
	if err != nil {
		jsonError(w, "invalid level: "+levelStr, http.StatusBadRequest)
		return
	}
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	unmet := config.UnmetPackRequirements(s.deps.Config, pack)
	var notes []string
	for _, id := range pack.Requires {
		if id == config.PackRequirementGitHubAppPermissions {
			var appUnmet []config.PackRequirement
			appUnmet, notes = s.githubAppPackRequirements(r.Context(), pack)
			unmet = append(unmet, appUnmet...)
			break
		}
	}
	jsonResponse(w, map[string]interface{}{
		"level":    level,
		"name":     pack.Name,
		"requires": pack.Requires,
		"ready":    len(unmet) == 0,
		"unmet":    unmet,
		"notes":    notes,
	})
}
