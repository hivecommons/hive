package config

import (
	"strings"
	"time"
)

// DecisionsConfig (top-level `decisions:`) tunes how decisions on items parked
// at stage/085-needs-decision / 045 are recorded.
type DecisionsConfig struct {
	// Delegate is the "Let hive decide" owner-delegate decider.
	Delegate DelegateDecisionConfig `yaml:"delegate,omitempty" json:"delegate,omitempty"`
	// OwnerActionNudgeInterval (`decisions.owner_action_nudge_interval`) is
	// how often a needs-decision item whose action is a one-shot owner write
	// (repo settings, org config) is re-nudged instead of being held for the
	// full cooldown (hivecommons/hive#21368). A Go duration string; default 72h.
	OwnerActionNudgeInterval string `yaml:"owner_action_nudge_interval,omitempty" json:"owner_action_nudge_interval,omitempty"`
	// GateProposal (`decisions.gate_proposal:`) gates the stale gate-proposal
	// sweep (hivecommons/hive#24267, RFC #24265 item 2). Default off.
	GateProposal GateProposalConfig `yaml:"gate_proposal,omitempty" json:"gate_proposal,omitempty"`
	// FiledForHelp (`decisions.filed_for_help:`) gates the filed-for-help
	// close-release sweep (hivecommons/hive#24307, RFC #24265). Default off.
	FiledForHelp FiledForHelpDecisionsConfig `yaml:"filed_for_help,omitempty" json:"filed_for_help,omitempty"`
	// InfraRetest (`decisions.infra_retest:`) gates the one automatic
	// /retest for a head whose every red CI triage diagnosed as
	// infrastructure (hivecommons/hive#24307, RFC #24265). Default off.
	InfraRetest InfraRetestConfig `yaml:"infra_retest,omitempty" json:"infra_retest,omitempty"`
	// FixLoop (`decisions.fix_loop:`) gates the fix-loop stall detector
	// (hivecommons/hive#24842, RFC #24265). Default off.
	FixLoop FixLoopDecisionsConfig `yaml:"fix_loop,omitempty" json:"fix_loop,omitempty"`
	// OneRule (`decisions.one_rule:`) tunes the one rule that says when the
	// hive asks a person (hivecommons/hive#27691). Unset means the rule
	// reports what it would change and changes nothing.
	OneRule *OneRuleConfig `yaml:"one_rule,omitempty" json:"one_rule,omitempty"`
	// BoardVerdict (`decisions.board_verdict`) picks the answer the activity
	// monitor's board and the decision endpoint show (hivecommons/hive#28657):
	// `legacy` keeps the answers the row pipeline works out today, `evaluate`
	// takes the ask, the buttons, the hold, readiness and the row's words from
	// the one forge-neutral verdict (stageengine.Evaluate). Default `legacy`
	// until the new answer has run on the owner's hive; the setting is the
	// roll back.
	BoardVerdict string `yaml:"board_verdict,omitempty" json:"board_verdict,omitempty"`
	// WorkerVerdict (`decisions.worker_verdict`) picks the answer the worker
	// lanes read for whether an item is offered, and to whom
	// (hivecommons/hive#28659): `legacy` keeps the admission ladder's answer,
	// `report` keeps it and logs every item the one verdict
	// (stageengine.Evaluate) would offer differently, and `evaluate` withholds
	// what the verdict does not hand to a contributor. Default `legacy`; the
	// setting is the roll back.
	WorkerVerdict string `yaml:"worker_verdict,omitempty" json:"worker_verdict,omitempty"`
}

// FixLoopDecisionsConfig (`decisions.fix_loop:`) gates the fix-loop stall
// detector (hivecommons/hive#24842): a hive PR whose CI is red and whose head
// has not moved for stall_after has a dead fix loop (the lane's agent died
// mid-cycle), even while the hive's comment stream on it stays active. Past
// stall_after the detector raises one operator-visible dashboard alert per
// PR and records one audit event per stalled head. With redispatch set it also
// kicks the stalled PR's agent once per head. It never pushes, comments,
// labels or releases a claim.
type FixLoopDecisionsConfig struct {
	// StallAfter (`decisions.fix_loop.stall_after`) is how long a red hive PR
	// may keep the same head before it is reported as stalled. A Go duration
	// string. Default "" keeps the detector OFF (opt-in, #24842); "2h" is the
	// suggested setting and "0" also disables it.
	StallAfter string `yaml:"stall_after,omitempty" json:"stall_after,omitempty"`
	// Redispatch (`decisions.fix_loop.redispatch`) additionally kicks the
	// stalled PR's agent once per stalled head. Default false (opt-in); it
	// has no effect while stall_after is unset.
	Redispatch bool `yaml:"redispatch,omitempty" json:"redispatch,omitempty"`
}

// StallAfterDuration parses StallAfter. Unset, unparsable, zero and negative
// values all mean disabled, so a bad value cannot turn the detector on.
func (c FixLoopDecisionsConfig) StallAfterDuration() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.StallAfter))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// FiledForHelpDecisionsConfig (`decisions.filed_for_help:`) gates the sweep
// that releases a filed-for-help marker once its issue closes
// (hivecommons/hive#24307): the marker binds the filer out while the issue
// waits for outside help, but it outlives that reason, parking PRs at
// stage/085 and refusing the filer's own PR-open long after the issue has
// closed. With release_on_close set, a sweep strips the marker from every
// closed issue that still carries one and posts one release note, so the
// gates that read the issue body live find nothing to hold the PRs with.
// The sweep never un-parks a PR, labels or closes anything itself: the PRs
// release on their own next pass once the marker is gone.
type FiledForHelpDecisionsConfig struct {
	// ReleaseOnClose (`decisions.filed_for_help.release_on_close`) turns the
	// close-release sweep on. Default false keeps it OFF (the feature ships
	// opt-in, #24307); true is the recommended setting once an operator has
	// accepted the note the sweep posts.
	ReleaseOnClose bool `yaml:"release_on_close,omitempty" json:"release_on_close,omitempty"`
}

// InfraRetestConfig (`decisions.infra_retest:`) gates the one automatic
// /retest for diagnosed infra-outage reds (hivecommons/hive#24307): a head
// whose every failing check an agent triaged as infrastructure
// (`hive-ci-transient` markers) but whose reds are external CI (no failed
// GitHub Actions run the hive could re-run itself) sat for a maintainer's
// /retest during the prow minio outage while the diagnosis was already on
// record. With enabled set, the hive posts one /retest comment per head,
// through the ci_rerun write-back gate and the same once-per-head ledger
// discipline as its Actions re-run, and records it in the audit log. The
// comment only clears CI where the external system trusts the hive's
// account; elsewhere it is a visible, audited no-op.
type InfraRetestConfig struct {
	// Enabled (`decisions.infra_retest.enabled`) permits the one /retest
	// comment per head. Default false keeps today's behaviour exactly (the
	// fix loop or the red-CI hand-off resumes on the head).
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// GateProposalConfig (`decisions.gate_proposal:`) gates the stale
// gate-proposal sweep (hivecommons/hive#24267, RFC #24265 item 2): a gate
// proposal an agent lane filed parked at stage/045-needs-decision must
// implement-or-decide, not sit indefinitely. Past stale_after, a gate
// proposal with no `Risk: owner-only` rationale and no implementing pull
// request gets one note (edited in place) naming the two ways out. The sweep
// never un-parks, labels or closes the issue; it only surfaces the parked
// proposal so it cannot silently accumulate in needs-human.
type GateProposalConfig struct {
	// StaleAfter (`decisions.gate_proposal.stale_after`) is how long a gate
	// proposal may sit parked before the sweep surfaces it. A Go duration
	// string. Default "" keeps the sweep OFF (the feature ships opt-in,
	// #24267); "168h" (7 days) is the recommended setting and "0" also
	// disables it.
	StaleAfter string `yaml:"stale_after,omitempty" json:"stale_after,omitempty"`
}

// GateProposalStaleAfterDuration parses StaleAfter. Unset, unparsable, zero
// and negative values all mean disabled: the sweep is strictly opt-in, and a
// bad value must not turn it on (or shorten its age) by accident.
func (c GateProposalConfig) StaleAfterDuration() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.StaleAfter))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// DefaultOwnerActionNudgeInterval is the owner_action_nudge_interval default.
const DefaultOwnerActionNudgeInterval = 72 * time.Hour

// OwnerActionNudgeIntervalDuration parses OwnerActionNudgeInterval, falling
// back to the default when unset or unparsable.
func (c DecisionsConfig) OwnerActionNudgeIntervalDuration() time.Duration {
	return parseDurationOr(c.OwnerActionNudgeInterval, DefaultOwnerActionNudgeInterval)
}

// DelegateDecisionConfig (`decisions.delegate:`) gates the activity monitor's
// "Let hive decide" action: the hive decides a needs-human item itself under
// the owner-delegate policy (pkg/delegatedecision.PolicyText) and records it
// as a human decision would be. Default ON, the same default-on `*bool`
// pattern as stage adoption and good-first-issue: the owner's standing
// instruction is that the hive decides for him. `enabled: false` turns the
// action off hive-wide (the menu entry greys out and the endpoint answers
// 403); `repos.<owner/repo>.enabled` overrides per repository.
type DelegateDecisionConfig struct {
	// Enabled turns the delegate on. nil = true. Read via IsEnabledFor.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos holds per-repository overrides keyed by `owner/repo` or bare
	// repo name (matched case-insensitively, exact slug first).
	Repos map[string]DelegateDecisionRepoConfig `yaml:"repos,omitempty" json:"repos,omitempty"`
	// LLM is the model step for the non-mechanical cases. A pointer so an
	// unset block leaves the serialised config unchanged.
	LLM *DelegateDecisionLLMConfig `yaml:"llm,omitempty" json:"llm,omitempty"`
	// EffectTimeout (`decisions.delegate.effect_timeout`) is how long a
	// recorded delegated decision may go without its expected effect (the
	// stage or label change, merge, close, or fresh PR) before the hive
	// calls it stuck: the row action reports `no-effect` with the plain
	// reason and the concrete options, and a follow-up comment says so on
	// the PR (hivecommons/hive#14822). A Go duration string; default 30m.
	EffectTimeout string `yaml:"effect_timeout,omitempty" json:"effect_timeout,omitempty"`
	// AuthorSilenceTimeout (`decisions.delegate.author_silence_timeout`) is
	// how long a recorded "ask the author to fix CI" direction may sit with
	// no new commit and no author reply before the row moves from waiting
	// on the author to offering adoption ("adopt due to no response"). The
	// window is judged from the direction's recorded time, and a new commit
	// on the branch ends the wait immediately. A Go duration string;
	// default 6h.
	AuthorSilenceTimeout string `yaml:"author_silence_timeout,omitempty" json:"author_silence_timeout,omitempty"`
	// PreviewBudget (`decisions.delegate.preview_budget`) bounds how long the
	// "Let hive decide" preview (POST .../decide-delegated/plan) holds a
	// request open while the hive reads the item from the forge. Past it the
	// preview answers "still reading" and the dashboard asks again, joining
	// the read already in flight, so the dialog never sits on a silent
	// spinner. A Go duration string; default 3s.
	PreviewBudget string `yaml:"preview_budget,omitempty" json:"preview_budget,omitempty"`
	// RequiresHumanDefaultApprove (`decisions.delegate.requires_human_default_approve`)
	// extends the delegate's default-approve to a PR the review swarm parked
	// on `requires_human` with nothing left to answer: zero findings and no
	// open question on the current head, a role/trusted author, green
	// checks, DCO passing, no sentinel alert, no provenance or licence call,
	// and a soak with no new findings (hivecommons/hive#22003). A pointer
	// so an unset block leaves the serialised config unchanged. Default OFF:
	// it loosens a human gate, so an operator opts in.
	RequiresHumanDefaultApprove *RequiresHumanDefaultApproveConfig `yaml:"requires_human_default_approve,omitempty" json:"requires_human_default_approve,omitempty"`
}

// RequiresHumanDefaultApproveConfig is
// `decisions.delegate.requires_human_default_approve:`.
type RequiresHumanDefaultApproveConfig struct {
	// Enabled turns the rule on. nil = false.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Soak is how long the head's requires_human verdict must stand with
	// no new findings before the delegate approves it. A Go duration
	// string; default 1h.
	Soak string `yaml:"soak,omitempty" json:"soak,omitempty"`
	// SensitiveSoak is the soak for a head that changes a sensitive path
	// (sentinel / security sensitive paths). A Go duration string; default
	// 4h, and never shorter than Soak.
	SensitiveSoak string `yaml:"sensitive_soak,omitempty" json:"sensitive_soak,omitempty"`
	// ReadOnlyScopes
	// (`decisions.delegate.requires_human_default_approve.read_only_scopes`)
	// extends the rule to the one head it always refused: one the security
	// review routed to a person. The release fires only when the entire
	// diff is workflow `permissions:` lines whose additions are at level
	// read — proved mechanically from the diff and from each workflow
	// before and after, never `write`, never `id-token`, no triggers, no
	// new actions — the security perspective is the only holdout, every
	// other perspective approved, and the head passes the rule's own gates
	// (trusted author who is not the owner, green checks, DCO, no sentinel
	// alert, the soak). Each release is recorded in the audit log
	// with the exact permission lines (hivecommons/hive#27328). Requires
	// Enabled. nil = false.
	ReadOnlyScopes *bool `yaml:"read_only_scopes,omitempty" json:"read_only_scopes,omitempty"`
}

// Defaults for RequiresHumanDefaultApproveConfig.
const (
	DefaultRequiresHumanDefaultApproveSoak          = time.Hour
	DefaultRequiresHumanDefaultApproveSensitiveSoak = 4 * time.Hour
)

// RequiresHumanDefaultApproveEnabled reports whether the rule is on
// (default off). The hive-wide / per-repo delegate switch still gates it.
func (c DelegateDecisionConfig) RequiresHumanDefaultApproveEnabled() bool {
	r := c.RequiresHumanDefaultApprove
	return r != nil && r.Enabled != nil && *r.Enabled
}

// RequiresHumanDefaultApproveReadOnlyScopesEnabled reports whether the
// read-only workflow permission release is on (default off). It extends the
// default-approve rule into security-routed heads, so the rule itself must
// be on too (RequiresHumanDefaultApproveEnabled); it loosens a human gate
// the owner accepted narrowly (hivecommons/hive#27328), so an operator opts
// in twice.
func (c DelegateDecisionConfig) RequiresHumanDefaultApproveReadOnlyScopesEnabled() bool {
	r := c.RequiresHumanDefaultApprove
	return r != nil && r.Enabled != nil && *r.Enabled && r.ReadOnlyScopes != nil && *r.ReadOnlyScopes
}

// RequiresHumanDefaultApproveSoaks returns the normal and sensitive-path
// soaks, falling back to the defaults when unset or unparsable. The
// sensitive soak is never shorter than the normal one.
func (c DelegateDecisionConfig) RequiresHumanDefaultApproveSoaks() (normal, sensitive time.Duration) {
	var r RequiresHumanDefaultApproveConfig
	if c.RequiresHumanDefaultApprove != nil {
		r = *c.RequiresHumanDefaultApprove
	}
	normal = parseDurationOr(r.Soak, DefaultRequiresHumanDefaultApproveSoak)
	sensitive = parseDurationOr(r.SensitiveSoak, DefaultRequiresHumanDefaultApproveSensitiveSoak)
	if sensitive < normal {
		sensitive = normal
	}
	return normal, sensitive
}

// DefaultDelegateDecisionEffectTimeout is the effect_timeout default.
const DefaultDelegateDecisionEffectTimeout = 30 * time.Minute

// EffectTimeoutDuration parses EffectTimeout, falling back to the default
// when unset or unparsable (a bad value must not make decisions look
// stuck instantly or never).
func (c DelegateDecisionConfig) EffectTimeoutDuration() time.Duration {
	raw := strings.TrimSpace(c.EffectTimeout)
	if raw == "" {
		return DefaultDelegateDecisionEffectTimeout
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultDelegateDecisionEffectTimeout
	}
	return d
}

// DefaultDelegateDecisionAuthorSilenceTimeout is the author_silence_timeout
// default: how long an "ask the author to fix CI" direction waits before the
// row offers adoption.
const DefaultDelegateDecisionAuthorSilenceTimeout = 6 * time.Hour

// AuthorSilenceTimeoutDuration parses AuthorSilenceTimeout, falling back to
// the default when unset or unparsable (a bad value must not make an author
// look silent at once or never).
func (c DelegateDecisionConfig) AuthorSilenceTimeoutDuration() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.AuthorSilenceTimeout))
	if err != nil || d <= 0 {
		return DefaultDelegateDecisionAuthorSilenceTimeout
	}
	return d
}

// DefaultDelegateDecisionPreviewBudget is the preview_budget default: how
// long the "Let hive decide" preview waits for the forge before it answers
// "still reading".
const DefaultDelegateDecisionPreviewBudget = 3 * time.Second

// PreviewBudgetDuration parses PreviewBudget, falling back to the default
// when unset or unparsable (a bad value must not make every preview read as
// slow, or hold the dialog open without bound).
func (c DelegateDecisionConfig) PreviewBudgetDuration() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.PreviewBudget))
	if err != nil || d <= 0 {
		return DefaultDelegateDecisionPreviewBudget
	}
	return d
}

// DelegateDecisionLLMConfig (`decisions.delegate.llm:`) gates the LLM-backed
// owner-delegate decider. It runs only when the rules-first decider falls
// through to the reversible default, and its result goes through the same
// safety rails. Default OFF: the conservative choice until an operator opts
// in. The model call uses the governor reviewer endpoint
// (governor.trajectory / governor.litellm); Model overrides the model.
type DelegateDecisionLLMConfig struct {
	// Enabled turns the LLM step on. nil = false.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Model overrides the reviewer model for the decider turn.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}

// LLMEnabled reports whether the LLM step is on (default off). The
// hive-wide / per-repo delegate switch still gates the whole action.
func (c DelegateDecisionConfig) LLMEnabled() bool {
	return c.LLM != nil && c.LLM.Enabled != nil && *c.LLM.Enabled
}

// LLMModel is the configured model override, "" when none.
func (c DelegateDecisionConfig) LLMModel() string {
	if c.LLM == nil {
		return ""
	}
	return strings.TrimSpace(c.LLM.Model)
}

// DelegateDecisionRepoConfig is one repository's override.
type DelegateDecisionRepoConfig struct {
	// Enabled overrides the hive-wide switch for this repository. nil
	// inherits.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports the hive-wide switch (default on).
func (c DelegateDecisionConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// IsEnabledFor reports whether the delegate may decide items in repo: the
// per-repo override when one is configured, else the hive-wide switch. Repo
// may be a bare name or owner/repo.
func (c DelegateDecisionConfig) IsEnabledFor(repo string) bool {
	repo = strings.TrimSpace(repo)
	bare := repo
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}
	for key, rc := range c.Repos {
		if strings.EqualFold(strings.TrimSpace(key), repo) && rc.Enabled != nil {
			return *rc.Enabled
		}
	}
	for key, rc := range c.Repos {
		kBare := strings.TrimSpace(key)
		if i := strings.LastIndex(kBare, "/"); i >= 0 {
			kBare = kBare[i+1:]
		}
		if bare != "" && strings.EqualFold(kBare, bare) && rc.Enabled != nil {
			return *rc.Enabled
		}
	}
	return c.IsEnabled()
}
