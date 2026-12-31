package hub

import (
	"net/url"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/hubactivity"
	"github.com/hivecommons/hive/pkg/inferencehealth"
	"github.com/hivecommons/hive/pkg/nous"
	spokesig "github.com/hivecommons/hive/pkg/spoke"
	"github.com/hivecommons/hive/pkg/tracing"
)

type AgentSummary struct {
	Name            string `json:"name"`
	State           string `json:"state"`
	Mode            string `json:"mode,omitempty"`
	Paused          bool   `json:"paused,omitempty"`
	PausedTrigger   string `json:"pausedTrigger,omitempty"`
	PausedReason    string `json:"pausedReason,omitempty"`
	PausedBy        string `json:"pausedBy,omitempty"`
	PausedAt        string `json:"pausedAt,omitempty"`
	NeedsLogin      bool   `json:"needsLogin,omitempty"`
	QuotaExhausted  bool   `json:"quotaExhausted,omitempty"`
	SessionMissing  bool   `json:"sessionMissing,omitempty"`
	StartedAt       string `json:"startedAt,omitempty"`
	LastActivityAt  string `json:"lastActivityAt,omitempty"`
	KickIntervalSec int64  `json:"kickIntervalSec,omitempty"`
	// LaneQueuedWork is the actionable backlog in this agent's own lane, when
	// the spoke reports it. nil (older spokes) falls back to the hive-wide count.
	LaneQueuedWork       *int                  `json:"laneQueuedWork,omitempty"`
	ExpectedActive       bool                  `json:"expectedActive,omitempty"`
	CanOpenIssue         bool                  `json:"canOpenIssue,omitempty"`
	CanOpenPR            bool                  `json:"canOpenPR,omitempty"`
	CanMerge             bool                  `json:"canMerge,omitempty"`
	Backend              string                `json:"backend,omitempty"`
	Model                string                `json:"model,omitempty"`
	Enabled              bool                  `json:"enabled,omitempty"`
	StartBlockedReason   string                `json:"startBlockedReason,omitempty"`
	StartFailureReason   string                `json:"startFailureReason,omitempty"`
	StartFailureCount    int                   `json:"startFailureCount,omitempty"`
	StartFailureLastAt   string                `json:"startFailureLastAt,omitempty"`
	StartBlocked         bool                  `json:"startBlocked,omitempty"`
	StartFailureExitCode *int                  `json:"startFailureExitCode,omitempty"`
	StartFailureSignal   string                `json:"startFailureSignal,omitempty"`
	Restarts             AgentRestartTelemetry `json:"restarts,omitempty"`
	BackendAuthStatus    string                `json:"backendAuthStatus,omitempty"`
	BackendAuthSince     string                `json:"backendAuthSince,omitempty"`
	BackendAuthLastError string                `json:"backendAuthLastError,omitempty"`
	// BackendAuthRefreshable is claude.HasUsableToken over the agent's own
	// credential (ADR-0024); nil = unknown (non-Claude backend or old spoke).
	BackendAuthRefreshable *bool `json:"backendAuthRefreshable,omitempty"`
}

type AgentRestartTelemetry struct {
	Total         int    `json:"total,omitempty"`
	Last24h       int    `json:"last_24h,omitempty"`
	LastRestartAt string `json:"last_restart_at,omitempty"`
	LastReason    string `json:"last_reason,omitempty"`
	PodRestarts   int    `json:"pod_restarts,omitempty"`
	ResetAt       string `json:"reset_at,omitempty"`
	ResetBy       string `json:"reset_by,omitempty"`
}

type AgentActivity struct {
	Paused               bool
	PausedTrigger        string
	PausedReason         string
	PausedBy             string
	PausedAt             time.Time
	NeedsLogin           bool
	QuotaExhausted       bool
	SessionMissing       bool
	StartedAt            time.Time
	LastActivityAt       time.Time
	KickInterval         time.Duration
	ExpectedActive       bool
	CanOpenIssue         bool
	CanOpenPR            bool
	CanMerge             bool
	Backend              string
	Model                string
	Enabled              bool
	StartBlockedReason   string
	StartFailureReason   string
	StartFailureCount    int
	StartFailureLastAt   time.Time
	StartBlocked         bool
	StartFailureExitCode *int
	StartFailureSignal   string
	Restarts             AgentRestartTelemetry
	BackendAuthStatus    string
	BackendAuthSince     time.Time
	BackendAuthLastError string
	// BackendAuthRefreshable — see the matching AgentSummary field.
	BackendAuthRefreshable *bool
}

func NewAgentSummary(name, state, mode string, act AgentActivity) AgentSummary {
	as := AgentSummary{
		Name:                 name,
		State:                state,
		Mode:                 mode,
		Paused:               act.Paused,
		PausedTrigger:        act.PausedTrigger,
		PausedReason:         act.PausedReason,
		PausedBy:             act.PausedBy,
		NeedsLogin:           act.NeedsLogin,
		QuotaExhausted:       act.QuotaExhausted,
		SessionMissing:       act.SessionMissing,
		ExpectedActive:       act.ExpectedActive,
		CanOpenIssue:         act.CanOpenIssue,
		CanOpenPR:            act.CanOpenPR,
		CanMerge:             act.CanMerge,
		Backend:              act.Backend,
		Model:                act.Model,
		Enabled:              act.Enabled,
		Restarts:             act.Restarts,
		StartBlockedReason:   act.StartBlockedReason,
		StartFailureReason:   act.StartFailureReason,
		StartFailureCount:    act.StartFailureCount,
		StartBlocked:         act.StartBlocked,
		StartFailureExitCode: act.StartFailureExitCode,
		StartFailureSignal:   act.StartFailureSignal,
		BackendAuthStatus:    act.BackendAuthStatus,
		BackendAuthLastError: act.BackendAuthLastError,

		BackendAuthRefreshable: act.BackendAuthRefreshable,
	}
	if !act.PausedAt.IsZero() {
		as.PausedAt = act.PausedAt.UTC().Format(time.RFC3339)
	}
	if !act.StartedAt.IsZero() {
		as.StartedAt = act.StartedAt.UTC().Format(time.RFC3339)
	}
	if !act.LastActivityAt.IsZero() {
		as.LastActivityAt = act.LastActivityAt.UTC().Format(time.RFC3339)
	}
	if !act.StartFailureLastAt.IsZero() {
		as.StartFailureLastAt = act.StartFailureLastAt.UTC().Format(time.RFC3339)
	}
	if !act.BackendAuthSince.IsZero() {
		as.BackendAuthSince = act.BackendAuthSince.UTC().Format(time.RFC3339)
	}
	if act.KickInterval > 0 {
		as.KickIntervalSec = int64(act.KickInterval / time.Second)
	}
	return as
}

type GovernorSummary struct {
	Mode       string `json:"mode"`
	Issues     int    `json:"issues"`
	PRs        int    `json:"prs"`
	WorkSource string `json:"work_source,omitempty"`
	OpenIssues int    `json:"open_issues,omitempty"`
	OpenPRs    int    `json:"open_prs,omitempty"`
}

type ContributorSummary struct {
	Active     int `json:"active"`
	Registered int `json:"registered"`
}

type RunsSummary struct {
	Active               *int    `json:"active,omitempty"`
	WaitingOnHuman       *int    `json:"waiting_on_human,omitempty"`
	OldestWaitSeconds    *int64  `json:"oldest_wait_seconds,omitempty"`
	LastStageCompletedAt *string `json:"last_stage_completed_at,omitempty"`
}

type LeaderboardEntry struct {
	GitHubUsername string `json:"github_username"`
	AvatarURL      string `json:"avatar_url"`
	TrustTier      string `json:"trust_tier"`
	TasksCompleted int    `json:"tasks_completed"`
	TasksFailed    int    `json:"tasks_failed"`
	Abandoned      int    `json:"abandoned"`
	Active         bool   `json:"active"`
	CurrentTask    string `json:"current_task,omitempty"`
	HiveName       string `json:"hive_name,omitempty"`
	// StagesCompleted counts run stage completions credited to this
	// contributor (#8349). Pointer + omitempty: a v5 spoke never sends it and
	// the hub must keep that as unknown (nil), never as zero.
	StagesCompleted *int `json:"stages_completed,omitempty"`
	// StageCredit is hub-derived: StagesCompleted weighted by
	// LeaderboardStageCreditWeight after cross-hive merge (#8349). nil when no
	// hive reported stage counts for this contributor (unknown, never zero).
	StageCredit *int `json:"stage_credit,omitempty"`
	// ClankerStats is the clanker's MTTR and rework; mergeLeaderboards
	// combines it across public hives (hivecommons/hive#20604).
	ClankerStats *spoke.ClankerStats `json:"clanker_stats,omitempty"`
}

// UpgradeDrainReport mirrors spoke.UpgradeDrainReport: the spoke is holding an
// instructed upgrade on purpose until its in-flight agent kicks finish, and
// will proceed on its own once RemainingS reaches zero.
type UpgradeDrainReport struct {
	Target     string   `json:"target"`
	InFlight   []string `json:"in_flight,omitempty"`
	WaitedS    int      `json:"waited_s"`
	RemainingS int      `json:"remaining_s"`
	// Turns mirrors spoke.UpgradeDrainReport.Turns: per-agent turn elapsed
	// for the InFlight agents. Absent from older spokes.
	Turns []spoke.UpgradeTurn `json:"turns,omitempty"`
}

// HeartbeatClusterHealthReport contains cluster node and GPU metrics
// collected by the spoke in-cluster and sent to the hub via heartbeat.
// This allows the hub to display health data for firewalled clusters
// that it cannot query directly via kubectl.
type HeartbeatClusterHealthReport struct {
	Nodes       []HeartbeatNodeMetric   `json:"nodes"`
	Summary     HeartbeatClusterSummary `json:"summary"`
	GPUSummary  *HeartbeatGPUSummary    `json:"gpu_summary,omitempty"`
	CollectedAt string                  `json:"collected_at"`
	// NodeHealthError carries the spoke-side reason health is partial or
	// absent, for example a missing metrics API or forbidden node list.
	NodeHealthError string `json:"node_health_error,omitempty"`
	// NodeRBAC is the spoke's verdict on its cluster-scoped Node read access:
	// "ok" when listing /api/v1/nodes succeeded, "forbidden" on HTTP 403.
	// Empty from spokes that predate the field (or on any other failure).
	NodeRBAC string `json:"node_rbac,omitempty"`
}

type HeartbeatNodeMetric struct {
	Name          string   `json:"name"`
	CPUCores      int      `json:"cpu_cores"`
	CPUUsedMillis int64    `json:"cpu_used_millicores"`
	CPUPercent    int      `json:"cpu_percent"`
	MemTotalMB    int64    `json:"mem_total_mb"`
	MemUsedMB     int64    `json:"mem_used_mb"`
	MemPercent    int      `json:"mem_percent"`
	DiskTotalMB   *int64   `json:"disk_total_mb,omitempty"`
	DiskUsedMB    *int64   `json:"disk_used_mb,omitempty"`
	DiskPercent   *int     `json:"disk_percent,omitempty"`
	Pods          int      `json:"pods"`
	PodCapacity   int      `json:"pod_capacity"`
	HiveCount     int      `json:"hive_count,omitempty"`
	Ready         bool     `json:"ready"`
	Conditions    []string `json:"conditions"`
	DiskPressure  bool     `json:"disk_pressure"`
	GPUs          int      `json:"gpus,omitempty"`
	GPUType       string   `json:"gpu_type,omitempty"`
}

type HeartbeatClusterSummary struct {
	TotalNodes            int  `json:"total_nodes"`
	ReadyNodes            int  `json:"ready_nodes"`
	TotalCPUCores         int  `json:"total_cpu_cores"`
	TotalCPUPct           int  `json:"total_cpu_percent"`
	TotalMemGB            int  `json:"total_mem_gb"`
	TotalMemPct           int  `json:"total_mem_percent"`
	TotalDiskGB           *int `json:"total_disk_gb,omitempty"`
	TotalDiskPct          *int `json:"total_disk_percent,omitempty"`
	TotalPods             int  `json:"total_pods"`
	HiveCapacityRemaining *int `json:"hive_capacity_remaining,omitempty"`
}

// HeartbeatGPUSummary reports aggregate GPU counts collected on the spoke.
type HeartbeatGPUSummary struct {
	Total     int      `json:"total"`
	Allocated int      `json:"allocated"`
	Types     []string `json:"types"`
}

type HeartbeatPayload struct {
	HiveID      string   `json:"hive_id"`
	Org         string   `json:"org"`
	Repos       []string `json:"repos"`
	PrimaryRepo string   `json:"primary_repo"`
	ProjectName *string  `json:"project_name"`
	Description *string  `json:"description,omitempty"`
	// Charter is the spoke's project.charter scope statement
	// (hivecommons/hive#26148, RFC #5691 slice 1). Pointer like Description:
	// nil (older spokes, cached beats) preserves the stored value; an
	// explicit string — empty included — is the spoke's current truth. Keep
	// in step with spoke.HeartbeatPayload.Charter.
	Charter               *string                 `json:"charter,omitempty"`
	AIAuthor              string                  `json:"ai_author,omitempty"`
	AIAuthorEffective     string                  `json:"ai_author_effective,omitempty"`
	GitHubAPIURL          string                  `json:"github_api_url,omitempty"`
	ACMMLevel             int                     `json:"acmm_level"`
	Agents                []AgentSummary          `json:"agents"`
	Governor              GovernorSummary         `json:"governor"`
	Tokens24h             int64                   `json:"tokens_24h"`
	Contributors          ContributorSummary      `json:"contributors"`
	Runs                  *RunsSummary            `json:"runs,omitempty"`
	Leaderboard           []LeaderboardEntry      `json:"leaderboard"`
	ActiveSessionUsers    []string                `json:"active_session_users,omitempty"`
	EngagedSessionUsers   []string                `json:"engaged_session_users,omitempty"`
	DashboardTokenHash    string                  `json:"dashboard_token_hash,omitempty"`
	UserLastActions       map[string]string       `json:"user_last_actions,omitempty"`
	AuditChainSeq         int64                   `json:"audit_chain_seq,omitempty"`
	AuditChainHead        string                  `json:"audit_chain_head,omitempty"`
	StartedAt             string                  `json:"started_at,omitempty"`
	OpenFDs               int                     `json:"open_fds,omitempty"`
	FDSoftLimit           uint64                  `json:"fd_soft_limit,omitempty"`
	DataVolume            *spoke.DataVolumeReport `json:"data_volume,omitempty"`
	HubTunnel             *spoke.HubTunnelReport  `json:"hub_tunnel,omitempty"`
	Reporter              string                  `json:"reporter,omitempty"`
	AdvisoryLastPostedAt  string                  `json:"advisory_last_posted_at,omitempty"`
	AdvisoryError         string                  `json:"advisory_error,omitempty"`
	AdvisoryFindingCount  int                     `json:"advisory_finding_count,omitempty"`
	AdvisoryOverflowCount int                     `json:"advisory_overflow_count,omitempty"`
	InferenceAuthError    string                  `json:"inference_auth_error,omitempty"`
	ProviderLimitReason   string                  `json:"provider_limit_reason,omitempty"`
	ProviderLimitRebuffs  int                     `json:"provider_limit_rebuffs,omitempty"`
	ProviderLimitHiveWide bool                    `json:"provider_limit_hive_wide,omitempty"`
	ProviderLimitAgents   []string                `json:"provider_limit_agents,omitempty"`
	Providers             []crux.ProviderStatus   `json:"providers,omitempty"`
	// ProviderHeadroom is the spoke's per-provider normalized capacity
	// reading (RFC #5698 limit windows) for fleet-level aggregation
	// (hivecommons/hive#26148, RFC #5691 slice 2). Nil (older spokes, beats
	// from a spoke with no rotation manager or headroom publisher) preserves
	// the hub's stored value. Keep in step with
	// spoke.HeartbeatPayload.ProviderHeadroom.
	ProviderHeadroom []spoke.FleetProviderHeadroom `json:"provider_headroom,omitempty"`
	// GitHubAppBudget is the spoke's reading of the GitHub App installation
	// budget it spends (hivecommons/hive#26148, RFC #5691 slice 3):
	// installation rate-limit remaining and reset from the passive
	// core-bucket snapshot. Nil (older spokes, PAT-authed hives, no reading
	// yet) preserves the hub's stored value. Keep in step with
	// spoke.HeartbeatPayload.GitHubAppBudget.
	GitHubAppBudget              *spoke.GitHubAppBudgetReport    `json:"github_app_budget,omitempty"`
	Health                       map[string]any                  `json:"health"`
	DashboardURL                 string                          `json:"dashboard_url"`
	LastWriteCapableKickAt       string                          `json:"last_write_capable_kick_at,omitempty"`
	LastKickDisposition          string                          `json:"last_kick_disposition,omitempty"`
	LastKickSkipReason           string                          `json:"last_kick_skip_reason,omitempty"`
	NotWritableQueued            int                             `json:"not_writable_queued,omitempty"`
	PublicURLSelfCheck           *PublicURLSelfCheck             `json:"public_url_self_check,omitempty"`
	RouteExists                  *RouteExistenceCheck            `json:"route_exists,omitempty"`
	SnapshotURL                  string                          `json:"snapshot_url"`
	Owner                        string                          `json:"owner,omitempty"`
	HiveType                     string                          `json:"hive_type,omitempty"`
	ClusterID                    string                          `json:"cluster_id,omitempty"`
	IsPublic                     bool                            `json:"is_public"`
	Version                      string                          `json:"version"`
	GitHash                      string                          `json:"git_hash"`
	GitBranch                    string                          `json:"git_branch,omitempty"`
	ImageRef                     string                          `json:"image_ref,omitempty"`
	ImageDigest                  string                          `json:"image_digest,omitempty"`
	GitHubHost                   string                          `json:"github_host,omitempty"`
	ForgeKind                    string                          `json:"forge_kind,omitempty"`
	ForgeBaseURL                 string                          `json:"forge_base_url,omitempty"`
	ForgeLogin                   string                          `json:"forge_login,omitempty"`
	NoGitHubRepos                bool                            `json:"no_github_repos,omitempty"`
	ForgeUnreachable             bool                            `json:"forge_unreachable,omitempty"`
	Timestamp                    string                          `json:"timestamp"`
	GitHubAppRequired            bool                            `json:"github_app_required,omitempty"`
	GitHubAppPermIssue           string                          `json:"github_app_perm_issue,omitempty"`
	GitHubAppTokenStatus         string                          `json:"github_app_token_status,omitempty"`
	GitHubAppTokenLastMintAt     string                          `json:"github_app_token_last_mint_at,omitempty"`
	GitHubAppTokenError          string                          `json:"github_app_token_error,omitempty"`
	GitHubAppErrorClass          string                          `json:"github_app_error_class,omitempty"`
	GitHubAppHTTPStatus          int                             `json:"github_app_http_status,omitempty"`
	RepoTargetMisconfigured      bool                            `json:"repo_target_misconfigured,omitempty"`
	RepoTargetIssue              string                          `json:"repo_target_issue,omitempty"`
	GitHubAppState               string                          `json:"github_app_state,omitempty"`
	PRGateCause                  string                          `json:"pr_gate_cause,omitempty"`
	PRGateDependsOn              bool                            `json:"pr_gate_depends_on,omitempty"`
	AutoUpgrade                  bool                            `json:"auto_upgrade,omitempty"`
	Upgrading                    bool                            `json:"upgrading,omitempty"`
	UpgradeTargetSHA             string                          `json:"upgrade_target_sha,omitempty"`
	UpgradeDrainUntil            string                          `json:"upgrade_drain_until,omitempty"`
	UpgradeFailed                bool                            `json:"upgrade_failed,omitempty"`
	UpgradeError                 string                          `json:"upgrade_error,omitempty"`
	UpgradePendingRestart        bool                            `json:"upgrade_pending_restart,omitempty"`
	UpgradeDrain                 *UpgradeDrainReport             `json:"upgrade_drain,omitempty"`
	SelfServiceUpgrade           *spoke.SelfServiceUpgradeReport `json:"self_service_upgrade,omitempty"`
	PendingGitHubAppInstall      bool                            `json:"pending_github_app_install,omitempty"`
	ClusterHealth                *HeartbeatClusterHealthReport   `json:"cluster_health,omitempty"`
	PRsMerged90d                 *int                            `json:"prs_merged_90d,omitempty"`
	PRsRejected90d               *int                            `json:"prs_rejected_90d,omitempty"`
	CVEsClosed                   *int                            `json:"cves_closed,omitempty"`
	FleetStatsCollectedAt        string                          `json:"fleet_stats_collected_at,omitempty"`
	RepoActivity                 []RepoActivityWire              `json:"repo_activity,omitempty"`
	RepoActivityCollectedAt      string                          `json:"repo_activity_collected_at,omitempty"`
	RepoActivityWindowHours      int                             `json:"repo_activity_window_hours,omitempty"`
	RepoActivityCountWindowHours int                             `json:"repo_activity_count_window_hours,omitempty"`
	BudgetCurrentSpend           *int64                          `json:"budget_current_spend,omitempty"`
	BudgetLimit                  *int64                          `json:"budget_limit,omitempty"`
	BudgetWindowStartsAt         string                          `json:"budget_window_starts_at,omitempty"`
	BudgetWindowEndsAt           string                          `json:"budget_window_ends_at,omitempty"`
	BudgetExhausted              *bool                           `json:"budget_exhausted,omitempty"`
	BudgetIgnored                *bool                           `json:"budget_ignored,omitempty"`
	HoldTotal                    *int                            `json:"hold_total,omitempty"`
	AwaitingReview               *int                            `json:"awaiting_review,omitempty"`
	AgentErrorStreaks            map[string]int                  `json:"agent_error_streaks"`
	ConsentWedged                []string                        `json:"consent_wedged"`
	NoCadenceAgents              []string                        `json:"no_cadence_agents"`
	SLAViolations                *int                            `json:"sla_violations,omitempty"`
	TasksCompleted7d             *int                            `json:"tasks_completed_7d,omitempty"`
	AgentsWithModel              *int                            `json:"agents_with_model,omitempty"`
	GatewayNames                 []string                        `json:"gateway_names,omitempty"`
	GatewayHealth                []inferencehealth.GatewayStatus `json:"gateway_health,omitempty"`
	GitHubAppKeyFingerprint      string                          `json:"github_app_key_fingerprint,omitempty"`
	GitHubAppKeyPerHive          bool                            `json:"github_app_key_per_hive,omitempty"`
	WebhookRelayKeyFingerprint   string                          `json:"webhook_relay_key_fingerprint,omitempty"`
	WebhookRelayEventBound       bool                            `json:"webhook_relay_event_bound,omitempty"`
	GitHubAppID                  int64                           `json:"github_app_id,omitempty"`
	GitHubAppSlug                string                          `json:"github_app_slug,omitempty"`
	GitHubInstallationID         int64                           `json:"github_installation_id,omitempty"`
	GitHubBaseURL                string                          `json:"github_base_url,omitempty"`
	GitHubAppKeysHeld            map[string]string               `json:"github_app_keys_held,omitempty"`
	// OwnerActionAck acknowledges an owner action delivered via the previous
	// heartbeat response. The spoke sends this on the next beat so the hub
	// knows the action was received and processed.
	OwnerActionAck string `json:"owner_action_ack,omitempty"`
	// OwnerActionResult is the spoke's outcome for OwnerActionAck: "ok",
	// "rejected" or "failed: <reason>". Advisory; shown on My Hives.
	OwnerActionResult string               `json:"owner_action_result,omitempty"`
	ComponentReach    *tracing.ReachReport `json:"component_reach,omitempty"`
	StatsStale        bool                 `json:"stats_stale,omitempty"`
	FreshAgentStats   bool                 `json:"fresh_agent_stats,omitempty"`
	Compliance        *HeartbeatCompliance `json:"compliance,omitempty"`
	Evidence          *HeartbeatEvidence   `json:"evidence,omitempty"`
	// Improve is the optional Betty improvement summary; absent from older
	// spokes and from hives whose loop is off.
	Improve *HeartbeatImprove `json:"improve,omitempty"`
	// SelfExperimentsOptIn is local consent; absent or false means opted out.
	SelfExperimentsOptIn bool `json:"self_experiments_opt_in,omitempty"`
	// Activity is the optional bounded activity digest (#15861/#15951).
	// Absent from older or non-participating spokes; the hub re-sanitizes it
	// and keeps it in memory only (activityStore).
	Activity *hubactivity.Digest `json:"activity,omitempty"`
	// Protocol is the optional feature negotiation offer (#19237). Absent
	// from older spokes; answered only while HIVE_HUB_HEARTBEAT_PROTOCOL is
	// on (heartbeat_protocol.go).
	Protocol *HeartbeatProtocol `json:"protocol,omitempty"`
	// Skins is the spoke's installed marketplace skin report (RFC #22969
	// S-35): id, version and channel per skin, at most 32 entries, so the
	// hub can answer skin_updates on the same beat. Absent from older or
	// skinless spokes; entries are re-sanitized here whatever the spoke sent.
	Skins []HeartbeatSkinReport `json:"skins,omitempty"`
	// SkinApplies are the skin apply results the spoke reports on this beat:
	// {id@version, ok, reason}. Failures block channel promotion and notify
	// authors; successes just confirm. Absent from older spokes.
	SkinApplies []HeartbeatSkinApply `json:"skin_applies,omitempty"`
}

// validatedHeartbeatDescription leaves the field empty when a spoke reports
// invalid text, so the rest of its heartbeat can still be processed.
func validatedHeartbeatDescription(description *string) string {
	if description == nil || config.ValidateHiveDescription(*description) != nil {
		return ""
	}
	return strings.TrimSpace(*description)
}

// validatedHeartbeatCharter is the charter twin of
// validatedHeartbeatDescription: an invalid spoke-reported charter is
// dropped, never rejected, so the rest of the heartbeat still lands.
func validatedHeartbeatCharter(charter *string) string {
	if charter == nil || config.ValidateSpokeCharter(*charter) != nil {
		return ""
	}
	return strings.TrimSpace(*charter)
}

// HeartbeatSkinApply is one skin apply result a spoke reports.
type HeartbeatSkinApply struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Reason  string `json:"reason,omitempty"`
}

// HeartbeatSkinReport is one installed marketplace skin a spoke reports.
type HeartbeatSkinReport struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Channel string `json:"channel,omitempty"`
	// ActiveHives is the number of viewers using this skin on the spoke
	// (report_usage aggregates; 0 = not reported).
	ActiveHives int `json:"active_hives,omitempty"`
}

const (
	PublicURLSelfCheckOK                     = "ok"
	PublicURLSelfCheckFail                   = "fail"
	PublicURLSelfCheckUnknown                = "unknown"
	publicURLSelfCheckMinConsecutiveFailures = 3
	RouteExistenceFound                      = "found"
	RouteExistenceMissing                    = "missing"
	RouteExistenceUnknown                    = "unknown"
)

// PublicURLSelfCheck reports the spoke's own view of whether its dashboard
// listener is serving locally. CheckedAt is RFC3339 UTC. HTTPStatus is set only
// when an HTTP response arrived; Error is a terse operator-safe cause on fail.
type PublicURLSelfCheck struct {
	Status     string `json:"status"`
	CheckedAt  string `json:"checked_at,omitempty"`
	Error      string `json:"error,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

// RouteExistenceCheck reports whether the spoke can confirm that its namespace
// contains an Ingress or OpenShift Route for the advertised dashboard host.
// Unknown is deliberately non-fatal: missing RBAC, local development, or an API
// transport error must never page as a missing route.
type RouteExistenceCheck struct {
	Status    string `json:"status"`
	CheckedAt string `json:"checked_at,omitempty"`
	Host      string `json:"host,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Error     string `json:"error,omitempty"`
}

func dashboardHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

type HeartbeatGitHubAppConfig struct {
	AppID             int64             `json:"app_id"`
	InstallationID    int64             `json:"installation_id"`
	PrivateKey        string            `json:"private_key,omitempty"`
	AppSlug           string            `json:"app_slug,omitempty"`
	ResetInstallation bool              `json:"reset_installation,omitempty"`
	APIURL            string            `json:"api_url,omitempty"`
	BaseURL           string            `json:"base_url,omitempty"`
	AdditionalKeys    []HeartbeatAppKey `json:"additional_keys,omitempty"`
	SecondaryKey      *HeartbeatAppKey  `json:"secondary_key,omitempty"`
	// WebhookRelayKey is this hive's own key for verifying webhooks the hub
	// relays to it (webhook_relay_key.go). Never the App webhook secret.
	// Empty means "leave the spoke's key unchanged".
	WebhookRelayKey string `json:"webhook_relay_key,omitempty"`
}

type HeartbeatAppKey struct {
	AppID       int64  `json:"app_id"`
	PrivateKey  string `json:"private_key"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type HeartbeatProjectConfig struct {
	Org          string                    `json:"org"`
	Repos        []string                  `json:"repos"`
	PrimaryRepo  string                    `json:"primary_repo,omitempty"`
	ACMMLevel    int                       `json:"acmm_level"`
	AIAuthor     string                    `json:"ai_author,omitempty"`
	DashboardURL string                    `json:"dashboard_url,omitempty"`
	GitHubAPIURL string                    `json:"github_api_url,omitempty"`
	IssueFilter  *config.IssueFilterConfig `json:"issue_filter,omitempty"`
	// Forge names the forge family of the claimed project when it is not
	// GitHub: "forgejo" today (#22076, phase 1 of the forge-parity epic
	// #22066). Empty means GitHub or "the hub is not speaking to this field",
	// so the every-beat echo can never flip a GitHub hive's project.forge.
	// Keep the JSON tags in step with spoke.HeartbeatProjectConfig, which is
	// what actually decodes the wire body.
	Forge string `json:"forge,omitempty"`
	// ForgejoURL is the Forgejo instance root ("https://codeberg.org") a
	// Forgejo claim adopts as forgejo.forgejo_url. It travels with Forge and
	// is only meaningful when Forge is "forgejo"; empty = leave the spoke's
	// forgejo.forgejo_url unchanged.
	ForgejoURL string `json:"forgejo_url,omitempty"`
	// Description is the requester's project.description from the
	// Request-a-Hive wizard (#24810). Sent only with an undelivered claim; the
	// spoke adopts it only while its own description is blank. Empty = leave
	// the spoke's description unchanged. Keep in step with
	// spoke.HeartbeatProjectConfig.
	Description string `json:"description,omitempty"`
}

type HeartbeatGatewayConfig struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Endpoint     string `json:"endpoint"`
	DefaultModel string `json:"default_model,omitempty"`
	Key          string `json:"key"`
}

type HeartbeatResponse struct {
	OK        bool   `json:"ok"`
	UpgradeTo string `json:"upgrade_to,omitempty"`
	// UpgradeInterrupt rides with UpgradeTo when the owner asked the upgrade
	// to proceed without draining in-flight agent turns (#14950). The spoke
	// skips its drain for this instruction only.
	UpgradeInterrupt bool `json:"upgrade_interrupt,omitempty"`
	// UpgradeChannelTag names the release channel whose tag already carries
	// UpgradeTo (or a newer build). Spokes pin the roll to the target's
	// immutable per-SHA image either way (#26212); the hint stays on the wire
	// for older spokes, which roll once on the channel tag (#17978), and for
	// logging. Decoded by spoke.HeartbeatResponse.UpgradeChannelTag.
	UpgradeChannelTag  string   `json:"upgrade_channel_tag,omitempty"`
	HubGitHash         string   `json:"hub_git_hash,omitempty"`
	LatestSHA          string   `json:"latest_sha,omitempty"`
	LatestTag          string   `json:"latest_tag,omitempty"`
	SwitchToTag        string   `json:"switch_to_tag,omitempty"`
	RestartSpoke       bool     `json:"restart_spoke,omitempty"`
	ResetAgentRestarts []string `json:"reset_agent_restarts,omitempty"`
	// Breaker is a one-shot fleet-breaker instruction ("engage"/"release")
	// queued from the hub's per-hive menu (#15092); empty means none.
	Breaker             string                    `json:"breaker,omitempty"`
	GitHubAppConfig     *HeartbeatGitHubAppConfig `json:"github_app_config,omitempty"`
	HubBanner           *HubBanner                `json:"hub_banner,omitempty"`
	IsPublic            *bool                     `json:"is_public,omitempty"`
	AuthorizedUsers     []string                  `json:"authorized_users,omitempty"`
	AuthorizedUserNames map[string]string         `json:"authorized_user_names,omitempty"`
	ProjectConfig       *HeartbeatProjectConfig   `json:"project_config,omitempty"`
	PendingGateway      *HeartbeatGatewayConfig   `json:"pending_gateway,omitempty"`
	ClusterID           string                    `json:"cluster_id,omitempty"`
	UpgradePolicy       *HeartbeatUpgradePolicy   `json:"upgrade_policy,omitempty"`
	// UpgradeAnnounce tells a hub-managed spoke its pod is about to be
	// rolled (#15788); the spoke dashboard shows the upgrade animation
	// before the kill. Decoded by spoke.HeartbeatResponse.UpgradeAnnounce.
	UpgradeAnnounce *spoke.UpgradeAnnounce `json:"upgrade_announce,omitempty"`
	SigHiveID       string                 `json:"sig_hive_id,omitempty"`
	SigSeq          int64                  `json:"sig_seq,omitempty"`
	SigSignedAt     int64                  `json:"sig_ts,omitempty"`
	SigVersion      int                    `json:"sig_v,omitempty"`
	// SelfExperimentFlag is authoritative: nil/absent withdraws any prior assignment.
	SelfExperimentFlag *nous.SelfFlagAssignment `json:"self_experiment_flag,omitempty"`
	// ActivityETag acknowledges the activity digest the hub now holds for
	// this hive ("" = none). A spoke whose etag differs sends its full
	// digest instead of an unchanged marker on the next beat.
	ActivityETag string `json:"activity_etag,omitempty"`
	// ActivityEventsAck is the highest activity event sequence number the
	// hub holds for this hive (#15964); the spoke drops buffered events up
	// to it. 0/absent = none. Decoded by spoke.HeartbeatResponse.
	ActivityEventsAck uint64 `json:"activity_events_ack,omitempty"`
	// HostAliases are the clusters.json host_aliases of the cluster the hub's
	// SaaS record places this hive on (#18637). Sent on every beat; the spoke
	// converges its own Deployment, which is the only path on a push-reported
	// cluster. Decoded by spoke.HeartbeatResponse.HostAliases.
	HostAliases []ClusterHostAlias `json:"host_aliases,omitempty"`
	// Protocol answers the payload's protocol offer with the accepted and
	// ignored features (#19237). Nil (absent) when the spoke made no offer
	// or HIVE_HUB_HEARTBEAT_PROTOCOL is off.
	Protocol *HeartbeatProtocolAck `json:"protocol,omitempty"`
	// PermissionsManifestVersion is the version of the hub's
	// desired-permissions manifest (#22483); the full manifest is at GET
	// /api/hub/permissions-manifest. 0/absent = no manifest configured.
	PermissionsManifestVersion int `json:"permissions_manifest_version,omitempty"`
	// PermissionRecheck is set when the hub's recorded grant for this hive's
	// installation is below the manifest: the hive should re-run its App
	// permission preflight now instead of waiting for its poll.
	PermissionRecheck *PermissionRecheck `json:"permission_recheck,omitempty"`
	// SkinUpdates is the skin_updates callback (RFC #22969 S-35): for each
	// skin the spoke reported, the newest version published on the spoke's
	// channel (or better) that the spoke does not have yet. The spoke
	// verifies the bundle signature and digest before applying anything.
	SkinUpdates []HeartbeatSkinUpdate `json:"skin_updates,omitempty"`
	// OwnerAction carries a self-service management request. The hub reply
	// authenticates transport; only a separate owner approval can authorize it.
	OwnerAction *OwnerAction `json:"owner_action,omitempty"`
}

// OwnerAction is a management action queued by the owner of a self-service hive.
type OwnerAction struct {
	// ID is picked by the owner for a signed approval.
	ID string `json:"id"`
	// Kind is the action type: "upgrade", "switch_channel", "restart",
	// "breaker", or "reset_agent_restarts".
	Kind string `json:"kind"`
	// Args carries action-specific arguments (e.g., target SHA for upgrade,
	// channel name for switch_channel, "engage"/"release" for breaker).
	Args map[string]string `json:"args,omitempty"`
	// RequestedBy is the GitHub login of the owner who queued the action.
	// It must match the hive's registered owner for the action to be
	// delivered to a self-service hive.
	RequestedBy string `json:"requested_by"`
	// RequestedAt is the RFC3339 timestamp when the owner queued the action.
	RequestedAt string                        `json:"requested_at"`
	Approval    *spokesig.OwnerActionApproval `json:"approval,omitempty"`
}

// HeartbeatSkinUpdate is one available skin update riding a heartbeat.
type HeartbeatSkinUpdate struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Channel string `json:"channel"`
	Digest  string `json:"digest"`
	Tier    string `json:"tier,omitempty"`
}

// HubBanner is a message from the hub admin displayed on spoke dashboards.
type HubBanner struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Color   string `json:"color"`
}

// HeartbeatUpgradePolicy is the hub's authoritative upgrade posture for one
// spoke (#7262). Every field is descriptive: nothing here instructs the spoke
// to change its image (UpgradeTo / SwitchToTag still do that). It exists so the
// spoke's Settings → Hub tab and top-bar "behind" readout render what the hub
// actually intends instead of local guesses.
type HeartbeatUpgradePolicy struct {
	// HubManaged is true when the hub rolls this hive's Deployment itself
	// (SaaS record with auto_upgrade on) — the spoke's own hub.auto_upgrade
	// flag is irrelevant and must not be rendered as the policy.
	HubManaged bool `json:"hub_managed"`
	// SpokeManaged is true when the spoke self-upgrades on UpgradeTo
	// instructions from the heartbeat (spoke config auto_upgrade with no
	// overriding SaaS record). Mutually exclusive with HubManaged.
	SpokeManaged bool `json:"spoke_managed"`
	// Schedule is the hub-side cadence: "instant", "daily", "weekly" or
	// "interval". An empty stored mode is the historical instant behaviour
	// and is reported as such rather than as unknown.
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
	// TargetSHA is the newest commit this spoke can actually land on — the
	// channel's current revision for a channel spoke, the branch head
	// otherwise. The spoke's "N behind" is measured against THIS, so every
	// surface (hub card, spoke top bar, Hub tab) agrees by construction.
	TargetSHA string `json:"target_sha,omitempty"`
	// TargetResolved is false only when the spoke tracks a channel the hub
	// could not resolve to a commit; the spoke must then render "unknown"
	// rather than fall back to a branch tip.
	TargetResolved bool `json:"target_resolved"`
	// ArmedTarget is the SHA the hub currently has armed for this hive (a
	// pending or in-flight upgrade), "" when none.
	ArmedTarget string `json:"armed_target,omitempty"`
	// NextUpdateAt is the next operator-relevant update time (RFC3339 UTC,
	// #10256): for stable-channel hives, the channel promotion ETA; otherwise,
	// for daily/weekly managed hives, the next scheduled upgrade window. Omitted
	// when unknown, instant, disabled, or paused. NextUpdateStatus is queued,
	// none, paused, or unknown when the hub can say why there is no timestamp.
	NextUpdateAt     string `json:"next_update_at,omitempty"`
	NextUpdateStatus string `json:"next_update_status,omitempty"`
	// CooldownSeconds is the per-hive minimum interval between automatic
	// upgrades for a hub-managed instant hive (#11825) — and an interval
	// hive's own minimum (#28744), relayed on the same field; omitted when
	// the minimum does not apply or is disabled. NextEligibleAt (RFC3339
	// UTC) is when the hive may next auto-upgrade, present only while it is
	// inside that minimum.
	CooldownSeconds int    `json:"cooldown_seconds,omitempty"`
	NextEligibleAt  string `json:"next_eligible_at,omitempty"`
	// ScheduledHoldReason is why the hub did not apply this hub-managed
	// daily/weekly hive's upgrade while its window was open (#11196), and
	// ScheduledHoldAt (RFC3339 UTC) is when that was first recorded. Omitted
	// when nothing is being held, so a spoke can explain a missed window
	// instead of only showing the previous upgrade.
	ScheduledHoldReason string `json:"scheduled_hold_reason,omitempty"`
	ScheduledHoldAt     string `json:"scheduled_hold_at,omitempty"`
	// NextWindowAt is this hive's OWN next daily/weekly window (RFC3339
	// UTC), sent regardless of channel so a :stable hive can show when it
	// will next be considered rather than only the channel's promotion ETA.
	NextWindowAt string `json:"next_window_at,omitempty"`
	// UpgradeHistory is the hub's persisted record of this hive's recent
	// upgrade attempts and missed windows, newest last (#14856).
	UpgradeHistory []spoke.UpgradeAttempt `json:"upgrade_history,omitempty"`
	// ChannelDigestVerdict is the digest-verifiable deployment verdict
	// (#26127): "verified" when the running digest the spoke reported
	// (image_digest) matches the digest its tracked channel currently
	// resolves to, "drifted" when both are known and differ. Empty for every
	// unknown — no tracked channel, a digest pin, a spoke too old to report a
	// running digest, or an unresolved channel — and rendered as nothing,
	// never as drift. ChannelDigestReason explains a drifted verdict. Mirrors
	// spoke.HeartbeatUpgradePolicy; the JSON tags are the wire contract.
	ChannelDigestVerdict string `json:"channel_digest_verdict,omitempty"`
	ChannelDigestReason  string `json:"channel_digest_reason,omitempty"`
}

type TaskStatusPayload struct {
	HiveID       string             `json:"hive_id"`
	Leaderboard  []LeaderboardEntry `json:"leaderboard"`
	Contributors ContributorSummary `json:"contributors"`
}

// serviceAccountDir is the projected service-account volume the control plane
// reads its own token from (see readSAToken).
var serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
