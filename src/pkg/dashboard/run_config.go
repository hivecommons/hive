package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// runConfigVersion is the schema version written on every new RunConfig
// (hivecommons/hive#21931). Bump it when a field's meaning changes, so a
// reader can tell which contract a stored record was written under. Version 0
// is reserved for the legacy view of records written before RunConfig existed.
const runConfigVersion = 1

// Role states as recorded on a RunConfig. Enabled and disabled reuse the
// relay vocabulary (roleStateEnabled / roleStateDisabled). Unreported means
// the relay never said (role-state reporting is OMP-only, so a Claude, Codex,
// Copilot, Agy or Pi run reports neither role); unknown means Hive has no
// usable record of the state: a legacy record, an attribution trailer, or a
// state the hub does not understand (hivecommons/hive#22873). Neither is
// ever read as off.
const (
	runRoleStateUnknown    = "unknown"
	runRoleStateUnreported = "unreported"
)

// Observed role usage for one run, distinct from the configured state.
const (
	runRoleUsed        = "used"         // seen doing work on this task
	runRoleNotObserved = "not_observed" // configured, never seen running for this task
	runRoleOff         = "off"          // explicitly disabled
	runRoleUnknown     = "unknown"      // no evidence either way (legacy record)
	runRoleUnreported  = "unreported"   // the relay does not report this role
)

// Configuration modes, the human-facing split of runs by assistance.
const (
	runModeSolo           = "solo"
	runModePrewalk        = "prewalk"
	runModeAdvisor        = "advisor"
	runModePrewalkAdvisor = "prewalk+advisor"
	// runModeUnreported: the relay did not report a role, so the mode
	// cannot be told (never solo); distinct from unknown (#22873).
	runModeUnreported = "unreported"
	runModeUnknown    = "unknown"
)

// RunConfigRole is one assisting role (prewalk planner or advisor): its
// state and, when enabled, the model and effort it was configured with.
type RunConfigRole struct {
	State  string `json:"state"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// RunConfigUsage is which roles were observed doing work for the task, as
// opposed to which were configured. A planning-only failure records the
// planner as used and the executor as not observed.
type RunConfigUsage struct {
	Executor string `json:"executor"`
	Planner  string `json:"planner"`
	Advisor  string `json:"advisor"`
}

// RunConfig is the versioned configuration a task ran under
// (hivecommons/hive#21931). It is captured from the connection's per-task
// snapshot at the moment the run is recorded, never from the contributor's
// mutable profile, and stored on TaskRunRecord so it survives the
// contributor leaving and the hub restarting. The flat Model / Effort /
// AdvisorModel / AdvisorEffort fields on the record are unchanged.
type RunConfig struct {
	Version int `json:"version"`
	// Legacy marks a view synthesized for a record written before RunConfig
	// existed. Such a record is never classified as solo.
	Legacy         bool   `json:"legacy,omitempty"`
	Backend        string `json:"backend,omitempty"`
	ExecutorModel  string `json:"executor_model,omitempty"`
	ExecutorEffort string `json:"executor_effort,omitempty"`
	// OrchestratorPlanner and OrchestratorExecutor (each with its effort)
	// are the pair an agy Orchestrator run used when the executor model is
	// an Orchestrator id (hivecommons/hive#23577). Empty on every other
	// run and on records written before the pair was carried; a literal
	// "unknown" records an Orchestrator run whose pair could not be read,
	// which stats must tell apart from a run that never recorded one.
	OrchestratorPlanner        string         `json:"orchestrator_planner,omitempty"`
	OrchestratorPlannerEffort  string         `json:"orchestrator_planner_effort,omitempty"`
	OrchestratorExecutor       string         `json:"orchestrator_executor,omitempty"`
	OrchestratorExecutorEffort string         `json:"orchestrator_executor_effort,omitempty"`
	Prewalk                    RunConfigRole  `json:"prewalk"`
	Advisor                    RunConfigRole  `json:"advisor"`
	Usage                      RunConfigUsage `json:"usage"`
	Mode                       string         `json:"mode"`
	// ID is a stable identity derived from the configured fields only
	// (version, backend, executor, orchestrator pair, prewalk, advisor).
	// Usage is evidence about one run and does not change it, so the
	// prewalk handoff cannot split a run into two configurations.
	ID string `json:"id"`
	// Summary is Label(), filled when a record is served (never needed to
	// derive anything), so a reader sees the roles without decoding ID.
	Summary string `json:"summary,omitempty"`
}

// normalizeRunRoleState maps a connection role state onto the recorded
// vocabulary: "" (never reported) becomes unreported, and any other state
// the hub does not understand becomes unknown.
func normalizeRunRoleState(state string) string {
	switch state {
	case roleStateEnabled, roleStateDisabled:
		return state
	case "":
		return runRoleStateUnreported
	}
	return runRoleStateUnknown
}

// runConfigMode classifies a configuration. Only two known states make a
// definite mode; any other role leaves the mode unreported (the relay never
// said) or unknown, rather than guessing that missing metadata meant "off".
func runConfigMode(prewalk, advisor string) string {
	pw, adv := prewalk == roleStateEnabled, advisor == roleStateEnabled
	pwOff, advOff := prewalk == roleStateDisabled, advisor == roleStateDisabled
	switch {
	case pw && adv:
		return runModePrewalkAdvisor
	case pw && advOff:
		return runModePrewalk
	case pwOff && adv:
		return runModeAdvisor
	case pwOff && advOff:
		return runModeSolo
	}
	if prewalk == runRoleStateUnknown || advisor == runRoleStateUnknown {
		return runModeUnknown
	}
	if prewalk == runRoleStateUnreported || advisor == runRoleStateUnreported {
		return runModeUnreported
	}
	return runModeUnknown
}

// runConfigID derives the stable identity. Models and efforts are compared
// case-insensitively but otherwise verbatim, so a quantization or context tag
// such as ":128k" stays part of the identity. Statistics read records through
// groupedRunConfig (run_config_group.go), which folds spelling variants and
// role-less legacy views read-time; the stored identity never changes.
func runConfigID(rc RunConfig) string {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	role := func(r RunConfigRole) string {
		if r.State != roleStateEnabled {
			return r.State
		}
		return r.State + ":" + norm(r.Model) + "@" + norm(r.Effort)
	}
	parts := []string{
		"v" + strconv.Itoa(rc.Version),
		norm(rc.Backend),
		norm(rc.ExecutorModel) + "@" + norm(rc.ExecutorEffort),
		"prewalk=" + role(rc.Prewalk),
		"advisor=" + role(rc.Advisor),
	}
	// The Orchestrator segment joins the identity only when a pair is
	// recorded, so configurations written before the pair existed keep
	// their IDs and rows.
	if rc.OrchestratorPlanner != "" || rc.OrchestratorPlannerEffort != "" ||
		rc.OrchestratorExecutor != "" || rc.OrchestratorExecutorEffort != "" {
		parts = append(parts, "orchestrator="+
			norm(rc.OrchestratorPlanner)+"@"+norm(rc.OrchestratorPlannerEffort)+"/"+
			norm(rc.OrchestratorExecutor)+"@"+norm(rc.OrchestratorExecutorEffort))
	}
	canon := strings.Join(parts, "|")
	sum := sha256.Sum256([]byte(canon))
	prefix := "rc" + strconv.Itoa(rc.Version) + "-"
	if rc.Legacy {
		prefix = "legacy-"
	}
	return prefix + hex.EncodeToString(sum[:8])
}

// current is rc in the present vocabulary. Records written before
// hivecommons/hive#22873 stored a role the relay never reported as unknown:
// at that version the hub only ever recorded enabled, disabled or "" (an
// advisor used earlier carries its model and records as enabled), so a
// non-legacy unknown role was always unreported. Reading it as unreported,
// with the identity re-derived, keeps old and new runs of one configuration
// in one row. Legacy views are returned unchanged.
func (rc RunConfig) current() RunConfig {
	if rc.Legacy || rc.Version != 1 {
		return rc
	}
	changed := false
	if rc.Prewalk.State == runRoleStateUnknown {
		rc.Prewalk.State, changed = runRoleStateUnreported, true
		if rc.Usage.Planner == runRoleUnknown {
			rc.Usage.Planner = runRoleUnreported
		}
	}
	if rc.Advisor.State == runRoleStateUnknown {
		rc.Advisor.State, changed = runRoleStateUnreported, true
		if rc.Usage.Advisor == runRoleUnknown {
			rc.Usage.Advisor = runRoleUnreported
		}
	}
	if !changed {
		return rc
	}
	return rc.finalize()
}

// finalize fills the derived fields (Mode, ID).
func (rc RunConfig) finalize() RunConfig {
	rc.Mode = runConfigMode(rc.Prewalk.State, rc.Advisor.State)
	rc.ID = runConfigID(rc)
	return rc
}

// runConfigLocked captures the run configuration of the task taskID that c
// holds or just finished. The caller holds c.mu (or is otherwise the only
// writer). completed says the relay reported the task done, which is
// evidence that the solo executor did run.
//
// The executor is the prewalk executor when a prewalk pair is configured,
// not whichever model happened to be running when the run ended: a
// planning-only failure still names the executor that was configured, and
// records it as not observed.
func (h *ContributeWSHub) runConfigLocked(c *ContributorConnection, taskID string, completed bool) *RunConfig {
	if c == nil {
		return nil
	}
	rc := RunConfig{
		Version:        runConfigVersion,
		Backend:        c.cliBackend,
		ExecutorModel:  c.model,
		ExecutorEffort: c.reasoningEffort,
		Prewalk:        RunConfigRole{State: normalizeRunRoleState(c.prewalk.State)},
		Advisor:        RunConfigRole{State: normalizeRunRoleState(c.advisorState)},
	}
	// An advisor model with no state came from a relay that predates the
	// explicit state; sending the model is what "enabled" meant then (such a
	// relay is recorded as enabled already). An advisor used earlier in the
	// run but off now (#21979) normalizes to unknown here too, and it did
	// take part in the run.
	if rc.Advisor.State != roleStateEnabled && rc.Advisor.State != roleStateDisabled && c.advisorModel != "" {
		rc.Advisor.State = roleStateEnabled
	}
	if rc.Advisor.State == roleStateEnabled {
		rc.Advisor.Model, rc.Advisor.Effort = c.advisorModel, c.advisorEffort
	}
	sawProgress := taskID != "" && c.tmuxOutputTask == taskID
	handoff := h.prewalkHandoffSeen(taskID)
	// An observed handoff is explicit evidence that prewalk ran, even when
	// the pair is no longer on the connection.
	if handoff && rc.Prewalk.State != roleStateDisabled {
		rc.Prewalk.State = roleStateEnabled
	}
	if c.prewalk.paired() {
		rc.Prewalk.State = roleStateEnabled
		rc.Prewalk.Model, rc.Prewalk.Effort = c.prewalk.PlannerModel, c.prewalk.PlannerEffort
		rc.ExecutorModel, rc.ExecutorEffort = c.prewalk.ExecutorModel, c.prewalk.ExecutorEffort
		switch {
		case handoff:
			rc.Usage.Planner, rc.Usage.Executor = runRoleUsed, runRoleUsed
		case sawProgress && c.prewalk.Phase == prewalkPhasePlanning:
			rc.Usage.Planner, rc.Usage.Executor = runRoleUsed, runRoleNotObserved
		default:
			rc.Usage.Planner, rc.Usage.Executor = runRoleNotObserved, runRoleNotObserved
		}
	} else {
		// Enabled with no reported pair names no planner, so nothing tells
		// its work apart from the executor's: unknown, unless a handoff
		// showed the planner ran. A relay that never reported prewalk
		// leaves it unreported.
		switch {
		case rc.Prewalk.State == roleStateDisabled:
			rc.Usage.Planner = runRoleOff
		case rc.Prewalk.State == runRoleStateUnreported:
			rc.Usage.Planner = runRoleUnreported
		case handoff:
			rc.Usage.Planner = runRoleUsed
		default:
			rc.Usage.Planner = runRoleUnknown
		}
		if completed || sawProgress {
			rc.Usage.Executor = runRoleUsed
		} else {
			rc.Usage.Executor = runRoleNotObserved
		}
	}
	switch rc.Advisor.State {
	case roleStateDisabled:
		rc.Usage.Advisor = runRoleOff
	case roleStateEnabled:
		// The relay does not report advisor invocations, so an enabled
		// advisor is configured, not observed.
		rc.Usage.Advisor = runRoleNotObserved
	case runRoleStateUnreported:
		rc.Usage.Advisor = runRoleUnreported
	default:
		rc.Usage.Advisor = runRoleUnknown
	}
	out := rc.finalize()
	return &out
}

// legacyRunConfig is the view of a record written before RunConfig existed.
// Prewalk is unknown (it was never recorded); the advisor is enabled only
// when the record named one, and unknown otherwise: missing metadata is not
// evidence that assistance was off.
func legacyRunConfig(rec TaskRunRecord) RunConfig {
	rc := RunConfig{
		Legacy:         true,
		Backend:        rec.Backend,
		ExecutorModel:  rec.Model,
		ExecutorEffort: rec.Effort,
		Prewalk:        RunConfigRole{State: runRoleStateUnknown},
		Advisor:        RunConfigRole{State: runRoleStateUnknown},
		Usage:          RunConfigUsage{Executor: runRoleUnknown, Planner: runRoleUnknown, Advisor: runRoleUnknown},
	}
	if rec.AdvisorModel != "" {
		rc.Advisor = RunConfigRole{State: roleStateEnabled, Model: rec.AdvisorModel, Effort: rec.AdvisorEffort}
	}
	return rc.finalize()
}

// EffectiveRunConfig is the record's run configuration: the stored one (in
// the current vocabulary), or the legacy/unknown view for a record that
// predates it.
func (rec TaskRunRecord) EffectiveRunConfig() RunConfig {
	if rec.RunConfig != nil {
		return rec.RunConfig.current()
	}
	return legacyRunConfig(rec)
}

// OrchestratorLabel renders the planner/executor pair of an agy
// Orchestrator run, e.g. "Orchestrator (gemini-4-neon (high) planner,
// gemini-4-hydrogen (low) executor)" (hivecommons/hive#23577). Empty when
// the executor is not an Orchestrator id and no pair is recorded. An
// Orchestrator run with no recorded pair (a trailer written before the
// pair keys existed, or a contributor run) reads both members unknown:
// naming the pair unknown is evidence, guessing it would not be.
func (rc RunConfig) OrchestratorLabel() string {
	if !modelfamily.IsOrchestrator(rc.ExecutorModel) &&
		rc.OrchestratorPlanner == "" && rc.OrchestratorExecutor == "" &&
		rc.OrchestratorPlannerEffort == "" && rc.OrchestratorExecutorEffort == "" {
		return ""
	}
	planner := runConfigModelEffort(rc.OrchestratorPlanner, rc.OrchestratorPlannerEffort)
	executor := runConfigModelEffort(rc.OrchestratorExecutor, rc.OrchestratorExecutorEffort)
	return "Orchestrator (" + planner + " planner, " + executor + " executor)"
}

// Label renders the configuration for a person, naming every role and its
// effort, e.g.
//
//	omp | executor: ollama/qwen (high) | prewalk: openai-codex/luna (max), used | advisor: off
//
// A role the relay did not report reads "not reported", and when neither was
// reported the two collapse into one "roles: not reported" field, so a
// backend whose relay has no prewalk/advisor detector does not look as
// though Hive checked and failed (#22873):
//
//	claude | executor: claude-opus-5-5 (high) | roles: not reported
func (rc RunConfig) Label() string {
	role := func(r RunConfigRole, usage string) string {
		switch r.State {
		case roleStateDisabled:
			return "off"
		case roleStateEnabled:
			s := runConfigModelEffort(r.Model, r.Effort)
			if usage == runRoleUsed {
				return s + ", used"
			}
			if usage == runRoleNotObserved {
				return s + ", configured, not observed"
			}
			return s
		case runRoleStateUnreported:
			return "not reported"
		}
		return "unknown"
	}
	backend := rc.Backend
	if backend == "" {
		backend = "unknown backend"
	}
	parts := []string{}
	if rc.Legacy {
		parts = append(parts, "legacy")
	}
	parts = append(parts,
		backend,
		"executor: "+runConfigModelEffort(rc.ExecutorModel, rc.ExecutorEffort),
	)
	if orch := rc.OrchestratorLabel(); orch != "" {
		parts = append(parts, "orchestrator: "+orch)
	}
	if rc.Prewalk.State == runRoleStateUnreported && rc.Advisor.State == runRoleStateUnreported {
		parts = append(parts, "roles: not reported")
	} else {
		parts = append(parts,
			"prewalk: "+role(rc.Prewalk, rc.Usage.Planner),
			"advisor: "+role(rc.Advisor, rc.Usage.Advisor),
		)
	}
	return strings.Join(parts, " | ")
}
