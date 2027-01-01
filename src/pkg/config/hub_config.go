package config

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// GitHubActivityConfig gates the hub's org-wide GitHub issue/PR activity feed.
// The feed is default-off. When enabled, the hub polls org repos, diffs issue
// and PR state, and posts concise lines to notifications.discord.factory_webhook.
type GitHubActivityConfig struct {
	Enabled          bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Org              string   `yaml:"org,omitempty" json:"org,omitempty"`
	APIURL           string   `yaml:"api_url,omitempty" json:"api_url,omitempty"`
	PollIntervalS    int      `yaml:"poll_interval_s,omitempty" json:"poll_interval_s,omitempty"`
	Repos            []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	Events           []string `yaml:"events,omitempty" json:"events,omitempty"`
	AllowAuthors     []string `yaml:"allow_authors,omitempty" json:"allow_authors,omitempty"`
	DenyAuthors      []string `yaml:"deny_authors,omitempty" json:"deny_authors,omitempty"`
	FilterBots       *bool    `yaml:"filter_bots,omitempty" json:"filter_bots,omitempty"`
	FilterDependabot *bool    `yaml:"filter_dependabot,omitempty" json:"filter_dependabot,omitempty"`
}

type HubNotificationsConfig struct {
	Discord HubDiscordNotificationsConfig `yaml:"discord,omitempty" json:"-"`
}

type HubDiscordNotificationsConfig struct {
	RequestsWebhookURL string `yaml:"requests_webhook_url,omitempty" json:"-"`
}

func (g GitHubActivityConfig) EffectiveOrg(projectOrg string) string {
	if strings.TrimSpace(g.Org) != "" {
		return strings.TrimSpace(g.Org)
	}
	return strings.TrimSpace(projectOrg)
}

func (g GitHubActivityConfig) BotsFiltered() bool {
	return g.FilterBots == nil || *g.FilterBots
}

func (g GitHubActivityConfig) DependabotFiltered() bool {
	return g.FilterDependabot == nil || *g.FilterDependabot
}

// ContributeAnnouncement is the operator-set message surfaced to contributors on
// /contribute, the SSE stream, and connected relays. Text is plain, server-
// sanitised display text; Level is "info" or "warning"; ExpiresAt is optional
// RFC3339. ID is minted by the dashboard whenever Text changes so per-viewer
// dismissals reset for a new announcement.
type ContributeAnnouncement struct {
	ID        string `yaml:"id,omitempty" json:"id,omitempty"`
	Text      string `yaml:"text,omitempty" json:"text,omitempty"`
	Level     string `yaml:"level,omitempty" json:"level,omitempty"`
	ExpiresAt string `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
	// SetBy is the GitHub login of the person who last changed the text.
	SetBy string `yaml:"set_by,omitempty" json:"set_by,omitempty"`
}

// ContributeConfig groups operator-facing settings for contributor surfaces that
// are not admission/queue controls.
type ContributeConfig struct {
	// ExternalAgentJoin enables sponsor-authenticated contributor MCP enrollment.
	ExternalAgentJoin bool `yaml:"external_agent_join,omitempty" json:"external_agent_join,omitempty"`
	// TokenMaxAge bounds registration tokens (Go duration; default 2160h / 90 days).
	TokenMaxAge string `yaml:"token_max_age,omitempty" json:"token_max_age,omitempty"`
	// TokenIdleMax optionally expires unused registration tokens (default off).
	TokenIdleMax string               `yaml:"token_idle_max,omitempty" json:"token_idle_max,omitempty"`
	HelpLinks    []ContributeHelpLink `yaml:"help_links,omitempty" json:"help_links,omitempty"`
	// MaxParallelFixes caps how many red-PR fix sessions the hive dispatches
	// to one relay connection at a time, regardless of what the relay
	// advertises (hivecommons/hive#12436). The cap is per connection
	// (hivecommons/hive#25905): a contributor running several relays can hold
	// that many fixes on each. 0/unset = DefaultMaxParallelFixes. A relay
	// that advertises no parallel capability always gets capacity 1.
	MaxParallelFixes int `yaml:"max_parallel_fixes,omitempty" json:"max_parallel_fixes,omitempty"`
	// MinFocusWindow is the minimum uninterrupted time a preempted primary
	// task runs after resuming before the hive may preempt it again
	// (default 30m). Only applies to relays without parallel sessions.
	MinFocusWindow string `yaml:"min_focus_window,omitempty" json:"min_focus_window,omitempty"`
	// PauseMaxHoldS is the longest, in seconds, a contributor relay may hold
	// a paused task (capability task_pause_v1, hivecommons/hive#24537). While
	// paused the hub keeps the task's lease, claim and issue hold; once the
	// hold passes it releases the task as a hand-back, booking no failure.
	// Unset = DefaultPauseMaxHold; 0 refuses pauses (the hub then does not
	// advertise task_pause_v1); values above MaxPauseMaxHold are clamped.
	PauseMaxHoldS *int `yaml:"pause_max_hold_s,omitempty" json:"pause_max_hold_s,omitempty"`
	// RelayLaneRework decides whether an idle relay that holds a role lane is
	// handed the PR rework that lane offers (the rework_author_owned rows of
	// GET /api/contribute/role-work) before it is told there is no work
	// (hivecommons/hive#26249). Unset = on. Resolved by RelayLaneReworkEnabled.
	RelayLaneRework *bool `yaml:"relay_lane_rework,omitempty" json:"relay_lane_rework,omitempty"`
	// ReworkTakeover decides whether that rework may go to a relay of a
	// login other than the PR author's. Unset = on: any contributor's relay
	// that holds the role and can deliver the fix may take it. Off: only the
	// author's own relays are handed it. Resolved by ReworkTakeoverEnabled.
	ReworkTakeover *bool `yaml:"rework_takeover,omitempty" json:"rework_takeover,omitempty"`
	// ReworkAuthorFirstWindow is how long, from the moment a PR was returned,
	// its rework is kept for the author's own relays while one of them is
	// online; after it any relay that may take it is handed it. Go duration,
	// default DefaultReworkAuthorFirstWindow; a value that does not parse or
	// is not positive reads as the default. Only used when ReworkTakeover is on.
	ReworkAuthorFirstWindow string `yaml:"rework_author_first_window,omitempty" json:"rework_author_first_window,omitempty"`
	// HivePRRewriteLogins names the contributors whose relays may rewrite the
	// commit messages on a pull request the hive's App opened, to take out
	// lines crediting an AI tool (hivecommons/hive#28004). Unset = nobody; a
	// pull request's own author never needs to be listed. Resolved by
	// MayRewriteHivePR.
	HivePRRewriteLogins []string `yaml:"hive_pr_rewrite_logins,omitempty" json:"hive_pr_rewrite_logins,omitempty"`
	// ReworkRequeueMax is how many times one PR head is put back in the fix
	// queue after its delivery was lost (0/unset = DefaultReworkRequeueMax).
	ReworkRequeueMax int `yaml:"rework_requeue_max,omitempty" json:"rework_requeue_max,omitempty"`
	// ReworkRequeueInterval is the least time between two hand-outs of one
	// PR head, lost-delivery requeues and lane hand-outs alike. Go duration,
	// default DefaultReworkRequeueInterval.
	ReworkRequeueInterval string `yaml:"rework_requeue_interval,omitempty" json:"rework_requeue_interval,omitempty"`
	// RelayReworkMaxHandouts is how many hand-outs one PR head gets in all
	// (lost-delivery requeues plus lane hand-outs to relays) before relays
	// leave it to the stage engine and the lane's own workers
	// (0/unset = DefaultRelayReworkMaxHandouts). Never below ReworkRequeueMax.
	RelayReworkMaxHandouts int `yaml:"relay_rework_max_handouts,omitempty" json:"relay_rework_max_handouts,omitempty"`
	// HiveAuthoredRework decides whether the PRs this hive opened itself
	// (author kind hive) that wait in rework (stage 070 fixing and 072
	// returned: conflicting, failing checks, changes requested) are offered to
	// scanner workers, on the REST role-work lane and to relays, instead of
	// waiting for the hive's one resident fixer (hivecommons/hive#26253). One
	// worker per pull request: the resident fixer yields to a worker that
	// holds the PR and a PR the fixer is working is withheld. Unset = on.
	// Off restores the lane as it was: owner-authored 072 rows only.
	// Resolved by HiveAuthoredReworkEnabled.
	HiveAuthoredRework *bool `yaml:"hive_authored_rework,omitempty" json:"hive_authored_rework,omitempty"`
	// FixerAuthority says which answer to "is someone already fixing this pull
	// request" counts (hivecommons/hive#28120). shadow (the default): each
	// hand-out, claim and kick keeps its own check, and a difference with the
	// one shared answer is logged and counted. enforce: the shared answer.
	FixerAuthority string `yaml:"fixer_authority,omitempty" json:"fixer_authority,omitempty"`
	// ReworkBaseOnlyLast orders rework whose only problem is its base (a
	// conflict or needs-rebase, no failing check and no changes requested)
	// after rework with a defect of its own, inside each priority class, so
	// a worker is not spent on a rebase the next sibling merge undoes
	// (hivecommons/hive#26253). Unset = on. Resolved by
	// ReworkBaseOnlyLastEnabled.
	ReworkBaseOnlyLast *bool `yaml:"rework_base_only_last,omitempty" json:"rework_base_only_last,omitempty"`
	// ContributorRoundRobin decides whether new work (an unclaimed actionable
	// issue, or PR rework nobody holds) is shared in turn across the
	// contributors that have an idle, eligible worker asking for it, instead
	// of going to whichever worker asks first (hivecommons/hive#26265).
	// Unset = on. Resolved by ContributorRoundRobinEnabled.
	ContributorRoundRobin *bool `yaml:"contributor_round_robin,omitempty" json:"contributor_round_robin,omitempty"`
	// RoundRobinTurnPassAfter bounds a turn: a contributor whose turn it is
	// keeps an item away from the others for at most this long after the item
	// was first asked for, and one of its workers counts as idle for this
	// long after it last asked for work. Go duration, default
	// DefaultRoundRobinTurnPassAfter, never below MinRoundRobinTurnPassAfter.
	// Keep it above the workers' own poll interval.
	RoundRobinTurnPassAfter string `yaml:"round_robin_turn_pass_after,omitempty" json:"round_robin_turn_pass_after,omitempty"`
	// RoundRobinContinuityWindow is how long, from the moment a PR came back
	// for rework, that rework is kept for the contributor who opened the PR
	// or last worked it, while that contributor has an idle worker asking;
	// after it the rework is shared in turn like any new work. Go duration.
	// Unset = ReworkAuthorFirstWindow's value, so one number governs both.
	RoundRobinContinuityWindow string `yaml:"round_robin_continuity_window,omitempty" json:"round_robin_continuity_window,omitempty"`
	// MaxRelayConnections caps how many contributor relay WebSockets the hub
	// holds at once, counting sockets still authenticating as well as
	// authenticated ones (hivecommons/hive#26297). A dial past the cap is
	// refused with 503 "too many WebSocket connections (cap N, ...)". 0/unset =
	// DefaultMaxRelayConnections; values above MaxMaxRelayConnections are
	// clamped so the pre-auth bound (audit F9, CWE-770) stays finite.
	MaxRelayConnections int `yaml:"max_relay_connections,omitempty" json:"max_relay_connections,omitempty"`
}

// DefaultMaxRelayConnections is contribute.max_relay_connections's default.
const DefaultMaxRelayConnections = 50

// MaxMaxRelayConnections bounds contribute.max_relay_connections. Each slot
// can be held by an unauthenticated socket for a full auth timeout, so the
// ceiling keeps the cap a real resource bound rather than a formality.
const MaxMaxRelayConnections = 1000

// EffectiveMaxRelayConnections returns the hub's relay WebSocket cap.
func (c ContributeConfig) EffectiveMaxRelayConnections() int {
	switch {
	case c.MaxRelayConnections <= 0:
		return DefaultMaxRelayConnections
	case c.MaxRelayConnections > MaxMaxRelayConnections:
		return MaxMaxRelayConnections
	}
	return c.MaxRelayConnections
}

// HiveAuthoredReworkEnabled resolves contribute.hive_authored_rework (default on).
func (c ContributeConfig) HiveAuthoredReworkEnabled() bool {
	return c.HiveAuthoredRework == nil || *c.HiveAuthoredRework
}

// The values of contribute.fixer_authority.
const (
	FixerAuthorityShadow  = "shadow"
	FixerAuthorityEnforce = "enforce"
)

// EffectiveFixerAuthority resolves contribute.fixer_authority (default shadow).
func (c ContributeConfig) EffectiveFixerAuthority() string {
	if strings.EqualFold(strings.TrimSpace(c.FixerAuthority), FixerAuthorityEnforce) {
		return FixerAuthorityEnforce
	}
	return FixerAuthorityShadow
}

// ValidateFixerAuthority rejects an unknown contribute.fixer_authority.
func (c ContributeConfig) ValidateFixerAuthority() error {
	switch strings.ToLower(strings.TrimSpace(c.FixerAuthority)) {
	case "", FixerAuthorityShadow, FixerAuthorityEnforce:
		return nil
	}
	return fmt.Errorf("contribute.fixer_authority must be shadow or enforce, got %q", c.FixerAuthority)
}

// ReworkBaseOnlyLastEnabled resolves contribute.rework_base_only_last (default on).
func (c ContributeConfig) ReworkBaseOnlyLastEnabled() bool {
	return c.ReworkBaseOnlyLast == nil || *c.ReworkBaseOnlyLast
}

// Defaults of the contributor round-robin (hivecommons/hive#26265).
const (
	// DefaultRoundRobinTurnPassAfter is contribute.round_robin_turn_pass_after's default.
	DefaultRoundRobinTurnPassAfter = 90 * time.Second
	// MinRoundRobinTurnPassAfter is the least turn bound: a shorter one
	// passes a turn on before any worker's next poll could take it.
	MinRoundRobinTurnPassAfter = 10 * time.Second
)

// ContributorRoundRobinEnabled resolves contribute.contributor_round_robin (default on).
func (c ContributeConfig) ContributorRoundRobinEnabled() bool {
	return c.ContributorRoundRobin == nil || *c.ContributorRoundRobin
}

// EffectiveRoundRobinTurnPassAfter parses contribute.round_robin_turn_pass_after.
func (c ContributeConfig) EffectiveRoundRobinTurnPassAfter() time.Duration {
	return max(parseDurationOr(c.RoundRobinTurnPassAfter, DefaultRoundRobinTurnPassAfter), MinRoundRobinTurnPassAfter)
}

// EffectiveRoundRobinContinuityWindow parses
// contribute.round_robin_continuity_window; unset or unreadable, it is
// contribute.rework_author_first_window.
func (c ContributeConfig) EffectiveRoundRobinContinuityWindow() time.Duration {
	return parseDurationOr(c.RoundRobinContinuityWindow, c.EffectiveReworkAuthorFirstWindow())
}

// Defaults of the rework hand-out settings (hivecommons/hive#26249).
const (
	// DefaultReworkRequeueMax is contribute.rework_requeue_max's default.
	DefaultReworkRequeueMax = 3
	// DefaultReworkRequeueInterval is contribute.rework_requeue_interval's default.
	DefaultReworkRequeueInterval = 15 * time.Minute
	// DefaultRelayReworkMaxHandouts is contribute.relay_rework_max_handouts's default.
	DefaultRelayReworkMaxHandouts = 6
	// DefaultReworkAuthorFirstWindow is contribute.rework_author_first_window's default.
	DefaultReworkAuthorFirstWindow = 10 * time.Minute
)

// RelayLaneReworkEnabled resolves contribute.relay_lane_rework (default on).
func (c ContributeConfig) RelayLaneReworkEnabled() bool {
	return c.RelayLaneRework == nil || *c.RelayLaneRework
}

// ReworkTakeoverEnabled resolves contribute.rework_takeover (default on).
func (c ContributeConfig) ReworkTakeoverEnabled() bool {
	return c.ReworkTakeover == nil || *c.ReworkTakeover
}

// MayRewriteHivePR reports whether contribute.hive_pr_rewrite_logins names
// login. There is no wildcard: each login is a person's decision.
func (c ContributeConfig) MayRewriteHivePR(login string) bool {
	login = strings.TrimSpace(login)
	return login != "" && slices.ContainsFunc(c.HivePRRewriteLogins, func(named string) bool {
		return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(named), "@"), login)
	})
}

// EffectiveReworkAuthorFirstWindow parses contribute.rework_author_first_window.
func (c ContributeConfig) EffectiveReworkAuthorFirstWindow() time.Duration {
	return parseDurationOr(c.ReworkAuthorFirstWindow, DefaultReworkAuthorFirstWindow)
}

// EffectiveReworkRequeueMax resolves contribute.rework_requeue_max.
func (c ContributeConfig) EffectiveReworkRequeueMax() int {
	if c.ReworkRequeueMax <= 0 {
		return DefaultReworkRequeueMax
	}
	return c.ReworkRequeueMax
}

// EffectiveReworkRequeueInterval parses contribute.rework_requeue_interval.
func (c ContributeConfig) EffectiveReworkRequeueInterval() time.Duration {
	return parseDurationOr(c.ReworkRequeueInterval, DefaultReworkRequeueInterval)
}

// EffectiveRelayReworkMaxHandouts resolves contribute.relay_rework_max_handouts.
// It is never below the lost-delivery budget, so a lane hand-out is never
// refused for a head the requeue path would still put back.
func (c ContributeConfig) EffectiveRelayReworkMaxHandouts() int {
	n := c.RelayReworkMaxHandouts
	if n <= 0 {
		n = DefaultRelayReworkMaxHandouts
	}
	return max(n, c.EffectiveReworkRequeueMax())
}

// DefaultPauseMaxHold is contribute.pause_max_hold_s's default.
const DefaultPauseMaxHold = 60 * time.Minute

// MaxPauseMaxHold bounds contribute.pause_max_hold_s (#24614): a paused relay
// holds its issue no longer than a person's claim lasts by default (4h).
const MaxPauseMaxHold = 4 * time.Hour

// EffectivePauseMaxHold returns the longest hold a paused task keeps its
// lease, or 0 when the hive refuses pauses.
func (c ContributeConfig) EffectivePauseMaxHold() time.Duration {
	if c.PauseMaxHoldS == nil {
		return DefaultPauseMaxHold
	}
	if *c.PauseMaxHoldS <= 0 {
		return 0
	}
	d := time.Duration(*c.PauseMaxHoldS) * time.Second
	if d > MaxPauseMaxHold {
		return MaxPauseMaxHold
	}
	return d
}

// DefaultMaxParallelFixes is contribute.max_parallel_fixes's default.
const DefaultMaxParallelFixes = 2

// DefaultMinFocusWindow is contribute.min_focus_window's default.
const DefaultMinFocusWindow = 30 * time.Minute

// EffectiveMaxParallelFixes returns the server-side ceiling on per-relay-
// connection fix sessions (hivecommons/hive#25905).
func (c ContributeConfig) EffectiveMaxParallelFixes() int {
	if c.MaxParallelFixes <= 0 {
		return DefaultMaxParallelFixes
	}
	return c.MaxParallelFixes
}

// EffectiveMinFocusWindow parses MinFocusWindow with the 30m default.
func (c ContributeConfig) EffectiveMinFocusWindow() time.Duration {
	return parseDurationOr(c.MinFocusWindow, DefaultMinFocusWindow)
}

type ContributeHelpLink struct {
	Label string `yaml:"label" json:"label"`
	URL   string `yaml:"url" json:"url"`
}

type HubConfig struct {
	Enabled             bool   `yaml:"enabled"`
	URL                 string `yaml:"url"`
	IsPublic            bool   `yaml:"is_public"`
	SnapshotURL         string `yaml:"snapshot_url"`
	DashboardURL        string `yaml:"dashboard_url"`
	HiveType            string `yaml:"hive_type"`
	ClusterID           string `yaml:"cluster_id"`
	AutoSnapshot        bool   `yaml:"auto_snapshot"`
	AutoUpgrade         bool   `yaml:"auto_upgrade"`
	AutoUpgradeMode     string `yaml:"auto_upgrade_mode,omitempty"`
	ContributeSuspended bool   `yaml:"contribute_suspended"`
	// ReworkAcceptWindowS is how long, in seconds, the current claim holder has
	// to accept the rework of an item whose PR has failed CI or had changes
	// requested at its current head (hub.rework_accept_window_s). The offer is
	// made by the hub's rework-call sweep (claims_rework.go); a holder that does
	// not renew or re-claim inside the window loses the claim, whatever its
	// connection state, and the item returns to the ready pool. Unset uses
	// DefaultReworkAcceptWindow; an explicit 0 turns the rule off; values below
	// MinReworkAcceptWindow or above MaxReworkAcceptWindow are rejected by
	// ValidateReworkAcceptWindow. Resolve with EffectiveReworkAcceptWindow.
	ReworkAcceptWindowS *int `yaml:"rework_accept_window_s,omitempty" json:"rework_accept_window_s,omitempty"`
	// Tunnel opens one outbound, authenticated WebSocket to the hub so a
	// self-hosted hive that is not publicly reachable (tailnet, NAT) still
	// serves contributor relays. Off by default. See docs/register-self-hosted-hive.md.
	Tunnel bool `yaml:"tunnel,omitempty" json:"tunnel,omitempty"`
	// TunnelDashboard additionally lets the hub proxy the owner's dashboard
	// over the tunnel. Needs Tunnel; off by default.
	TunnelDashboard bool `yaml:"tunnel_dashboard,omitempty" json:"tunnel_dashboard,omitempty"`
	// UpgradeDrainTimeoutS bounds how long a hub-instructed self-upgrade waits
	// for in-flight agent kicks to finish. 0/unset uses the default; negative
	// disables draining. Resolve with EffectiveUpgradeDrainTimeout.
	UpgradeDrainTimeoutS int `yaml:"upgrade_drain_timeout_s,omitempty" json:"upgrade_drain_timeout_s,omitempty"`
	// TaskStatusPush controls the separate task-status push loop, not the core
	// heartbeat or hub-managed upgrade/config delivery. Nil defaults to true.
	// HIVE_HUB_TASK_STATUS_PUSH overrides it; resolve with TaskStatusPushEnabled.
	TaskStatusPush *bool `yaml:"task_status_push,omitempty" json:"task_status_push,omitempty"`
	// HeartbeatOmit lists sensitive-identifier classes withheld from the hub
	// heartbeat and task-status push: repos, users, task_titles,
	// dashboard_urls. Upgrade/config delivery is unaffected. See
	// docs/telemetry.md and HeartbeatOmitClasses.
	HeartbeatOmit []string `yaml:"heartbeat_omit,omitempty" json:"heartbeat_omit,omitempty"`
	// Activity configures the bounded activity digest published to the hub
	// with the heartbeat (#15963). See HubActivityConfig and ActivityEnabled.
	Activity HubActivityConfig `yaml:"activity,omitempty" json:"activity,omitempty"`
	// ContributeWallEnabled opts a hive into the public contributor wall on
	// /contribute. Default false so no deployment gets a public posting surface
	// without an operator decision.
	ContributeWallEnabled bool `yaml:"contribute_wall_enabled,omitempty"`
	// ContributeEvalEnabled opts this hive into the head-to-head evaluation
	// mode (hivecommons/hive#22316): the operator may enqueue `eval` tasks and
	// opted-in relays may be handed them when no real work is assignable.
	// Default false - no relay is ever handed an eval task, and no eval
	// dispatch code path fires, until an operator turns this on.
	ContributeEvalEnabled bool `yaml:"contribute_eval_enabled,omitempty"`
	// EvalJudgeModel is the model the hub's own blinded pairwise LLM-judge
	// comparison runs on (#22316 / #22359). Empty (the default) keeps the
	// judge fully disabled - no judge call is ever made. HIVE_EVAL_JUDGE_MODEL
	// overrides it. Resolve with EffectiveEvalJudgeModel(), never the raw
	// field.
	EvalJudgeModel string `yaml:"eval_judge_model,omitempty"`
	// EvalJudgeMaxPerDay caps how many judge comparisons the hub runs per UTC
	// day when the judge is enabled (#22359); 0 disables judging even when a
	// model is set, so enabling the judge always takes an explicit positive
	// cap. HIVE_EVAL_JUDGE_MAX_PER_DAY overrides it. Resolve with
	// EffectiveEvalJudgeMaxPerDay(), never the raw field.
	EvalJudgeMaxPerDay int `yaml:"eval_judge_max_per_day,omitempty"`
	// ContributeWallRetentionDays bounds persisted contributor-wall posts on the
	// hub data volume. 0/unset resolves to the dashboard's 90-day default.
	ContributeWallRetentionDays int `yaml:"contribute_wall_retention_days,omitempty"`
	// NPSEnabled opts this hive's dashboard into the NPS feedback prompt, whose
	// responses are forwarded to the hub (issue #9610). A POINTER so an absent
	// value means "use the default": ON for hub-provisioned hosted spokes, OFF
	// for every self-hosted or standalone install, because the hive never sends
	// data off-box without an explicit operator opt-in. HIVE_NPS_ENABLED
	// overrides it. Resolve with NPSFeedbackEnabled(), never the raw field.
	NPSEnabled *bool `yaml:"nps_enabled,omitempty"`
	// NPSRelayURL is the base URL of the hivecommons NPS relay (issue #9619).
	// A standalone spoke (NPS enabled, no hub link) registers a self-generated
	// Ed25519 key at <url>/register and POSTs signed responses here; a hub
	// pulls from <url>/pending and acks at <url>/ack. Empty (the default)
	// disables the relay path entirely. HIVE_NPS_RELAY_URL overrides it.
	// Resolve with EffectiveNPSRelayURL(), never the raw field.
	NPSRelayURL string `yaml:"nps_relay_url,omitempty"`
	// NPSRelayPullSecret is the hub's credential for pulling and acking relay
	// entries (issue #9619). Hub-only and a secret: never logged, and excluded
	// from JSON. HIVE_NPS_RELAY_PULL_SECRET overrides it.
	NPSRelayPullSecret string `yaml:"nps_relay_pull_secret,omitempty" json:"-"`
	// Notifications contains hub-only notification sinks. Secrets below this
	// node are intentionally excluded from JSON/status output.
	Notifications HubNotificationsConfig `yaml:"notifications,omitempty" json:"-"`
	// Contribute title/author/label filters use a single list plus a mode:
	//   - FilterModeAllow ("allow"): allowlist — an item passes ONLY if it
	//     matches the list (a non-empty list is required for the filter to gate;
	//     an empty allow list means "no items pass" is intentionally avoided —
	//     see passesContributeFilter, where an empty allow list is treated as
	//     "filter off" so a half-configured filter never silently blocks all).
	//   - FilterModeDeny ("deny", default): denylist — an item is skipped if it
	//     matches the list; everything else passes.
	// The *DenyTitles/*DenyAuthors/*DenyLabels fields hold the LIST for each
	// filter regardless of mode (names kept for backward compatibility with
	// existing on-disk config; the mode decides allow vs deny). ContributeAllowLabels
	// is retained only for one-time migration into DenyLabels+LabelsMode.
	ContributeTitlesMode  string   `yaml:"contribute_titles_mode,omitempty"`
	ContributeAuthorsMode string   `yaml:"contribute_authors_mode,omitempty"`
	ContributeLabelsMode  string   `yaml:"contribute_labels_mode,omitempty"`
	ContributeAllowLabels []string `yaml:"contribute_allow_labels"`
	ContributeDenyLabels  []string `yaml:"contribute_deny_labels"`
	// ContributeNeedsDecisionLabel is applied by contributor relays when an agent
	// concludes an issue is waiting on a maintainer decision. Nil means the default
	// needs-decision label; an explicit empty string disables relay labelling and
	// does not add a decision label to the skip set.
	ContributeNeedsDecisionLabel *string `yaml:"contribute_needs_decision_label,omitempty"`
	// ContributeAuditShareRequest is the relay audit level this hive ASKS
	// contributors to share with it (hivecommons/hive#13458): "lifecycle",
	// "commands" or "reasoning". It is advertised on auth_ok and on the
	// /contribute page so a contributor sees it before deciding; it is a
	// request only — nothing is uploaded unless the contributor opts in with
	// `hivectl hives set <name> --share-audit`, and a contributor who does not
	// is admitted exactly as before. Empty (the default) requests nothing.
	ContributeAuditShareRequest string `yaml:"contribute_audit_share_request,omitempty"`
	// ContributeSkipLabels is the hive-wide "not contributor work" label set.
	// Matching is case-insensitive and uses path.Match-style glob patterns (not
	// substring matching), so "discussion" matches that label and
	// "wayfinder:*" matches "wayfinder:grilling". The effective set defaults to
	// DefaultContributeSkipLabels and always includes "blocked" as the historical
	// floor, even if an operator-supplied list omits it.
	ContributeSkipLabels          []string `yaml:"contribute_skip_labels,omitempty"`
	ContributeDenyTitles          []string `yaml:"contribute_deny_titles"`
	ContributeDenyAuthors         []string `yaml:"contribute_deny_authors"`
	ContributeAllowModels         []string `yaml:"contribute_allow_models"`
	ContributeRejectUnknownModels bool     `yaml:"contribute_reject_unknown_models"`
	// ContributeModelPreference orders who is offered contributor work first.
	// Each entry is one group, the most preferred first: model patterns
	// (contribute_allow_models syntax) separated by spaces. An accepted model
	// in no group comes after every group. Empty = no preference. It admits
	// and rejects nobody. The model is what the worker reports and is not
	// verified: a worker can claim a preferred model to be offered work first.
	ContributeModelPreference []string `yaml:"contribute_model_preference,omitempty"`
	// ContributeAcceptedModelNames is the readable list of accepted models
	// shown to contributors on /contribute and in the relay's rejection
	// message, e.g. "Claude Opus 5" (hivecommons/hive#24110). Patterns cannot
	// always be turned into names, so the owner enters them; when empty the
	// notice lists the patterns, with regexes spelled out as names, and points
	// to a maintainer for the rest. Display only: admission is decided by
	// ContributeAllowModels alone.
	ContributeAcceptedModelNames []string `yaml:"contribute_accepted_model_names,omitempty"`
	// ContributeModelRequestURL is where a contributor asks a maintainer to
	// accept another model. Empty defaults to a new issue on the hive's
	// primary repository (DefaultContributeModelRequestURL).
	ContributeModelRequestURL string `yaml:"contribute_model_request_url,omitempty"`
	// ContributeMinReasoningEffort is the contributor reasoning-effort floor:
	// a relay whose reported reasoning_effort ranks below it on
	// ReasoningEffortLadder (minimal < low < medium < high < xhigh < max) is
	// rejected at connect time. Empty means no floor. The comparison is
	// per-backend (ReasoningEffortMeetsFloor), so a floor above a backend's
	// highest level is satisfied by that backend's highest level.
	ContributeMinReasoningEffort string `yaml:"contribute_min_reasoning_effort,omitempty"`
	// ContributeMinRelayVersion raises the minimum release for contributor
	// work that can write a pull request above the built-in repair floor.
	// A release value also requires a reported release for that work.
	// Set "warn-only" to warn at the built-in floor while admitting work.
	// Relays below the floor can still connect and receive update guidance.
	ContributeMinRelayVersion string `yaml:"contribute_min_relay_version,omitempty"`
	// ContributeRejectUnknownEffort decides how a relay whose effort cannot be
	// ranked (empty, unrecognised, or invalid for its backend) is treated when
	// a floor is set: rejected when true, admitted when false — the effort
	// analogue of ContributeRejectUnknownModels.
	ContributeRejectUnknownEffort bool `yaml:"contribute_reject_unknown_effort,omitempty"`
	// ContributeFixLentPush decides whether the hub may give a PR's rework to
	// a relay whose contributor cannot push to the PR's branch, lending that
	// one task a short-lived push key for the PR's repository
	// (hivecommons/hive#25022): off (default), fallback (only when no
	// connected relay can push with its own login, or after the PR has
	// waited an hour) or always. Resolved by FixLentPushMode.
	ContributeFixLentPush string `yaml:"contribute_fix_lent_push,omitempty"`
	// ContributeFixLentPushMinTier is the lowest trust tier a relay needs to
	// be lent a push key: contributor (default), trusted or merger. Resolved
	// by FixLentPushMinTier.
	ContributeFixLentPushMinTier string `yaml:"contribute_fix_lent_push_min_tier,omitempty"`
	// ContributeTokenRepoScope selects how many repositories a per-task
	// contributor push token is minted for (the C4 single-repo contract and
	// its widening, hivecommons/hive#29468 follow-on):
	//   - task (DEFAULT, the C4 behaviour): the task's own repository, or the
	//     declared fix repository when the issue body carries one
	//     (hivecommons/hive#28829). One repository per token.
	//   - task_and_fix_repo: the issue's repository PLUS the declared fix
	//     repository — the minimal widening for the cross-repo shape where a
	//     worker may need to reference or touch both.
	//   - all_managed: every GitHub repository in the hive's managed
	//     (contribution-eligible) set. A DELIBERATE, OPERATOR-SELECTED,
	//     TEMPORARY widening that re-widens what C4 narrowed; it must be
	//     turned back to task once filers emit the "Fix repository:"
	//     declaration reliably (#29468). Every mint names its scope mode in
	//     the audit log either way.
	// Resolved by TokenRepoScopeMode; an unknown value is refused at load
	// (Config.Validate) and on the settings editor (ValidateHubSettings).
	ContributeTokenRepoScope string `yaml:"contribute_token_repo_scope,omitempty"`
	// WorkflowMode is the issue-to-merge workflow: detailed (default) or
	// simple. Resolved by EffectiveWorkflowMode (workflow_mode.go).
	WorkflowMode string `yaml:"workflow_mode,omitempty"`
	// SimpleParkedFix lets the simple workflow offer a pull request that waits
	// on a person's decision for its red checks alone, and draw such a row as
	// PR in progress with the decision deferred. The question and its label
	// stay for a red check; a conflict moves the label to the fixing stage
	// (hivecommons/hive#26482). Unset is on; it has no effect in detailed
	// mode. Resolved by SimpleParkedFixEnabled (workflow_mode.go).
	SimpleParkedFix *bool `yaml:"simple_parked_fix,omitempty"`
	// PRWaitOwnDraftIdle is how long a draft pull request the hive or one of
	// its owners opened may go without an update before the simple workflow
	// offers it to workers to finish or close (default 30m; "off" never
	// offers it). Resolved by PRWaitOwnDraftIdleAfter (workflow_mode.go).
	PRWaitOwnDraftIdle string `yaml:"pr_wait_own_draft_idle,omitempty"`
	// PRWaitOfferLimit is how long a pull request may stay on offer with no
	// worker taking it before the board counts it (default 30m). Resolved by
	// EffectivePRWaitOfferLimit.
	PRWaitOfferLimit string `yaml:"pr_wait_offer_limit,omitempty"`
	// PRWaitRecheck is how long a pull request may wait for something outside
	// the hive (a bot's next run, a run in progress) before the board counts
	// it (default 1h). Resolved by EffectivePRWaitRecheck.
	PRWaitRecheck string `yaml:"pr_wait_recheck,omitempty"`
	// PRTakeoverLimit is how often the simple workflow offers a pull request
	// head its workers gave up on to workers again at once, before it pauses
	// between rounds (default 1). -1 switches the retries off: the owner is
	// asked instead. Resolved by EffectivePRTakeoverLimit (workflow_mode.go).
	PRTakeoverLimit *int `yaml:"pr_takeover_limit,omitempty"`
	// PRRetryPauseMax caps the pause between two such rounds, which starts at
	// pr_wait_recheck and doubles (default 6h). A pull request failing for
	// longer than this is counted in the board's health line. Resolved by
	// EffectivePRRetryPauseMax.
	PRRetryPauseMax string `yaml:"pr_retry_pause_max,omitempty"`
	// PRCopyAfter is how long the author of a pull request no worker may push
	// to has, from the worker's report, before the simple workflow opens the
	// hive's own pull request on the same commits (default 30m; "off" keeps
	// offering the head to workers). Resolved by PRCopyAfterWait
	// (workflow_mode.go, hivecommons/hive#28951).
	PRCopyAfter string `yaml:"pr_copy_after,omitempty"`
	// PRStuckAfter is how long such a pull request may stay on offer unchanged,
	// with nobody able to push it taking it, before the hive takes that step
	// anyway (default 1h; "off" waits without limit). Resolved by
	// PRStuckAfterWait.
	PRStuckAfter string `yaml:"pr_stuck_after,omitempty"`
	// BlockedRecheck: see EffectiveBlockedRecheck (default 72h; "off").
	BlockedRecheck string `yaml:"blocked_recheck,omitempty"`
	// CloseOnVerifiedReport lets the hive close an issue itself when a worker
	// it trusts reports that nothing is left and every pull request the report
	// cites is merged (hivecommons/hive#27312). Unset is on. Resolved by
	// CloseOnVerifiedReportEnabled (close_verified_report.go).
	CloseOnVerifiedReport *bool `yaml:"close_on_verified_report,omitempty"`
	// ContributeRepoFilters are optional, full owner/name keyed admission
	// filters layered on top of the hive-wide title/author/label filters.
	ContributeRepoFilters map[string]ContributeRepoFilter `yaml:"contribute_repo_filters,omitempty" json:"contribute_repo_filters,omitempty"`
	// ContributeUmbrella decides which issues are umbrella, tracker or
	// owner-only work that a contributor relay is never handed, with a
	// per-repo override map (hivecommons/hive#19078). See ContributeUmbrella.
	ContributeUmbrella ContributeUmbrella `yaml:"contribute_umbrella,omitempty" json:"contribute_umbrella,omitempty"`
	// ContributeSkipAssignedToOthers, when true, makes the /contribute queue
	// skip any issue that is already assigned to someone OTHER than the
	// contributor requesting work. An issue assigned to the contributor
	// themselves (or unassigned) is still eligible. Default false preserves the
	// prior behavior of handing out issues regardless of assignment (#2357).
	ContributeSkipAssignedToOthers bool `yaml:"contribute_skip_assigned_to_others"`
	// ContributeCooldownEnabled toggles the POST-COMPLETION cooldown that keeps a
	// just-worked issue out of the /contribute queue for a while (see
	// contribute_ws.go markTaskCompleted / isTaskInCooldown). It is a POINTER so
	// that an absent value (older on-disk config that predates this toggle) means
	// "unset" and defaults to ENABLED — the prior, backward-compatible behavior.
	// A non-nil false explicitly DISABLES cooldown gating (no completed issue is
	// ever excluded from the queue for cooldown; failure quarantine is unaffected
	// and stays on). Use IsContributeCooldownEnabled() to resolve the effective
	// value rather than reading the pointer directly.
	ContributeCooldownEnabled *bool `yaml:"contribute_cooldown_enabled,omitempty"`
	// ContributeCooldownHours is the WITH-PR completion cooldown period in hours —
	// the operator-tunable replacement for the hardcoded default of
	// contributeCooldownDefaultHours (168h / one week). 0 or unset means "use the
	// default"; any positive value is clamped to
	// [contributeCooldownMinHours, contributeCooldownMaxHours] in Normalize.
	// Resolve with ContributeCooldownHoursOrDefault(), never by reading the raw
	// field (which may legitimately be 0 == default). The short NO-PR cooldown is
	// left as its own const and is not tuned here (the operator specifically asked
	// for the week-long period to be adjustable).
	ContributeCooldownHours int `yaml:"contribute_cooldown_hours,omitempty"`
	// TaskMCPRelatedWorkRecencyDays bounds how far back task MCP related_work()
	// includes merged/closed work when serving cache-only context.
	TaskMCPRelatedWorkRecencyDays int `yaml:"task_mcp_related_work_recency_days,omitempty" json:"task_mcp_related_work_recency_days,omitempty"`
	// TaskMCPHistoryLimit bounds cached history() rows before pagination.
	TaskMCPHistoryLimit int `yaml:"task_mcp_history_limit,omitempty" json:"task_mcp_history_limit,omitempty"`
	// TaskMCPKnowledgeLimit bounds cached knowledge() results before pagination.
	TaskMCPKnowledgeLimit int `yaml:"task_mcp_knowledge_limit,omitempty" json:"task_mcp_knowledge_limit,omitempty"`
	// TaskMCPDependenciesLimit bounds dependency graph rows before pagination.
	TaskMCPDependenciesLimit int `yaml:"task_mcp_dependencies_limit,omitempty" json:"task_mcp_dependencies_limit,omitempty"`
	// ContributeCloseAlreadyDone lets the hub close an issue when a contributor's
	// no_work_needed verdict is explicitly "already done" and the cited PR/commit
	// verifies as landed on the repo's default branch. Nil defaults OFF: the safe
	// default is comment + label, so maintainers can close after reviewing.
	ContributeCloseAlreadyDone *bool `yaml:"contribute_close_already_done,omitempty"`
	// ContributeAlreadyDoneLabel is applied to issues a contributor found already
	// resolved when the cited PR verifies as merged. An "already done" verdict
	// with no cited PR/commit, or one that fails verification, gets a comment and
	// the ContributeAlreadyDoneHoldDays hold instead, never this label. It is also
	// in the default contribute skip label set, so labelled issues stay out of
	// the offer queue until a maintainer removes it.
	ContributeAlreadyDoneLabel string `yaml:"contribute_already_done_label,omitempty"`
	// ContributeAlreadyDoneHoldDays is the longer offer suppression for
	// an "already done" verdict while the label/comment path is pending or if
	// cited evidence cannot be verified. It is
	// deliberately separate from ContributeCooldownHours so operators can shorten
	// ordinary task cooldowns without re-offering likely-settled issues daily.
	ContributeAlreadyDoneHoldDays int `yaml:"contribute_already_done_hold_days,omitempty"`
	// Deprecated: use contribute_already_done_hold_days. Kept so existing
	// experimental configs from the partial #8477 branch continue to load.
	ContributeAlreadyDoneUnverifiedHoldDays int `yaml:"contribute_already_done_unverified_hold_days,omitempty"`
	// ContributeQueueOrder is the OPERATOR PRIORITY OVERRIDE for the ready-work
	// queue: an ordered list of "owner/repo#number" keys the operator dragged to
	// the front on the Operations tab. When set, these issues are OFFERED FIRST —
	// both in the queue display (ReadyQueue) and in selectTask's candidate ordering
	// — in exactly this order; everything else follows in the established default
	// order. It only reorders OFFER PRIORITY: a key here that is filtered out by
	// admission / cooldown / disabled-repo / in-flight rules is still excluded, and
	// a stale key (no longer actionable) is simply skipped. Persisted through the
	// same Config.Hub.* mechanism as the other admission settings so it survives
	// restart, and edited only through the authenticated PUT /api/contribute/queue/order
	// endpoint (owner/read-write only).
	ContributeQueueOrder []string `yaml:"contribute_queue_order,omitempty"`
	// ContributeQueueHold is the OPERATOR HOLD set for the ready-work queue: an
	// unordered list of "owner/repo#number" keys the operator parked from the
	// Operations tab. A held issue is NEVER offered — it is excluded from BOTH the
	// queue display's offer-eligible set (ReadyQueue) and selectTask's candidate
	// selection — and it stays parked INDEFINITELY until the operator Resumes it.
	// This is DISTINCT from cooldown (time-based, self-clearing): a hold is a
	// manual, persistent operator decision. Held rows remain VISIBLE on the
	// Operations tab (rendered greyed with an "on hold" badge) so the operator can
	// always see and Resume them. Persisted through the same Config.Hub.* mechanism
	// as ContributeQueueOrder so it survives restart, and edited only through the
	// authenticated POST /api/contribute/queue/hold endpoint (owner/read-write only).
	ContributeQueueHold []string `yaml:"contribute_queue_hold,omitempty"`
	// ContributeQueueHoldReasons is an OPTIONAL parallel map (canonical
	// "owner/repo#number" key -> short operator note) annotating why an issue in
	// ContributeQueueHold was parked. It is a companion to — not a replacement for —
	// ContributeQueueHold: the []string set above remains the authoritative source of
	// truth for WHICH issues are held (every admission check reads it); this map only
	// carries the human-facing REASON, surfaced in the on-hold badge tooltip. A hold
	// with no reason simply has no entry here (the badge falls back to its generic
	// text), so holding without a note works exactly as before. Kept as a parallel
	// map, rather than folding the reason into ContributeQueueHold, so the many
	// read sites of the []string set stay untouched. Written only by the same
	// authenticated POST /api/contribute/queue/hold endpoint that maintains the set,
	// and pruned to the held keys on every write so it never leaks stale reasons.
	ContributeQueueHoldReasons map[string]string `yaml:"contribute_queue_hold_reasons,omitempty"`
	// OwnerActions is the opt-in list of management actions the owner of a
	// self-service (byo-) hive allows the hub to deliver via the heartbeat
	// response. When empty (default), no owner actions are ever acted on.
	// Valid values: "upgrade", "switch_channel", "restart", "breaker",
	// "reset_agent_restarts". The spoke runs an action only with an approval
	// signed by OwnerActionPublicKey's private key (hivectl owner-action sign).
	OwnerActions []string `yaml:"owner_actions,omitempty" json:"owner_actions,omitempty"`
	// OwnerActionPublicKey is the hex Ed25519 public key enrolled locally by
	// the owner to approve actions (hivectl owner-action keygen prints it). It
	// must not be a hub signing key. Unset means no owner action ever runs.
	OwnerActionPublicKey string `yaml:"owner_action_public_key,omitempty" json:"owner_action_public_key,omitempty"`
	// ContributeRequireExplicitAccept gates HOW a contributor's scoped GitHub
	// credential is delivered relative to task acceptance (kubestellar/hive#2537).
	// The credential is ALWAYS delivered only AFTER an acceptance decision — it no
	// longer travels bundled in the task_assign message. This toggle only chooses
	// WHO makes that decision:
	//   - nil / false (DEFAULT): trusted-source AUTO-ACCEPT. A task that already
	//     passed admission (the title/author/label filters, disabled-repo/tier
	//     gates, cooldown, and the per-tier trust gate in selectTask) is
	//     auto-accepted the instant it is assigned, and the scoped credential is
	//     delivered immediately after — no human in the loop. This keeps an
	//     unattended fleet running exactly as before: the only observable change is
	//     that the credential arrives in a distinct message right after task_assign
	//     rather than inside it.
	//   - true: EXPLICIT (manual/human) acceptance. The hub withholds the credential
	//     until the client sends a task_accepted for the assigned task; a task that
	//     is never accepted (declined, timed out, or reconnected away) never
	//     receives a credential. This is the opt-in "mandatory acceptance" mode for
	//     operators who want a wait state.
	// A POINTER so an absent value (older on-disk config) resolves to the
	// backward-compatible auto-accept default via IsContributeRequireExplicitAccept().
	ContributeRequireExplicitAccept *bool `yaml:"contribute_require_explicit_accept,omitempty"`
	// ContributeDelegatableRoles is the hive-wide allow-list of spoke agent roles
	// an owner may assign to a contributor ("Acting as"). It does NOT govern a
	// relay's own HIVE_AGENT_ROLE / auth_response.role request: since #26319
	// that is checked against ClankerAgentRoles and ClankerAgentGrants.
	// Empty means the safe default set: scanner, quality, outreach. Privileged roles
	// (ci-maintainer, sec-check, architect) must be explicitly listed here AND
	// granted on the contributor profile; supervisor is never delegatable.
	ContributeDelegatableRoles []string `yaml:"contribute_delegatable_roles,omitempty"`
	// ClankerAgentRoles lists which hive agent roles a contributor's Clanker
	// may RUN, that is, take over as the hive agent itself rather than merely
	// working a contributor task under the contributor's identity. It is a
	// SEPARATE and STRICTER path than ContributeDelegatableRoles: being
	// delegatable to a contributor relay never implies being runnable by a
	// Clanker, and scanner is refused here even though it is delegatable
	// there. EMPTY IS THE DEFAULT AND MEANS NONE: with no entry no role may
	// be run by a Clanker. And a role being listed is necessary but not
	// sufficient: the contributor also needs an explicit grant in
	// ClankerAgentGrants for that same role. supervisor is never runnable by
	// a Clanker and is dropped if listed. Resolve through
	// ClankerAgentRoleSet/ClankerAgentAllowed.
	ClankerAgentRoles []string `yaml:"clanker_agent_roles,omitempty" json:"clanker_agent_roles,omitempty"`
	// ClankerAgentGrants names the contributor identities allowed to run a
	// given hive agent role in their Clanker. EACH GRANT IS ONE IDENTITY AND
	// ONE ROLE: a grant for scanner does not admit reviewer, and a grant for
	// one login says nothing about another. EMPTY IS THE DEFAULT AND MEANS
	// NOBODY. A grant for a role that ClankerAgentRoles does not list is
	// refused at load, because it could never take effect. Resolve through
	// HasClankerAgentGrant/ClankerAgentAllowed.
	ClankerAgentGrants []ClankerAgentGrant `yaml:"clanker_agent_grants,omitempty" json:"clanker_agent_grants,omitempty"`
	// ClankerLaneClaimTTLS is how long a Clanker's lane claim
	// (/api/contribute/role-work/{claim,renew}) is held without renewal. It
	// exists because the claim is the ONLY thing that keeps an item away from
	// every other worker: the lane claim store is in memory and expires on
	// this deadline, so a Clanker that dies without releasing leaves its
	// items unoffered for exactly this long. The default is deliberately
	// short (see DefaultClankerLaneClaimTTLS) because renewal is one cheap
	// HTTP call and a dead holder is the failure worth bounding. A relay
	// renews at a third of this value, so nothing is lost to a single slow
	// request. Zero means the default; the loader raises anything below
	// MinClankerLaneClaimTTLS to that floor. Hot reload applies a new value to
	// the next claim or renew without a restart.
	ClankerLaneClaimTTLS int `yaml:"clanker_lane_claim_ttl_s,omitempty" json:"clanker_lane_claim_ttl_s,omitempty"`
	// ClankerLaneNoProgressCap is how many lane turns may end on one head of
	// a pull request without a new head before the lane stops offering that
	// head (withheld reason no_progress, hivecommons/hive#25999). It bounds
	// the loop in which worker after worker claims the same head, pushes
	// nothing and leaves another comment. A new head starts from zero. Zero
	// or unset means DefaultClankerLaneNoProgressCap; hot reload applies a
	// new value to the next lane read.
	ClankerLaneNoProgressCap int `yaml:"clanker_lane_no_progress_cap,omitempty" json:"clanker_lane_no_progress_cap,omitempty"`
	// PriorityItems is hub.priority_items (hivecommons/hive#26224): which
	// items every hand-out surface offers first - a counted star, an end-user
	// customer's issue, a high-priority label - and the starvation guard for
	// the rest. It changes order only, never eligibility. nil means the
	// defaults in hub_priority_items.go; resolve through the PriorityItems*
	// accessors, and it is validated by ValidatePriorityItems.
	PriorityItems *PriorityItemsConfig `yaml:"priority_items,omitempty" json:"priority_items,omitempty"`
	// ClankerAdjudicatorLiftsNeedsHuman decides what a ClankeR adjudicator's
	// REPAIR or DE-ESCALATE verdict does to the hive's own `needs-human`
	// (hivecommons/hive#26216). It is a SEPARATE switch from permitting and
	// granting the adjudicator role on purpose: clanker_agent_roles and
	// clanker_agent_grants let a contributor's ClankeR work the adjudication
	// lane and record verdicts, and they never, by themselves, let that
	// ClankeR release a hold a person is waiting behind.
	//   - false (DEFAULT, and the zero value): the verdict is recorded and the
	//     pull request is handed to a maintainer for confirmation. needs-human
	//     stays; a trusted merger's `/hive approve` lifts it.
	//   - true: the hive lifts a needs-human IT applied when the verdict is
	//     delivered. A needs-human a person applied is never lifted by a
	//     ClankeR verdict, whatever this says.
	// Read from the live config on every verdict, so a change applies to the
	// next one without a restart.
	ClankerAdjudicatorLiftsNeedsHuman bool `yaml:"clanker_adjudicator_lifts_needs_human,omitempty" json:"clanker_adjudicator_lifts_needs_human,omitempty"`
	// AdjudicatorShadowMode is on by default (nil). On, the adjudicator's
	// recommendations are recorded and shown as what it would recommend, and
	// nothing acts on them. Only a person turns it off, once the track record
	// (GET /api/adjudicator/track-record) is good enough
	// (hivecommons/hive#28793).
	AdjudicatorShadowMode *bool `yaml:"adjudicator_shadow_mode,omitempty" json:"adjudicator_shadow_mode,omitempty"`
	// ClankerLaneHolderBootGraceS is how long after the hive process starts
	// a lane claim holder's missing presence is NOT read as the holder being
	// gone. Relay heartbeats and worker-presence rows live in the process's
	// memory and are empty after a restart, while lane claims are read back
	// from the durable ledger; without this grace the first lane poll after
	// every upgrade would release each restored claim whose worker had not
	// yet heartbeated again and hand its item to a second worker. Zero means
	// the default (DefaultClankerLaneHolderBootGraceS). It only matters when
	// clanker_lane_claim_ttl_s is longer than the presence window: with a
	// shorter TTL the TTL alone ends a dead holder's claim.
	ClankerLaneHolderBootGraceS int `yaml:"clanker_lane_holder_boot_grace_s,omitempty" json:"clanker_lane_holder_boot_grace_s,omitempty"`
	// StandbyContributors is the hive-wide approved list for standby
	// (RFC #7629): the GitHub logins whose relays may be offered work from a
	// lane paused for budget. Approval is durable and lives here; a relay
	// declaring standby is volunteering, which grants nothing. A login here
	// grants nothing else either — not a trust tier, not a role, not a
	// credential. Empty (the default) means standby can offer work to nobody,
	// and a lane with `standby.enabled: true` and an empty list fails the
	// load rather than sitting inert. Resolve through
	// StandbyContributorSet()/IsStandbyContributorApproved().
	StandbyContributors []string `yaml:"standby_contributors,omitempty"`
	// StandbyModelTiers maps whole contributor model configurations to the
	// RFC #6825 capability tiers. Owner-authored, and it ships EMPTY with no
	// defaults: an unmapped configuration is unknown, and unknown never
	// qualifies, so a hive that has not written this mapping reports "0
	// qualify" rather than admitting a model nobody assessed.
	StandbyModelTiers []StandbyModelTier `yaml:"standby_model_tiers,omitempty"`
	// StandbyItemTiers maps classes of WORK ITEM to the tier a donated
	// configuration must have to be offered one. Owner-authored, and it ships
	// EMPTY: with no entries, item-tier matching is not in force at all and
	// the lane floor decides alone, exactly as it did before S7. An item that
	// is not on a non-empty list is `unknown`, and an unknown item is not
	// standby-eligible.
	//
	// It is the authoritative T3 list. Hive's classifier can PROPOSE a tier
	// for an item, and no proposal can put an item on this list or widen what
	// the list says — see `standby.ItemTiers` and the design record's answer
	// to the RFC's fourth open question.
	StandbyItemTiers []StandbyItemTier `yaml:"standby_item_tiers,omitempty"`
	// StandbyAllowPrivateRepos opts standby dispatch into private
	// repositories. Default OFF: a standby contributor receives the full task
	// context, which for a private repository is read access in substance.
	// Resolve through IsStandbyPrivateReposAllowed().
	StandbyAllowPrivateRepos bool                   `yaml:"standby_allow_private_repos,omitempty"`
	ContributeAnnouncement   ContributeAnnouncement `yaml:"contribute_announcement,omitempty" json:"contribute_announcement,omitempty"`
	DisabledRepos            []string               `yaml:"disabled_repos"`
	DisabledTiers            []string               `yaml:"disabled_tiers"`
	TierLimits               map[string]TierRate    `yaml:"tier_limits"`
	SnapshotIntervalMin      int                    `yaml:"snapshot_interval_min"`
	// NPSTiming overrides the dashboard NPS prompt's eligibility rules (issue
	// #9610). Every zero field keeps the console-identical default; resolve
	// with EffectiveNPSTiming(), never the raw fields. See nps_options_config.go.
	NPSTiming NPSTimingConfig `yaml:"nps_timing,omitempty"`
	// NPSDetractorIssues opts this hive into letting a detractor (score 1)
	// open a PUBLIC issue from their NPS feedback, with explicit consent.
	// Default OFF. See nps_options_config.go.
	NPSDetractorIssues NPSDetractorIssuesConfig `yaml:"nps_detractor_issues,omitempty"`
}

// Contribute completion-cooldown defaults and clamp bounds. These live in the
// config package because both the resolver methods below and the Normalize path
// reference them; the dashboard keeps its own equal DEFAULT const
// (completedTaskCooldownHours) as the runtime fallback for hubs built without a
// Config (e.g. direct-in-test construction).
const (
	// DefaultTaskMCPRelatedWorkRecencyDays is the cache-only related_work()
	// recency window when hive.yaml does not override it.
	DefaultTaskMCPRelatedWorkRecencyDays = 14
	DefaultTaskMCPHistoryLimit           = 20
	DefaultTaskMCPKnowledgeLimit         = 20
	DefaultTaskMCPDependenciesLimit      = 20
	// contributeCooldownDefaultHours is the with-PR completion cooldown used when
	// ContributeCooldownHours is unset/0 — one week, matching the historical
	// hardcoded default.
	contributeCooldownDefaultHours = 168
	// contributeCooldownMinHours / contributeCooldownMaxHours clamp an
	// operator-supplied period to a sane range (one hour .. one year) so a stray
	// value cannot park an issue effectively forever or disable the cooldown by
	// rounding to zero.
	contributeCooldownMinHours        = 1
	contributeCooldownMaxHours        = 8760
	contributeAlreadyDoneLabelDefault = DefaultContributeAlreadyDoneLabel
	contributeAlreadyDoneDefaultDays  = DefaultContributeAlreadyDoneHoldDays
	contributeAlreadyDoneMinDays      = 1
	contributeAlreadyDoneMaxDays      = 365
)

// IsContributeCooldownEnabled resolves the effective on/off state of the
// post-completion cooldown. A nil pointer (unset, older config) defaults to
// ENABLED for backward compatibility; an explicit false disables it.
func (h HubConfig) IsContributeCooldownEnabled() bool {
	return h.ContributeCooldownEnabled == nil || *h.ContributeCooldownEnabled
}

// IsContributeCloseAlreadyDone resolves the verified already-done auto-close
// toggle. Unset defaults to false; the default action is comment + label.
func (h HubConfig) IsContributeCloseAlreadyDone() bool {
	return h.ContributeCloseAlreadyDone != nil && *h.ContributeCloseAlreadyDone
}

// ContributeAlreadyDoneLabelOrDefault resolves the label that marks issues a
// contributor found already resolved.
func (h HubConfig) ContributeAlreadyDoneLabelOrDefault() string {
	if label := strings.TrimSpace(h.ContributeAlreadyDoneLabel); label != "" {
		return label
	}
	return contributeAlreadyDoneLabelDefault
}

// IsContributeRequireExplicitAccept resolves the effective acceptance mode for
// contributor credential delivery (kubestellar/hive#2537). A nil pointer (unset,
// older config) resolves to FALSE — trusted-source auto-accept — so an existing
// deployment keeps handing credentials to admitted tasks without a wait state; an
// explicit true opts into mandatory (human/manual) acceptance where the credential
// is withheld until the client accepts the assigned task.
func (h HubConfig) IsContributeRequireExplicitAccept() bool {
	return h.ContributeRequireExplicitAccept != nil && *h.ContributeRequireExplicitAccept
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

// Per-task push-token repository-scope modes (hivecommons/hive#29468
// follow-on). The default keeps the C4 single-repo contract; the other two
// are explicit, audited widenings an operator opts into.
const (
	// TokenRepoScopeTask is the default: one repository per token — the
	// task's own, or its declared fix repository.
	TokenRepoScopeTask = "task"
	// TokenRepoScopeTaskAndFixRepo mints for the issue's repository and the
	// declared fix repository together.
	TokenRepoScopeTaskAndFixRepo = "task_and_fix_repo"
	// TokenRepoScopeAllManaged mints for every GitHub repository in the
	// hive's contribution-eligible managed set. Temporary operator-selected
	// test mode: it re-widens what C4 narrowed, so it must not outlive the
	// "Fix repository:" declaration rollout.
	TokenRepoScopeAllManaged = "all_managed"

	DefaultTokenRepoScope = TokenRepoScopeTask
)

// TokenRepoScopes are the accepted values of hub.contribute_token_repo_scope,
// in order.
var TokenRepoScopes = []string{TokenRepoScopeTask, TokenRepoScopeTaskAndFixRepo, TokenRepoScopeAllManaged}

// TokenRepoScopeMode resolves hub.contribute_token_repo_scope: trimmed and
// lower-cased; empty or unknown is task (the C4 default). Unknown values are
// ALSO refused at load and by the settings editor, so this fallback only
// covers a hub whose config predates the key.
func (h HubConfig) TokenRepoScopeMode() string {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeTokenRepoScope)); slices.Contains(TokenRepoScopes, v) {
		return v
	}
	return DefaultTokenRepoScope
}

// ValidateTokenRepoScope refuses a hub.contribute_token_repo_scope that is
// neither empty nor one of TokenRepoScopes. It is the single shape rule
// shared by Config.Validate (boot and reload) and ValidateHubSettings (the
// settings editor), so the two can never disagree about what the key accepts.
func (h HubConfig) ValidateTokenRepoScope() error {
	if v := strings.ToLower(strings.TrimSpace(h.ContributeTokenRepoScope)); v != "" && !slices.Contains(TokenRepoScopes, v) {
		return fmt.Errorf("hub.contribute_token_repo_scope must be one of %s", strings.Join(TokenRepoScopes, ", "))
	}
	return nil
}

func (h HubConfig) TaskMCPRelatedWorkRecencyDaysOrDefault() int {
	if h.TaskMCPRelatedWorkRecencyDays > 0 {
		return h.TaskMCPRelatedWorkRecencyDays
	}
	return DefaultTaskMCPRelatedWorkRecencyDays
}

func (h HubConfig) TaskMCPHistoryLimitOrDefault() int {
	if h.TaskMCPHistoryLimit > 0 {
		return h.TaskMCPHistoryLimit
	}
	return DefaultTaskMCPHistoryLimit
}

// AdjudicatorShadow reports whether the adjudicator's recommendations are only
// watched. Anything but an explicit false is on.
func (h HubConfig) AdjudicatorShadow() bool {
	return h.AdjudicatorShadowMode == nil || *h.AdjudicatorShadowMode
}

func (h HubConfig) TaskMCPKnowledgeLimitOrDefault() int {
	if h.TaskMCPKnowledgeLimit > 0 {
		return h.TaskMCPKnowledgeLimit
	}
	return DefaultTaskMCPKnowledgeLimit
}

func (h HubConfig) TaskMCPDependenciesLimitOrDefault() int {
	if h.TaskMCPDependenciesLimit > 0 {
		return h.TaskMCPDependenciesLimit
	}
	return DefaultTaskMCPDependenciesLimit
}

const ContributeSkipLabelsEnvVar = "HIVE_CONTRIBUTE_SKIP_LABELS"

var defaultContributeSkipLabels = []string{
	"blocked",
	contributeAlreadyDoneLabelDefault,
	"tracking",
	"epic",
	"discussion",
	"question",
	DefaultNeedsDecisionLabel,
	LegacyNeedsDecisionLabel,
	"needs-triage",
}

// DefaultContributeSkipLabels returns the default hive-wide "not contributor
// work" label patterns. Callers receive a copy so tests and UI code cannot
// mutate the process-wide defaults.
func DefaultContributeSkipLabels() []string {
	out := make([]string, len(defaultContributeSkipLabels))
	copy(out, defaultContributeSkipLabels)
	return out
}

func parseContributeSkipLabels(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if label := strings.TrimSpace(part); label != "" {
			out = append(out, label)
		}
	}
	return out
}

func normalizeContributeSkipLabels(labels []string, needsDecisionLabel string) []string {
	if len(labels) == 0 {
		labels = DefaultContributeSkipLabels()
	}
	out := make([]string, 0, len(labels)+1)
	seen := map[string]struct{}{}
	add := func(label string) {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	for _, label := range labels {
		add(label)
	}
	add(blockedWorkflowSkipLabel)
	add(needsDecisionLabel)
	return out
}

const (
	blockedWorkflowSkipLabel  = "blocked"
	defaultNeedsDecisionLabel = DefaultNeedsDecisionLabel
)

// ContributeNeedsDecisionLabelOrDefault resolves the label relays should apply
// to issues that are waiting on a maintainer decision. An explicit empty string
// disables label application; unset config uses the default label.
func (h HubConfig) ContributeNeedsDecisionLabelOrDefault() string {
	if h.ContributeNeedsDecisionLabel == nil {
		return defaultNeedsDecisionLabel
	}
	return strings.TrimSpace(*h.ContributeNeedsDecisionLabel)
}

// RelayAuditShareLevels are the relay audit levels a contributor may share
// with a hive, lowest first (hivecommons/hive#13458). Each is a strict superset
// of the one before it; they mirror the relay's local capture levels minus
// "off", which shares nothing.
var RelayAuditShareLevels = []string{"lifecycle", "commands", "reasoning"}

// NormalizeRelayAuditShareLevel returns the canonical spelling of a relay audit
// share level, or "" when v is empty or not one of RelayAuditShareLevels.
func NormalizeRelayAuditShareLevel(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, l := range RelayAuditShareLevels {
		if v == l {
			return l
		}
	}
	return ""
}

// ContributeAuditShareRequestOrNone resolves the share level this hive requests
// from contributors. An unset or unrecognised value requests nothing ("").
func (h HubConfig) ContributeAuditShareRequestOrNone() string {
	return NormalizeRelayAuditShareLevel(h.ContributeAuditShareRequest)
}

// ContributeSkipLabelPatterns resolves the effective hive-wide "not contributor
// work" label patterns. It applies the default plus the historical
// blocked-label and already-done-label floors defensively so tests and direct
// HubConfig literals behave like loaded config.
func (h HubConfig) ContributeSkipLabelPatterns() []string {
	labels := h.ContributeSkipLabels
	if len(labels) == 0 {
		labels = DefaultContributeSkipLabels()
	}
	labels = append(append([]string{}, labels...), h.ContributeAlreadyDoneLabelOrDefault())
	return normalizeContributeSkipLabels(labels, h.ContributeNeedsDecisionLabelOrDefault())
}

// MatchContributeSkipLabel returns the issue label that matches the configured
// contributor-skip set. Patterns are case-insensitive and use path.Match-style
// glob syntax; invalid patterns fall back to exact case-insensitive matching so
// a typo cannot broaden the skip set.
//
// It does not know who filed the issue, so it treats the author as untrusted
// (the reporter-trust awaiting label skips). Callers that know the author use
// MatchContributeSkipLabelFor.
func (h HubConfig) MatchContributeSkipLabel(labels []string) (string, bool) {
	return h.MatchContributeSkipLabelFor(labels, false)
}

// MatchContributeSkipLabelFor is MatchContributeSkipLabel for an issue whose
// author the caller knows. The reporter-trust awaiting label
// (DefaultReporterTrustAwaitingLabel, `needs-triage`) means "awaiting a
// person's first look" only on an untrusted author's issue: a triage bot such
// as Prow puts it on every new issue, including the hive's own and a
// maintainer's, and the owner decided triage is not a step for those
// (hivecommons/hive#13298). So when authorTrusted is true that one label is
// passed over and every other skip label still matches; with no other match
// the issue is not skipped. authorTrusted is false for an unknown author, so
// the label keeps withholding the issue exactly as before.
func (h HubConfig) MatchContributeSkipLabelFor(labels []string, authorTrusted bool) (string, bool) {
	patterns := h.ContributeSkipLabelPatterns()
	for _, label := range labels {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			continue
		}
		if authorTrusted && strings.EqualFold(trimmed, DefaultReporterTrustAwaitingLabel) {
			continue
		}
		candidate := strings.ToLower(trimmed)
		for _, pattern := range patterns {
			matched, err := path.Match(pattern, candidate)
			if err != nil {
				matched = candidate == strings.ToLower(strings.TrimSpace(pattern))
			}
			if matched {
				return trimmed, true
			}
		}
	}
	return "", false
}

var defaultContributeDelegatableRoles = []string{"scanner", "quality", "outreach"}

// ContributeDelegatableRoleSet resolves the hive-wide allow-list of spoke roles
// a clanker may claim. Empty config preserves the safe v1 default; supervisor is
// deliberately removed even if an operator lists it because it manages the fleet.
func (h HubConfig) ContributeDelegatableRoleSet() map[string]bool {
	out := make(map[string]bool, len(defaultContributeDelegatableRoles)+len(h.ContributeDelegatableRoles))
	for _, role := range defaultContributeDelegatableRoles {
		out[role] = true
	}
	roles := h.ContributeDelegatableRoles
	for _, role := range roles {
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "" || role == "supervisor" {
			continue
		}
		out[role] = true
	}
	return out
}

// IsContributeRoleDelegatable reports whether role is enabled hive-wide for
// clanker delegation. It does not make any per-contributor or trust-tier decision.
func (h HubConfig) IsContributeRoleDelegatable(role string) bool {
	return h.ContributeDelegatableRoleSet()[strings.ToLower(strings.TrimSpace(role))]
}

// ContributeCooldownHoursOrDefault resolves the with-PR cooldown PERIOD in
// hours. A value <= 0 (unset) yields the default (contributeCooldownDefaultHours);
// a positive value is returned as-is (Normalize has already clamped any stored
// value to the valid range, and this method re-clamps defensively for callers
// that build a Hub without running Normalize, e.g. tests).
func (h HubConfig) ContributeCooldownHoursOrDefault() int {
	if h.ContributeCooldownHours <= 0 {
		return contributeCooldownDefaultHours
	}
	if h.ContributeCooldownHours < contributeCooldownMinHours {
		return contributeCooldownMinHours
	}
	if h.ContributeCooldownHours > contributeCooldownMaxHours {
		return contributeCooldownMaxHours
	}
	return h.ContributeCooldownHours
}

// ContributeAlreadyDoneHoldDaysOrDefault resolves the longer hold for
// already-done verdicts.
func (h HubConfig) ContributeAlreadyDoneHoldDaysOrDefault() int {
	days := h.ContributeAlreadyDoneHoldDays
	if days <= 0 {
		days = h.ContributeAlreadyDoneUnverifiedHoldDays
	}
	if days <= 0 {
		return contributeAlreadyDoneDefaultDays
	}
	if days < contributeAlreadyDoneMinDays {
		return contributeAlreadyDoneMinDays
	}
	if days > contributeAlreadyDoneMaxDays {
		return contributeAlreadyDoneMaxDays
	}
	return days
}

type TierRate struct {
	MaxPerHour    int `yaml:"max_per_hour" json:"max_per_hour"`
	MaxPerDay     int `yaml:"max_per_day" json:"max_per_day"`
	MaxConcurrent int `yaml:"max_concurrent" json:"max_concurrent"`
}

// WithEnv applies the HubURLEnvVar (HIVE_HUB_URL) override the way boot does:
// a non-empty value both enables the hub AND replaces the URL, because hosted
// and BYO spokes are pointed at their hub by environment, not hive.yaml. Pass
// os.Getenv(HubURLEnvVar). cmd/hive's resolveHubTarget uses it, so anything
// asking "is this hive on a hub" must ask WithEnv(...).HeartbeatsToHub() to
// see what boot saw.
func (h HubConfig) WithEnv(envHubURL string) HubConfig {
	if envHubURL != "" {
		h.URL = envHubURL
		h.Enabled = true
	}
	return h
}

// HeartbeatsToHub reports whether this hive heartbeats to a hub: the hub must
// be enabled AND have a URL. defaults.go fills an empty URL with the public
// hub and sets IsPublic, so URL and IsPublic alone do not mean the hive is
// connected. cmd/hive's boot starts the heartbeat on this same predicate, so
// callers asking "is this hive on a hub" cannot drift from what boot does.
// Call it on WithEnv's result; the raw yaml view misses HIVE_HUB_URL.
func (h HubConfig) HeartbeatsToHub() bool {
	return h.Enabled && h.URL != ""
}

// ListedPubliclyOnHub reports whether a hub lists this hive publicly: it
// heartbeats to the hub and is marked public (#24810).
func (h HubConfig) ListedPubliclyOnHub() bool {
	return h.HeartbeatsToHub() && h.IsPublic
}
