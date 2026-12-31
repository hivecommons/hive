package spoke

// HeartbeatUpgradePolicy is the hub's authoritative upgrade posture for one
// spoke (#7262). Every field is descriptive: nothing here instructs the spoke
// to change its image (UpgradeTo / SwitchToTag still do that). Wire-compatible
// with pkg/hub.HeartbeatUpgradePolicy.
type HeartbeatUpgradePolicy struct {
	// HubManaged is true when the hub rolls this hive's Deployment itself.
	HubManaged bool `json:"hub_managed"`
	// SpokeManaged is true when the spoke self-upgrades on UpgradeTo
	// instructions from the heartbeat. Mutually exclusive with HubManaged.
	SpokeManaged bool `json:"spoke_managed"`
	// Schedule is the hub-side cadence: "instant", "daily", "weekly" or
	// "interval".
	Schedule string `json:"schedule,omitempty"`
	// ScheduleHour is the 24h local hour at/after which scheduled daily/weekly
	// auto-upgrades may fire. Omitted for instant/manual policies.
	ScheduleHour int `json:"schedule_hour,omitempty"`
	// ScheduleTimezone is the IANA timezone for ScheduleHour.
	ScheduleTimezone string `json:"schedule_timezone,omitempty"`
	// ScheduleWeekday is the weekly window's opening day, e.g. "Tuesday".
	ScheduleWeekday string `json:"schedule_weekday,omitempty"`
	// Paused is the fleet-wide spoke-upgrade kill switch state.
	Paused bool `json:"paused"`
	// Branch is the git line the spoke reports running (its target line).
	Branch string `json:"branch,omitempty"`
	// Channel is the release channel the spoke's Deployment actually follows
	// ("stable"/"candidate"/"edge"), "" for a branch tag or a pin.
	Channel string `json:"channel,omitempty"`
	// TargetSHA is the newest commit this spoke can actually land on. The
	// spoke's "N behind" is measured against THIS.
	TargetSHA string `json:"target_sha,omitempty"`
	// TargetResolved is false only when the spoke tracks a channel the hub
	// could not resolve to a commit; the spoke must then render "unknown".
	TargetResolved bool `json:"target_resolved"`
	// ArmedTarget is the SHA the hub currently has armed for this hive, "" when none.
	ArmedTarget string `json:"armed_target,omitempty"`
	// NextUpdateAt is the next operator-relevant update time (RFC3339 UTC):
	// either the stable-channel promotion ETA or the next daily/weekly managed
	// upgrade window. Empty means unknown — including older hubs that do not
	// send it — and must not be rendered as "no update coming".
	NextUpdateAt     string `json:"next_update_at,omitempty"`
	NextUpdateStatus string `json:"next_update_status,omitempty"`
	// CooldownSeconds is the per-hive minimum interval between automatic
	// upgrades for a hub-managed instant hive, and an interval hive's own
	// minimum; omitted when the minimum does not apply or is disabled.
	// NextEligibleAt (RFC3339 UTC) is when the hive may next auto-upgrade,
	// present only while it is inside that minimum. Both are empty when the
	// hub is too old to send them.
	CooldownSeconds int    `json:"cooldown_seconds,omitempty"`
	NextEligibleAt  string `json:"next_eligible_at,omitempty"`
	// ScheduledHoldReason is why the hub did not apply this hive's daily/weekly
	// upgrade while its window was open; ScheduledHoldAt (RFC3339 UTC) is when
	// it was recorded. Empty when nothing is held or the hub is too old to say.
	ScheduledHoldReason string `json:"scheduled_hold_reason,omitempty"`
	ScheduledHoldAt     string `json:"scheduled_hold_at,omitempty"`
	// NextWindowAt is this hive's OWN next daily/weekly window (RFC3339
	// UTC), independent of the channel promotion estimate in NextUpdateAt.
	// Empty for instant/manual policies and for hubs too old to send it.
	NextWindowAt string `json:"next_window_at,omitempty"`
	// UpgradeHistory is the hub's record of this hive's recent upgrade
	// attempts and missed windows, newest last, so the spoke dashboard can
	// show why a window did not land without asking the hub.
	UpgradeHistory []UpgradeAttempt `json:"upgrade_history,omitempty"`
	// ChannelDigestVerdict is the hub's digest-verifiable deployment verdict
	// (#26127): "verified" when the running digest this spoke reported
	// (image_digest) matches the digest its tracked channel currently
	// resolves to, "drifted" when both are known and differ. Empty for every
	// unknown — no tracked channel, a digest pin, a spoke too old to report a
	// running digest, or an unresolved channel — and rendered as nothing,
	// never as drift. ChannelDigestReason explains a drifted verdict.
	ChannelDigestVerdict string `json:"channel_digest_verdict,omitempty"`
	ChannelDigestReason  string `json:"channel_digest_reason,omitempty"`
}

// Schedule values carried by HeartbeatUpgradePolicy.Schedule. These mirror
// pkg/hub's AutoUpgradeMode* constants; the spoke package cannot import pkg/hub.
const (
	AutoUpgradeModeInstant  = "instant"
	AutoUpgradeModeDaily    = "daily"
	AutoUpgradeModeWeekly   = "weekly"
	AutoUpgradeModeInterval = "interval"
)
