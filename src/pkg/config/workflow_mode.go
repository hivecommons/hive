package config

import (
	"slices"
	"strings"
	"time"
)

// hub.workflow_mode: which issue-to-merge workflow the hive follows.
//
//   - detailed (the default): every hold, cooldown, turn and stall rule its own
//     setting describes.
//   - simple: an item that needs a first pull request, a fix or a rebase is on
//     offer to every worker unless a worker holds a live claim on it. Only a
//     person's hold, a decision for the owner, or running CI keeps it back
//     (src/docs/simple-workflow.md).
const (
	WorkflowModeDetailed = "detailed"
	WorkflowModeSimple   = "simple"
	DefaultWorkflowMode  = WorkflowModeDetailed

	// SimpleWorkflowMaxUnmovedTurns is the simple workflow's one loop guard:
	// after this many consecutive worker turns that produced no new commit the
	// item goes to Needs decision.
	SimpleWorkflowMaxUnmovedTurns = 5
	// SimpleWorkflowMaxIssueTurns is the same guard for an issue: this many
	// workers in a row that leave no pull request send it to Needs decision.
	SimpleWorkflowMaxIssueTurns = 2
)

// WorkflowModes lists the accepted hub.workflow_mode values.
var WorkflowModes = []string{WorkflowModeSimple, WorkflowModeDetailed}

// EffectiveWorkflowMode resolves hub.workflow_mode; an unset or unknown value
// is the default.
func (h HubConfig) EffectiveWorkflowMode() string {
	if v := strings.ToLower(strings.TrimSpace(h.WorkflowMode)); slices.Contains(WorkflowModes, v) {
		return v
	}
	return DefaultWorkflowMode
}

// SimpleWorkflow reports whether the hive follows the simple workflow.
func (h HubConfig) SimpleWorkflow() bool {
	return h.EffectiveWorkflowMode() == WorkflowModeSimple
}

// hub.simple_parked_fix: in the simple workflow a pull request that waits on a
// person's decision is still offered to workers for the one mechanical job its
// head needs, a red check or a conflict with its base, and its row reads PR in
// progress with the decision deferred. Nothing is approved and the question
// stays on the pull request: it is asked again once the head is green and up to
// date. Off keeps a parked pull request with a red check off every lane until a
// person answers, and offers only a conflict.
const DefaultSimpleParkedFix = true

// SimpleParkedFixEnabled resolves hub.simple_parked_fix: on unless it is set
// to false, and only in the simple workflow.
func (h HubConfig) SimpleParkedFixEnabled() bool {
	if !h.SimpleWorkflow() {
		return false
	}
	if h.SimpleParkedFix == nil {
		return DefaultSimpleParkedFix
	}
	return *h.SimpleParkedFix
}

// A pull request in progress that nobody works on has an owner and a deadline
// (hivecommons/hive#27329). These three settings are its clocks; the
// contributor takeover clock is governor.labels.stage's existing one.
const (
	// DefaultPRWaitOwnDraftIdle is hub.pr_wait_own_draft_idle.
	DefaultPRWaitOwnDraftIdle = 30 * time.Minute
	// DefaultPRWaitOfferLimit is hub.pr_wait_offer_limit.
	DefaultPRWaitOfferLimit = 30 * time.Minute
	// DefaultPRWaitRecheck is hub.pr_wait_recheck.
	DefaultPRWaitRecheck = time.Hour
	// PRWaitOff is the value that switches hub.pr_wait_own_draft_idle,
	// hub.pr_copy_after, hub.pr_stuck_after or hub.blocked_recheck off.
	PRWaitOff = "off"
)

// PRWaitOwnDraftIdleAfter resolves hub.pr_wait_own_draft_idle: how long the
// hive's own draft rests before workers are offered it. ok is false when the
// setting is "off": such a draft is then never offered.
func (h HubConfig) PRWaitOwnDraftIdleAfter() (after time.Duration, ok bool) {
	if strings.EqualFold(strings.TrimSpace(h.PRWaitOwnDraftIdle), PRWaitOff) {
		return 0, false
	}
	return parseDurationOr(h.PRWaitOwnDraftIdle, DefaultPRWaitOwnDraftIdle), true
}

// DraftTakeoverEnabled reports whether the hive takes over a contributor's
// draft nobody moves. The takeover opens another draft, so only take over
// when workers can be offered the copy. Detailed mode uses the hive-authored
// rework lane for this offer.
func (c *Config) DraftTakeoverEnabled() bool {
	h := c.HubView()
	_, offered := h.PRWaitOwnDraftIdleAfter()
	return offered && (h.SimpleWorkflow() || c.Contribute.HiveAuthoredReworkEnabled())
}

// EffectivePRWaitOfferLimit resolves hub.pr_wait_offer_limit.
func (h HubConfig) EffectivePRWaitOfferLimit() time.Duration {
	return parseDurationOr(h.PRWaitOfferLimit, DefaultPRWaitOfferLimit)
}

// EffectivePRWaitRecheck resolves hub.pr_wait_recheck.
func (h HubConfig) EffectivePRWaitRecheck() time.Duration {
	return parseDurationOr(h.PRWaitRecheck, DefaultPRWaitRecheck)
}

// DefaultBlockedRecheck is hub.blocked_recheck.
const DefaultBlockedRecheck = 72 * time.Hour

// EffectiveBlockedRecheck resolves hub.blocked_recheck: the longest an issue
// that waits for an outside event stays blocked before a worker looks at it
// again. 0 when it is "off": then only the marker's own date counts.
func (h HubConfig) EffectiveBlockedRecheck() time.Duration {
	if strings.EqualFold(strings.TrimSpace(h.BlockedRecheck), PRWaitOff) {
		return 0
	}
	return parseDurationOr(h.BlockedRecheck, DefaultBlockedRecheck)
}

const (
	// DefaultPRTakeoverLimit is hub.pr_takeover_limit.
	DefaultPRTakeoverLimit = 1
	// DefaultPRRetryPauseMax is hub.pr_retry_pause_max.
	DefaultPRRetryPauseMax = 6 * time.Hour
	// DefaultPRCopyAfter is hub.pr_copy_after.
	DefaultPRCopyAfter = 30 * time.Minute
	// DefaultPRStuckAfter is hub.pr_stuck_after.
	DefaultPRStuckAfter = time.Hour
)

// PRStuckAfterWait resolves hub.pr_stuck_after. on is false when it is "off", or
// when hub.pr_copy_after leaves no step to take.
func (h HubConfig) PRStuckAfterWait() (wait time.Duration, on bool) {
	if _, copies := h.PRCopyAfterWait(); !copies || strings.EqualFold(strings.TrimSpace(h.PRStuckAfter), PRWaitOff) {
		return 0, false
	}
	return parseDurationOr(h.PRStuckAfter, DefaultPRStuckAfter), true
}

// PRCopyAfterWait resolves hub.pr_copy_after. on is false when it is "off", or
// when hub.pr_takeover_limit switches every takeover off.
func (h HubConfig) PRCopyAfterWait() (wait time.Duration, on bool) {
	if _, takeovers := h.EffectivePRTakeoverLimit(); !takeovers || strings.EqualFold(strings.TrimSpace(h.PRCopyAfter), PRWaitOff) {
		return 0, false
	}
	return parseDurationOr(h.PRCopyAfter, DefaultPRCopyAfter), true
}

// EffectivePRTakeoverLimit resolves hub.pr_takeover_limit. on is false when it
// is negative: no pull request is offered again, and its owner is asked.
func (h HubConfig) EffectivePRTakeoverLimit() (limit int, on bool) {
	if h.PRTakeoverLimit == nil {
		return DefaultPRTakeoverLimit, true
	}
	return max(*h.PRTakeoverLimit, 0), *h.PRTakeoverLimit >= 0
}

// EffectivePRRetryPauseMax resolves hub.pr_retry_pause_max.
func (h HubConfig) EffectivePRRetryPauseMax() time.Duration {
	return parseDurationOr(h.PRRetryPauseMax, DefaultPRRetryPauseMax)
}

// PRRetryPause is how long the hive waits before round (1 is the first one that
// waits) of offering a failing pull request again.
func (h HubConfig) PRRetryPause(round int) time.Duration {
	pause, longest := h.EffectivePRWaitRecheck(), h.EffectivePRRetryPauseMax()
	for ; round > 1 && pause < longest; round-- {
		pause *= 2
	}
	return min(pause, longest)
}

// OfferView is the config the offer and withhold rules read. In detailed mode
// it is c itself. In simple mode it is a shallow copy with the existing
// settings that keep work from a worker switched to their off values: the
// contributor round-robin, the wait for a merge train's front, and the
// switches that keep rework for its author or for the hive's own fixer. The
// stored settings are not changed, so going back to detailed restores them.
func (c *Config) OfferView() *Config {
	if c == nil || !c.HubView().SimpleWorkflow() {
		return c
	}
	on, off := true, false
	// The copy reads every field, Project.PausedRepos and the other
	// repoPauseMu-guarded repo settings among them, so it takes that lock:
	// a dashboard pause or repo-policy write runs on other goroutines
	// (hivecommons/hive#27036).
	repoPauseMu.RLock()
	view := *c
	repoPauseMu.RUnlock()
	view.Contribute.ContributorRoundRobin = &off
	view.Contribute.ReworkTakeover = &on
	view.Contribute.HiveAuthoredRework = &on
	view.AutoMerge.PROverlap.OutsideTrainsFirst = &off
	return &view
}
