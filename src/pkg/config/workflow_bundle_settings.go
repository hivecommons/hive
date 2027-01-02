package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// This file resolves the settings a workflow bundle may declare
// (hivecommons/hive#28663) against the hive's own: the worker lane's mode
// and clocks, the agent cadences and the role policies. Each resolver
// takes the compiled workflowmodel.Profile bound to the repository and the
// hive's own answer, and returns the effective one: the bundle's
// declaration where it makes one, the hive's setting everywhere the bundle
// leaves it out. hive-default and every workflow that declares none of a
// field keep the hive's setting, so no hive changes behaviour by existing.
//
// The caps the issue and the owner's 2026-12-30 decision put on a bundle:
// the hive's budget limits stay above any bundle (the governor's budget
// gate vetoes a due kick whatever declared its cadence); and a cadence or
// a role policy from a bundle never gives an agent more than its mode at
// the repository's ACMM level — a cadence may only change when an agent
// wakes, never what it may do, and a named policy that would lift an
// agent past the mode in force for the repository does not apply.

// EffectiveWorkerModeFor resolves the worker mode the repository's
// workflow runs: the workflow's declaration, or the hive's
// hub.workflow_mode when it declares none.
func (c *Config) EffectiveWorkerModeFor(p *workflowmodel.Profile) string {
	if c == nil {
		return DefaultWorkflowMode
	}
	return p.EffectiveWorkerMode(c.HubView().EffectiveWorkflowMode())
}

// SimpleWorkflowFor reports whether the repository's workflow runs the
// simple worker lane.
func (c *Config) SimpleWorkflowFor(p *workflowmodel.Profile) bool {
	if c == nil {
		return false
	}
	return p.SimpleWorkflow(c.HubView().SimpleWorkflow())
}

// SimpleParkedFixEnabledFor resolves hub.simple_parked_fix for the
// repository's workflow: its declaration, or the hive's setting. As the
// hive's own resolver does, it is on only in the simple workflow.
func (c *Config) SimpleParkedFixEnabledFor(p *workflowmodel.Profile) bool {
	if !c.SimpleWorkflowFor(p) {
		return false
	}
	if p == nil || p.Worker == nil || p.Worker.SimpleParkedFix == nil {
		if c == nil {
			return DefaultSimpleParkedFix
		}
		// The raw setting, not the hive's own SimpleParkedFixEnabled:
		// that resolver couples the answer to the hive's workflow mode,
		// which the gate above already resolved for the workflow, so a
		// workflow that switches a detailed hive to simple keeps the
		// hive's simple_parked_fix instead of losing it.
		return c.HubView().rawSimpleParkedFixEnabled()
	}
	return *p.Worker.SimpleParkedFix
}

// PRWaitOwnDraftIdleAfterFor resolves hub.pr_wait_own_draft_idle for the
// repository's workflow. ok is false when the effective setting is "off":
// such a draft is then never offered.
func (c *Config) PRWaitOwnDraftIdleAfterFor(p *workflowmodel.Profile) (after time.Duration, ok bool) {
	if p == nil || p.Worker == nil || p.Worker.PRWaitOwnDraftIdle == nil {
		if c == nil {
			return DefaultPRWaitOwnDraftIdle, true
		}
		return c.HubView().PRWaitOwnDraftIdleAfter()
	}
	w := p.Worker.PRWaitOwnDraftIdle
	return w.Wait, w.On
}

// DraftTakeoverEnabledFor reports whether the hive takes over a
// contributor's draft nobody moves on the repository's workflow. The
// takeover opens another draft, so only take over when workers can be
// offered the copy: the simple worker lane offers it, and in detailed
// mode the hive-authored rework lane does while the hive's
// contribute.hive_authored_rework is on — the same disjunction the hive's
// own DraftTakeoverEnabled uses, so a workflow that changes only the mode
// cannot switch the takeover off.
func (c *Config) DraftTakeoverEnabledFor(p *workflowmodel.Profile) bool {
	_, offered := c.PRWaitOwnDraftIdleAfterFor(p)
	if !offered {
		return false
	}
	if c == nil {
		return true // contribute.hive_authored_rework defaults on
	}
	return c.SimpleWorkflowFor(p) || c.Contribute.HiveAuthoredReworkEnabled()
}

// EffectivePRWaitOfferLimitFor resolves hub.pr_wait_offer_limit for the
// repository's workflow.
func (c *Config) EffectivePRWaitOfferLimitFor(p *workflowmodel.Profile) time.Duration {
	if p != nil && p.Worker != nil && p.Worker.PRWaitOfferLimit != nil {
		return *p.Worker.PRWaitOfferLimit
	}
	if c == nil {
		return DefaultPRWaitOfferLimit
	}
	return c.HubView().EffectivePRWaitOfferLimit()
}

// EffectivePRWaitRecheckFor resolves hub.pr_wait_recheck for the
// repository's workflow.
func (c *Config) EffectivePRWaitRecheckFor(p *workflowmodel.Profile) time.Duration {
	if p != nil && p.Worker != nil && p.Worker.PRWaitRecheck != nil {
		return *p.Worker.PRWaitRecheck
	}
	if c == nil {
		return DefaultPRWaitRecheck
	}
	return c.HubView().EffectivePRWaitRecheck()
}

// EffectivePRTakeoverLimitFor resolves hub.pr_takeover_limit for the
// repository's workflow. on is false when it is negative: no pull request
// is offered again, and its owner is asked.
func (c *Config) EffectivePRTakeoverLimitFor(p *workflowmodel.Profile) (limit int, on bool) {
	if p != nil && p.Worker != nil && p.Worker.PRTakeoverLimit != nil {
		return max(*p.Worker.PRTakeoverLimit, 0), *p.Worker.PRTakeoverLimit >= 0
	}
	if c == nil {
		return DefaultPRTakeoverLimit, true
	}
	return c.HubView().EffectivePRTakeoverLimit()
}

// The bundle resolvers below fall back to the hive's raw setting for a
// field, never to the hive's own coupled resolver for it: the gate at the
// top of each resolver has already composed the clocks above that field
// with the workflow's declarations, so a coupled fallback would switch an
// upstream clock the workflow re-enabled back off. Each raw helper reads
// one setting alone — its "off" form and its value — with nothing above
// it re-checked.

// rawSimpleParkedFixEnabled reads hub.simple_parked_fix alone, without the
// workflow-mode coupling of SimpleParkedFixEnabled.
func (h HubConfig) rawSimpleParkedFixEnabled() bool {
	if h.SimpleParkedFix == nil {
		return DefaultSimpleParkedFix
	}
	return *h.SimpleParkedFix
}

// rawPRCopyAfterWait reads hub.pr_copy_after alone, without the takeover
// coupling of PRCopyAfterWait.
func (h HubConfig) rawPRCopyAfterWait() (wait time.Duration, on bool) {
	if strings.EqualFold(strings.TrimSpace(h.PRCopyAfter), PRWaitOff) {
		return 0, false
	}
	return parseDurationOr(h.PRCopyAfter, DefaultPRCopyAfter), true
}

// rawPRStuckAfterWait reads hub.pr_stuck_after alone, without the copy
// coupling of PRStuckAfterWait.
func (h HubConfig) rawPRStuckAfterWait() (wait time.Duration, on bool) {
	if strings.EqualFold(strings.TrimSpace(h.PRStuckAfter), PRWaitOff) {
		return 0, false
	}
	return parseDurationOr(h.PRStuckAfter, DefaultPRStuckAfter), true
}

// PRCopyAfterWaitFor resolves hub.pr_copy_after for the repository's
// workflow. on is false when it is "off", or when the effective takeover
// limit switches every takeover off.
func (c *Config) PRCopyAfterWaitFor(p *workflowmodel.Profile) (wait time.Duration, on bool) {
	if _, takeovers := c.EffectivePRTakeoverLimitFor(p); !takeovers {
		return 0, false
	}
	if p != nil && p.Worker != nil && p.Worker.PRCopyAfter != nil {
		return p.Worker.PRCopyAfter.Wait, p.Worker.PRCopyAfter.On
	}
	if c == nil {
		return DefaultPRCopyAfter, true
	}
	// The raw setting, not the hive's own PRCopyAfterWait: that resolver
	// couples the copy clock to the hive's takeover limit, which the gate
	// above already resolved for the workflow, so a workflow that
	// re-enables takeovers the hive switched off keeps the hive's copy
	// clock instead of losing it.
	return c.HubView().rawPRCopyAfterWait()
}

// PRStuckAfterWaitFor resolves hub.pr_stuck_after for the repository's
// workflow. on is false when it is "off", or when the effective copy clock
// leaves no step to take.
func (c *Config) PRStuckAfterWaitFor(p *workflowmodel.Profile) (wait time.Duration, on bool) {
	if _, copies := c.PRCopyAfterWaitFor(p); !copies {
		return 0, false
	}
	if p != nil && p.Worker != nil && p.Worker.PRStuckAfter != nil {
		return p.Worker.PRStuckAfter.Wait, p.Worker.PRStuckAfter.On
	}
	if c == nil {
		return DefaultPRStuckAfter, true
	}
	// The raw setting, not the hive's own PRStuckAfterWait: that resolver
	// couples the stuck clock to the hive's own copy clock, which the gate
	// above already resolved for the workflow, so a workflow that switches
	// the copy on where the hive switched it off keeps the hive's stuck
	// clock instead of losing it.
	return c.HubView().rawPRStuckAfterWait()
}

// EffectivePRRetryPauseMaxFor resolves hub.pr_retry_pause_max for the
// repository's workflow.
func (c *Config) EffectivePRRetryPauseMaxFor(p *workflowmodel.Profile) time.Duration {
	if p != nil && p.Worker != nil && p.Worker.PRRetryPauseMax != nil {
		return *p.Worker.PRRetryPauseMax
	}
	if c == nil {
		return DefaultPRRetryPauseMax
	}
	return c.HubView().EffectivePRRetryPauseMax()
}

// CadenceFromSpec converts a workflow's declared cadence value to the
// governor's own Cadence, validating it with the same rules the hive's
// setting follows — and, for the string form, that the interval is one the
// governor can read (CompileCadences refuses it at compile time; this
// keeps a hand-built profile honest too).
func CadenceFromSpec(v workflowmodel.CadenceValue) (Cadence, error) {
	obj := cadenceObject{Interval: strings.TrimSpace(v.Interval), Times: v.Times, Days: v.Days, TZ: strings.TrimSpace(v.TZ), Cron: strings.TrimSpace(v.Cron)}
	var c Cadence
	if !v.IsObject() {
		c = NewIntervalCadence(v.Interval)
	} else {
		b, err := json.Marshal(obj)
		if err != nil {
			return "", err
		}
		c = Cadence(cadenceObjectPrefix + string(b))
	}
	if err := c.Validate(); err != nil {
		return "", err
	}
	if c.Mode() == CadenceModeInterval && !c.IsPaused() {
		if d, err := time.ParseDuration(c.Interval()); err != nil || d <= 0 {
			return "", fmt.Errorf("interval %q is not a positive duration or a pause keyword", c.Interval())
		}
	}
	return c, nil
}

// CadenceFor resolves the cadence an agent runs on in governor mode for a
// repository whose workflow is p: the workflow's declaration where it
// makes one, else the hive's own table. The ACMM cap: a bundle never
// summons an agent the hive's own cadence table does not run, and what an
// agent may do stays capped by its mode at the repository's level whatever
// its cadence wakes it for.
func (c *Config) CadenceFor(p *workflowmodel.Profile, modeName, agentName, baseName string) (Cadence, bool) {
	if c == nil {
		return Cadence(""), false
	}
	hive, hiveOK := ResolveModeCadence(c.Governor.Modes, modeName, agentName, baseName)
	if p == nil {
		return hive, hiveOK
	}
	declared, ok := p.CadenceFor(modeName, agentName, baseName)
	if !ok {
		return hive, hiveOK
	}
	if !hiveOK || hive.IsPaused() {
		// The hive's table runs no live cadence for the agent: the
		// level's roster does not include it, or the operator paused or
		// switched it off. A bundle cannot add an agent or un-pause one,
		// so its declaration does not apply and the hive's cadence stands.
		return hive, hiveOK
	}
	cad, err := CadenceFromSpec(declared)
	if err != nil {
		// An unreadable declaration falls back to the hive's cadence
		// rather than pausing the agent silently.
		return hive, hiveOK
	}
	return cad, true
}

// CadenceAcrossRepos resolves the cadence for one kick of an agent that
// serves repositories on several workflows. Whose cadence applies is the
// rule this implements (hivecommons/hive#28663 asks for one to be
// proposed): the least frequent cadence among the workflows the kick
// serves — a workflow that pauses the agent pauses the shared kick — so no
// repository's workflow makes the agent run more often than every bound
// workflow allows. The hive's budget gate stays above the answer, as it
// does above every cadence. A repository's own kick (governor
// cadence_scope per_repo) uses CadenceFor with that repository's workflow
// alone.
func (c *Config) CadenceAcrossRepos(profiles []*workflowmodel.Profile, modeName, agentName, baseName string, now time.Time) (Cadence, bool) {
	if c == nil {
		return Cadence(""), false
	}
	hive, hiveOK := ResolveModeCadence(c.Governor.Modes, modeName, agentName, baseName)
	if len(profiles) == 0 {
		return hive, hiveOK
	}
	var best Cadence
	var bestPeriod time.Duration
	haveBest := false
	for _, p := range profiles {
		cad, ok := c.CadenceFor(p, modeName, agentName, baseName)
		if !ok || cad.IsPaused() {
			return cad, false
		}
		// A cadence with no period to rank by — continuous above all —
		// runs the agent at least as often as any timed one, so it
		// ranks as the most frequent and never wins the least-frequent
		// pick. The comparison is on the period alone, so the answer
		// does not depend on the order the workflows are listed in.
		period := cadencePeriod(cad, now)
		if !haveBest || period > bestPeriod {
			best, bestPeriod, haveBest = cad, period, true
		}
	}
	return best, true
}

// cadencePeriod ranks one cadence against another for the least-frequent
// pick: its period when it has one, else zero. Continuous and unreadable
// cadences have no period, and run the agent at least as often as any
// timed one, so they rank as the most frequent.
func cadencePeriod(cad Cadence, now time.Time) time.Duration {
	if period, ok := cad.Period(now); ok {
		return period
	}
	return 0
}

// rolePolicyModeLadder maps a policy name's mode suffix to the interaction
// mode it describes, mirroring the ACMM packs' naming
// (scanner-advisory.md, scanner-issues.md, scanner-holdgated.md,
// scanner-automerge.md, ci-maintainer-full.md). A name without a known
// suffix names no mode: the write-mode seams around the prompt hold
// whatever the template says, so it applies uncapped by this ladder.
var rolePolicyModeLadder = []struct {
	suffix string
	mode   crux.AgentMode
}{
	{"-advisory", crux.ModeAdvisory},
	{"-issues", crux.ModeIssuesOnly},
	{"-holdgated", crux.ModeIssuesAndPRs},
	{"-automerge", crux.ModeIssuesPRsMerge},
	{"-full", crux.ModeIssuesPRsMerge},
}

// rolePolicyMode returns the mode a policy name describes, and whether it
// names one.
func rolePolicyMode(name string) (crux.AgentMode, bool) {
	for _, rung := range rolePolicyModeLadder {
		if strings.Contains(name, rung.suffix+".") {
			return rung.mode, true
		}
	}
	return crux.ModeAdvisory, false
}

// agentModeForRepo is the agent's interaction mode in force for a
// repository: the lower of its configured mode and the repository's
// effective ACMM level's default for the agent.
func (c *Config) agentModeForRepo(agent, repo string) crux.AgentMode {
	mode := c.AgentInteractionMode(agent)
	level := c.EffectiveACMMLevelForRepo(repo)
	if level <= 0 {
		return mode
	}
	levelDefault := crux.DefaultAgentMode(agent, level)
	if levelDefault < mode {
		return levelDefault
	}
	return mode
}

// RolePolicyFor resolves the role policy an agent runs with on a
// repository whose workflow is p: the workflow's named policy where it
// names one that the repository's mode in force allows, else the hive's
// own choice (ok is false). The cap: a role policy from a bundle never
// gives an agent more than its mode at the repository's ACMM level — a
// policy that names a higher rung of the ladder than the agent's mode in
// force does not apply, and the write-mode seams around the prompt hold
// whatever a template says.
func (c *Config) RolePolicyFor(p *workflowmodel.Profile, repo, agent string) (string, bool) {
	if c == nil || p == nil {
		return "", false
	}
	name, ok := p.RolePolicyFor(agent)
	if !ok {
		return "", false
	}
	if mode, known := rolePolicyMode(name); known && mode > c.agentModeForRepo(agent, repo) {
		return "", false
	}
	return name, true
}
