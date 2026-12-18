package config

// EscalationConfig tunes the fix-loop circuit breaker (pkg/escalation): after
// Threshold distinct failed fix attempts on the same agent-authored PR, the
// hub stops dispatching further fixes and escalates to a human with the raw
// CI failure evidence.
type EscalationConfig struct {
	// Disabled turns the breaker off entirely (the zero value keeps it on —
	// escalation is a safety net and must be opt-out, not opt-in).
	Disabled bool `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	// Threshold is the distinct-red-attempt count that triggers escalation.
	// Zero means DefaultEscalationThreshold.
	Threshold int `yaml:"threshold,omitempty" json:"threshold,omitempty"`
	// StaleHoldAfter is how long an open PR may sit behind a hold label
	// (StaleHoldLabels) with every check green before the hive raises it to
	// a person, once per head: a notification plus a blocked lifecycle
	// event. A Go duration ("2h", "90m"); empty means DefaultStaleHoldAfter;
	// "off" or "0" disables it. The HIVE_STALE_HOLD_AFTER environment
	// variable overrides it.
	StaleHoldAfter string `yaml:"stale_hold_after,omitempty" json:"stale_hold_after,omitempty"`
	// StaleHoldLabels are the hold labels the stale-hold signal and the
	// release-when-green label act on, matched exactly and
	// case-insensitively. Empty means DefaultStaleHoldLabels.
	StaleHoldLabels []string `yaml:"stale_hold_labels,omitempty" json:"stale_hold_labels,omitempty"`
	// ReleaseWhenGreenLabel is the opt-in label that asks the hive to remove
	// a PR's StaleHoldLabels, and then this label, once every check on the
	// head is green. A hold without it is never removed by the hive, and
	// nothing else (no lgtm, no approval) is added. Empty means
	// DefaultReleaseWhenGreenLabel; "off" disables releases.
	ReleaseWhenGreenLabel string `yaml:"release_when_green_label,omitempty" json:"release_when_green_label,omitempty"`
	// Email configures outbound SMTP escalation mail. Default disabled.
	Email EscalationEmailConfig `yaml:"email,omitempty" json:"email,omitempty"`
	// Push configures outbound push/on-call sinks. Default disabled.
	Push EscalationPushConfig `yaml:"push,omitempty" json:"push,omitempty"`
}

type EscalationEmailConfig struct {
	Enabled bool                   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	SMTP    EscalationSMTPConfig   `yaml:"smtp,omitempty" json:"smtp,omitempty"`
	From    string                 `yaml:"from,omitempty" json:"from,omitempty"`
	To      []string               `yaml:"to,omitempty" json:"to,omitempty"`
	Digest  EscalationDigestConfig `yaml:"digest,omitempty" json:"digest,omitempty"`
}

type EscalationSMTPConfig struct {
	Host     string `yaml:"host,omitempty" json:"host,omitempty"`
	Port     int    `yaml:"port,omitempty" json:"port,omitempty"`
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
}

type EscalationDigestConfig struct {
	To []string `yaml:"to,omitempty" json:"to,omitempty"`
	At string   `yaml:"at,omitempty" json:"at,omitempty"`
}

type EscalationPushConfig struct {
	Enabled     bool                      `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MinSeverity string                    `yaml:"min_severity,omitempty" json:"min_severity,omitempty"`
	Ntfy        EscalationNtfyConfig      `yaml:"ntfy,omitempty" json:"ntfy,omitempty"`
	Pushover    EscalationPushoverConfig  `yaml:"pushover,omitempty" json:"pushover,omitempty"`
	PagerDuty   EscalationPagerDutyConfig `yaml:"pagerduty,omitempty" json:"pagerduty,omitempty"`
}

type EscalationNtfyConfig struct {
	URL   string `yaml:"url,omitempty" json:"url,omitempty"`
	Token string `yaml:"token,omitempty" json:"token,omitempty"`
}

type EscalationPushoverConfig struct {
	AppToken string `yaml:"app_token,omitempty" json:"app_token,omitempty"`
	UserKey  string `yaml:"user_key,omitempty" json:"user_key,omitempty"`
}

type EscalationPagerDutyConfig struct {
	RoutingKey string `yaml:"routing_key,omitempty" json:"routing_key,omitempty"`
}
