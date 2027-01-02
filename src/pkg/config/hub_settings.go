package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Hub defaults the runtime resolves when the matching hub.* key is 0 or
// empty; runtime editors substitute the same values so a cleared field
// restores the default.
const (
	DefaultContributeAlreadyDoneLabel    = "hive/already-done"
	DefaultContributeAlreadyDoneHoldDays = 30
	DefaultContributeWallRetentionDays   = 90
	DefaultSnapshotIntervalMin           = 15
	DefaultUpgradeDrainTimeoutS          = 45 * 60

	// MaxContributeWallRetentionDays is the clamp applyDefaults uses.
	MaxContributeWallRetentionDays = 3650
	// MinSnapshotIntervalMin is the shortest snapshot rebuild interval; a
	// smaller positive value is treated as the default.
	MinSnapshotIntervalMin = 5
	// MaxSnapshotIntervalMin caps the editor at one day.
	MaxSnapshotIntervalMin = 24 * 60
	// MaxUpgradeDrainTimeoutS caps the editor at one day.
	MaxUpgradeDrainTimeoutS = 24 * 60 * 60
	// MaxContributeAlreadyDoneLabelLen is GitHub's label name limit.
	MaxContributeAlreadyDoneLabelLen = 50
	// MaxEvalJudgeModelLen bounds hub.eval_judge_model: it is rendered on the
	// settings surface, and a model id is a compact token.
	MaxEvalJudgeModelLen = 128
	// MaxEvalJudgePerDay caps hub.eval_judge_max_per_day. Judge comparisons
	// spend hub-side tokens, so the editor ceiling stays small.
	MaxEvalJudgePerDay = 1000
)

// EffectiveEvalJudgeModel resolves the judge model with the
// HIVE_EVAL_JUDGE_MODEL override (#22316 / #22359). Empty means the judge is
// disabled - the default, and the standing "everything off unless opted in"
// posture of the whole eval family.
func (h HubConfig) EffectiveEvalJudgeModel() string {
	if v := strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_MODEL")); v != "" {
		return v
	}
	return strings.TrimSpace(h.EvalJudgeModel)
}

// EffectiveEvalJudgeMaxPerDay resolves the judge daily cap with the
// HIVE_EVAL_JUDGE_MAX_PER_DAY override (#22359). 0 disables judging.
func (h HubConfig) EffectiveEvalJudgeMaxPerDay() int {
	if v := strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_MAX_PER_DAY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	if h.EvalJudgeMaxPerDay < 0 {
		return 0
	}
	return h.EvalJudgeMaxPerDay
}

// ValidateHubSettings checks the scalar hub keys the dashboard edits:
// contribute_wall_retention_days in [0, 3650], contribute_already_done_hold_days
// in [0, 365], a contribute_already_done_label no longer than a GitHub label,
// snapshot_interval_min of 0 or in [5, 1440], upgrade_drain_timeout_s at most
// one day (negative disables draining), and an announcement expires_at that is
// RFC3339, and the lent push key mode and tier (hivecommons/hive#25022)
// and the per-task push-token repository scope among their accepted values.
// Unset (zero) fields pass, so callers can validate just the keys they edit.
func ValidateHubSettings(h HubConfig) error {
	if d := h.ContributeWallRetentionDays; d < 0 || d > MaxContributeWallRetentionDays {
		return fmt.Errorf("hub.contribute_wall_retention_days must be between 0 and %d", MaxContributeWallRetentionDays)
	}
	if d := h.ContributeAlreadyDoneHoldDays; d < 0 || d > contributeAlreadyDoneMaxDays {
		return fmt.Errorf("hub.contribute_already_done_hold_days must be between 0 and %d", contributeAlreadyDoneMaxDays)
	}
	if l := strings.TrimSpace(h.ContributeAlreadyDoneLabel); len([]rune(l)) > MaxContributeAlreadyDoneLabelLen {
		return fmt.Errorf("hub.contribute_already_done_label must be at most %d characters", MaxContributeAlreadyDoneLabelLen)
	}
	if m := h.SnapshotIntervalMin; m != 0 && (m < MinSnapshotIntervalMin || m > MaxSnapshotIntervalMin) {
		return fmt.Errorf("hub.snapshot_interval_min must be 0 (default) or between %d and %d", MinSnapshotIntervalMin, MaxSnapshotIntervalMin)
	}
	if h.UpgradeDrainTimeoutS > MaxUpgradeDrainTimeoutS {
		return fmt.Errorf("hub.upgrade_drain_timeout_s must be at most %d (negative disables draining)", MaxUpgradeDrainTimeoutS)
	}
	if e := strings.TrimSpace(h.ContributeAnnouncement.ExpiresAt); e != "" {
		if _, err := time.Parse(time.RFC3339, e); err != nil {
			return fmt.Errorf("hub.contribute_announcement.expires_at must be RFC3339")
		}
	}
	if m := strings.TrimSpace(h.EvalJudgeModel); len([]rune(m)) > MaxEvalJudgeModelLen {
		return fmt.Errorf("hub.eval_judge_model must be at most %d characters", MaxEvalJudgeModelLen)
	}
	if h.EvalJudgeMaxPerDay < 0 || h.EvalJudgeMaxPerDay > MaxEvalJudgePerDay {
		return fmt.Errorf("hub.eval_judge_max_per_day must be between 0 and %d (0 disables the judge)", MaxEvalJudgePerDay)
	}
	if v := strings.ToLower(strings.TrimSpace(h.ContributeFixLentPush)); v != "" && !slices.Contains(FixLentPushModes, v) {
		return fmt.Errorf("hub.contribute_fix_lent_push must be one of %s", strings.Join(FixLentPushModes, ", "))
	}
	if v := strings.ToLower(strings.TrimSpace(h.ContributeFixLentPushMinTier)); v != "" && !slices.Contains(FixLentPushMinTiers, v) {
		return fmt.Errorf("hub.contribute_fix_lent_push_min_tier must be one of %s", strings.Join(FixLentPushMinTiers, ", "))
	}
	if err := h.ValidateTokenRepoScope(); err != nil {
		return err
	}
	return nil
}

// Lent push key modes and tiers (hivecommons/hive#25022).
const (
	FixLentPushOff      = "off"
	FixLentPushFallback = "fallback"
	FixLentPushAlways   = "always"

	DefaultFixLentPushMode = FixLentPushOff
	// trusted by default: a lent installation key covers the whole repository
	// (only the relay's push command keeps it to the PR's branch), so it goes
	// only to tiers a maintainer grants unless an owner lowers this.
	DefaultFixLentPushMinTier = "trusted"
)

// FixLentPushModes and FixLentPushMinTiers are the accepted values of
// hub.contribute_fix_lent_push and hub.contribute_fix_lent_push_min_tier,
// in order.
var (
	FixLentPushModes    = []string{FixLentPushOff, FixLentPushFallback, FixLentPushAlways}
	FixLentPushMinTiers = []string{"contributor", "trusted", "merger"}
)

// FixLentPushMode resolves hub.contribute_fix_lent_push: trimmed and
// lower-cased; empty or unknown is off.
func (h HubConfig) FixLentPushMode() string {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeFixLentPush)); slices.Contains(FixLentPushModes, v) {
		return v
	}
	return DefaultFixLentPushMode
}

// FixLentPushMinTier resolves hub.contribute_fix_lent_push_min_tier:
// trimmed and lower-cased; empty or unknown is trusted.
func (h HubConfig) FixLentPushMinTier() string {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeFixLentPushMinTier)); slices.Contains(FixLentPushMinTiers, v) {
		return v
	}
	return DefaultFixLentPushMinTier
}

// ValidateHubKeysAtLoad bundles the hub-key checks Config.Validate runs at
// boot and on every reload: the heartbeat omit classes (hub.heartbeat_omit)
// and the per-task push-token repository scope
// (hub.contribute_token_repo_scope, hivecommons/hive#29468 follow-on). One
// bundled call keeps the check sites in validate.go from multiplying as hub
// keys gain load-time shape rules.
func (h HubConfig) ValidateHubKeysAtLoad() error {
	if _, err := HeartbeatOmitClasses(h.HeartbeatOmit); err != nil {
		return err
	}
	return h.ValidateTokenRepoScope()
}
