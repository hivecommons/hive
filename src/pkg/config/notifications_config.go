package config

import "time"

// Notification channel names a targeted send can address (#25214). They
// match the prnotice channel kinds, so a notice's ChannelRef.Kind names the
// notifier channel directly.
const (
	NotifyChannelNtfy    = "ntfy"
	NotifyChannelSlack   = "slack"
	NotifyChannelDiscord = "discord"
	// NotifyChannelPush and NotifyChannelEmailDigest are the escalation push
	// sinks and the email digest, the remaining two operator-notice channels
	// (#25209).
	NotifyChannelPush        = "push"
	NotifyChannelEmailDigest = "email_digest"
)

// Defaults for notifications.pr_events (#25215). They match the spec and the
// prnotice engine's own defaults, so an unset knob behaves the same whether
// it was defaulted here or in the engine.
const (
	DefaultPREventsSettleWindow   = 5 * time.Minute
	DefaultPREventsBurstThreshold = 5
	DefaultPREventsBurstPeriod    = 2 * time.Minute
)

// PREventsConfig is notifications.pr_events: the hive-wide switch and tuning
// for operator PR notices (#25209, #25215). It is off by default, so an
// upgrade sends nothing. The per-operator event and channel choices live in
// the prnotice store, not here.
type PREventsConfig struct {
	// Enabled turns the operator notice route on for the whole hive.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// SettleWindow is how long a stage event must hold before its notice
	// goes out; a PR that leaves and returns inside it sends nothing. Zero
	// applies DefaultPREventsSettleWindow; a negative value disables the
	// wait.
	SettleWindow time.Duration `yaml:"settle_window,omitempty" json:"settle_window,omitempty"`
	// BurstThreshold is how many notices one channel may receive inside a
	// burst period before the rest are coalesced into one summary. Zero
	// applies DefaultPREventsBurstThreshold; a negative value disables
	// coalescing.
	BurstThreshold int `yaml:"burst_threshold,omitempty" json:"burst_threshold,omitempty"`
	// BurstPeriod is the coalescing window. Zero applies
	// DefaultPREventsBurstPeriod.
	BurstPeriod time.Duration `yaml:"burst_period,omitempty" json:"burst_period,omitempty"`
	// AllowedChannels limits which channels may carry a notice. Empty means
	// every configured channel. Operators can only choose from this list.
	AllowedChannels []string `yaml:"allowed_channels,omitempty" json:"allowed_channels,omitempty"`
}

// EffectiveSettleWindow returns the settle window the engine should use.
func (c PREventsConfig) EffectiveSettleWindow() time.Duration {
	if c.SettleWindow == 0 {
		return DefaultPREventsSettleWindow
	}
	return c.SettleWindow
}

// EffectiveBurstThreshold returns the coalescing threshold.
func (c PREventsConfig) EffectiveBurstThreshold() int {
	if c.BurstThreshold == 0 {
		return DefaultPREventsBurstThreshold
	}
	return c.BurstThreshold
}

// EffectiveBurstPeriod returns the coalescing window.
func (c PREventsConfig) EffectiveBurstPeriod() time.Duration {
	if c.BurstPeriod == 0 {
		return DefaultPREventsBurstPeriod
	}
	return c.BurstPeriod
}

type NotificationsConfig struct {
	Ntfy           *NtfyConfig           `yaml:"ntfy,omitempty"`
	Slack          *SlackConfig          `yaml:"slack,omitempty"`
	Matrix         *MatrixConfig         `yaml:"matrix,omitempty"`
	Telegram       *TelegramConfig       `yaml:"telegram,omitempty"`
	MSTeams        *MSTeamsConfig        `yaml:"msteams,omitempty"`
	Discord        *DiscordConfig        `yaml:"discord,omitempty"`
	GitHubActivity *GitHubActivityConfig `yaml:"github_activity,omitempty"`
	Events         []string              `yaml:"events,omitempty" json:"events,omitempty"`
	// PREvents configures operator PR notices (#25209, #25215). Off by
	// default.
	PREvents PREventsConfig `yaml:"pr_events,omitempty" json:"pr_events,omitempty"`
	// FlowSummary sends the Flow panel's hourly summary through the channels
	// above (hivecommons/hive#28750): FlowSummaryOff (the default),
	// FlowSummaryEveryHour or FlowSummaryUnderTarget.
	FlowSummary string `yaml:"flow_summary,omitempty" json:"flow_summary,omitempty"`
}

// The values of notifications.flow_summary.
const (
	FlowSummaryOff         = "off"
	FlowSummaryEveryHour   = "every_hour"
	FlowSummaryUnderTarget = "under_target"
)

// FlowSummaryModes lists the values notifications.flow_summary accepts.
var FlowSummaryModes = []string{FlowSummaryOff, FlowSummaryEveryHour, FlowSummaryUnderTarget}

// FlowSummaryMode is notifications.flow_summary in force. Empty, and any
// value it does not know, is FlowSummaryOff: nothing is sent unless asked for.
func (n NotificationsConfig) FlowSummaryMode() string {
	switch n.FlowSummary {
	case FlowSummaryEveryHour, FlowSummaryUnderTarget:
		return n.FlowSummary
	}
	return FlowSummaryOff
}

type NtfyConfig struct {
	Server string `yaml:"server"`
	Topic  string `yaml:"topic"`
}

type SlackConfig struct {
	Webhook   string `yaml:"webhook"`
	Enabled   bool   `yaml:"enabled"`
	AppToken  string `yaml:"app_token"`
	BotToken  string `yaml:"bot_token"`
	ChannelID string `yaml:"channel_id"`
	// AllowedUsers is an allowlist of Slack user IDs permitted to issue bot
	// COMMANDS (!kick, !pause, agent actions — anything that drives an agent).
	// SECURITY: without it, any member of the channel who can post in the channel
	// can inject prompts into the agents. When empty, command handling is
	// DISABLED (fail closed) — the bot still posts status but accepts no
	// commands — so an operator must opt in by listing the trusted user IDs.
	// Entries may be "id" or "id:role"; the first bare entry is treated as
	// owner and later bare entries are treated as read.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}

type TelegramConfig struct {
	Enabled  bool   `yaml:"enabled"`
	BotToken string `yaml:"bot_token"`
	ChatID   string `yaml:"chat_id"`
	// AllowedUsers is an allowlist of Telegram user IDs permitted to issue bot
	// COMMANDS (!kick, !pause, agent actions — anything that drives an agent).
	// SECURITY: without it, any member of the chat who can post in the channel
	// can inject prompts into the agents. When empty, command handling is
	// DISABLED (fail closed) — the bot still posts status but accepts no
	// commands — so an operator must opt in by listing the trusted user IDs.
	// Entries may be "id" or "id:role"; the first bare entry is treated as
	// owner and later bare entries are treated as read.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}

type MatrixConfig struct {
	Enabled       bool   `yaml:"enabled"`
	HomeserverURL string `yaml:"homeserver_url"`
	AccessToken   string `yaml:"access_token"`
	RoomID        string `yaml:"room_id"`
	// AllowedUsers is an allowlist of full Matrix user IDs permitted to issue bot
	// COMMANDS (!kick, !pause, agent actions — anything that drives an agent).
	// SECURITY: without it, any member of the room who can post in the room can
	// inject prompts into the agents. When empty, command handling is DISABLED
	// (fail closed) by the chat spine, so an operator must opt in by listing the
	// trusted MXIDs.
	// Entries may be "id" or "id:role"; the first bare entry is treated as
	// owner and later bare entries are treated as read.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}

// MSTeamsConfig configures the Teams chat surface. Inbound thread replies are
// polled only under the five newest bot-authored root posts. After five newer
// bot posts, replies under an older checkpoint prompt are ignored, even while
// its checkpoint is pending. Notifications, command replies, split message parts,
// and the 15-minute heartbeat all consume this window (~75 minutes with only
// heartbeats). For older prompts, send a new top-level channel post: approve
// (one pending checkpoint for you) or !runs approve <key> (explicit run key).
// Approval still requires an allowed user with the owner role.
type MSTeamsConfig struct {
	Enabled      bool   `yaml:"enabled"`
	TenantID     string `yaml:"tenant_id"`
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	TeamID       string `yaml:"team_id"`
	ChannelID    string `yaml:"channel_id"`
	// WebhookURL is the outbound URL of a Teams Workflows (Power Automate)
	// "Post to a channel when a webhook request is received" flow targeting
	// channel_id; Hive posts Adaptive Card message envelopes to it. Legacy
	// Office 365 Incoming Webhook connector URLs stopped working when Microsoft
	// retired connectors in May 2026 and are not supported.
	WebhookURL string `yaml:"webhook_url"`
	// AllowedUsers is an allowlist of Azure AD user object IDs permitted to issue
	// bot COMMANDS (!kick, !pause, agent actions — anything that drives an
	// agent). SECURITY: without it, any channel member who can post in the channel
	// can inject prompts into the agents. When empty, command handling is
	// DISABLED (fail closed) — the bot still posts status but accepts no commands
	// — so an operator must opt in by listing the trusted AAD object IDs.
	// Entries may be "id" or "id:role"; the first bare entry is treated as
	// owner and later bare entries are treated as read.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}

// DiscordRFCChannelIDEnvVar overrides notifications.discord.rfc_channel_id.
const DiscordRFCChannelIDEnvVar = "HIVE_DISCORD_RFC_CHANNEL_ID"

type DiscordConfig struct {
	Webhook        string `yaml:"webhook"`
	FactoryWebhook string `yaml:"factory_webhook,omitempty"`
	// RequestsWebhookURL posts new hosted-hive provision requests to the
	// community request channel. Secret; do not expose over JSON/status APIs.
	RequestsWebhookURL string `yaml:"requests_webhook_url,omitempty" json:"-"`
	BotToken           string `yaml:"bot_token"`
	ChannelID          string `yaml:"channel_id"`
	// RFCChannelID is the channel that receives RFC lifecycle notices (an
	// RFC issue opened, closed, or taken off hold; pkg/rfcnotify). Posted
	// with BotToken; needs no ChannelID and does not start the command bot.
	// Empty (the default) disables the notices. The env var
	// HIVE_DISCORD_RFC_CHANNEL_ID overrides it.
	RFCChannelID string `yaml:"rfc_channel_id,omitempty" json:"rfc_channel_id,omitempty"`
	// RFCFormat picks how RFC notices render: "" or "line" (the default,
	// one line per transition) or "card". Card rendering lands later; today
	// "card" only switches on the rich-mode announcer gate.
	RFCFormat string `yaml:"rfc_format,omitempty" json:"rfc_format,omitempty"`
	// RFCThreads opts into one Discord thread per RFC (rich mode). Off by
	// default.
	RFCThreads bool `yaml:"rfc_threads,omitempty" json:"rfc_threads,omitempty"`
	// RFCAnnouncer designates this hive as the one announcer for
	// RFCChannelID. A rich mode (RFCFormat "card" or RFCThreads) posts
	// nothing without it, so several hives sharing a channel do not race.
	// Line mode ignores it.
	RFCAnnouncer bool `yaml:"rfc_announcer,omitempty" json:"rfc_announcer,omitempty"`
	// RFCBacklinkComment opts into a GitHub comment on the RFC linking its
	// Discord thread. Parsed now; the behaviour lands with threads.
	RFCBacklinkComment bool `yaml:"rfc_backlink_comment,omitempty" json:"rfc_backlink_comment,omitempty"`
	// RFCIncludePrivate authorizes posting RFCs from private repositories
	// (titles and links) to RFCChannelID. Off by default: a private-repo
	// RFC, or one whose visibility cannot be resolved, is not posted in
	// any mode.
	RFCIncludePrivate bool `yaml:"rfc_include_private,omitempty" json:"rfc_include_private,omitempty"`
	// AllowedUsers is an allowlist of Discord user IDs permitted to issue bot
	// COMMANDS (!kick, !pause, agent actions — anything that drives an agent).
	// SECURITY: without it, any member of the guild who can post in the channel
	// can inject prompts into the agents. When empty, command handling is
	// DISABLED (fail closed) — the bot still posts status but accepts no
	// commands — so an operator must opt in by listing the trusted user IDs.
	// Entries may be "id" or "id:role"; the first bare entry is treated as
	// owner and later bare entries are treated as read.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}
