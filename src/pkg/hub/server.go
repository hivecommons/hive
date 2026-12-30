package hub

import (
	"context"
	cryptoRand "crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"github.com/hivecommons/hive/pkg/hubtunnel"
	"html"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/openrouter"
	"github.com/hivecommons/hive/pkg/auth"
	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
	"github.com/hivecommons/hive/pkg/delegation"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/inferencehealth"
	"github.com/hivecommons/hive/pkg/netguard"
	"github.com/hivecommons/hive/pkg/reach"
	"github.com/hivecommons/hive/pkg/tracing"
)

//go:embed static/*
var staticFS embed.FS

type hubErrorPageMessage struct {
	Title       string
	Message     string
	Icon        string
	ShowLogin   bool
	ShowHome    bool
	ShowSpinner bool
	AutoRefresh bool
}

const (
	hubErrorPagePath = "/error/"
	hubLoginPath     = "/login"
)

var hubErrorPageMessages = map[int]hubErrorPageMessage{
	http.StatusForbidden: {
		Title:     "Access Denied",
		Message:   "You don't have permission to view this page. Try logging in first.",
		Icon:      "🔒",
		ShowLogin: true,
	},
	http.StatusNotFound: {
		Title:    "Page Not Found",
		Message:  "The page you're looking for doesn't exist or has moved.",
		Icon:     "🔍",
		ShowHome: true,
	},
	http.StatusBadGateway: {
		Title:       "Hive Upgrading",
		Message:     "This hive is being upgraded to a new version. It'll be back in a moment.",
		Icon:        "🐝",
		ShowSpinner: true,
		AutoRefresh: true,
	},
	http.StatusServiceUnavailable: {
		Title:       "Hive Restarting",
		Message:     "This hive is restarting. It'll be back in a few seconds.",
		Icon:        "🐝",
		ShowSpinner: true,
		AutoRefresh: true,
	},
	http.StatusGatewayTimeout: {
		Title:       "Gateway Timeout",
		Message:     "The hive took too long to respond. It may be under heavy load.",
		Icon:        "⏱",
		ShowSpinner: true,
		AutoRefresh: true,
	},
}

// registryPath is the DEFAULT on-disk hub registry file. A var (not a const)
// so tests can redirect it at a temp file before constructing a server;
// production keeps the default. NewHubServer copies it into the per-instance
// HubServer.registryPath at construction, and all production reads and writes
// go through that field — never this global — so a saveLoop goroutine leaked
// by one test's server can never race a later test reassigning this var.
var registryPath = "/data/hub-registry.json"

// hubBannersPath is the on-disk file where admin-sent banners are persisted so
// they survive hub restarts and upgrades (an in-place upgrade rolls the pod,
// which would otherwise wipe the in-memory map and silently drop every active
// banner). A var (not a const) so tests can redirect it at a temp file.
var hubBannersPath = "/data/saas/hub-banners.json"

// hubSecretPath is the on-disk file holding the hub's MASTER secret when
// HIVE_HUB_SECRET is unset: NewHubServer reads it, and generates + writes it
// when absent; provisionMasterSecret (hub_keys.go) reads it at provision time.
// A var (not a const) for the same reason as registryPath: NewHubServer
// touches this path UNCONDITIONALLY on construction, so every test that builds
// a real server would otherwise read — or worse, create — /data/saas on the
// host running the suite. newHubServerForTest points it into a per-test
// t.TempDir. Production never reassigns it.
var hubSecretPath = "/data/saas/hub-secret.key"

// hubBannerMaxAge bounds how long a persisted banner is honored after it was
// sent. On load, entries older than this are dropped so a long-forgotten banner
// does not resurrect across an upgrade months later. Admins still clear banners
// explicitly; this is only a backstop for stale on-disk state.
const hubBannerMaxAge = 30 * 24 * time.Hour

const (
	maxHeartbeatAge     = 5 * time.Minute
	staleRemoveAge      = 24 * time.Hour
	registrySaveDelay   = 5 * time.Second
	maxPayloadBytes     = 1 << 20 // 1MB
	staleUpgradeTimeout = 10 * time.Minute
	// maxUpgradeDrainDeadline caps how far ahead a spoke-reported drain
	// deadline is honoured, so a bogus value cannot mute stuck detection.
	maxUpgradeDrainDeadline = 6 * time.Hour
)

type Registry struct {
	Hives     []RegistryEntry `json:"hives"`
	UpdatedAt string          `json:"updatedAt"`
	// FleetStatsLKG is the last fleet-stats aggregate that met the coverage
	// bar, persisted with the registry so it survives a hub restart. It is what
	// the landing page falls back to when coverage dips: a figure that is
	// honestly labelled stale beats a blank strip, because "no number" reads to
	// a visitor as "this fleet did nothing" rather than "we are recollecting".
	// Nil until the fleet has ever reported well enough to produce one — that
	// genuine first-boot state is the only case where the page shows no total.
	FleetStatsLKG *FleetStatsSnapshot `json:"fleetStatsLastKnownGood,omitempty"`
}

// FleetStatsSnapshot is a point-in-time fleet aggregate retained as the
// last-known-good figure. It stores the counts together with the coverage they
// were computed from, so the UI can say not just "as of 14:20" but "based on
// 12 of 18 hives" — staleness that describes itself rather than a bare number
// the viewer has to trust blindly.
type FleetStatsSnapshot struct {
	ReposManaged int `json:"repos_managed"`
	PRsMerged    int `json:"prs_merged"`
	PRsRejected  int `json:"prs_rejected"`
	CVEsClosed   int `json:"cves_closed"`
	Hives        int `json:"hives"`
	Reporting    int `json:"reporting"`
	Eligible     int `json:"eligible"`
	// ContributorsTotal carries the registered-contributor total (see
	// FleetStats.ContributorsTotal) into the last-known-good fallback so a
	// recollecting fleet still serves a stable figure instead of dropping to
	// 0 while coverage is below the publish threshold.
	ContributorsTotal int `json:"contributors_total"`
	// CollectedAt is when this aggregate was computed, i.e. what "as of" means
	// on the public page.
	CollectedAt time.Time `json:"collected_at"`
}

type RegistryEntry struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Org   string   `json:"org"`
	Repos []string `json:"repos"`
	// ProjectName is reported by self-hosted spokes; for hosted hives the
	// operator-editable SaaS record is authoritative and handleRenameHive
	// persists changes to that record. The My Hives row renders the name
	// as its top line; when empty, the client falls back to an org/repo
	// label. Omission by older spokes preserves the last reported name.
	ProjectName string `json:"projectName,omitempty"`
	Description string `json:"description,omitempty"`
	// CharterSpoke is the spoke-reported project.charter scope statement
	// (hivecommons/hive#26148, RFC #5691 slice 1): one line naming the kind
	// of work this spoke owns, so a repo-claim overlap between two spokes
	// reads as "these two one-line scopes disagree" instead of a bare
	// collision. Carried forward across a beat that omits the field; an
	// explicit empty string from a current spoke clears it.
	CharterSpoke string `json:"charterSpoke,omitempty"`
	// CharterOverride is the hub operator's fleet-side override of the
	// charter: re-scope or retire a spoke without a spoke redeploy. Nil (the
	// default) means no override and the spoke-reported value stands.
	CharterOverride *RegistryCharterOverride `json:"charterOverride,omitempty"`
	// Charter is the EFFECTIVE charter the registry API and fleet UI show:
	// the override's value when one exists (empty value = deliberately
	// retired), else CharterSpoke. Recomputed by refreshEffectiveCharter on
	// every write of CharterSpoke or CharterOverride, so it can never lag
	// the two inputs it summarizes.
	Charter string `json:"charter,omitempty"`
	// CharterSource says where the effective Charter came from:
	// CharterSourceSpoke, CharterSourceHub, or "" when there is no charter
	// at all.
	CharterSource string `json:"charterSource,omitempty"`
	// AIAuthor is the GitHub account this hive's agents open PRs as, as
	// reported by the spoke. The hub needs it to echo project config back
	// without blanking it, and it is the author the fleet-stats counts are
	// scoped to.
	AIAuthor string `json:"aiAuthor,omitempty"`
	// AIAuthorEffective is who the spoke's agents actually author PRs/commits
	// as — ai_author when set, else the GitHub App bot login ("<slug>[bot]").
	// Display-only in the spokes table; never echoed back into project config.
	AIAuthorEffective string `json:"aiAuthorEffective,omitempty"`
	// StartedAt is the spoke process start time, reported over the heartbeat.
	// Rendered as an uptime pill in My Hives so a crash-looping hive is visible.
	StartedAt string `json:"startedAt,omitempty"`
	// AuditChainSeq and AuditChainHead are the newest row of the spoke's
	// hash-chained audit log as of its last heartbeat (#19439). Carried
	// forward across a beat that omits them; a seq that goes backwards is
	// recorded on the timeline (TimelineAuditChainRegressed).
	AuditChainSeq  int64  `json:"auditChainSeq,omitempty"`
	AuditChainHead string `json:"auditChainHead,omitempty"`
	// AdvisoryLastPostedAt is when the spoke last SUCCESSFULLY posted its
	// advisory digest (RFC3339), reported over the heartbeat. Empty means the
	// hive has never posted one — not-advisory-mode or an old spoke — which the
	// staleness gate reads as UNKNOWN, never as an alarm. My Hives renders a
	// "stale advisory" pill (advisoryStaleSummary) when this ages past
	// advisoryStaleThreshold on a hive whose App can write.
	AdvisoryLastPostedAt string `json:"advisoryLastPostedAt,omitempty"`
	// AdvisoryError is the log-safe error from the spoke's most recent failed
	// advisory-post attempt ("" on success). When set on an app-can-write hive
	// it trips the stale pill directly, carrying the specific cause.
	AdvisoryError string `json:"advisoryError,omitempty"`
	// AdvisoryFindingCount is the finding count in the spoke's last posted
	// digest; AdvisoryOverflowCount is how many further findings the top-N cap
	// withheld from it (0 = nothing capped, or an old spoke that does not report
	// it). My Hives renders the pair so a capped digest never reads as complete.
	AdvisoryFindingCount  int `json:"advisoryFindingCount,omitempty"`
	AdvisoryOverflowCount int `json:"advisoryOverflowCount,omitempty"`
	// InferenceAuthError is the log-safe cause set when the spoke's inference
	// backend has rejected several consecutive calls with 401 (a stale gateway
	// key). Empty = inference auth healthy / no inference backend / old spoke,
	// which the hub reads as no-signal. Non-empty raises the inference-auth
	// alert (AlertTypeInferenceAuthFailed) and, on an advisory-participating
	// hive, also trips advisory staleness immediately with this cause. Self-
	// clears when inference recovers. Never carries key material.
	InferenceAuthError string `json:"inferenceAuthError,omitempty"`
	// GatewayHealth is the spoke-reported set of currently failing inference gateways.
	GatewayHealth []inferencehealth.GatewayStatus `json:"gatewayHealth,omitempty"`
	// AuthHealth is the hub-COMPUTED fleet-wide agent backend-auth canary
	// (#6558): ok / degraded / down, derived from this hive's Agents'
	// BackendAuthStatus/BackendAuthSince by evaluateAuthHealth on every
	// heartbeat. Unlike InferenceAuthError (spoke-computed, one inference
	// gateway), this looks at every enabled AGENT's own classified backend
	// auth state and is what the fleet badge and the down-transition
	// notification key off. AuthHealthSince is when the current AuthHealth
	// status began (zero when ok).
	AuthHealth       string    `json:"authHealth,omitempty"`
	AuthHealthReason string    `json:"authHealthReason,omitempty"`
	AuthHealthSince  time.Time `json:"authHealthSince,omitempty"`
	// Providers is the spoke-reported per-provider roll-up of agent auth and
	// provider availability (ADR-0024, #12611) — two separate dimensions, so
	// "not authenticated" never reads as "provider unavailable" or vice
	// versa. Nil = old spoke or provider status disabled (no signal).
	Providers []crux.ProviderStatus `json:"providers,omitempty"`
	// ProviderHeadroom is the spoke-reported per-provider capacity reading
	// (RFC #5698 limit windows) for fleet-level aggregation
	// (hivecommons/hive#26148, RFC #5691 slice 2): a list of limit windows
	// with freshness and error category, never a scalar. The hub aggregates
	// by the reported pool key and never calls provider usage endpoints
	// itself. Nil = old spoke or a spoke with no headroom reporter (no
	// signal); carried forward across a beat that omits it. Withheld from
	// the public registry copy: it exposes subscription usage of the
	// operator's accounts.
	ProviderHeadroom []spoke.FleetProviderHeadroom `json:"providerHeadroom,omitempty"`
	// GitHubAppBudget is the spoke's reading of the GitHub App installation
	// budget it spends (hivecommons/hive#26148, RFC #5691 slice 3): the
	// installation's core-bucket remaining and reset, from the passive
	// snapshot the spoke's REST transport keeps. The hub aggregates these
	// keyed by App/installation ID into fleet budget pressure and never
	// calls GitHub itself. Nil = old spoke or a PAT-authed hive (no
	// signal); carried forward across a beat that omits it. Withheld from
	// the public registry copy: it exposes how hard the operators'
	// installation budget is being spent.
	GitHubAppBudget *spoke.GitHubAppBudgetReport `json:"githubAppBudget,omitempty"`
	// ProviderLimitReason is the spoke-reported provider spending/quota refusal
	// banner. It is separate from BudgetExhausted, which is hive-local governor
	// budget; this means the upstream provider is refusing token purchases.
	ProviderLimitReason   string   `json:"providerLimitReason,omitempty"`
	ProviderLimitRebuffs  int      `json:"providerLimitRebuffs,omitempty"`
	ProviderLimitHiveWide bool     `json:"providerLimitHiveWide,omitempty"`
	ProviderLimitAgents   []string `json:"providerLimitAgents,omitempty"`
	PrimaryRepo           string   `json:"primaryRepo"`
	DashboardURL          string   `json:"dashboardUrl"`
	// PublicURLSelfCheck is the spoke's own reachability verdict for
	// DashboardURL. It is intentionally separate from the hub-side probe:
	// private-network hives may be unreachable from the public hub while alive
	// from their own cluster. Nil means an old spoke did not report it.
	PublicURLSelfCheck *PublicURLSelfCheck `json:"publicUrlSelfCheck,omitempty"`
	// PublicReachable is the hub-side verdict on the hive's public URL from
	// the hub's own probe (urlHealthState.publicReachability), the public
	// vantage that PublicURLSelfCheck lacks (#23490). Derived at read time on
	// /api/registry copies only, never persisted. Nil means the hub has not
	// probed it yet.
	PublicReachable *bool `json:"publicReachable,omitempty"`
	// TunnelContributeURL is the hub-side relay URL for a connected spoke
	// tunnel (<hub>/h/<id>/contribute). Derived at read time on /api/registry
	// and /api/saas/my-hives copies only, never persisted and not part of the
	// heartbeat rebuild. Empty means no usable tunnel.
	TunnelContributeURL string `json:"tunnelContributeUrl,omitempty"`
	// RouteExists is the spoke's in-cluster confirmation that an Ingress or
	// OpenShift Route exists for DashboardURL's host. Nil means an old spoke
	// did not report it; unknown means it could not verify (for example RBAC).
	RouteExists *RouteExistenceCheck `json:"routeExists,omitempty"`
	// HubTunnel is the spoke's outbound-tunnel state (hub.tunnel,
	// hivecommons/hive#24407): a self-hosted hive behind a tailnet or NAT
	// keeps one outbound, authenticated connection open to the hub, and the
	// hub forwards contributor relays and owner dashboard requests to it
	// over /h/<hive-id>/. Nil means the spoke runs no tunnel or is too old
	// to report it (nothing to show); a non-nil report with Up false means
	// the tunnel is configured but currently down, so relays and the
	// tunnelled dashboard answer as offline even though the heartbeat still
	// arrives. Rebuilt verbatim from each beat.
	HubTunnel        *spoke.HubTunnelReport `json:"hubTunnel,omitempty"`
	SnapshotURL      string                 `json:"snapshotUrl,omitempty"`
	ACMMLevel        int                    `json:"acmmLevel"`
	AgentCount       int                    `json:"agentCount"`
	GovernorMode     string                 `json:"governorMode"`
	TotalTokens24h   int64                  `json:"totalTokens24h"`
	ActionableIssues int                    `json:"actionableIssues"`
	ActionablePRs    int                    `json:"actionablePRs"`
	// OpenIssues/OpenPRs are all open issues and PRs across the hive's repos,
	// from the heartbeat's governor summary. Zero when an older spoke did not
	// report them.
	OpenIssues int `json:"openIssues,omitempty"`
	OpenPRs    int `json:"openPRs,omitempty"`
	// Output-freshness telemetry explains L3-L6 "no write" verdicts. Empty
	// means an older spoke omitted the optional fields and current behavior is
	// preserved.
	LastWriteCapableKickAt time.Time `json:"lastWriteCapableKickAt,omitempty"`
	LastKickDisposition    string    `json:"lastKickDisposition,omitempty"`
	LastKickSkipReason     string    `json:"lastKickSkipReason,omitempty"`
	NotWritableQueued      int       `json:"notWritableQueued,omitempty"`
	// WorkSource is the spoke's configured non-default work source type
	// ("github_projects", "linear", "jira"). Empty for GitHub Issues (the
	// default) — the dashboard only shows a badge when non-empty.
	WorkSource         string                `json:"workSource,omitempty"`
	ContributorCount   int                   `json:"contributorCount"`
	ActiveContributors int                   `json:"activeContributors"`
	Owner              string                `json:"owner,omitempty"`
	ClusterID          string                `json:"clusterId,omitempty"`
	ClusterName        string                `json:"clusterName,omitempty"`
	HiveType           string                `json:"hiveType,omitempty"`
	Lite               bool                  `json:"lite,omitempty"`
	LiteConfig         *LiteEnrollmentConfig `json:"liteConfig,omitempty"`
	// Namespace is the Kubernetes namespace this hive's spoke runs in. For a
	// hub-provisioned (hosted) hive it is hostedNamespaceForHive(sh) —
	// "hive-hosted-<id>" — overlaid from the authoritative SaaSHive record on
	// the heartbeat path (NOT reported by the spoke), so operators can
	// `kubectl -n <ns> exec …` straight from My Hives without re-grepping
	// `kubectl get ns` on a live cluster. It is derived, not renamed: a claimed
	// placeholder keeps its "hive-hosted-<placeholder-id>" namespace forever
	// (the ID never changes on claim — see hosted_namespace_identity.go), so
	// this stays correct across reassignment. Empty for a self-hosted/BYO hive
	// that does not run in a hub-provisioned namespace, or for a hive with no
	// SaaSHive record (old spoke) — never guessed for those.
	Namespace string `json:"namespace,omitempty"`
	// ProvStatus is the authoritative provisioning status copied from the hive's
	// SaaSHive record (sh.Status) on the heartbeat path — statusAvailable
	// ("available") for a genuinely-unclaimed pool placeholder, else a claimed
	// status ("claimed", "assigned", …) or "" for a hive with no SaaSHive record.
	//
	// It exists because a CLAIMED placeholder KEEPS its "hosted-available-" ID and
	// leftover pool org after assignment (the ID is minted at pool creation and
	// never changes on claim), so the ID/org prefix alone OVER-counts available
	// hives. computeFleetStats and isPlaceholderEntry both treat this field as
	// authoritative, with the prefix used only as a fallback when it is empty, so
	// the landing-page count and the dashboard's Assigned/Unassigned sections
	// agree on what "available" means. A scalar status — no PII.
	ProvStatus    string         `json:"provStatus,omitempty"`
	IsPublic      bool           `json:"isPublic"`
	RegisteredAt  string         `json:"registeredAt"`
	LastHeartbeat string         `json:"lastHeartbeat"`
	Health        map[string]any `json:"health"`
	Version       string         `json:"version"`
	GitHash       string         `json:"gitHash,omitempty"`
	GitBranch     string         `json:"gitBranch,omitempty"`
	// ImageRef is the container image this spoke's own Deployment runs, as
	// read in-cluster by the spoke and reported over the heartbeat. The hub
	// cannot see it any other way for firewalled/heartbeat-only spokes, and
	// without it there is no way to tell a hive pinned to an immutable
	// ghcr.io/hivecommons/hive:<sha> tag — which can never receive a rolling
	// upgrade — from one riding <branch>-latest. Empty on spokes that are not
	// in-cluster or predate this field; drift detection skips the signal
	// rather than guessing.
	ImageRef string `json:"imageRef,omitempty"`
	// ImageDigest is the registry digest of the image this spoke's pod
	// ACTUALLY pulled and runs (pod status containerStatuses[].imageID), as
	// read in-cluster by the spoke and reported over the heartbeat (#26127).
	// ImageRef says what the Deployment spec asks for; this says what the
	// kubelet delivered — the two differ exactly when a rollout is mid-flight
	// or the pod runs a build the channel no longer carries, which is what
	// the channel digest verdict (channelDigestVerdict) surfaces. Empty on
	// spokes too old to report it, without pod-read RBAC, or not in-cluster;
	// every consumer reads empty as no-signal, never as drift.
	ImageDigest string `json:"imageDigest,omitempty"`
	// GitHubHost is the bare hostname of the GitHub instance this hive targets
	// ("github.com", "github.ibm.com", …), rendered as a pill in the My Hives
	// Location column. Resolution order, most to least authoritative:
	//   1. the spoke's own reported runtime github.base_url (heartbeat), which
	//      is the only source that is right when a hive's GitHub differs from
	//      its cluster's default;
	//   2. the hive's recorded SaaSHive.GitHubHost / its cluster default, for
	//      spokes too old to report it;
	//   3. "github.com" at render time, so a chip is never blank.
	// Empty here means "not reported" — resolved on read, never guessed.
	GitHubHost  string             `json:"githubHost,omitempty"`
	Agents      []AgentSummary     `json:"agents,omitempty"`
	Leaderboard []LeaderboardEntry `json:"leaderboard,omitempty"`
	Online      bool               `json:"online"`
	// ForgeKind, ForgeBaseURL and ForgeLogin are the spoke-reported forge of
	// the hive's primary repo (heartbeat_forge.go). For a kind other than
	// GitHub they, not GitHubHost, drive the Location pill, the repo link and
	// the "as:" identity line: a Forgejo-only spoke's GitHubHost is the
	// github.com default of an empty github block (hivecommons/hive#20181).
	// ForgeBaseURL and ForgeLogin are empty for a GitHub hive.
	ForgeKind    string `json:"forgeKind,omitempty"`
	ForgeBaseURL string `json:"forgeBaseUrl,omitempty"`
	ForgeLogin   string `json:"forgeLogin,omitempty"`
	// StatsStale marks a liveness beat whose expensive heartbeat stats came
	// from cache. The hive is online, but health/agent-derived truth must be
	// rendered as stale/unknown unless the beat explicitly carried a fresh
	// in-memory agent overlay.
	StatsStale bool `json:"statsStale,omitempty"`
	// ForgeUnreachable is the spoke-reported flag that the GitHub host in
	// GitHubHost cannot be reached from the pod (forge probe timed out or
	// failed at the transport layer). The pod is healthy; the break is egress,
	// so the hub labels the row by host and exempts it from health/advisory
	// penalties. Old spokes omit it (false = today's behaviour).
	ForgeUnreachable bool      `json:"forgeUnreachable,omitempty"`
	Upgrading        bool      `json:"upgrading,omitempty"`
	UpgradeTarget    string    `json:"upgradeTarget,omitempty"`
	UpgradeStartedAt time.Time `json:"upgradeStartedAt,omitempty"`
	// UpgradeDrainUntil is the deadline the spoke reported for deferring its
	// self-upgrade while agent kicks drain. Until it passes the upgrade is
	// waiting, not stuck. Zero when the spoke is not draining.
	UpgradeDrainUntil time.Time `json:"upgradeDrainUntil,omitempty"`
	// SpokeReportedUpgrading is the spoke's own latest heartbeat
	// payload.Upgrading, unlike Upgrading above, which is also the hub's
	// durable latch. In-memory only.
	SpokeReportedUpgrading bool `json:"-"`
	// SpokeAutoUpgrade is the spoke's own latest heartbeat payload.AutoUpgrade
	// (its ConfigMap auto_upgrade), shown on a self-hosted hive's My Hives
	// entry (#24914). In-memory only: the next heartbeat restores it.
	SpokeAutoUpgrade   bool                            `json:"-"`
	SelfServiceUpgrade *spoke.SelfServiceUpgradeReport `json:"-"`
	// UpgradeFailed records that the spoke reported an upgrade it could not
	// complete, with the cause. Distinct from Upgrading: "failed" is a terminal
	// state a human must see, not an in-flight one.
	UpgradeFailed   bool      `json:"upgradeFailed,omitempty"`
	UpgradeError    string    `json:"upgradeError,omitempty"`
	UpgradeFailedAt time.Time `json:"upgradeFailedAt,omitempty"`
	// UpgradeRestartFallback is the spoke's explanation for why it could not
	// PATCH its own Deployment during the in-flight upgrade and exited so the
	// kubelet re-pulls its floating tag instead (typically an admission
	// webhook rejecting or timing out the patch). Not a failure: the latch
	// stays, no attempt is spent. Carried across beats while Upgrading and
	// dropped with the latch, so the orphan sweep and the stuck-upgrade alert
	// can name the real cause instead of guessing at the image tag.
	UpgradeRestartFallback string `json:"upgradeRestartFallback,omitempty"`
	// UpgradeDrain is the spoke's latest heartbeat account of an upgrade it is
	// deliberately holding until in-flight agent kicks finish. Rebuilt from
	// every beat (nil when the spoke reports no drain), so a non-nil value
	// means the MOST RECENT beat was still draining. The orphan sweep reads it
	// to keep a draining attempt latched instead of abandoning it.
	UpgradeDrain *UpgradeDrainReport `json:"upgradeDrain,omitempty"`
	// OrphanedUpgradeSweeps counts how many times the orphan sweep has cleared
	// and re-armed an upgrade for this hive without it ever landing. A spoke
	// that cannot advance (it restarts, comes back on a SHA that is neither the
	// old one nor the target, and goes quiet again) would otherwise be swept and
	// re-armed forever, which looks like progress but never is. Past
	// maxOrphanedUpgradeSweeps the hub stops retrying and records a failure a
	// human can see. Reset whenever the hive reaches a target.
	OrphanedUpgradeSweeps    int          `json:"orphanedUpgradeSweeps,omitempty"`
	IssueHistory             []SparkPoint `json:"issueHistory,omitempty"`
	PRHistory                []SparkPoint `json:"prHistory,omitempty"`
	GitHubAppRequired        bool         `json:"githubAppRequired,omitempty"`
	GitHubAppPermIssue       string       `json:"githubAppPermIssue,omitempty"`
	GitHubAppState           string       `json:"githubAppState,omitempty"`
	PRGateCause              string       `json:"prGateCause,omitempty"`
	PRGateDependsOn          bool         `json:"prGateDependsOn,omitempty"`
	GitHubAppTokenStatus     string       `json:"githubAppTokenStatus,omitempty"`
	GitHubAppTokenLastMintAt string       `json:"githubAppTokenLastMintAt,omitempty"`
	GitHubAppTokenError      string       `json:"githubAppTokenError,omitempty"`
	GitHubAppErrorClass      string       `json:"githubAppErrorClass,omitempty"`
	GitHubAppHTTPStatus      int          `json:"githubAppHttpStatus,omitempty"`
	RepoTargetMisconfigured  bool         `json:"repoTargetMisconfigured,omitempty"`
	RepoTargetIssue          string       `json:"repoTargetIssue,omitempty"`
	// ConflictingReporters names two spoke instances that are BOTH reporting
	// as this hive (e.g. "hive-abc… ↔ hive-def…"), set when their beats
	// alternate. Non-empty is a critical drift signal: every field in this
	// entry is only as trustworthy as whichever instance reported last.
	ConflictingReporters string `json:"conflictingReporters,omitempty"`
	// StatusFlipping is true while this hive's reported App-auth state keeps
	// alternating between two values (status_flip.go) — the row cannot be
	// trusted because each beat tells a different story. Works for spokes too
	// old to report a Reporter; when both fire, duplicate-spoke names the
	// culprit pods.
	StatusFlipping bool `json:"statusFlipping,omitempty"`
	// VersionAbsent is true while this hive's last several heartbeats have all
	// arrived WITHOUT a git_hash (version_absent.go). The hub compares the
	// reported hash against the branch target to decide whether to instruct an
	// upgrade, so with no hash it instructs nothing: the hive is frozen at
	// whatever build it happens to run while still counting as online. Set from
	// the beat, never from the spoke's own opinion, so a spoke too degraded to
	// report its version cannot also suppress the signal about that.
	VersionAbsent bool `json:"versionAbsent,omitempty"`
	// GitHubAppID is the App ID the spoke reports it is authenticating AS.
	//
	// Carried into the registry so the hub can SEE a spoke running the
	// placeholder sentinel (config.PlaceholderAppID) without waiting for that
	// spoke to classify and report the fault itself. The spoke's own
	// classification is the better signal when it arrives, but it depends on the
	// spoke being new enough to produce it — and the sentinel's whole failure
	// mode is that nothing said anything for weeks. A raw, hub-observed number
	// cannot be silenced by a stale spoke.
	//
	// Zero means "not reported", never "no App".
	GitHubAppID int64 `json:"githubAppId,omitempty"`
	// GitHubAppSlug, GitHubInstallationID, GitHubAPIURL and GitHubBaseURL
	// complete the hub's picture of the identity the spoke is RUNNING.
	//
	// They are carried here for the same reason GitHubAppID is: a hub-observed
	// fact cannot be silenced by a stale or too-old spoke. Together they make a
	// half-applied identity detectable — a GHE app_id with an empty api_url
	// authenticates as nothing and 404s on every token request, and with only
	// app_id reported it looked exactly like a healthy delivery.
	//
	// Zero/empty means "not reported", never "not configured".
	GitHubAppSlug             string    `json:"githubAppSlug,omitempty"`
	GitHubInstallationID      int64     `json:"githubInstallationId,omitempty"`
	GitHubAPIURL              string    `json:"githubApiUrl,omitempty"`
	GitHubBaseURL             string    `json:"githubBaseUrl,omitempty"`
	PendingGitHubAppInstall   bool      `json:"pendingGitHubAppInstall,omitempty"`
	PendingGitHubAppInstallAt time.Time `json:"pendingGitHubAppInstallAt,omitempty"`
	// Fleet contribution counts reported by the spoke (nil = not reported /
	// not yet computed). Aggregated across public, non-stale hives into the
	// /api/fleet-stats total. Pointers preserve the nil-vs-zero distinction so
	// a hive that never reported is never counted as a zero.
	PRsMerged90d   *int `json:"prsMerged90d,omitempty"`
	PRsRejected90d *int `json:"prsRejected90d,omitempty"`
	CVEsClosed     *int `json:"cvesClosed,omitempty"`
	// FleetStatsCollectedAt is when the spoke last SUCCESSFULLY computed the
	// counts above — not when it last sent a heartbeat. The counts are carried
	// forward across restarts, so without this the hub cannot tell a count
	// gathered minutes ago from one frozen since a collector started failing.
	// The aggregator refuses to count contributions older than
	// fleetStatsMaxAge. Zero means the spoke is too old to report it, which is
	// treated as "not stale" so an upgrade does not blank the strip.
	FleetStatsCollectedAt time.Time `json:"fleetStatsCollectedAt,omitempty"`

	// RepoActivity is the spoke's audit-derived per-repo output summary
	// (hive-health), always the sanitized product of sanitizeRepoActivity,
	// never the raw payload. nil = the spoke is too old to report it ("no
	// data", never "zero output"); carried forward across beats that omit it,
	// like ComponentReach, so a restart or minimal upgrade-beat does not blank
	// the last real summary. RepoActivityCollectedAt / RepoActivityWindowHours
	// travel with it so the hub can age the summary and know the intended
	// freshness window (see health_verdict.go).
	RepoActivity                 []RepoActivityWire `json:"repoActivity,omitempty"`
	RepoActivityCollectedAt      time.Time          `json:"repoActivityCollectedAt,omitempty"`
	RepoActivityWindowHours      int                `json:"repoActivityWindowHours,omitempty"`
	RepoActivityCountWindowHours int                `json:"repoActivityCountWindowHours,omitempty"`
	// Runs is the optional run-state summary reported by v6 spokes. Nil means
	// old spoke or unavailable projection: unknown, never a substituted zero.
	Runs *RunsSummary `json:"runs,omitempty"`

	// Quadrant signals reported by the spoke (nil = not reported). These back
	// the per-hive quadrant score; see quadrant.go for how each is used and
	// why absent evidence must never collapse to zero.
	//
	// BudgetCurrentSpend is tokens used in the CURRENT budget window, which is
	// only meaningful alongside the window bounds — a bare zero cannot be told
	// apart from a window that just rolled. The window length is the spoke's
	// governor.budget.period_days (default 7d), so it must be normalised before
	// being compared with the 90-day PR counters above.
	BudgetCurrentSpend   *int64    `json:"budgetCurrentSpend,omitempty"`
	BudgetLimit          *int64    `json:"budgetLimit,omitempty"`
	BudgetWindowStartsAt time.Time `json:"budgetWindowStartsAt,omitempty"`
	BudgetWindowEndsAt   time.Time `json:"budgetWindowEndsAt,omitempty"`
	BudgetExhausted      *bool     `json:"budgetExhausted,omitempty"`
	BudgetIgnored        *bool     `json:"budgetIgnored,omitempty"`
	// HoldTotal / AwaitingReview / SLAViolations measure work stalled on a
	// human or aging past its threshold; TasksCompleted7d is relay throughput
	// summed on the spoke from its hourly buckets.
	HoldTotal        *int `json:"holdTotal,omitempty"`
	AwaitingReview   *int `json:"awaitingReview,omitempty"`
	SLAViolations    *int `json:"slaViolations,omitempty"`
	TasksCompleted7d *int `json:"tasksCompleted7d,omitempty"`
	// DataVolume is the spoke's /data size and janitor state (#20927).
	DataVolume *spoke.DataVolumeReport `json:"dataVolume,omitempty"`

	// Remediation-hint detectors (#5577), always the sanitized product of
	// sanitizeAgentErrorStreaks / sanitizeAgentNameList, never the raw
	// payload. nil = not measured (old spoke / collector not warm), carried
	// forward across beats that omit them like the quadrant signals above; a
	// MEASURED all-clear arrives as an empty (non-nil) value and overwrites,
	// so a recovered hive clears its own signal. See the matching
	// HeartbeatPayload fields for the semantics of each.
	AgentErrorStreaks map[string]int `json:"agentErrorStreaks,omitempty"`
	ConsentWedged     []string       `json:"consentWedged,omitempty"`
	NoCadenceAgents   []string       `json:"noCadenceAgents,omitempty"`

	// ComponentReach is the LATEST component-reach report from this hive's
	// spoke (#3993, phase 2a of #3973): per (component, running commit) span
	// counters aggregated in-process on the spoke and carried on the
	// heartbeat. Persisted with the registry so fleet reach survives hub
	// restarts. STORAGE ONLY at this phase — no endpoint, no PR mapping, no
	// ancestry join, no UI reads it until #3994; the JSON entry keys
	// (component / commit / spans_total / spans_error / first_seen /
	// last_seen) are 2b's fixed read interface. Always the sanitized/clipped
	// product of sanitizeComponentReach, never the raw payload. nil means the
	// spoke has never reported reach (old spoke, or no spans yet) — "no
	// data", never "zero reach". Carried forward across beats that omit it so
	// a spoke restart does not blank the last real report.
	ComponentReach *tracing.ReachReport `json:"component_reach,omitempty"`

	// Compliance is the spoke's framework profile and latest posture-check
	// summary (#11083), always the sanitized product of sanitizeCompliance.
	// nil = the spoke has never reported compliance (old spoke); a non-nil
	// value with no frameworks = compliance not configured. Carried forward
	// across beats that omit it.
	Compliance *HeartbeatCompliance `json:"compliance,omitempty"`

	// Evidence is the spoke's evidence-pipeline summary (#12080), always the
	// product of sanitizeEvidence. nil = never reported (old spoke).
	Evidence *HeartbeatEvidence `json:"evidence,omitempty"`

	// Improve is the spoke's Betty improvement summary, always the product
	// of sanitizeImprove; buildImproveRollup aggregates it read-only. nil =
	// never reported (old spoke, or the loop is off). Carried forward across
	// beats that omit it. Its themes derive from attendee questions, so it is
	// owner/admin-only like Compliance.
	Improve *HeartbeatImprove `json:"improve,omitempty"`
	// AgentsWithModel is the spoke-reported count of agents that have a method
	// (backend) or model assigned. nil = the spoke is too old to report it, so
	// journey stage 2 is treated as unknown rather than unsatisfied.
	AgentsWithModel *int `json:"agentsWithModel,omitempty"`
	// Journey is the computed user-journey status (which adoption stage this
	// hive is stalled on, how hard it is being nudged, and whether stage 2 is
	// satisfied via ClankeR, the contributor relay). Computed on read from the journey
	// state store — never persisted on the registry entry itself.
	Journey *JourneyStatus `json:"journey,omitempty"`
}

type SparkPoint struct {
	T int64 `json:"t"`
	V int   `json:"v"`
}

// sparkWirePoints is how many history points /api/saas/my-hives ships per
// series. The registry keeps the full 7-day, 15-minute series (sparkMaxPoints
// = 672), but the dashboard renders it into a 50x14 px SVG polyline — at 672
// points that is ~13 points per horizontal pixel, so all but a handful are
// invisible. 48 points keeps the shape of the trend at roughly one point per
// pixel while cutting the two history arrays from ~755 KB to ~54 KB across a
// 42-hive fleet (they were 92% of an 818 KB payload).
const sparkWirePoints = 48

// downsampleSpark reduces a stored series to at most sparkWirePoints for the
// wire. It keeps the FIRST and LAST samples exactly (the sparkline's endpoints
// are what the eye anchors on, and the last point is the current value shown
// next to it) and picks evenly spaced samples in between. Series already at or
// under the cap are returned unchanged, so short histories keep full detail.
//
// Returning a fresh slice matters: the input aliases the registry's stored
// history, and callers marshal the result while other goroutines may append.
func downsampleSpark(points []SparkPoint, max int) []SparkPoint {
	if max <= 0 {
		return nil
	}
	if len(points) <= max {
		return points
	}
	if max == 1 {
		// A single-point cap has no "in between" to spread across, and the step
		// formula below divides by (max-1)==0 → +Inf, so int(Round(0*Inf)) is
		// math.MinInt64 and indexes out of range. Keep the first sample. (Ported
		// from v2 alongside its TestDownsampleSpark_MaxOne regression test.)
		return []SparkPoint{points[0]}
	}
	out := make([]SparkPoint, 0, max)
	// Spread max samples across the series, inclusive of both endpoints.
	step := float64(len(points)-1) / float64(max-1)
	for i := 0; i < max; i++ {
		idx := int(math.Round(float64(i) * step))
		if idx >= len(points) {
			idx = len(points) - 1
		}
		out = append(out, points[idx])
	}
	return out
}

var safeNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func sanitizeField(s string) string {
	s = html.EscapeString(strings.TrimSpace(s))
	const maxSanitizedRunes = 200
	if runes := []rune(s); len(runes) > maxSanitizedRunes {
		s = string(runes[:maxSanitizedRunes])
	}
	return s
}

func isValidName(s string) bool {
	return safeNamePattern.MatchString(s) && len(s) <= 100
}

// publicGitHubHost is the bare hostname of public GitHub. A hive record stores
// "" for public GitHub, but a REQUEST must name its forge explicitly, and this
// is the label a requester types (or the picker submits) to mean "public".
const publicGitHubHost = "github.com"

// minForgeHostLabels is the fewest dot-separated labels a forge hostname can
// have. A GitHub forge is always at least "host.tld" (github.com,
// github.ibm.com); a single bare label like "github" is a typo, not a forge,
// and accepting it would provision a hive against a host that resolves nowhere.
const minForgeHostLabels = 2

// normalizeForgeHost turns whatever a user typed into a "GitHub forge" field
// into a bare hostname, and reports whether the result is a usable forge.
//
// It accepts every form the request modal advertises — with or without a
// scheme, with or without a trailing slash — because those are what people
// actually paste out of a browser address bar:
//
//	github.com            -> ("github.com",     true)
//	https://github.com    -> ("github.com",     true)
//	github.ibm.com        -> ("github.ibm.com", true)
//	https://github.ibm.com/ -> ("github.ibm.com", true)
//	""                    -> ("",               false)
//	"not a host"          -> ("not a host",     false)
//
// Normalization runs BEFORE validation deliberately. isValidName rejects ":"
// and "/", so validating the raw input would reject "https://github.ibm.com" —
// a form the request form explicitly tells users to use. Callers must
// normalize first and validate the result.
//
// githubHostLabel does the scheme/slash stripping and is reused here rather
// than duplicated, so the hostname a request records and the hostname the
// dashboard renders can never drift into two spellings.
func normalizeForgeHost(s string) (string, bool) {
	host := strings.ToLower(githubHostLabel(strings.TrimSpace(s)))
	// githubHostLabel maps empty -> "github.com". For a REQUEST that default is
	// wrong: an omitted forge must fail, not silently become public GitHub.
	if strings.TrimSpace(s) == "" {
		return "", false
	}
	// A pasted org URL ("github.ibm.com/my-org") carries a path; keep only the
	// host so the forge field tolerates the same paste the org field does.
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if !isValidName(host) {
		return host, false
	}
	// Every label must be non-empty and contain something other than dots, so
	// "..", "../..", and ".github.com" are rejected. isValidName permits dots
	// (legitimately — hostnames need them), which on its own would let a
	// path-traversal prefix like "../../etc/passwd" survive truncation at the
	// first slash and be stored as the forge "..".
	labels := strings.Split(host, ".")
	if len(labels) < minForgeHostLabels {
		return host, false
	}
	for _, label := range labels {
		if label == "" {
			return host, false
		}
	}
	return host, true
}

// normalizeOrgRef accepts what a user actually pastes into an "org" field and
// splits it into a GitHub host and a bare org name.
//
// The field is labelled "GitHub Organization", but pasting the org's URL is the
// obvious reading, and safeNamePattern rejects ":" and "/" — so a paste like
// "https://github.ibm.com/z-aiops-unite" failed with a bare "invalid org name"
// that named neither the problem nor the fix.
//
// Any GitHub Enterprise host is accepted (github.ibm.com, github.cisco.com, …),
// not a fixed allow-list. Returns (host, org); host is "" when the input was a
// bare org name, which callers should read as public github.com.
//
//	https://github.ibm.com/z-aiops-unite  -> ("github.ibm.com", "z-aiops-unite")
//	github.ibm.com/z-aiops-unite          -> ("github.ibm.com", "z-aiops-unite")
//	z-aiops-unite                         -> ("",               "z-aiops-unite")
//	https://github.ibm.com                -> ("github.ibm.com", "")
//	github.ibm.com                        -> ("github.ibm.com", "")
//
// The last two cases are the claim-path footgun this guards: a user who reads
// "GitHub Organization" and pastes ONLY the forge host (no org segment) must
// NOT have that hostname captured as the org. Before this, "github.ibm.com"
// with no path fell through to the bare-name return and became org
// "github.ibm.com" — the hive was then claimed against host-as-org, its vanity
// URL minted from <host>-<repo>, and agents targeted github.ibm.com/<repo>.
// Returning ("host", "") instead leaves the org empty, so the caller's
// isValidName("") check rejects the paste with the "use the org name or its
// URL" message rather than silently storing a broken project.
func normalizeOrgRef(s string) (host, org string) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	if s == "" {
		return "", ""
	}
	parts := strings.Split(s, "/")
	// A leading segment containing a dot is a hostname (github.com,
	// github.ibm.com). A bare org can also contain dots, so only treat the
	// first segment as a host when something follows it.
	if len(parts) > 1 && strings.Contains(parts[0], ".") {
		return parts[0], parts[1]
	}
	// A lone segment with no path that is itself a GitHub forge host is a host,
	// not an org — the user pasted the forge URL into the org field and left the
	// real org out. Recognise "github.<something>" (github.com, github.ibm.com,
	// github.cisco.com, …) so the hostname is never mistaken for the org. A
	// legitimate org that merely contains a dot ("my.org") does not start with
	// "github." and is untouched.
	if len(parts) == 1 && looksLikeGitHubForgeHost(parts[0]) {
		return parts[0], ""
	}
	return "", parts[0]
}

// normalizeProjectRef splits a GitHub project reference into forge host, org,
// and repo path segments. Public GitHub's ordinary "org/repo" shape is left as
// (host="", org="org", repos=["repo"]); a leading GitHub forge host is stripped,
// so "github.ibm.com/org/repo" becomes (host="github.ibm.com", org="org",
// repos=["repo"]). Dotted orgs such as "my.org/repo" remain public org/repo
// refs, matching normalizeOrgRef's host-vs-org rule.
func normalizeProjectRef(s string) (host, org string, repos []string) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if s == "" {
		return "", "", nil
	}
	rawParts := strings.Split(s, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "", "", nil
	}
	if looksLikeGitHubForgeHost(parts[0]) {
		host = parts[0]
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return host, "", nil
	}
	org = parts[0]
	if len(parts) > 1 {
		repos = append(repos, parts[1:]...)
	}
	return host, org, repos
}

func firstCSV(s string) string {
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			return p
		}
	}
	return ""
}

func replaceFirstCSV(s, first string) string {
	parts := strings.Split(s, ",")
	for i := range parts {
		if strings.TrimSpace(parts[i]) != "" {
			if strings.TrimSpace(first) == "" {
				parts = append(parts[:i], parts[i+1:]...)
			} else {
				parts[i] = first
			}
			return strings.Join(parts, ",")
		}
	}
	return strings.TrimSpace(first)
}

// looksLikeGitHubForgeHost reports whether a bare label is a GitHub forge
// hostname (github.com or a GitHub Enterprise host like github.ibm.com) rather
// than an org name. GitHub Enterprise hosts are conventionally "github.<org
// domain>", and the public host is "github.com"; both start with "github." and
// carry at least two dot-separated labels. This is deliberately narrow: it must
// never reclassify a real org that happens to contain a dot, so it keys on the
// "github." prefix that only a forge host carries. Case-insensitive.
func looksLikeGitHubForgeHost(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	if !strings.HasPrefix(l, "github.") {
		return false
	}
	// "github." alone (a trailing-dot typo) is not a host; require a non-empty
	// domain after the prefix, i.e. at least two labels total.
	return len(strings.Split(l, ".")) >= minForgeHostLabels && !strings.HasSuffix(l, ".")
}

// normalizeRepoRef strips a GitHub URL or "org/repo" prefix down to the bare
// repo name, so users can paste a repo URL into the repos field. Returns the
// repo name; the org is already carried separately.
//
//	https://github.ibm.com/z-aiops-unite/ui -> "ui"
//	z-aiops-unite/ui                        -> "ui"
//	ui                                      -> "ui"
func normalizeRepoRef(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	return parts[len(parts)-1]
}

// repoRefHost extracts the GitHub host a repo string was pasted with, or "" when
// none was given (a bare name or "owner/repo" with no host = "belongs to the
// spoke's host"). It parallels normalizeOrgRef's host detection: a leading
// dotted segment is the hostname.
//
//	https://github.ibm.com/z-aiops-unite/ui -> "github.ibm.com"
//	github.ibm.com/z-aiops-unite/ui         -> "github.ibm.com"
//	z-aiops-unite/ui                        -> ""   (no explicit host)
//	ui                                      -> ""
//
// This is what makes the single-host-per-spoke invariant enforceable: the
// caller compares every repo's host (and the primary's) against the spoke host
// and rejects any that differ, so a spoke can never mix github.com and a GHE
// instance. Hosts are compared case-insensitively; "github.com" and "" both
// mean public GitHub (see sameGitHubHost).
func repoRefHost(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	if len(parts) > 1 && strings.Contains(parts[0], ".") {
		return parts[0]
	}
	return ""
}

// repoDisplayLine derives the human-readable "owner/repo" project line shown in
// My Hives (the name-cell second line) and in audit/timeline strings, from a
// hive's org + primary repo. It is the doubling-safe replacement for the naive
// org + "/" + primaryRepo join.
//
// Why a join is not enough: primaryRepo is stored VERBATIM and, for some hives,
// already carries a full "owner/repo" path rather than a bare repo name. Live
// fleet evidence: a GitHub Pages / GHE hive was recorded with
//
//	org         = "castrojo.github.io"   (a HOST wrongly parsed into the org field)
//	primaryRepo = "castrojo/endusers"    (already owner/repo)
//
// so org + "/" + primaryRepo rendered "castrojo.github.io/castrojo/endusers" —
// the host masquerading as an org, with the owner doubled. When primaryRepo
// already contains a slash it is a complete path and is returned as-is; only a
// bare repo name is qualified with the org. The result never contains a
// dangling slash: with one half known it returns that half alone, with neither
// it returns "".
//
//	repoDisplayLine("myorg", "repo")               -> "myorg/repo"
//	repoDisplayLine("castrojo.github.io", "castrojo/endusers") -> "castrojo/endusers"
//	repoDisplayLine("myorg", "")                   -> "myorg"
//	repoDisplayLine("", "owner/repo")              -> "owner/repo"
//	repoDisplayLine("", "")                        -> ""
//
// The dashboard JS hiveLabel() mirrors this logic; keep the two in sync.
func repoDisplayLine(org, primaryRepo string) string {
	org = strings.TrimSpace(org)
	primaryRepo = strings.TrimSpace(primaryRepo)
	if primaryRepo == "" {
		return org
	}
	// A primaryRepo that already carries an "owner/repo" path is complete;
	// prefixing the org would double the owner (the github.io/GHE defect).
	if strings.Contains(primaryRepo, "/") {
		return primaryRepo
	}
	if org == "" {
		return primaryRepo
	}
	return org + "/" + primaryRepo
}

// sameGitHubHost reports whether two host labels refer to the same GitHub. Both
// "" and "github.com" mean public GitHub, so they are equal; a GHE host
// ("github.ibm.com") equals only itself. Case-insensitive.
func sameGitHubHost(a, b string) bool {
	norm := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || h == "github.com" {
			return "github.com"
		}
		return h
	}
	return norm(a) == norm(b)
}

// validateSingleRepoHost enforces the single-host-per-spoke invariant: every
// repo (and the primary repo) must live on the SAME GitHub host as the spoke.
// spokeHost is the host derived from the org/primary (normalizeOrgRef); "" means
// public github.com. repos is the raw, still-host-qualified list as the user
// pasted it (parse the host BEFORE normalizeRepoRef strips it). Returns a
// non-nil error naming the first offending repo, so the request/assign handler
// can 400 with a clear, onboarding-friendly message.
func validateSingleRepoHost(spokeHost, primaryRepo string, repos []string) error {
	label := func(h string) string {
		if h == "" || strings.EqualFold(h, "github.com") {
			return "github.com"
		}
		return h
	}
	for _, ref := range append(append([]string{}, repos...), primaryRepo) {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		rh := repoRefHost(ref)
		if rh == "" {
			continue // no explicit host — belongs to the spoke host by definition
		}
		if !sameGitHubHost(rh, spokeHost) {
			return fmt.Errorf("repo %q is on %s but this hive is on %s — a hive's repos must all be on one GitHub host (github.com or a single GitHub Enterprise instance). Fix the mismatched repo or request a separate hive for it",
				ref, label(rh), label(spokeHost))
		}
	}
	return nil
}

// isValidRepoRef validates a repo entry, which may be a bare name ("repo")
// or a cross-org "owner/repo" reference. Both segments must be safe names
// (no path traversal); at most one slash is allowed. "." and ".." pass the
// safe-name charset but are dot segments that url.JoinPath and friends
// resolve (owner/.. would become a request for /repos), and GitHub allows
// neither as a repo or owner name, so both are refused (#18166). Cross-org repos are a
// supported hive config (e.g. a primary repo in one org plus a secondary in
// another), so the heartbeat must not 400-reject them — doing so silently
// took a whole hive offline (no heartbeats → no upgrades, shows offline).
func isValidRepoRef(s string) bool {
	if len(s) > 201 {
		return false
	}
	parts := strings.Split(s, "/")
	if len(parts) > 2 {
		return false
	}
	for _, p := range parts {
		if !isValidName(p) || p == "." || p == ".." {
			return false
		}
	}
	return true
}

func secureCompareHub(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// AUDIT F24 TOMBSTONE — heartbeatBearerOK WAS HERE AND IS DELETED.
// Do not reintroduce it, and do not "restore" it from history.
//
// It was a complete F2/N1 lane: it accepted the RAW fleet master (s.hubSecret)
// as a bearer, and the fleet-wide heartbeatKey() = HMAC(master,
// "hive-heartbeat-v1"). Neither comparand binds a hive identity, so any spoke
// presenting either token could claim ANY hive_id — the original N1 IDOR. It was
// the only place in the hub tree where the raw master was an authentication
// comparand.
//
// It had zero non-test callers when deleted, so removal is behaviour-preserving.
// It is removed rather than left dead because its tests ASSERTED THE VULNERABLE
// BEHAVIOUR ("heartbeatBearerOK must accept raw master secret"), which would
// have made a future refactor that re-wired it look verified-correct against a
// green suite. Those tests are INVERTED, not deleted, in
// server_handlers_coverage_test.go — they now assert the fleet-wide and
// raw-master bearers are REJECTED, so this cannot come back silently.
//
// The live, correct path is verifyHeartbeatBearer (hub_keys.go), which is
// per-hive-only: derivePerHiveKey(master_g, infoHeartbeatKey, hiveID) for every
// live generation, with no deriveDomainKey fleet-wide branch anywhere (F2).

// heartbeatHealthStaleness is the maximum age of heartbeat-reported health
// data before it is considered stale and displayed with a warning.
const heartbeatHealthStaleness = 5 * time.Minute

// HeartbeatHealthEntry stores heartbeat-reported cluster health along with
// the timestamp it was received, so the hub can detect staleness.
type HeartbeatHealthEntry struct {
	Report     *HeartbeatClusterHealthReport
	ReceivedAt time.Time
}

type HubServer struct {
	// tunnels holds the outbound spoke tunnels of self-hosted hives (hubtunnel).
	tunnels hubtunnel.Registry
	// tunnelDomain is the validated HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN: a
	// tunnelled hive's dashboard is served on <hive-id>.<tunnelDomain>. Empty
	// turns that off (tunnel_dashboard.go).
	tunnelDomain string
	// openGateProbe overrides how the /open gate asks whether a spoke is
	// serving (#20912). Nil means probeSpokeServing; tests set a stub so no
	// handler test reaches the network.
	openGateProbe func(ctx context.Context, base string) int

	// webhookNoSecretOnce limits the missing-webhook-secret warning to once per process (#13666).
	webhookNoSecretOnce sync.Once
	selfExperimentFlags sync.Map // hive ID -> nous.SelfFlagAssignment; restart fails closed
	mux                 *http.ServeMux
	mailReply           *mailReplier // nil unless the reply DKIM key is configured (#18746)
	ask                 *hubAsk      // nil unless Ask AI help is enabled and configured (#19180)
	registry            Registry
	mu                  sync.RWMutex
	logger              *slog.Logger
	hostedPodMu         sync.RWMutex
	hostedPodIncidents  map[string]hostedPodIncident
	hostedPodNotified   map[string]time.Time
	activity            activityStore       // per-hive activity digests, memory only (#15951); leaf lock
	hubMCPTokens        hubMCPTokenStore    // scoped read-only hub MCP tokens, hashed on disk (#23448); leaf lock
	hubMCPConfirms      hubMCPConfirmStore  // hub MCP write confirmations this hub issued, memory only (#23472); leaf lock
	publicActivity      publicActivityCache // short-TTL anonymous activity body (#16111)
	saveCh              chan struct{}
	// provisionState* are the in-memory half of the provisioning recovery
	// markers (provision_recovery.go). The hive record is the durable source of
	// truth (provision_attempt_at / provision_requeues); these maps only stop
	// this process from re-requeuing a job it has already queued or attempted
	// while the record write or the worker pickup is still in flight.
	provisionStateMu     sync.Mutex
	provisionAttempts    map[string]time.Time
	provisionRequeued    map[string]time.Time
	githubActivityFeed   *GitHubActivityFeed
	githubActivityMu     sync.Mutex
	githubActivityCtx    context.Context
	githubActivityCancel context.CancelFunc
	configPath           string
	envGitHubToken       string
	discordRequests      discordRequestNotificationState
	// saveLoopStop / saveLoopDone make the debounced saveLoop goroutine
	// joinable (#4774). A hub built by NewHubServer used to leak its saveLoop
	// forever: in tests, the loop could wake up to registrySaveDelay after the
	// test returned and recreate registry files inside a t.TempDir the test
	// framework was already removing — "TempDir RemoveAll cleanup: directory
	// not empty" flakes. StopSaveLoop closes saveLoopStop and blocks on
	// saveLoopDone, so a test that stops the server KNOWS no further registry
	// write can happen. Both are nil on bare &HubServer{} test literals, which
	// never start the loop; StopSaveLoop is a no-op for them.
	saveLoopStop     chan struct{}
	saveLoopDone     chan struct{}
	saveLoopStopOnce sync.Once

	// probeMu guards the readiness state below (probes.go, #26022): the
	// shutdown flag Shutdown sets, and the registry-save health the save
	// loop records. A leaf lock — never taken while holding s.mu.
	probeMu          sync.RWMutex
	hubShuttingDown  bool
	saveLoopTickedAt time.Time
	lastSaveOKAt     time.Time
	lastSaveErrClass string

	// authProviders is the enabled human-login provider set (GitHub OAuth plus any
	// configured OIDC providers — Google/IBMid/Red Hat/Microsoft/custom). Built
	// once in registerOAuth from the environment; nil until then. The login picker
	// and the OIDC callback read it. It governs ONLY human dashboard login/access —
	// never the GitHub App token or agent logins.
	authProviders *auth.Registry
	// registryPath is this server's on-disk registry file, captured from the
	// package-level default at construction and immutable afterwards. It is a
	// per-instance field (not a use-time read of the global) so the saveLoop
	// goroutine — which outlives test servers, since nothing closes saveCh —
	// only ever sees its own path and cannot race a test redirecting the
	// global for the next server (the TestLoadRegistry -race failure).
	registryPath    string
	hubGitHash      string
	hubGitBranch    string
	sharedAgentPool *sharedAgentPool
	hubSecret       string
	// selfService holds owner-registered (byo-) hives and the hashes of their
	// random heartbeat keys (#18060). Nil on bare test literals; every method
	// is nil-safe and answers "nothing registered".
	selfService *selfServiceStore
	// selfServiceOwnership is the GitHub repo-admin check the registration API
	// runs with the user's own token (selfservice_api.go). Nil means the
	// production api.github.com checker; tests inject an httptest stub.
	selfServiceOwnership *selfServiceOwnershipChecker
	myHivesCacheMu       sync.Mutex
	myHivesCache         map[string]myHivesSnapshot
	// keyGenerations is the ordered set of master generations this hub accepts
	// (hub_generations.go). Until a rotation happens it holds exactly ONE
	// generation whose secret IS hubSecret, so every derived key is
	// byte-identical to the single-master behavior and dual acceptance
	// degenerates to single acceptance.
	//
	// GUARDED BY keyGenerationsMu. The admin rotate endpoint replaces this
	// pointer while heartbeat and cookie verifiers are concurrently reading it,
	// so every read goes through currentGenerations() rather than touching the
	// field, and every write holds keyGenerationsMu for the duration of its
	// evaluate-persist-install sequence. The field itself is only ever REPLACED,
	// never mutated in place — generationSet.rotate is pure and returns a new
	// set — so a reader that grabbed the old pointer keeps a consistent,
	// immutable snapshot and simply verifies against the pre-rotation set for
	// the remainder of its request. That is correct, not a race: the outgoing
	// generation is still acceptable.
	keyGenerationsMu sync.RWMutex
	keyGenerations   *generationSet
	// lastKeyRotation is when the current generation was minted, used ONLY by
	// the double-rotation cooldown (evaluateRotation). It is never consulted to
	// decide whether a key is acceptable — VerifyUntil alone does that.
	lastKeyRotation time.Time
	// lastHubUpgradeTrigger debounces the hub self-upgrade rollout restart so the
	// every-cycle check doesn't re-restart while a rollout is still in flight
	// (see the auto-upgrade block in the SHA-poll loop). For hubUpgradeDebounce
	// after a trigger, auto or admin, the hub reports "upgrading" rather than
	// "queued". hubUpgradeTarget is the SHA being rolled to.
	lastHubUpgradeTrigger time.Time
	// shaPollerStartedAt starts the automatic-rollout cooldown (hubUpgradeCooldown).
	shaPollerStartedAt time.Time
	hubUpgradeTarget   string
	// hubUpgradeFault holds a human-readable reason the last self-upgrade did
	// not land: a refused (malformed) image tag, or a rollout that never became
	// Ready. Empty means healthy. It exists so a stuck upgrade is visible in the
	// dashboard instead of only in `kubectl describe` — the `target1` incident
	// left the hub serving stale code for ~20 minutes with nothing surfaced.
	hubUpgradeFault string
	hubUpgradeMu    sync.Mutex // guards lastHubUpgradeTrigger + hubUpgradeTarget + hubUpgradeFault + hubWatcherRunning
	// hubWatcherRunning is true while a watchHubRollout goroutine is alive.
	hubWatcherRunning bool
	// Admin upgrade kill switch (upgrade_pause.go). Lazily loaded from its
	// durable JSON file on first use so the state survives the hub's own
	// frequent auto-rolls; guarded by its own mutex because it is consulted on
	// every heartbeat and every upgrade-poll cycle, never under s.mu.
	upgradePause         UpgradePauseState
	upgradePauseLoaded   bool
	upgradePauseMu       sync.Mutex // guards upgradePause + upgradePauseLoaded
	upgradePauseObserver func(UpgradePauseEvent)
	httpServer           *http.Server
	hostedPodWorkersDone <-chan struct{}
	httpMu               sync.Mutex // guards httpServer and hostedPodWorkersDone
	clusters             map[string]ClusterConfig

	// vanityHostServable overrides how the retroactive vanity-URL repair makes a
	// vanity host servable (see makeVanityHostServable). nil in production, where
	// the real addVanityHostToIngress runs; set by tests, which have no cluster to
	// kubectl to.
	vanityHostServable func(hiveID, vanityHost string, cluster *ClusterConfig) error
	// vanityRepairInFlight tracks hive IDs whose retroactive vanity-URL repair
	// is currently running in the background (kickVanityURLRepairAsync), so the
	// heartbeat path starts at most one per hive. On an unreachable cluster a
	// single repair attempt spends minutes in kubectl dial timeouts while beats
	// keep arriving every ~2 min; without this guard the attempts pile up
	// goroutines all hanging against the same dead cluster.
	vanityRepairInFlight sync.Map // hive ID → struct{}
	// vanityMintTimes are the timestamps of vanity-host MINTS performed by the
	// retroactive repair path within the current vanityMintWindow — the
	// fleet-wide budget guarding the registered domain's shared ACME quota
	// (#5923: an unbounded re-mint storm exhausted Let's Encrypt's
	// 50-certs/168h cap in about an hour). Persisted to the SaaS data directory
	// so a hub restart cannot forget the registered domain's still-live 168h
	// ACME debt and reopen the storm. Guarded by vanityMintMu, never s.mu.
	vanityMintTimes        []time.Time
	vanityMintLedgerLoaded bool
	vanityMintMu           sync.Mutex
	// claimWorkInFlight tracks hive IDs whose claim-time cluster work
	// (namespace identity stamp + vanity mint) is currently running in the
	// background (kickClaimClusterWorkAsync), so assign/approve start at most
	// one work-set per hive. Same rationale as vanityRepairInFlight above: a
	// single attempt against an unreachable cluster spends minutes in kubectl
	// dial timeouts, and stacking attempts piles up goroutines for no benefit.
	claimWorkInFlight sync.Map                         // hive ID → struct{}
	heartbeatHealth   map[string]*HeartbeatHealthEntry // cluster ID → latest health from spoke heartbeat
	heartbeatHealthMu sync.RWMutex

	// liveHiveUsers maps a GitHub username → the last time any hive reported it as
	// having a live dashboard session. It powers the "logged into their hive right
	// now" avatar treatment (a green dashed border). In-memory only and rebuilt
	// from heartbeats — a hub restart simply re-learns it within a beat or two.
	// Freshness-gated on read (liveHiveUsernames), so a user whose hive stopped
	// beating drops out on its own rather than staying "live" forever.
	liveHiveUsers   map[string]time.Time
	liveHiveUsersMu sync.RWMutex
	// engagedHiveUsers is the same shape as liveHiveUsers but for ENGAGED
	// presence: username → last time any hive reported the user's browser as
	// focused with recent input (heartbeat EngagedSessionUsers). The gap
	// between the two sets is exactly the idle-open-tab crowd. Guarded by
	// liveHiveUsersMu (always touched on the same paths), freshness-gated on
	// read like liveHiveUsers. Old spokes never report engaged users, so this
	// map simply stays empty for them — optional data, never an error.
	engagedHiveUsers map[string]time.Time

	// topRepoRefreshInFlight de-duplicates asynchronous provider-profile refreshes
	// kicked by the login path. The cached fields live on
	// SaaSUser records; this map is only a per-process rate-limit guard.
	topRepoRefreshInFlight sync.Map // canonical user id → struct{}
	topRepoRefreshEnabled  bool
	// colonyAffiliation holds the hivecommons/colony providers the refresh
	// asks for Affiliation (affiliation_colony.go). Nil skips colony.
	colonyAffiliation *colonyAffiliator
	// lfxInsights holds the LFX Insights client the refresh uses
	// (affiliation_lfx.go). Off unless HIVE_HUB_LFX_INSIGHTS_ENABLED.
	lfxInsights *lfxAffiliator

	// usageHistory is the sampled fleet-total token trend, appended on
	// heartbeat at usageSnapshotInterval and bounded to
	// usageSnapshotMaxPoints (see usage.go). Guarded by usageMu rather than
	// s.mu: the heartbeat path already holds s.mu when it samples, and
	// re-locking a held non-reentrant mutex would deadlock the hub.
	usageHistory []UsageSnapshot
	usageMu      sync.RWMutex

	// heartbeatUpgrade tracks hives that should be upgraded via heartbeat
	// UpgradeTo because kubectl rollout restart failed (cluster unreachable).
	// Key: hive ID, value: target SHA.  Cleared when the spoke reports the
	// target SHA, proving the upgrade completed.
	heartbeatUpgrade map[string]string
	// heartbeatFallbackDirectPatch records direct Deployment patches attempted
	// after a hub-managed heartbeat fallback stayed armed too long. It is
	// in-memory throttle state only: a hub restart may try once more, which is
	// acceptable for an idempotent set-image repair.
	heartbeatFallbackDirectPatch map[string]heartbeatFallbackDirectPatchRecord

	// uncollectibleUpgradeNoted de-duplicates the timeline entry written when
	// the hub declines to arm an upgrade a hive cannot collect. Key: hive ID,
	// value: the target the refusal was last reported for, so a genuinely new
	// upgrade opportunity is reported again while the same refusal is not
	// repeated every 2-minute poll. See pullonly_upgrade.go.
	//
	// PER-SERVER, not a package global: two hubs in one process would otherwise
	// share and clobber this, letting one server's arming suppress a refusal the
	// other should have reported. Guarded by its own mutex rather than s.mu
	// because noteUncollectibleUpgrade is called from paths that do not hold
	// s.mu and goes on to call recordTimeline.
	uncollectibleUpgradeMu    sync.Mutex
	uncollectibleUpgradeNoted map[string]string

	// clusterUnreachableUntil suppresses kubectl against clusters the hub has
	// just proven it cannot route to (firewalled GPU clusters like the heartbeat-only cluster).
	// Without this, triggerAutoUpgrades() paid a full dial timeout PER HIVE PER
	// CYCLE — 15 heartbeat-only-cluster hives serialized into ~30 minutes of blocking, which
	// starved the hub's own auto-upgrade check at the end of the same loop and
	// left the hub pinned to an old SHA indefinitely. Key: cluster ID, value:
	// the time after which kubectl may be retried.
	clusterUnreachableUntil map[string]time.Time
	clusterUnreachableMu    sync.Mutex
	// lastNetAdminReconcile throttles the NET_ADMIN securityContext-drift
	// reconcile (netadmin_reconcile.go). The SHA poller ticks every 2 min, but
	// the drift is static remediation, not a hot path, so we run the sweep at
	// most once per netAdminReconcileInterval. Guarded by clusterUnreachableMu
	// (both are poller-loop-only state; no need for a separate mutex).
	lastNetAdminReconcile time.Time

	// Guarded by clusterUnreachableMu; repairs legacy tenant ClusterRoles.
	lastNodeHealthRBACReconcile time.Time
	// lastPerHiveEnvReconcile throttles the per-hive security env reconcile
	// (perhive_env_reconcile.go), which ensures HIVE_HEARTBEAT_KEY /
	// HIVE_TERMINAL_KEY / HIVE_SESSION_KEY / HIVE_SSO_PUBLIC_KEY /
	// HIVE_SESSION_PUBLIC_KEY are present and correct on every hosted spoke.
	// Same rationale and same guarding mutex as lastNetAdminReconcile above:
	// both are poller-loop-only state.
	lastPerHiveEnvReconcile time.Time
	// lastHostAliasesReconcile throttles the per-cluster host_aliases
	// reconcile (cluster_host_aliases.go). Same mutex, same rationale.
	lastHostAliasesReconcile time.Time
	// lastStartupProbeReconcile throttles the template startupProbe / init
	// image reconcile (startup_probe_reconcile.go). Same mutex, same rationale.
	lastStartupProbeReconcile time.Time
	// lastContributeIngressReconcile throttles the hive-contribute Ingress
	// auth-url reconcile (contribute_ingress_reconcile.go), which puts the
	// #7457 annotations onto spokes provisioned before that fix (#7517).
	// Same rationale and same guarding mutex as the two above.
	lastContributeIngressReconcile time.Time
	// lastOrphanedPodReap throttles the orphaned Terminating-pod reaper
	// (orphaned_pod_reaper.go), which force-deletes hive-namespace pods left
	// behind when a node disappears without draining (#5328). Same rationale
	// and same guarding mutex as the two above: poller-loop-only state.
	lastOrphanedPodReap time.Time
	// lastGenerationRetire throttles the expired-master-generation retirement
	// sweep (hub_generations_retire.go). Same rationale and same guarding mutex
	// as the two above: poller-loop-only state.
	//
	// NOTE this throttles CLEANUP AND ALERTING ONLY. A generation stops being
	// ACCEPTED at its VerifyUntil via acceptableGenerations, on the wall clock,
	// whether or not this sweep ever runs — so a missed tick delays rewriting
	// hub-generations.json, never extends the acceptance window.
	lastGenerationRetire time.Time
	// lastAccessExpirySweep throttles the expired-access persistence sweep
	// (access_expiry.go). Same rationale and same guarding mutex as the sweeps
	// above: poller-loop-only state.
	//
	// NOTE this throttles PERSISTENCE AND THE TIMELINE EVENT ONLY. An expired
	// grant stops being honored at read time via loadSaaSUser's prune, on the
	// wall clock, whether or not this sweep ever runs.
	lastAccessExpirySweep time.Time
	// lastOrphanedUpgradeSweep throttles the orphaned-upgrade latch sweep
	// (stale_upgrade.go). Same rationale and same guarding mutex as the sweeps
	// above: poller-loop-only state.
	lastOrphanedUpgradeSweep time.Time
	// lastStuckAssignmentSweep throttles the stuck-assignment reset sweep
	// (saas_reset_assignment.go). Same rationale and same guarding mutex as the
	// sweeps above: poller-loop-only state.
	lastStuckAssignmentSweep time.Time
	// lastPoolReplenish throttles the watermark pool replenisher
	// (pool_replenisher.go); poolReplenishHold suspends a cluster's
	// replenishing until the recorded time after a failed seed. Same
	// poller-loop-only guarding mutex as the sweeps above.
	lastPoolReplenish time.Time
	poolReplenishHold map[string]time.Time
	// perHiveEnvSeen is the Deployment-SOURCED convergence view backing
	// PerHiveEnvSnapshot: hive ID → what the hub last actually read off that
	// hive's Deployment. Deliberately NOT derived from heartbeat recency (see
	// the long note on PerHiveEnvSnapshot) so a paused spoke cannot drop out of
	// the denominator and make the fleet read converged while it is not.
	perHiveEnvSeen map[string]perHiveEnvObservation
	// perHiveEnvConsidered / perHiveEnvSkippedByStatus record the LAST sweep's
	// hive-selection split: how many hives the status filter admitted versus
	// rejected. Published on the readiness surface so "the sweep is selecting
	// nobody" is visible rather than silent — the failure this lane shipped
	// with, where every downstream counter sat at zero and read exactly like a
	// converged fleet. Guarded by perHiveEnvMu with perHiveEnvSeen.
	perHiveEnvConsidered      int
	perHiveEnvSkippedByStatus int
	// perHiveEnvUnreachable / perHiveEnvUnreachableClusters record the LAST
	// sweep's hives that were admitted by status but could not be READ at all —
	// push-reported cluster, no registry entry, or inside the unreachable-cluster
	// breaker window. Without these the sweep's skip paths left no trace, so an
	// unreachable spoke was indistinguishable from one that does not exist and
	// the surface reported a partially-observed fleet as converged. Guarded by
	// perHiveEnvMu with perHiveEnvSeen.
	perHiveEnvUnreachable         int
	perHiveEnvUnreachableClusters []string
	perHiveEnvMu                  sync.RWMutex
	// reporterSeen tracks which spoke instance (payload.Reporter, the pod
	// name) last reported as each hive, to catch two instances alternating
	// under one hive_id. Guarded by reporterMu, not s.mu — it is touched on
	// every beat and must never contend with the registry lock.
	reporterSeen map[string]*reporterFlipState
	reporterMu   sync.Mutex
	// statusFlipSeen tracks each hive's reported App-auth state to catch
	// oscillation (status_flip.go). Same shape as reporterSeen, separate
	// mutex for the same reason: touched on every beat.
	statusFlipSeen map[string]*reporterFlipState
	statusFlipMu   sync.Mutex
	// versionAbsentSeen tracks each hive's run of consecutive heartbeats that
	// carried no git_hash (version_absent.go), which is what makes a hive
	// invisible to the upgrade comparison. Same shape and same separate-mutex
	// reason as statusFlipSeen: touched on every beat.
	versionAbsentSeen map[string]*versionAbsentState
	versionAbsentMu   sync.Mutex
	// appKeyDelivery tracks, per hive, consecutive GitHub App key deliveries
	// that the spoke never reflected, so a broken reporter cannot pull key
	// material onto the wire every beat forever (app_key_backoff.go, #2496).
	// Own mutex for the reporterSeen reason: touched on every beat.
	appKeyDelivery   map[string]*appKeyDeliveryState
	appKeyDeliveryMu sync.Mutex
	// heartbeatSwitchTag tracks hives that should switch their deployment
	// image to a specific tag (branch switch) via heartbeat, for clusters
	// the hub can't reach over kubectl. Cleared once the spoke reports it.
	heartbeatSwitchTag map[string]string
	// heartbeatSwitchSent records when each hive was last handed its
	// heartbeatSwitchTag on the wire, keyed by hive ID, so the same tag is
	// re-sent no more often than switchResendInterval. The OLD pod keeps
	// heartbeating the old tag while the new pod initializes, and a spoke
	// that re-patches on every beat kills that pod mid-init each time (the
	// a-ks-wec2 n0sv loop: 18 ReplicaSets in 8 minutes, none Ready). A
	// different tag, or a cleared switch, resets the clock.
	heartbeatSwitchSent map[string]switchSend
	// heartbeatChannelPinSent records, per hive, the target last sent as
	// UpgradeTo to a release-channel follower. A current spoke pins its
	// Deployment to the target's per-SHA tag on every instructed upgrade,
	// whether or not the channel lags (#26212); the tracked-channel re-arm
	// leaves that pin alone instead of rolling the pod a second time just to
	// restore the channel tag, and the next upgrade patches SHA to SHA rather
	// than returning to the channel. In memory only: after a hub restart the
	// re-arm moves a settled follower back onto its channel tag once.
	heartbeatChannelPinSent map[string]string

	// pendingWebhooks stores GitHub App installation webhooks that arrived
	// before the matching spoke heartbeat.  Key: lowercase org name.
	pendingWebhooks   map[string]*pendingWebhookEntry
	pendingWebhooksMu sync.Mutex

	// installationGrants records the permissions each GitHub App installation
	// has actually granted, as reported by verified installation webhooks
	// (#22482). Key: installation ID. In memory only, like pendingWebhooks:
	// GitHub re-reports the grant on the next installation event.
	installationGrants   map[int64]*installationGrant
	installationGrantsMu sync.Mutex

	// pendingGitHubAppConfigs stores GitHub App config to deliver to spokes
	// via heartbeat response (bypasses OAuth proxies). Key: hive ID.
	pendingGitHubAppConfigs   map[string]*HeartbeatGitHubAppConfig
	pendingGitHubAppConfigsMu sync.Mutex

	// hubBanners stores admin-sent banners to deliver to spokes via
	// heartbeat response. Key: hive ID → banner entry.
	hubBanners   map[string]*HubBannerEntry
	hubBannersMu sync.RWMutex

	// spokeProxyAuthCache memoizes each hive's dashboard token (the shared
	// secret the spoke holds as DASHBOARD_AUTH_TOKEN) so the auth-check
	// subrequest — which fires on EVERY hub-proxied request — does not pay a
	// kubectl exec per call. Key: hive ID → cached token + expiry. Guarded by
	// spokeProxyAuthMu. See handleSaaSAuthCheck / spokeProxyAuthToken.
	spokeProxyAuthCache map[string]spokeProxyAuthEntry
	spokeProxyAuthMu    sync.Mutex
	// spokeProxyAuthUnresolvedLogged throttles the auth-check's "token could
	// not be resolved" warning to once per hive per spokeProxyAuthCacheTTL.
	// Guarded by spokeProxyAuthMu.
	spokeProxyAuthUnresolvedLogged map[string]time.Time

	// authRolloutSeen records, per hive, which credential FORMAT that spoke last
	// authenticated with — the readiness signal for #3234.
	//
	// N1 and N2 shipped verify-both/mint-new compatibility lanes so the fleet
	// could roll without a flag day. Those lanes ARE the vulnerabilities they
	// replaced (a fleet-wide bearer does not bind identity; a symmetric session
	// key that verifies can also mint), so they must be deleted — but deleting
	// them before every spoke has re-provisioned 401s the whole fleet.
	//
	// Without this, "has the fleet rolled?" is unanswerable except by inspecting
	// every Deployment by hand. Key: hive ID → last-seen auth path. Guarded by
	// authRolloutMu.
	authRolloutSeen map[string]authRolloutEntry
	authRolloutMu   sync.RWMutex

	// pendingGateways stores OpenRouter gateways funded via the hub's
	// scan-to-fund flow, to deliver to firewalled/heartbeat-only spokes via the
	// heartbeat response. Key: hive ID → gateway (carries the secret key VALUE,
	// so it is drained on delivery, never re-sent). In-memory only — an
	// undelivered fund is retried by the sponsor, not persisted across restarts.
	pendingGateways   map[string]*HeartbeatGatewayConfig
	pendingGatewaysMu sync.Mutex

	// openRouterState holds in-progress hub-side OpenRouter PKCE flows
	// (single-use state → verifier/hive/model). Lazily initialized.
	openRouterStateOnce  sync.Once
	openRouterStateStore *openrouter.StateStore

	// timeline is the append-only per-hive activity event store. It records
	// state TRANSITIONS observed on the heartbeat (version, health, upgrade,
	// restart, …) plus human-initiated actions, so "why is hive X stuck?" is
	// answerable from the hub instead of `kubectl logs`. It carries its own
	// leaf mutex and is never guarded by s.mu. See timeline.go.
	timeline *timelineStore

	// upgradeHistory is the per-hive record of upgrade attempts and held
	// windows with their outcomes (#14856). Leaf mutex; see upgrade_history.go.
	upgradeHistory *upgradeHistoryStore

	// Serializes upgrade reconciliation, manual starts and schedule changes
	// so a fire date is read and consumed only once. Acquired before mu.
	upgradeScheduleMu sync.Mutex

	// upgradeInterrupts holds "Upgrade now (interrupt turns)" requests until
	// the spoke collects them on its heartbeat (#14950). Leaf mutex.
	upgradeInterrupts *upgradeInterrupts

	// journey holds per-hive user-journey nudge state: which banner each owner
	// was last sent and when, plus admin snoozes. Persisted to the PVC.
	journey *journeyStore

	// alerts holds the fleet-alert observation memory (restart history,
	// per-condition first-seen timestamps, admin acknowledgements). It carries
	// its own leaf mutex and is never touched while s.mu is held — see
	// alerts.go.
	alerts *alertState

	// revokedSessions holds session IDs invalidated before their signed expiry
	// (audit F10 — logout used to only delete the browser's copy). Persisted to
	// the PVC because the hub restarts often and an in-memory-only set would
	// un-revoke everything on the next roll. Carries its own leaf mutex and is
	// never touched while s.mu is held — see hub_session_revocation.go.
	revokedSessions *revokedSessions

	// revokedSave* coalesce the revocation set's disk writes (audit F15) without
	// giving up durability: concurrent revocations collapse into one full-file
	// rewrite instead of one each, but every revocation is still on disk before
	// its call returns — a deferred-only flush would un-revoke sessions across a
	// hub roll, which is the F10 bug. Leaf mutex like the store's own, never
	// touched while s.mu is held — see flushRevokedSessions.
	revokedSaveMu    sync.Mutex
	revokedSaveDirty bool

	// urlHealth remembers how many consecutive times each hive's PUBLIC
	// dashboard URL failed to serve, so a transient blip can be told apart from
	// a link that has been dead for hours. Populated by the auth-audit loop,
	// which already probes those URLs, plus the /contribute portal URL of
	// landing-listed hives that are not hub-fronted (#23490). Carries its own leaf mutex and is never
	// touched while s.mu is held — see url_reachability.go.
	urlHealth *urlHealthState

	// githubInstallationAccount resolves a GitHub App installation ID to its
	// owning account login. Nil means use the fleet App key. Tests replace it
	// with a fake API.
	githubInstallationAccount func(context.Context, int64) (string, error)

	// permissionsManifest is the hub-published desired-permissions manifest
	// (#22483, permissions_manifest.go). Zero value: none loaded.
	permissionsManifest permissionsManifestState

	// permissionReports queues installations below the manifest for the
	// deduped fleet report (#22485, permissions_fleet_report.go).
	permissionReports permissionReportState

	// reachReporter / reachPRSource / reachAncestry are the three injected
	// dependencies of the read-only /api/reach endpoint (#3994, phase 2b of
	// #3973). The reporter defaults to reach.StubReachReporter until phase
	// 2a's heartbeat-fed store lands (its wiring is a one-line
	// SetReachReporter call); the PR source is wired from runHub when GitHub
	// credentials exist and the handler answers 503 while it is nil; the
	// ancestry resolver defaults to the compare-API adapter over the same
	// cache commit_order.go uses. Set before Start, read-only afterwards —
	// see reach_api.go.
	reachReporter reach.ReachReporter
	reachPRSource reach.PRSource
	reachAncestry reach.Ancestry

	// reachHistory is the fleet-level error-rate retention (#3995, phase 2c):
	// hourly per-component activity buckets folded in on heartbeat receive,
	// persisted to reachHistoryPath, read by /api/reach for before/after
	// deltas. nil on bare test servers; every touch point is nil-safe.
	reachHistory *reachHistoryStore

	// dibsPublic caches "is this repo public on github.com?" verdicts for the
	// dibs repo feed (#4233, dibs_public_check.go). Created lazily by
	// dibsChecker on the first /api/saas/dibs/repos request; tests pre-set the
	// field to point at a fake GitHub API before that first call.
	dibsPublicOnce sync.Once
	dibsPublic     *dibsPublicChecker

	// Workflow marketplace catalogue (#17620 phase 7, marketplace*.go).
	// Created lazily by marketplace(); tests pre-set the store/refresher.
	marketplaceOnce      sync.Once
	marketplaceStore     *marketplaceStore
	marketplaceRefresher *marketplaceRefresher

	// Skin marketplace catalogue (RFC #22969, skinmarket*.go). Created
	// lazily by skinMarketplace(); tests pre-set the store.
	skinMarketplaceOnce  sync.Once
	skinMarketplaceStore *skinStore
}

// HubBannerEntry stores an admin banner targeted at a specific hive.
type HubBannerEntry struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Color   string `json:"color"`
	SentAt  string `json:"sent_at"`
}

// saveHubBanners persists the in-memory banner map to the PVC so banners survive
// hub restarts and upgrades. Caller must NOT hold hubBannersMu — this takes an
// RLock itself. Writes atomically (tmp + rename) so a crash mid-write never
// leaves a half-written file. A persistence failure is logged, not fatal: a lost
// banner is a soft failure, and the admin can resend.
func (s *HubServer) saveHubBanners() {
	s.hubBannersMu.RLock()
	snapshot := make(map[string]*HubBannerEntry, len(s.hubBanners))
	for id, entry := range s.hubBanners {
		snapshot[id] = entry
	}
	s.hubBannersMu.RUnlock()

	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		s.logger.Error("failed to marshal hub banners for persistence", "error", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(hubBannersPath), 0o755); err != nil {
		s.logger.Error("failed to create hub banners dir", "error", err)
		return
	}
	tmpPath := hubBannersPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		s.logger.Error("failed to write hub banners tmp file", "error", err)
		return
	}
	if err := os.Rename(tmpPath, hubBannersPath); err != nil {
		s.logger.Error("failed to rename hub banners file", "error", err)
	}
}

// loadHubBanners reads persisted banners from the PVC into the in-memory map on
// startup. Entries older than hubBannerMaxAge (by SentAt) are dropped so stale
// banners do not resurrect long after they were relevant; if any are dropped the
// pruned set is written back. A missing file is normal (no banners yet).
func (s *HubServer) loadHubBanners() {
	data, err := os.ReadFile(hubBannersPath)
	if err != nil {
		if !os.IsNotExist(err) {
			s.logger.Error("failed to read persisted hub banners", "error", err)
		}
		return
	}
	var stored map[string]*HubBannerEntry
	if err := json.Unmarshal(data, &stored); err != nil {
		s.logger.Error("failed to parse persisted hub banners", "error", err)
		return
	}

	pruned := false
	s.hubBannersMu.Lock()
	for id, entry := range stored {
		if entry == nil {
			pruned = true
			continue
		}
		if sent, perr := time.Parse(time.RFC3339, entry.SentAt); perr == nil {
			if time.Since(sent) > hubBannerMaxAge {
				pruned = true
				continue // drop stale banner
			}
		}
		s.hubBanners[id] = entry
	}
	loaded := len(s.hubBanners)
	s.hubBannersMu.Unlock()

	if loaded > 0 {
		s.logger.Info("loaded persisted hub banners", "count", loaded)
	}
	if pruned {
		// Rewrite the file without the dropped/stale entries.
		s.saveHubBanners()
	}
}

func NewHubServer(port int, logger *slog.Logger, gitHash, gitBranch string) *HubServer {
	if gitBranch == "" || gitBranch == "unknown" {
		// Build info missing: assume the stable release line rather than a
		// retired one (#8061). stableReleaseLine needs the poller caches,
		// which do not exist yet at construction, so this is the cold fallback.
		gitBranch = fallbackReleaseLine
	}
	secret := os.Getenv("HIVE_HUB_SECRET")
	if secret == "" {
		if data, err := os.ReadFile(hubSecretPath); err == nil {
			secret = strings.TrimSpace(string(data))
		}
	}
	if secret == "" {
		const secretLen = 32
		b := make([]byte, secretLen)
		cryptoRand.Read(b)
		secret = fmt.Sprintf("%x", b)
		// Best-effort: a failed mkdir surfaces via the WriteFile error below.
		_ = os.MkdirAll(filepath.Dir(hubSecretPath), 0o755)
		if err := os.WriteFile(hubSecretPath, []byte(secret), 0o600); err != nil {
			logger.Error("failed to write hub secret", "error", err)
		}
		logger.Info("generated hub secret", "path", hubSecretPath)
	}
	s := &HubServer{
		mux:             http.NewServeMux(),
		logger:          logger,
		saveCh:          make(chan struct{}, 1),
		saveLoopStop:    make(chan struct{}),
		saveLoopDone:    make(chan struct{}),
		registryPath:    registryPath,
		selfService:     newSelfServiceStore(selfServiceStorePath),
		hubGitHash:      gitHash,
		hubGitBranch:    gitBranch,
		sharedAgentPool: newSharedAgentPool(),
		hubSecret:       secret,
		// Provisional single generation holding the existing master. Replaced
		// immediately below by loadGenerations, which reads any persisted
		// rotation off the PVC. It is set here too so the field is never nil
		// between struct construction and that load.
		keyGenerations:               legacyGenerationSet(secret),
		clusters:                     loadClusters(logger),
		heartbeatHealth:              make(map[string]*HeartbeatHealthEntry),
		poolReplenishHold:            make(map[string]time.Time),
		heartbeatUpgrade:             make(map[string]string),
		heartbeatFallbackDirectPatch: make(map[string]heartbeatFallbackDirectPatchRecord),
		heartbeatSwitchTag:           make(map[string]string),
		heartbeatSwitchSent:          make(map[string]switchSend),
		clusterUnreachableUntil:      make(map[string]time.Time),
		pendingWebhooks:              make(map[string]*pendingWebhookEntry),
		installationGrants:           make(map[int64]*installationGrant),
		pendingGitHubAppConfigs:      make(map[string]*HeartbeatGitHubAppConfig),
		pendingGateways:              make(map[string]*HeartbeatGatewayConfig),
		hubBanners:                   make(map[string]*HubBannerEntry),
		spokeProxyAuthCache:          make(map[string]spokeProxyAuthEntry),
		topRepoRefreshEnabled:        true,
		colonyAffiliation:            newColonyAffiliator(),
		lfxInsights:                  newLFXAffiliator(),
		authRolloutSeen:              make(map[string]authRolloutEntry),
		timeline:                     newTimelineStore(),
		upgradeHistory:               newUpgradeHistoryStore(),
		upgradeInterrupts:            newUpgradeInterrupts(),
		journey:                      newJourneyStore(),
		alerts:                       newAlertState(),
		revokedSessions:              newRevokedSessions(),
		urlHealth:                    newURLHealthState(),
		// /api/reach dependencies (#3994): the stub reporter answers an
		// empty fleet until phase 2a's store is wired via SetReachReporter;
		// the ancestry backend defaults to the compare-API adapter over
		// commit_order.go's cache (no repo clone ships in the hub image).
		reachReporter: &reach.StubReachReporter{},
		reachAncestry: newReachAncestry(logger),
		// Fleet error-rate history (#3995, phase 2c): loads its persisted
		// ring from disk here, before the first heartbeat can append.
		reachHistory: newReachHistoryStore(reachHistoryPath, logger),
	}

	// Restore any persisted rotation BEFORE anything mints or verifies. A hub
	// that came back on generation 1 after a rotation would reject every
	// artifact minted since it and quietly re-mint on the old key — strictly
	// worse than never having rotated.
	//
	// AUDIT 8 / F20. Three outcomes, and the third is the fix. An ABSENT file
	// means no rotation has ever been persisted, so the provisional legacy set
	// assigned above is already correct and generation 1 really is current. An
	// UNTRUSTED file — unreadable after retries, unparseable, or carrying no
	// minting generation — means a rotation MAY have been recorded and the hub
	// cannot tell which generation is current. In that case it must not keep
	// the provisional legacy set either: that set is the SUPERSEDED master, and
	// installing it is the silent un-rotation this finding is about.
	// AUDIT 8 / F19. Each arm below ALSO installs the set into the package-level
	// pointer the spoke-bound derivation path reads (setLiveGenerations). Before
	// this, provisionGenerationSet() ignored everything decided here and
	// unconditionally rebuilt generation 1 from the raw hub-secret.key, so the
	// hub minted on one set and provisioned the fleet from another. The two must
	// come from the same load or a rotation never reaches a spoke.
	switch gs, rotatedAt, outcome := loadGenerations(secret, logger); outcome {
	case generationsLoaded:
		s.keyGenerations = gs
		// Restore the rotation timestamp too, or the cooldown would reset on
		// every hub roll and stop guarding anything.
		s.lastKeyRotation = rotatedAt
		installLiveGenerations(gs, secret)
	case generationsNeverRotated:
		// Legitimate fallback: keep the provisional legacy set built from
		// hub-secret.key. This is the state of every hub in the fleet today.
		if gs != nil {
			s.keyGenerations = gs
		}
		// Install it on the derivation side too. On a never-rotated hub this is
		// byte-identical to the pre-F19 legacyGenerationSet(provisionMasterSecret())
		// whenever HIVE_HUB_SECRET and hub-secret.key agree, which is the whole
		// fleet today — so this arm is a no-op in effect, by construction.
		installLiveGenerations(gs, secret)
	case generationsUntrusted:
		// FAIL CLOSED. Drop the provisional legacy set rather than serve on it.
		//
		// WHY THIS SHAPE OF FAIL-CLOSED, and not the two alternatives:
		//
		//   - Not "refuse to start". The hub rolls several times a day and a
		//     crash-loop on a transient PVC fault would take SSO and the
		//     dashboard down fleet-wide — an availability failure strictly
		//     worse than the confidentiality one being fixed, and the hub
		//     cannot re-read the file if it is not running.
		//
		//   - Not "keep the last known in-memory set". At NewHubServer there is
		//     no last known set; the only thing in the field is the provisional
		//     legacy one, which IS the superseded material.
		//
		// So: nil the generation set. Every consumer of it is already
		// fail-closed on nil by contract — currentGeneration returns
		// (zero,false), currentSecret returns "", deriveDomainKey returns "" for
		// an empty master, and acceptableGenerations returns nil (signing falls back to
		// s.hubSecret via mintingSecret, single-master, #20102). Heartbeat verification and
		// session verification both fall through to their documented
		// single-master paths (hub_keys.go:287, hub_session_revocation.go:434),
		// which key off s.hubSecret and are untouched here, so EXISTING SPOKES
		// KEEP AUTHENTICATING while the rotation-dependent lanes are held. That
		// is the deliberate trade: hold what could downgrade, keep what keeps
		// the fleet up.
		//
		// lastKeyRotation is left at its zero value only because nothing has
		// been loaded to set it from — and with keyGenerations nil, rotation is
		// refused outright by rotateMasterSecret, so the cleared cooldown can
		// no longer be used to strand anyone. See generationsUntrusted.
		s.keyGenerations = nil
		// AUDIT 8 / F19 + F20. Latch the untrusted state on the derivation side
		// too, and note this is NOT the same as installing nil there: nil means
		// "no hub in this process" and falls back to the legacy set, which is
		// exactly the re-derivation from superseded material that must not
		// happen here. The explicit flag makes provisionGenerationSet() return
		// nil, so desiredPerHiveEnv's empty-master guard skips every hive and the
		// sweep patches nothing rather than pushing the fleet backwards onto
		// generation 1.
		setLiveGenerations(nil, true)
		logger.Error("hub master generation state is UNTRUSTED — minting and rotation are DISABLED until an operator resolves the generations file; "+
			"existing spokes continue to authenticate on the single-master path",
			"path", hubGenerationsPath)
	}

	s.loadRegistry()
	if err := s.selfService.load(); err != nil {
		// Fail closed: an unreadable store means no self-service hive
		// authenticates until an operator fixes the file.
		logger.Warn("self-service registry not loaded; byo- hives will not authenticate", "path", selfServiceStorePath, "error", err)
	} else if n := len(s.selfService.list()); n > 0 {
		logger.Info("self-service registry loaded", "hives", n)
	}
	logHubGitHubIdentityMode(logger)
	// Rebuild the in-memory upgrade-delivery map from the durable registry
	// BEFORE the server takes its first heartbeat, so a hub restart can never
	// orphan an armed upgrade (#2476).
	s.recoverArmedUpgrades()
	s.loadHubBanners()
	s.timeline.load()
	s.upgradeHistory.load()
	if err := s.journey.load(time.Now()); err != nil {
		// Losing journey state is a soft failure: the worst case is that a few
		// owners get one duplicate nudge. Never block hub startup on it.
		logger.Error("failed to load journey nudge state", "error", err)
	}
	s.loadAlertAcks()
	s.loadAlertState() // after the acks, so an ack's FirstSeen wins over the bookkeeping file (#11826)
	s.loadURLHealth()
	// F10: restore the session revocation set BEFORE the mux starts serving, so
	// a hub that has just rolled never honours a session revoked before it.
	s.loadRevokedSessions()

	handleSharedPoolLeases := func(w http.ResponseWriter, r *http.Request) {
		s.sharedAgentPool.handle(w, r, s)
	}
	s.mux.HandleFunc("POST /api/shared-agent-pool/leases", handleSharedPoolLeases)
	s.mux.HandleFunc("PUT /api/shared-agent-pool/leases", handleSharedPoolLeases)
	s.mux.HandleFunc("DELETE /api/shared-agent-pool/leases", handleSharedPoolLeases)
	s.mux.HandleFunc("POST /api/heartbeat", s.handleHeartbeat)
	// Health and readiness probes (#26022), registered unauthenticated on
	// purpose — like the spoke's public probe paths: a kubelet or load
	// balancer must not depend on OAuth, a hub secret or a tenant Host
	// header. /healthz answers whenever the HTTP server answers (liveness);
	// /readyz gates on the hub's hard dependencies (probes.go). The
	// Deployment's probes point at these routes, and
	// src/deploy/check-hub-manifest.py refuses a manifest whose probes do
	// not.
	s.mux.HandleFunc("GET "+healthzPath, s.handleHealthz)
	s.mux.HandleFunc("GET "+readyzPath, s.handleReadyz)
	// Desired-permissions manifest for hives (#22483): per-hive heartbeat
	// bearer plus X-Hive-ID, like the ask relay.
	s.mux.HandleFunc("GET /api/hub/permissions-manifest", s.handlePermissionsManifest)
	s.mux.HandleFunc("POST /api/task-status", s.handleTaskStatus)
	// NPS feedback forwarded by spokes (#9610): per-hive heartbeat bearer, the
	// same credential as /api/task-status. The only read path is the admin-gated
	// GET registered in registerSaaSRoutes.
	s.mux.HandleFunc("POST "+npsIngestPath, s.handleNPSIngest)
	// Fleet benchmark records from spokes (hivecommons/hive#17694).
	s.mux.HandleFunc("POST "+benchmarksIngestPath, s.handleBenchmarksIngest)
	s.mux.HandleFunc("GET "+benchmarksStatusPath, s.handleBenchmarksStatus)
	s.mux.HandleFunc("POST "+feedbackIngestPath, s.handleFeedbackIngest)
	s.registerTunnelRoutes()
	s.mux.HandleFunc("POST "+selfReportIngestPath, s.handleSelfReportIngest)
	s.mux.HandleFunc("GET "+feedbackIssuesPath, s.handleFeedbackIssues)
	s.mux.HandleFunc("GET /api/registry", s.handleRegistry)
	s.mux.HandleFunc("GET /api/hub/leaderboard", s.handleLeaderboard)
	s.mux.HandleFunc("GET /api/hub/stats", s.handleStats)
	s.mux.HandleFunc("GET /api/fleet-stats", s.handleFleetStats)
	s.registerRollupRoutes() // compliance and Betty improve exports (admin only)
	s.mux.HandleFunc("GET "+evidencePath, s.requireAdmin(s.handleEvidence))
	// Hub-wide activity (#15951): any signed-in user, scoped per hive inside
	// the handler; read-only.
	s.mux.HandleFunc("GET "+activityPath, s.requireAuth(s.handleHubActivity))
	s.mux.HandleFunc("GET "+evidenceReportPath, s.requireAdmin(s.handleEvidenceReport))
	s.mux.HandleFunc("GET /api/gh-rate-limits", s.requireAdmin(s.handleGHRateLimits))
	s.mux.HandleFunc("GET /api/hub/version", s.handleHubVersion)
	// Delegation-chain verification material (JWKS-equivalent). Registered
	// WITHOUT requireAuth on purpose: the whole point of a verifiable chain is
	// that a TENANT — or an auditor they delegate to, holding no hive
	// credential at all — can check it without asking the operator to vouch for
	// it. The response is Ed25519 PUBLIC keys plus generation numbers, both
	// already non-secret in this codebase (a generation ID names a key; it is
	// not a key), so there is nothing here for auth to protect. Observe-only:
	// no hub decision reads a chain. See src/docs/delegation-chain.md.
	s.mux.HandleFunc("GET "+delegation.KeysPath, s.handleDelegationKeys)
	s.mux.HandleFunc("DELETE /api/hub/registry/{id}", s.handleRegistryDelete)
	// Self-service (byo-) hive registration (#18060, selfservice_api.go).
	// Behind HIVE_HUB_SELFSERVICE_REGISTRATION: every route but /status answers
	// 404 while the flag is off.
	s.mux.HandleFunc("GET /api/hub/selfservice/status", s.requireAuth(s.handleSelfServiceStatus))
	s.mux.HandleFunc("GET /api/hub/selfservice/hives", s.requireAuth(s.handleSelfServiceList))
	s.mux.HandleFunc("POST /api/hub/selfservice/hives", s.requireAuth(s.handleSelfServiceRegister))
	s.mux.HandleFunc("POST /api/hub/selfservice/hives/{id}/rotate", s.requireAuth(s.handleSelfServiceRotate))
	s.mux.HandleFunc("DELETE /api/hub/selfservice/hives/{id}", s.requireAuth(s.handleSelfServiceDelete))
	s.mux.HandleFunc("POST /api/hub/selfservice/hives/{id}/action", s.requireAuth(s.handleSelfServiceOwnerAction))
	// Hub registration protocol v1 (#18642, selfservice_v1_api.go): discovery
	// first; the resource routes follow in later steps of the rollout.
	s.registerHubV1Routes()
	s.mux.HandleFunc("POST /api/contribute/register", s.handleContributeProxy)
	s.mux.HandleFunc("GET /api/contribute/status", s.handleContributeStatus)
	s.mux.HandleFunc("GET /api/contribute/ws", s.handleContributeWSProxy)
	s.mux.HandleFunc("POST /api/github/webhook", s.handleGitHubWebhook)
	// hive-mx mail routing (#18395, mail_relay.go); 404 without HIVE_HUB_MAIL_TOKEN.
	s.registerMailRoutes()
	s.mux.HandleFunc("GET /gh-setup", s.handleGitHubAppSetupRouter)
	s.mux.HandleFunc("GET /learn", s.serveStatic("static/learn.html"))
	s.mux.HandleFunc("GET /get-started", s.serveStatic("static/get-started.html"))
	s.mux.HandleFunc("GET /contribute", s.handleContributeLanding)
	s.mux.HandleFunc("GET /contribute/{$}", s.handleContributeLanding)
	s.mux.HandleFunc("GET /api/docs", s.serveStatic("static/api-docs.html"))
	s.mux.HandleFunc("GET /tokens.css", s.serveStatic("static/tokens.css"))
	s.mux.HandleFunc("GET /components.css", s.serveStatic("static/components.css"))
	// Shared GA4 loader every hub page links instead of its own gtag
	// snippet (#28537): it fails closed on Global Privacy Control / Do Not
	// Track and only loads gtag.js when HIVE_HUB_GA4_MEASUREMENT_ID is set.
	s.mux.HandleFunc("GET /analytics.js", s.handleAnalyticsJS)
	// Hub skin engine (RFC #22969, S-32/S-45): the built-in skin catalogue
	// and compiled skin CSS the My Hives dashboard links, plus the /skins
	// redirect to the marketplace storefront in hivecommons/docs.
	s.registerSkinRoutes()
	// Public skins MCP and authenticated hub inventory MCP.
	s.registerSkinMCPRoutes()
	s.mux.HandleFunc("POST /api/hub/mcp", s.handleHubMCP)
	// Explicit methods: a method-less pattern conflicts with the root catch-all (#23448).
	s.mux.HandleFunc("GET /api/hub/mcp/tokens", s.handleHubMCPTokens)
	s.mux.HandleFunc("POST /api/hub/mcp/tokens", s.handleHubMCPTokens)
	s.mux.HandleFunc("DELETE /api/hub/mcp/tokens", s.handleHubMCPTokens)
	s.mux.HandleFunc("GET /api/reading-list", s.handleReadingList)
	s.mux.HandleFunc("GET /reading", s.serveStatic("static/reading.html"))
	s.mux.HandleFunc("GET /robots.txt", s.handleRobotsTxt)
	s.mux.HandleFunc("GET /sitemap.xml", s.serveStatic("static/sitemap.xml"))
	s.mux.HandleFunc("GET /llms.txt", s.serveStatic("static/llms.txt"))
	s.mux.HandleFunc("GET "+hubErrorPagePath+"{code}", s.handleHubErrorPage)
	// Unlinked page (not in nav, noindex) — direct-URL only. The CNCF End User
	// reference-architecture draft, shareable without artifact permissions.
	s.mux.HandleFunc("GET /cncf-reference-architecture", s.serveStatic("static/cncf-reference-architecture.html"))
	s.mux.HandleFunc("GET /cncf-reference-architecture/console", s.serveStatic("static/cncf-reference-architecture-console.html"))
	s.mux.HandleFunc("GET /cncf-reference-architecture/bluefin", s.serveStatic("static/cncf-reference-architecture-bluefin.html"))
	// Fleet-divergence view. The HTML shell is inert (no data) and served
	// unauthenticated like every other static page; all sensitive data comes
	// from GET /api/saas/my-hives, which is requireAuth-gated. On a 401 the page
	// redirects to the OAuth login (see static/my-hives.html).
	// The page lives at /fleet — matching the "Fleet" nav button that opens it.
	// /my-hives (the original path) permanently redirects so old bookmarks,
	// OAuth redirect params, and shared links keep working; the API endpoint
	// /api/saas/my-hives is unchanged.
	s.mux.HandleFunc("GET /fleet", s.serveStatic("static/my-hives.html"))
	s.mux.HandleFunc("GET /my-hives", func(w http.ResponseWriter, r *http.Request) {
		target := "/fleet"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
	s.mux.HandleFunc("GET /{$}", s.serveStatic("static/index.html"))
	// Open Graph preview image for shared links. Registered here rather than in
	// registerOAuth because that function returns early when OAuth is
	// unconfigured, which would leave the image 404ing and every unfurled Hive
	// link showing a blank card.
	s.mux.HandleFunc("GET /og-card.png", s.handleOGCard)
	s.mux.Handle("GET /static/", webstatic.FileServer(staticFS))
	s.mux.HandleFunc("GET /", s.handleHubNotFound)

	s.registerOAuth()
	s.registerSaaSRoutes()
	s.registerOpenRouterRoutes()
	// Fleet activity page (#16063): signed-in, read-only board over
	// GET /api/hub/activity.
	s.registerActivityPageRoutes()
	// Workflow marketplace catalogue (#17620 phase 7).
	s.registerMarketplaceRoutes()
	// Skin marketplace catalogue (RFC #22969).
	s.registerSkinMarketplaceRoutes()
	// Skin preview renderer and spotlight surfaces (RFC #22969 S-36/S-50).
	s.registerSkinPreviewRoutes()
	s.registerSkinSpotlightRoutes()
	s.registerMetricsRoute()
	go s.saveLoop()
	go s.refreshActiveMyHivesSnapshotsLoop()
	// Derives the LFX Insights project list from the joined hives' repos
	// (#20968); each pass is a no-op unless that source is on.
	go s.lfxProjectsLoop()

	return s
}

const (
	hubReadTimeout  = 30 * time.Second
	hubWriteTimeout = 60 * time.Second
	hubIdleTimeout  = 120 * time.Second
)

func (s *HubServer) Start(port int) error {
	addr := fmt.Sprintf(":%d", port)
	s.logger.Info("hub server starting", "addr", addr)
	srv := &http.Server{
		Addr:         addr,
		Handler:      s.Handler(),
		ReadTimeout:  hubReadTimeout,
		WriteTimeout: hubWriteTimeout,
		IdleTimeout:  hubIdleTimeout,
	}
	// Publish the worker completion channel with the server so Shutdown can
	// join both startup workers even if it races their launch.
	done := make(chan struct{})
	s.httpMu.Lock()
	s.httpServer = srv
	s.hostedPodWorkersDone = done
	s.httpMu.Unlock()
	go func() {
		var workers sync.WaitGroup
		workers.Add(2)
		go func() {
			defer workers.Done()
			s.runHostedPodHealth()
		}()
		go func() {
			defer workers.Done()
			// #21227: label pods of hosted hives with older templates.
			s.runHostedPodLabelBackfill()
		}()
		workers.Wait()
		close(done)
	}()
	return srv.ListenAndServe()
}

func (s *HubServer) Shutdown(timeout time.Duration) error {
	// Close the readiness gate first, so /readyz answers 503 while the
	// graceful drain below is still running and the pod's endpoint is
	// withdrawn as early as possible (#26022, the same split as the spoke
	// dashboard's MarkShuttingDown, #24088).
	s.markHubShuttingDown()
	// Join the registry save loop first, flushing any pending debounced write
	// (#4774) — after this, no background registry I/O remains.
	s.StopSaveLoop()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	s.httpMu.Lock()
	srv, workersDone := s.httpServer, s.hostedPodWorkersDone
	s.httpMu.Unlock()
	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
	}
	if workersDone != nil {
		select {
		case <-workersDone:
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
		}
	}
	// Flush after the workers have stopped, including their alert updates.
	s.reachHistory.SaveNow()
	s.saveAlertState()
	return err
}

func (s *HubServer) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	// Heartbeats authenticate with the derived HEARTBEAT sub-key, not the master
	// secret — the master never leaves the hub (C2 domain separation). Spokes are
	// injected only this sub-key, so a spoke operator's bearer can prove
	// "I am a provisioned spoke" but cannot sign a session/SSO/impersonation value.
	// The bearer is captured here but VERIFIED below, after the body is parsed:
	// the per-hive bearer (N1) can only be checked once the claimed hive_id is
	// known. It is now the ONLY accepted credential — the fleet-wide lane was
	// deleted (F2). See verifyHeartbeatBearer.
	presentedBearer := ""
	if s.hubSecret != "" {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		presentedBearer = strings.TrimPrefix(auth, "Bearer ")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxPayloadBytes))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}

	var payload HeartbeatPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	payload.HiveID = sanitizeHeartbeatField(payload.HiveID)
	if payload.HiveID == "" {
		http.Error(w, "hive_id required", http.StatusBadRequest)
		return
	}
	if !isValidName(payload.HiveID) {
		http.Error(w, "invalid hive_id", http.StatusBadRequest)
		return
	}

	// SECURITY (audit N1, CWE-200/639/862): bind the bearer to the CLAIMED
	// identity.
	//
	// The bearer used to be checked against s.heartbeatKey() alone — one
	// fleet-wide value derived from a fixed label, so every spoke held the same
	// bytes. Possession proved "some provisioned spoke" and nothing more, and
	// payload.HiveID was then trusted verbatim. Three key-delivery lanes read
	// off that claimed ID (pending OpenRouter key, legacy pending App config,
	// standing cluster App key), so any spoke could beat as any victim and be
	// handed the victim's key material.
	if s.hubSecret != "" {
		if !s.verifyHeartbeatBearer(presentedBearer, payload.HiveID) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// #3234: record WHICH format authenticated. The fleet-wide compat lane is
		// now DELETED (F2), so this can only ever record the per-hive format; it is
		// retained to back GET /api/saas/admin/auth-rollout, where an operator can
		// confirm no hive regressed after the cutover.
		s.noteHeartbeatAuthPath(payload.HiveID, s.heartbeatBearerIsPerHive(presentedBearer, payload.HiveID))
		// A self-service hive's accepted heartbeat is the liveness signal its
		// registration expiry reads (#18060). Stamped only after the bearer
		// bound this beat to the claimed ID.
		if IsSelfServiceHiveID(payload.HiveID) {
			if err := s.selfService.noteAcceptedHeartbeat(payload.HiveID, time.Now()); err != nil {
				s.logger.Warn("self-service heartbeat stamp not persisted", "hive", payload.HiveID, "error", err)
			}
		}
	}
	// Adopt the spoke's reported dashboard-token hash into the hub's stored
	// record — the reference spoke-relayed upgrade requests verify their proof
	// against. Done only after the per-hive bearer authenticated the beat (a
	// hive can only set its OWN record), only for hosted hives that have a
	// record, and only when the value is a well-formed digest that changed.
	s.adoptSpokeDashboardTokenHash(&payload)
	// Process owner action acknowledgment from self-service hives.
	if payload.OwnerActionAck != "" && IsSelfServiceHiveID(payload.HiveID) {
		s.recordOwnerActionResult(payload.HiveID, payload.OwnerActionAck, payload.OwnerActionResult)
	}
	// Normalize the reported SHA to the canonical short length up front so every
	// downstream comparison is same-length against the hub's 7-char stored SHAs.
	// (Spokes now build gitShort with `--short=7`; this covers any that predate
	// that or report a longer value.)
	payload.GitHash = shortSHA(payload.GitHash)
	// Normalize the reported running digest once, the same way: a digest is a
	// closed shape (sha256 + 64 hex), so anything else is dropped to empty
	// here rather than sanitized character-by-character — a truncated or
	// mangled value must never reach the registry or the switch-completion
	// check, where it would be compared as truth (#26127).
	payload.ImageDigest = sanitizeImageDigest(payload.ImageDigest)
	// (hive_id is validated above, before the bearer check — the per-hive bearer
	// is derived from it, so it must be well-formed before it can authenticate.)
	if payload.Org != "" && !isValidName(payload.Org) {
		http.Error(w, "invalid org name", http.StatusBadRequest)
		return
	}
	if payload.PrimaryRepo != "" && !isValidRepoRef(payload.PrimaryRepo) {
		http.Error(w, "invalid repo name", http.StatusBadRequest)
		return
	}
	for _, repo := range payload.Repos {
		if !isValidRepoRef(repo) {
			http.Error(w, "invalid repo name in list", http.StatusBadRequest)
			return
		}
	}
	if payload.DashboardURL != "" && !strings.HasPrefix(payload.DashboardURL, "http://") && !strings.HasPrefix(payload.DashboardURL, "https://") {
		http.Error(w, "dashboard_url must start with http:// or https://", http.StatusBadRequest)
		return
	}
	if payload.SnapshotURL != "" && !strings.HasPrefix(payload.SnapshotURL, "http://") && !strings.HasPrefix(payload.SnapshotURL, "https://") {
		http.Error(w, "snapshot_url must start with http:// or https://", http.StatusBadRequest)
		return
	}

	payload.Org = sanitizeField(payload.Org)
	payload.PrimaryRepo = sanitizeField(payload.PrimaryRepo)
	payload.Owner = sanitizeField(payload.Owner)
	for i, a := range payload.Agents {
		if !isValidName(a.Name) {
			http.Error(w, "invalid agent name", http.StatusBadRequest)
			return
		}
		payload.Agents[i].Name = sanitizeField(a.Name)
	}
	for i, lb := range payload.Leaderboard {
		if !isValidName(lb.GitHubUsername) {
			http.Error(w, "invalid leaderboard username", http.StatusBadRequest)
			return
		}
		payload.Leaderboard[i].GitHubUsername = sanitizeField(lb.GitHubUsername)
		payload.Leaderboard[i].HiveName = sanitizeField(lb.HiveName)
		payload.Leaderboard[i].StagesCompleted = clampFleetCount(lb.StagesCompleted)
		payload.Leaderboard[i].StageCredit = nil
	}
	safeOrg := payload.Org
	safePrimary := payload.PrimaryRepo

	entry := RegistryEntry{
		ID:   payload.HiveID,
		Name: safeOrg + "/" + safePrimary,
		Org:  safeOrg,
		Repos: func() []string {
			safe := make([]string, len(payload.Repos))
			for i, r := range payload.Repos {
				safe[i] = sanitizeHeartbeatField(r)
			}
			return safe
		}(),
		ProjectName: func() string {
			if payload.ProjectName == nil {
				return ""
			}
			return sanitizeProseField(strings.TrimSpace(*payload.ProjectName))
		}(),
		Description:       validatedHeartbeatDescription(payload.Description),
		CharterSpoke:      validatedHeartbeatCharter(payload.Charter),
		PrimaryRepo:       safePrimary,
		AIAuthor:          sanitizeField(payload.AIAuthor),
		AIAuthorEffective: sanitizeField(payload.AIAuthorEffective),
		StartedAt:         sanitizeHeartbeatTime(payload.StartedAt),
		AuditChainSeq:     clampInt64(payload.AuditChainSeq, 0, math.MaxInt64),
		AuditChainHead:    sanitizeAuditChainHead(payload.AuditChainHead),
		// Duplicate-instance detection. noteReporter returns "" until two
		// distinct reporters have ALTERNATED (A→B→A), so a normal rollout
		// (A→B, B stays) never trips it.
		ConflictingReporters: s.noteReporter(payload.HiveID, sanitizeField(payload.Reporter)),
		// Advisory-staleness signal. The timestamp is an identifier-shaped
		// string; the error is prose (a sentence shown to a human), so it takes
		// the prose sanitizer — html.EscapeString here plus the dashboard's own
		// esc() double-escaped it into "&amp;amp;" artifacts. An empty
		// AdvisoryLastPostedAt is preserved as empty so the render/gate reads
		// it as UNKNOWN rather than stale.
		AdvisoryLastPostedAt:  sanitizeHeartbeatTime(payload.AdvisoryLastPostedAt),
		AdvisoryFindingCount:  payload.AdvisoryFindingCount,
		AdvisoryOverflowCount: payload.AdvisoryOverflowCount,
		AdvisoryError:         sanitizeProseField(payload.AdvisoryError),
		// Inference-backend auth-failure signal. Sanitized like every other
		// spoke-reported string; empty is preserved as empty (no signal).
		InferenceAuthError:    sanitizeField(payload.InferenceAuthError),
		GatewayHealth:         sanitizeGatewayHealth(payload.GatewayHealth),
		ProviderLimitReason:   sanitizeProseField(payload.ProviderLimitReason),
		ProviderLimitRebuffs:  clampInt(payload.ProviderLimitRebuffs, 0, 1_000_000),
		ProviderLimitHiveWide: payload.ProviderLimitHiveWide,
		ProviderLimitAgents:   sanitizeAgentNameList(payload.ProviderLimitAgents),
		Providers:             sanitizeProviderStatuses(payload.Providers),
		ProviderHeadroom:      sanitizeFleetHeadroom(payload.ProviderHeadroom),
		GitHubAppBudget:       sanitizeGitHubAppBudget(payload.GitHubAppBudget),
		DashboardURL:          payload.DashboardURL,
		PublicURLSelfCheck:    sanitizePublicURLSelfCheck(payload.PublicURLSelfCheck),
		RouteExists:           sanitizeRouteExistenceCheck(payload.RouteExists),
		SnapshotURL:           payload.SnapshotURL,
		ACMMLevel:             clampInt(payload.ACMMLevel, 0, 6),
		AgentCount: func() int {
			count := 0
			for _, a := range payload.Agents {
				if a.State == "running" {
					count++
				}
			}
			return count
		}(),
		GovernorMode:           sanitizeHeartbeatField(payload.Governor.Mode),
		TotalTokens24h:         clampInt64(payload.Tokens24h, 0, 100_000_000_000),
		ActionableIssues:       clampInt(payload.Governor.Issues, 0, 10_000),
		ActionablePRs:          clampInt(payload.Governor.PRs, 0, 10_000),
		OpenIssues:             clampInt(payload.Governor.OpenIssues, 0, 1_000_000),
		OpenPRs:                clampInt(payload.Governor.OpenPRs, 0, 1_000_000),
		LastWriteCapableKickAt: parseHeartbeatTime(payload.LastWriteCapableKickAt),
		LastKickDisposition:    sanitizeHeartbeatField(payload.LastKickDisposition),
		LastKickSkipReason:     sanitizeProseField(payload.LastKickSkipReason),
		NotWritableQueued:      clampInt(payload.NotWritableQueued, 0, 10_000),
		WorkSource:             sanitizeHeartbeatField(payload.Governor.WorkSource),
		ContributorCount:       clampInt(payload.Contributors.Registered, 0, 10_000),
		ActiveContributors:     clampInt(payload.Contributors.Active, 0, 10_000),
		Owner:                  sanitizeHeartbeatField(payload.Owner),
		// byo- hives are typed by the hub from the ID prefix, never from the
		// payload (#18146); see hubAssignedHiveType.
		HiveType:      hubAssignedHiveType(payload.HiveID, payload.HiveType),
		IsPublic:      payload.IsPublic,
		LastHeartbeat: time.Now().UTC().Format(time.RFC3339),
		Health:        payload.Health,
		Version:       sanitizeHeartbeatField(payload.Version),
		GitHash:       shortSHA(sanitizeHeartbeatField(payload.GitHash)),
		GitBranch:     sanitizeHeartbeatField(payload.GitBranch),
		ImageRef:      sanitizeImageRef(payload.ImageRef),
		ImageDigest:   payload.ImageDigest,
		// Normalize through githubHostLabel so "https://github.ibm.com/" and
		// "github.ibm.com" persist identically, then sanitize as a hostname.
		// A spoke that does not report the field leaves this empty rather
		// than recording a fabricated "github.com" — empty is what lets the
		// read path fall back to the hive's recorded/cluster host instead.
		GitHubHost: func() string {
			if strings.TrimSpace(payload.GitHubHost) == "" {
				return ""
			}
			return sanitizeHeartbeatField(githubHostLabel(payload.GitHubHost))
		}(),
		ForgeKind:    sanitizeHeartbeatForgeKind(payload.ForgeKind),
		ForgeBaseURL: sanitizeHeartbeatForgeBaseURL(payload.ForgeKind, payload.ForgeBaseURL),
		ForgeLogin:   sanitizeHeartbeatForgeLogin(payload.ForgeKind, payload.ForgeLogin),
		Agents: func() []AgentSummary {
			for i := range payload.Agents {
				payload.Agents[i].Name = sanitizeHeartbeatField(payload.Agents[i].Name)
				payload.Agents[i].State = sanitizeHeartbeatField(payload.Agents[i].State)
				payload.Agents[i].Mode = sanitizeHeartbeatField(payload.Agents[i].Mode)
				// Timestamps are spoke-reported strings like every other field
				// here. An unparseable value is later read as "unknown" by the
				// inactive-agent rule, never as evidence of idleness.
				payload.Agents[i].StartedAt = sanitizeHeartbeatTime(payload.Agents[i].StartedAt)
				payload.Agents[i].LastActivityAt = sanitizeHeartbeatTime(payload.Agents[i].LastActivityAt)
				// Pause provenance (#4041). Trigger and actor are identifiers
				// ("dashboard-api", a GitHub login); the reason is prose the
				// hover renders to a human; the timestamp keeps its colons via
				// the HTML-escaping sanitizer, same as the entry's StartedAt.
				payload.Agents[i].PausedTrigger = sanitizeHeartbeatField(payload.Agents[i].PausedTrigger)
				payload.Agents[i].PausedBy = sanitizeHeartbeatField(payload.Agents[i].PausedBy)
				payload.Agents[i].PausedReason = sanitizeProseField(payload.Agents[i].PausedReason)
				payload.Agents[i].PausedAt = sanitizeHeartbeatTime(payload.Agents[i].PausedAt)
				// Fleet-divergence signals (#hub-fleet-view). Backend and Model are
				// spoke-reported identifiers (claude/copilot/gemini/…, a model id)
				// and are sanitized like State/Mode. The remaining new signals — ExpectedActive,
				// CanOpenIssue, CanOpenPR, CanMerge, Enabled — are bools with no
				// injectable surface, so they pass through unchanged; they are
				// acknowledged here so a future reader sees every new field was
				// considered by the sanitize pass.
				payload.Agents[i].Backend = sanitizeHeartbeatField(payload.Agents[i].Backend)
				payload.Agents[i].Model = sanitizeHeartbeatField(payload.Agents[i].Model)
				payload.Agents[i].Restarts.Total = clampInt(payload.Agents[i].Restarts.Total, 0, 1_000_000)
				payload.Agents[i].Restarts.Last24h = clampInt(payload.Agents[i].Restarts.Last24h, 0, 1_000_000)
				payload.Agents[i].Restarts.LastRestartAt = sanitizeHeartbeatTime(payload.Agents[i].Restarts.LastRestartAt)
				payload.Agents[i].Restarts.LastReason = sanitizeProseField(payload.Agents[i].Restarts.LastReason)
				payload.Agents[i].Restarts.PodRestarts = clampInt(payload.Agents[i].Restarts.PodRestarts, 0, 1_000_000)
				payload.Agents[i].StartBlockedReason = sanitizeProseField(payload.Agents[i].StartBlockedReason)
				payload.Agents[i].StartFailureReason = sanitizeProseField(payload.Agents[i].StartFailureReason)
				payload.Agents[i].StartFailureCount = clampInt(payload.Agents[i].StartFailureCount, 0, 1_000_000)
				payload.Agents[i].StartFailureLastAt = sanitizeHeartbeatTime(payload.Agents[i].StartFailureLastAt)
				payload.Agents[i].StartFailureSignal = sanitizeHeartbeatField(payload.Agents[i].StartFailureSignal)
				// BackendAuth (#6558): Status is a closed identifier set
				// (crux.BackendAuthUnlicensed etc.), Since a timestamp, and
				// LastError prose from the offending pane line — same
				// treatment as the other three field kinds beside it.
				payload.Agents[i].BackendAuthStatus = sanitizeHeartbeatField(payload.Agents[i].BackendAuthStatus)
				payload.Agents[i].BackendAuthSince = sanitizeHeartbeatTime(payload.Agents[i].BackendAuthSince)
				payload.Agents[i].BackendAuthLastError = sanitizeProseField(payload.Agents[i].BackendAuthLastError)
				// BackendAuthRefreshable (ADR-0024) is a *bool: no injectable
				// surface, passes through unchanged.
			}
			const maxAgents = 50
			if len(payload.Agents) > maxAgents {
				payload.Agents = payload.Agents[:maxAgents]
			}
			return payload.Agents
		}(),
		Leaderboard: func() []LeaderboardEntry {
			hiveName := safeOrg + "/" + safePrimary
			for i := range payload.Leaderboard {
				payload.Leaderboard[i].HiveName = hiveName
				payload.Leaderboard[i].GitHubUsername = sanitizeHeartbeatField(payload.Leaderboard[i].GitHubUsername)
				// A task title is prose ("Fix the drift hover"), not an
				// identifier — the strict sanitizer would strip its spaces.
				payload.Leaderboard[i].CurrentTask = sanitizeProseField(payload.Leaderboard[i].CurrentTask)
			}
			return payload.Leaderboard
		}(),
		Online:            true,
		StatsStale:        payload.StatsStale,
		ForgeUnreachable:  payload.ForgeUnreachable,
		GitHubAppRequired: payload.GitHubAppRequired,
		// GitHubAppPermIssue is a full sentence the drift hover renders
		// verbatim ("The GitHub App is configured but has no installation.
		// Install the app on your org to enable agents.") — the strict
		// identifier sanitizer stripped every space out of it.
		GitHubAppPermIssue:       sanitizeProseField(payload.GitHubAppPermIssue),
		GitHubAppState:           sanitizeHeartbeatField(payload.GitHubAppState),
		PRGateCause:              sanitizeHeartbeatField(payload.PRGateCause),
		PRGateDependsOn:          payload.PRGateDependsOn,
		GitHubAppTokenStatus:     sanitizeHeartbeatField(payload.GitHubAppTokenStatus),
		GitHubAppTokenLastMintAt: sanitizeField(payload.GitHubAppTokenLastMintAt),
		GitHubAppTokenError:      sanitizeProseField(payload.GitHubAppTokenError),
		GitHubAppErrorClass:      sanitizeHeartbeatField(payload.GitHubAppErrorClass),
		GitHubAppHTTPStatus:      clampInt(payload.GitHubAppHTTPStatus, 0, 599),
		RepoTargetMisconfigured:  payload.RepoTargetMisconfigured,
		RepoTargetIssue:          sanitizeProseField(payload.RepoTargetIssue),
		StatusFlipping:           s.noteStatusFlip(payload.HiveID, sanitizeHeartbeatField(payload.GitHubAppState)),
		// Asked with the SAME expression that fills GitHash above, so the
		// detector sees exactly the value the upgrade comparison will later
		// find missing - not the raw payload field, which could be non-empty
		// yet sanitize away to nothing.
		VersionAbsent:           s.noteVersionAbsent(payload.HiveID, shortSHA(sanitizeHeartbeatField(payload.GitHash))),
		GitHubAppID:             payload.GitHubAppID,
		GitHubAppSlug:           payload.GitHubAppSlug,
		GitHubInstallationID:    payload.GitHubInstallationID,
		GitHubAPIURL:            payload.GitHubAPIURL,
		GitHubBaseURL:           payload.GitHubBaseURL,
		PendingGitHubAppInstall: payload.PendingGitHubAppInstall,
		PendingGitHubAppInstallAt: func() time.Time {
			if payload.PendingGitHubAppInstall {
				return time.Now()
			}
			return time.Time{}
		}(),
		PRsMerged90d:   clampFleetCount(payload.PRsMerged90d),
		PRsRejected90d: clampFleetCount(payload.PRsRejected90d),
		CVEsClosed:     clampFleetCount(payload.CVEsClosed),
		// Quadrant signals. Reuse clampFleetCount's discipline: a negative is
		// nonsense from a spoke and becomes nil ("not reported") rather than
		// being clamped to zero, which would be indistinguishable from a real
		// measurement and would quietly drag the hive's score.
		BudgetCurrentSpend:   clampQuadrantSpend(payload.BudgetCurrentSpend),
		BudgetLimit:          clampQuadrantSpend(payload.BudgetLimit),
		BudgetWindowStartsAt: parseHeartbeatTime(payload.BudgetWindowStartsAt),
		BudgetWindowEndsAt:   parseHeartbeatTime(payload.BudgetWindowEndsAt),
		BudgetExhausted:      payload.BudgetExhausted,
		BudgetIgnored:        payload.BudgetIgnored,
		HoldTotal:            clampFleetCount(payload.HoldTotal),
		DataVolume:           payload.DataVolume,
		// Booleans only, nothing to sanitize; nil (no tunnel / old spoke)
		// passes through as nil so the row shows nothing (#24407).
		HubTunnel:        payload.HubTunnel,
		AwaitingReview:   clampFleetCount(payload.AwaitingReview),
		SLAViolations:    clampFleetCount(payload.SLAViolations),
		TasksCompleted7d: clampFleetCount(payload.TasksCompleted7d),
		// Remediation-hint detectors (#5577): sanitized + clamped, never the
		// raw payload. nil stays nil ("not measured") and is carried forward
		// below; a measured empty value stays empty and overwrites.
		AgentErrorStreaks: sanitizeAgentErrorStreaks(payload.AgentErrorStreaks),
		ConsentWedged:     sanitizeAgentNameList(payload.ConsentWedged),
		NoCadenceAgents:   sanitizeAgentNameList(payload.NoCadenceAgents),
		FleetStatsCollectedAt: func() time.Time {
			if payload.FleetStatsCollectedAt == "" {
				return time.Time{}
			}
			t, err := time.Parse(time.RFC3339, payload.FleetStatsCollectedAt)
			if err != nil {
				return time.Time{}
			}
			return t
		}(),
		// Preserve nil (old spoke, unknown) vs a real count — journey stage
		// detection depends on telling those two apart.
		AgentsWithModel: clampFleetCount(payload.AgentsWithModel),
		// Component reach (#3993): sanitized + clipped, never the raw spoke
		// report — see sanitizeComponentReach for the bounds. Storage only.
		ComponentReach: sanitizeComponentReach(payload.ComponentReach),
		Compliance:     sanitizeCompliance(payload.Compliance),
		Evidence:       sanitizeEvidence(payload.Evidence),
		Improve:        sanitizeImprove(payload.Improve),
		// Per-repo output activity (hive-health): sanitized/clamped, never the
		// raw payload. The collected-at + window travel with it so the verdict
		// can age the summary.
		RepoActivity:                 sanitizeRepoActivity(payload.RepoActivity),
		RepoActivityCollectedAt:      parseHeartbeatTime(payload.RepoActivityCollectedAt),
		RepoActivityWindowHours:      clampInt(payload.RepoActivityWindowHours, 0, repoActivityMaxWindowHours),
		RepoActivityCountWindowHours: clampInt(payload.RepoActivityCountWindowHours, 0, repoActivityMaxWindowHours),
		Runs:                         sanitizeRunsSummary(payload.Runs),
	}

	// Fleet-wide agent backend-auth canary (#6558): computed hub-side from
	// the just-sanitized entry.Agents, exactly once per heartbeat, so the
	// registry always carries the current verdict rather than a stale one
	// from whenever an operator last looked.
	authHealth := evaluateAuthHealth(entry.Agents, time.Now())
	entry.AuthHealth = authHealth.Status
	entry.AuthHealthReason = authHealth.Reason
	entry.AuthHealthSince = authHealth.Since

	// Fleet error-rate history (#3995, phase 2c): fold this beat's rolling
	// window_1h buckets into the hub's per-component retention ring. Runs on
	// the SANITIZED report only, and only when the beat actually carried one
	// — entry.ComponentReach is still the fresh value here; the carry-forward
	// of a previous report (below) never reaches this call, so a restarting
	// spoke's stale report is not re-appended (the dedupe cursor would refuse
	// it anyway, but not appending is cheaper and clearer).
	if entry.ComponentReach != nil {
		s.reachHistory.Append(entry.ID, entry.ComponentReach, time.Now())
	}

	// Populate ClusterID and the authoritative ProvStatus from the SaaS hive
	// record (a single load reused for both). ProvStatus is what lets
	// computeFleetStats tell a genuinely-unclaimed placeholder (statusAvailable)
	// from a CLAIMED one that still carries the "hosted-available-" ID — the ID
	// prefix alone over-counts available hives because it never changes on claim.
	clusterID := ""
	// Whether this hive has an authoritative SaaS record. Its Owner (the
	// authorization principal) comes from there when present, and the
	// existing-entry preservation below uses this to decide whether to carry the
	// prior Owner forward for non-SaaS (local) hives.
	hasSaaSRecord := false
	// saasVisibility carries the SaaS store's authoritative is_public for this
	// hive when a SaaSHive record exists. handleToggleVisibility persists the
	// operator's choice there (meta.json) as the source of truth, so it — not the
	// spoke's self-report — is what entry.IsPublic must reflect. nil means "no
	// SaaS record" (a bare/BYO spoke), in which case the spoke's own report stands.
	var saasVisibility *bool
	// The cluster the hub's own SaaS record places this hive on — never the
	// spoke's self-report nor the defaultClusterID fallback. Delivered back to
	// spokes that report no cluster_id (see heartbeatClusterIDToDeliver).
	saasClusterID := ""
	if sh := loadSaaSHive(payload.HiveID); sh != nil {
		hasSaaSRecord = true
		clusterID = sh.ClusterID
		saasClusterID = sh.ClusterID
		entry.ProvStatus = sh.Status
		isPub := sh.IsPublic
		saasVisibility = &isPub
		// Hosted names remain authoritative over the spoke's report.
		entry.ProjectName = sh.ProjectName
		// SECURITY (C1/N3, CWE-639): Owner is an authorization principal — every
		// saas.go handler gates writes on `h.Owner == username`. The SaaS store is
		// its authoritative source (set at provisioning and by ownership transfer),
		// so overlay it here and NEVER let the heartbeat body assert it. A spoke
		// beating with someone else's hive_id could otherwise rewrite that hive's
		// Owner in the registry the dashboard reads.
		entry.Owner = sh.Owner
		// Persist the hosted namespace ("hive-hosted-<id>") the same way — the
		// hub already derives it deterministically from the (stable) hive ID, so
		// storing it here makes it authoritative, self-healing across a claim/
		// reassign, and available to My Hives + kubectl-exec without a live
		// `kubectl get ns` hunt. Only set when a SaaSHive record exists, so a
		// self-hosted/BYO hive keeps Namespace empty rather than being wrongly
		// labelled with a namespace it does not run in.
		entry.Namespace = hostedNamespaceForHive(sh)
	}
	// The SaaS store's is_public is authoritative over the spoke's self-report.
	// Apply it here so BOTH the update path (existing registry entry) and the
	// first-heartbeat path (new entry, no previous registry row to preserve
	// from) reflect the operator's choice rather than the spoke's provisioning
	// default. Without this, an available placeholder — which keeps reporting
	// is_public: true every heartbeat — reverted the operator's PRIVATE setting
	// back to public on the next beat, and the authoritative-visibility push to
	// the spoke (gated on entry.IsPublic != payload.IsPublic below) never fired
	// because the two had been made equal.
	if saasVisibility != nil {
		entry.IsPublic = *saasVisibility
	}
	// Self-service (byo-) hives carry their owner's public-directory choice
	// on the stored record; when set it is authoritative over the spoke's
	// self-report, mirroring the SaaS overlay above (#23411). Legacy
	// records without a choice keep the spoke's report.
	if saasVisibility == nil && IsSelfServiceHiveID(payload.HiveID) && s.selfService != nil {
		if rec, ok := s.selfService.get(payload.HiveID); ok && rec.IsPublic != nil {
			entry.IsPublic = *rec.IsPublic
		}
	}
	if clusterID == "" && payload.ClusterID != "" {
		clusterID = sanitizeHeartbeatField(payload.ClusterID)
	}
	if clusterID == "" {
		clusterID = defaultClusterID
	}
	entry.ClusterID = clusterID
	if c, ok := s.clusters[clusterID]; ok {
		entry.ClusterName = c.Name
	}

	entry.SpokeReportedUpgrading = payload.Upgrading
	entry.SpokeAutoUpgrade = payload.AutoUpgrade
	if IsSelfServiceHiveID(payload.HiveID) {
		entry.SelfServiceUpgrade = sanitizeSelfServiceUpgrade(payload.SelfServiceUpgrade)
	}
	if payload.Upgrading {
		entry.Upgrading = true
	}
	// UpgradeDrainUntil is parsed below, once the entry's UpgradeStartedAt is
	// settled, because its cap is anchored to the start clock.
	entry.UpgradeDrain = payload.UpgradeDrain

	// A spoke that explicitly reports a FAILED upgrade must not be left showing
	// the "Upgrading" spinner, and must not be re-instructed on a loop. Record
	// the cause so operators can see WHY, and drop the pending instruction: the
	// spoke has already exhausted its own retry budget, so re-sending the same
	// target every heartbeat only reproduces the failure.
	if payload.UpgradePendingRestart && !payload.UpgradeFailed {
		// The spoke could not patch its Deployment but is restarting onto a
		// floating tag that will re-pull. Still in flight: keep the latch,
		// keep the cause visible, and spend no failed attempt on it.
		entry.Upgrading = true
		entry.UpgradeRestartFallback = sanitizeProseField(payload.UpgradeError)
		s.logger.Warn("heartbeat: spoke could not patch its Deployment, falling back to a process restart",
			"hive_id", payload.HiveID,
			"from", payload.GitHash,
			"to", payload.UpgradeTargetSHA,
			"hint", payload.UpgradeError,
		)
	}
	if payload.UpgradeFailed {
		entry.Upgrading = false
		entry.UpgradeFailed = true
		// An upgrade failure cause is a sentence, not an identifier.
		entry.UpgradeError = sanitizeProseField(payload.UpgradeError)
		entry.UpgradeFailedAt = time.Now()
		s.mu.Lock()
		delete(s.heartbeatUpgrade, payload.HiveID)
		s.mu.Unlock()
		s.logger.Error("heartbeat: spoke reported a FAILED upgrade",
			"hive_id", payload.HiveID,
			"from", payload.GitHash,
			"to", payload.UpgradeTargetSHA,
			"error", payload.UpgradeError,
		)
	}

	// Timeline: capture the pre-heartbeat entry inside the lock (it is the only
	// place old and new coexist), but diff and persist AFTER unlocking —
	// s.mu is a write lock held across the whole registry scan, so a file
	// write under it would serialize every heartbeat in the fleet.
	var prevEntry RegistryEntry
	hadPrev := false

	s.mu.Lock()
	found := false
	for i, h := range s.registry.Hives {
		if h.ID == payload.HiveID {
			// `h` is a value copy from the range, so it already snapshots the
			// scalar fields the timeline compares. Health is a map that the
			// new entry never mutates in place, so aliasing it is safe here.
			prevEntry, hadPrev = h, true
			entry.RegisteredAt = h.RegisteredAt
			if entry.SnapshotURL == "" {
				entry.SnapshotURL = h.SnapshotURL
			}
			// A beat without the audit chain head (old spoke, minimal
			// liveness beat) keeps the last one reported, so the next full
			// beat is compared against it rather than against zero.
			if entry.AuditChainSeq == 0 {
				entry.AuditChainSeq, entry.AuditChainHead = h.AuditChainSeq, h.AuditChainHead
			}
			// Project-identity carry-forward for DEGRADED beats. Three beat
			// classes legitimately omit project fields: the pre-restart
			// "upgrading" beat (a minimal payload, and the LAST beat the hub
			// holds for the whole restart window that follows), the identity-
			// only minimal liveness beat (fresh restart, collect timed out
			// with no cache — StatsStale), and the upgrade-failure report
			// (hive_id + SHAs only). The entry is otherwise rebuilt from the
			// payload VERBATIM, so those beats blanked org/primaryRepo/repos —
			// the public-directory row lost its repo link (contributors had
			// nothing to contribute to) and the hive rendered as "org/" until
			// the next full collect landed (observed live on the kubestellar/
			// hive spoke, which auto-upgrades several times a day).
			//
			// Gated on the degraded classes so a full, healthy collect always
			// wins — including a genuine clear. Repo fields carry only under
			// the SAME org: a reassignment/reset changes the org (a reset slot
			// reports its synthetic "available-<id>" org), and the old
			// tenant's repos must never survive it.
			if payload.Upgrading || payload.StatsStale || payload.UpgradeFailed || payload.UpgradePendingRestart {
				if entry.SelfServiceUpgrade == nil {
					entry.SelfServiceUpgrade = h.SelfServiceUpgrade
				}
				if entry.DashboardURL == "" && h.DashboardURL != "" {
					entry.DashboardURL = h.DashboardURL
				}
				if entry.Org == "" && h.Org != "" {
					entry.Org = h.Org
				}
				if strings.EqualFold(entry.Org, h.Org) {
					if entry.PrimaryRepo == "" && h.PrimaryRepo != "" {
						entry.PrimaryRepo = h.PrimaryRepo
					}
					if len(entry.Repos) == 0 && len(h.Repos) > 0 {
						entry.Repos = h.Repos
					}
					// The identity-only minimal beat carries no forge
					// fields; without this a Forgejo hive falls back to a
					// github.com pill and link until the next full collect.
					if entry.ForgeKind == "" && h.ForgeKind != "" {
						entry.ForgeKind, entry.ForgeBaseURL, entry.ForgeLogin = h.ForgeKind, h.ForgeBaseURL, h.ForgeLogin
					}
				}
				if entry.StartedAt == "" && h.StartedAt != "" {
					entry.StartedAt = h.StartedAt
				}
				// Name was computed from the payload's (possibly empty)
				// fields at build time — recompute it from the carried ones.
				entry.Name = entry.Org + "/" + entry.PrimaryRepo
			}
			if payload.StatsStale && !payload.FreshAgentStats {
				entry.Agents = h.Agents
				entry.AgentCount = h.AgentCount
				entry.Health = h.Health
				entry.LastWriteCapableKickAt = h.LastWriteCapableKickAt
				entry.LastKickDisposition = h.LastKickDisposition
				entry.LastKickSkipReason = h.LastKickSkipReason
				entry.NotWritableQueued = h.NotWritableQueued
				entry.ProviderLimitReason = h.ProviderLimitReason
				entry.ProviderLimitRebuffs = h.ProviderLimitRebuffs
				entry.ProviderLimitHiveWide = h.ProviderLimitHiveWide
				entry.ProviderLimitAgents = h.ProviderLimitAgents
				entry.Providers = h.Providers
				entry.ProviderHeadroom = h.ProviderHeadroom
				entry.GitHubAppBudget = h.GitHubAppBudget
				entry.AgentErrorStreaks = h.AgentErrorStreaks
				entry.ConsentWedged = h.ConsentWedged
				entry.NoCadenceAgents = h.NoCadenceAgents
			}
			// SECURITY (C1/N3, CWE-639): for an EXISTING entry, Owner is never taken
			// from the heartbeat body. When this hive has an authoritative SaaS
			// record its Owner was already overlaid above (sh.Owner). Otherwise
			// carry the previously-recorded Owner forward so a caller cannot rewrite
			// another hive's ownership principal simply by beating with its hive_id.
			// The heartbeat body's Owner is honoured only when first registering a
			// brand-new entry (the !found branch below), where there is no prior
			// value and no SaaS record to contradict it.
			if !hasSaaSRecord {
				entry.Owner = h.Owner
			}
			// Preserve hub-side visibility. When the hive has a SaaS record its
			// is_public was already applied above (authoritative in BOTH
			// directions). This fallback covers a bare/BYO spoke with no SaaS
			// record: keep a hub-set PUBLIC from being reverted by a spoke that
			// reports private.
			if saasVisibility == nil && h.IsPublic && !payload.IsPublic {
				entry.IsPublic = h.IsPublic
			}
			// Carry the last known fleet-stat counts forward when this
			// heartbeat does not carry them. The counts live only in the
			// spoke's memory, so every restart reports nil until the periodic
			// collector next succeeds. Overwriting the stored value with nil
			// dropped the hive out of the public total for that whole gap —
			// with a fleet-wide restart, that silently collapsed the landing
			// page's numbers. Preserving the previous value (with its
			// collection timestamp, which the aggregator ages out) keeps the
			// total honest instead of quietly shrinking it.
			if entry.PRsMerged90d == nil && h.PRsMerged90d != nil {
				entry.PRsMerged90d = h.PRsMerged90d
			}
			if entry.PRsRejected90d == nil && h.PRsRejected90d != nil {
				entry.PRsRejected90d = h.PRsRejected90d
			}
			if entry.CVEsClosed == nil && h.CVEsClosed != nil {
				entry.CVEsClosed = h.CVEsClosed
			}
			if entry.FleetStatsCollectedAt.IsZero() {
				entry.FleetStatsCollectedAt = h.FleetStatsCollectedAt
			}
			// Carry the quadrant signals forward for the same reason as the
			// counts above: a spoke that just restarted reports nil until its
			// governor and collectors warm back up, and overwriting with nil
			// would collapse that hive's kite to "not measured" for the gap —
			// which reads as a data problem rather than the transient it is.
			//
			// The budget window is carried WITH its spend, never apart from
			// it. The spend number means nothing without the bounds that scope
			// it, so preserving one while dropping the other would produce a
			// figure that looks current but describes a window that has since
			// rolled.
			if entry.BudgetCurrentSpend == nil && h.BudgetCurrentSpend != nil {
				entry.BudgetCurrentSpend = h.BudgetCurrentSpend
				entry.BudgetWindowStartsAt = h.BudgetWindowStartsAt
				entry.BudgetWindowEndsAt = h.BudgetWindowEndsAt
			}
			if entry.BudgetLimit == nil && h.BudgetLimit != nil {
				entry.BudgetLimit = h.BudgetLimit
			}
			if entry.BudgetExhausted == nil && h.BudgetExhausted != nil {
				entry.BudgetExhausted = h.BudgetExhausted
			}
			if entry.BudgetIgnored == nil && h.BudgetIgnored != nil {
				entry.BudgetIgnored = h.BudgetIgnored
			}
			if entry.HoldTotal == nil && h.HoldTotal != nil {
				entry.HoldTotal = h.HoldTotal
			}
			if entry.DataVolume == nil && h.DataVolume != nil {
				entry.DataVolume = h.DataVolume
			}
			if entry.AwaitingReview == nil && h.AwaitingReview != nil {
				entry.AwaitingReview = h.AwaitingReview
			}
			if entry.SLAViolations == nil && h.SLAViolations != nil {
				entry.SLAViolations = h.SLAViolations
			}
			if entry.TasksCompleted7d == nil && h.TasksCompleted7d != nil {
				entry.TasksCompleted7d = h.TasksCompleted7d
			}
			// Carry the remediation-hint detectors (#5577) forward the same
			// way: a restarting spoke reports nil ("not measured") until its
			// collectors warm up, and blanking the last real measurement
			// would hide a live wedge for exactly the window an operator is
			// most likely to be looking. A MEASURED all-clear arrives as an
			// empty non-nil value, is not nil here, and correctly overwrites.
			if entry.AgentErrorStreaks == nil && h.AgentErrorStreaks != nil {
				entry.AgentErrorStreaks = h.AgentErrorStreaks
			}
			if entry.ConsentWedged == nil && h.ConsentWedged != nil {
				entry.ConsentWedged = h.ConsentWedged
			}
			if entry.NoCadenceAgents == nil && h.NoCadenceAgents != nil {
				entry.NoCadenceAgents = h.NoCadenceAgents
			}
			// Carry the last real component-reach report forward when this
			// beat omits one (#3993) — a restarting spoke reports nil until
			// its counters warm back up from /data/reach-state.json, and
			// overwriting with nil would blank the hive's reach history for
			// that gap. Same pattern as the fleet-stat counts above.
			if entry.ComponentReach == nil && h.ComponentReach != nil {
				entry.ComponentReach = h.ComponentReach
			}
			if entry.Compliance == nil && h.Compliance != nil {
				entry.Compliance = h.Compliance
			}
			if entry.Evidence == nil && h.Evidence != nil {
				entry.Evidence = h.Evidence
			}
			if entry.Improve == nil && h.Improve != nil {
				entry.Improve = h.Improve
			}
			// Fleet provider headroom (#26148, RFC #5691 slice 2): a beat
			// from an older spoke, or one that runs no headroom reporter,
			// omits the field — that is "no signal", never "no headroom",
			// so the last reported readings survive; the wire cannot
			// state "none" — fleetHeadroomFreshBound ages those out.
			if entry.ProviderHeadroom == nil && h.ProviderHeadroom != nil {
				entry.ProviderHeadroom = h.ProviderHeadroom
			}
			// GitHub App budget (#26148, RFC #5691 slice 3): same
			// nil-preserving rule — a beat from an older spoke or a
			// PAT-authed hive omits the field, which is "no signal",
			// never "no budget reading"; fleetAppBudgetFreshBound ages
			// the stored one out instead.
			if entry.GitHubAppBudget == nil && h.GitHubAppBudget != nil {
				entry.GitHubAppBudget = h.GitHubAppBudget
			}
			// Carry the last real repo-activity summary forward when this beat
			// omits it (minimal upgrade-beat, or a spoke whose collector hasn't
			// re-warmed from /data/activity.json yet). The collected-at and
			// window travel WITH the summary — same reasoning as the budget
			// window: a count aged by a stale timestamp is honest, a count
			// carried without its timestamp looks current when it isn't.
			if entry.RepoActivity == nil && h.RepoActivity != nil {
				entry.RepoActivity = h.RepoActivity
				entry.RepoActivityCollectedAt = h.RepoActivityCollectedAt
				entry.RepoActivityWindowHours = h.RepoActivityWindowHours
				entry.RepoActivityCountWindowHours = h.RepoActivityCountWindowHours
			}
			// Advisory post time survives a spoke restart — see
			// carryAdvisoryPostTime for why that is the difference between a
			// wedged digest being flagged and being invisible forever.
			carryAdvisoryPostTime(&entry, h)
			branchForLatest := s.upgradeBranchOrDefault(payload.GitBranch)
			registryLatestSHA := getLatestSHAForBranch(branchForLatest)
			// The orphan-sweep retry budget is HUB-side state and must survive
			// ordinary heartbeats. The rebuilt entry starts from the payload
			// (which never carries it), so without this carry every ~2-min
			// beat silently reset OrphanedUpgradeSweeps to 0 — the terminal
			// "give up after maxOrphanedUpgradeSweeps and report UpgradeFailed"
			// state was unreachable for any hive that heartbeats at all, and a
			// structurally-unable-to-upgrade hive looped clear→re-arm→re-latch
			// forever, pinned in "Upgrading" with no human-visible fault. The
			// completion branches below still reset it to 0 explicitly, which
			// is the only legitimate reset: the upgrade actually landed.
			entry.OrphanedUpgradeSweeps = h.OrphanedUpgradeSweeps
			// A hive that demonstrably MOVED builds has ended whatever wedge
			// streak the budget was counting, even when no latch is set (e.g.
			// the sweep cleared it and the upgrade then landed) — carrying the
			// spent budget into the NEXT upgrade would let a single future
			// sweep tip a healthy hive straight into terminal UpgradeFailed.
			if entry.GitHash != "" && h.GitHash != "" && !sameCommit(entry.GitHash, h.GitHash) {
				entry.OrphanedUpgradeSweeps = 0
			}
			// Carry a previously-reported upgrade failure forward across ordinary
			// heartbeats (which do not repeat it), but clear it the moment the
			// spoke actually reports a NEW git hash — that means it finally moved.
			if h.UpgradeFailed && !payload.UpgradeFailed {
				if entry.GitHash != "" && h.GitHash != "" && entry.GitHash != h.GitHash {
					entry.UpgradeFailed = false
					entry.UpgradeError = ""
					entry.UpgradeFailedAt = time.Time{}
					s.logger.Info("heartbeat: previously failed upgrade has landed",
						"hive_id", payload.HiveID, "git_hash", entry.GitHash)
				} else {
					entry.UpgradeFailed = true
					entry.UpgradeError = h.UpgradeError
					entry.UpgradeFailedAt = h.UpgradeFailedAt
				}
			}
			// A floating-tag deployment (…-latest) pulls the tag on every
			// rollout and therefore CANNOT land on a specific historical
			// commit — it lands on whatever CI last published. So its reported
			// GitHash chases an ever-advancing branch HEAD and may equal
			// neither the armed target NOR the poller's registryLatestSHA at the
			// instant this beat arrives (the two caches can be a commit apart
			// while CI is active). Comparing SHAs at all is the wrong test for
			// these hives: a non-upgrading heartbeat is itself proof the rollout
			// finished onto the latest tag. Treat that as complete, or the hive
			// stays latched "Upgrading" and the stale-upgrade sweep re-arms and
			// re-rolls its pod every staleUpgradeTimeout forever. Commit-pinned
			// hives keep the exact-SHA test below — their tag resolves to one
			// build, so "did it reach the target" is a meaningful question.
			// A CHANNEL-switch latch ("stable") is only satisfied by the
			// reported image actually running that tag. Without this guard, a
			// spoke still on v4-latest (mutable) sending one quiet beat
			// cleared the latch — the switch evaporated from the dashboard
			// while the hive never moved (observed live 2026-08-13 when the
			// hub auto-rolled mid-switch).
			channelTarget := isReleaseChannel(h.UpgradeTarget)
			channelSatisfied := imageTagOf(sanitizeImageRef(payload.ImageRef)) == h.UpgradeTarget
			pendingHeartbeatTarget := s.heartbeatUpgrade[payload.HiveID]
			pendingHeartbeatSatisfied := pendingHeartbeatTarget == "" ||
				sameCommit(payload.GitHash, pendingHeartbeatTarget) ||
				(registryLatestSHA != "" && sameCommit(payload.GitHash, registryLatestSHA)) ||
				commitAtOrAheadOfTarget(payload.GitHash, pendingHeartbeatTarget, s.logger)
			floatingAtLatest := h.Upgrading && !payload.Upgrading && imageTagIsMutable(payload.ImageRef) &&
				(!channelTarget || channelSatisfied) && pendingHeartbeatSatisfied
			if floatingAtLatest {
				entry.Upgrading = false
				entry.UpgradeTarget = ""
				// The upgrade is done — drop the start clock so the next one
				// times from zero, not from this completed rollout.
				entry.UpgradeStartedAt = time.Time{}
				entry.OrphanedUpgradeSweeps = 0
			} else if h.Upgrading && !payload.Upgrading && (sameCommit(payload.GitHash, h.UpgradeTarget) || (registryLatestSHA != "" && sameCommit(payload.GitHash, registryLatestSHA)) || commitAtOrAheadOfTarget(payload.GitHash, h.UpgradeTarget, s.logger)) {
				// Non-upgrading heartbeat at the target SHA, at latest, or at
				// a commit AHEAD of the target — upgrade completed (image may
				// have advanced past the original target before the spoke
				// pulled it). sameCommit tolerates short/full SHA length
				// mismatch — a raw == left the Upgrading badge spinning
				// forever when the spoke reported a full SHA and the
				// target/latest was the 7-char short form. The at-or-ahead
				// check closes the remaining gap (the vllmd-13 wedge): a
				// floating-tag spoke that pulled a build NEWER than the armed
				// target while the branch advanced yet again reports a hash
				// that equals neither the target nor the current latest, and
				// only commit ANCESTRY can prove it surpassed the target.
				// Cache-only under s.mu — see commit_order.go.
				entry.Upgrading = false
				entry.UpgradeTarget = ""
				// Upgrade landed — clear the start clock so the next upgrade
				// times from zero.
				entry.UpgradeStartedAt = time.Time{}
				// The upgrade landed, so any orphan-sweep retry budget spent
				// getting here is no longer relevant. Reset it, or a hive that
				// needed one sweep on each of three separate upgrades would be
				// declared permanently faulty on the third.
				entry.OrphanedUpgradeSweeps = 0
			} else if h.Upgrading && !payload.Upgrading && h.UpgradeTarget == "" {
				// Upgrading with no target (stale flag from config-only restart).
				entry.Upgrading = false
				entry.UpgradeTarget = ""
				entry.UpgradeStartedAt = time.Time{}
			} else if payload.UpgradeFailed {
				// The spoke just told us the upgrade FAILED. That is direct
				// evidence and must beat the inference below, which would
				// otherwise re-assert the stale Upgrading flag (same GitHash as
				// before is exactly what a failed upgrade looks like) and put the
				// permanent spinner straight back.
				entry.Upgrading = false
				entry.UpgradeTarget = ""
				entry.UpgradeStartedAt = time.Time{}
			} else if h.Upgrading && h.UpgradeTarget != "" {
				if entry.GitHash != h.GitHash && entry.GitHash != "" {
					entry.Upgrading = false
					entry.UpgradeTarget = ""
					entry.UpgradeStartedAt = time.Time{}
				} else {
					entry.Upgrading = true
					entry.UpgradeTarget = h.UpgradeTarget
					// Preserve the trigger timestamp — losing it here made
					// the stale-upgrade recovery in triggerAutoUpgrades()
					// unreachable (it saw a zero UpgradeStartedAt forever).
					entry.UpgradeStartedAt = h.UpgradeStartedAt
				}
			}
			// A true Upgrading flag must ALWAYS carry a start time. The chain
			// above only carries the clock forward for HUB-armed upgrades
			// (h.UpgradeTarget != ""); a spoke-REPORTED upgrade left the
			// rebuilt entry with a zero clock every beat, so the "Upgrading"
			// badge rendered without its elapsed counter and the stuck-upgrade
			// alert (which gates on a non-zero clock) was blind. Carry the
			// previous beat's clock forward when there is one — re-stamping a
			// live clock would repeat the #2725 reset-every-retry bug — and
			// stamp now only when no clock has ever existed.
			stampObservedUpgrade(&entry, h.UpgradeStartedAt)
			entry.UpgradeDrainUntil = parseUpgradeDrainUntil(payload.UpgradeDrainUntil, entry.UpgradeStartedAt, time.Now())
			// The restart-fallback note lives exactly as long as the latch: an
			// ordinary beat never repeats it, so carry it while the upgrade is
			// still in flight and let it drop with the latch on completion.
			if entry.Upgrading && entry.UpgradeRestartFallback == "" {
				entry.UpgradeRestartFallback = h.UpgradeRestartFallback
			}
			if !entry.Upgrading {
				entry.UpgradeRestartFallback = ""
			}
			// Sparkline history: sample every 15 min, keep 7 days (672 points)
			const sparkSampleInterval = 15 * 60 // seconds
			const sparkMaxPoints = 672
			now := time.Now().Unix()
			entry.IssueHistory = h.IssueHistory
			entry.PRHistory = h.PRHistory
			shouldSample := len(h.IssueHistory) == 0 || (now-h.IssueHistory[len(h.IssueHistory)-1].T) >= sparkSampleInterval
			if shouldSample {
				entry.IssueHistory = append(entry.IssueHistory, SparkPoint{T: now, V: entry.ActionableIssues})
				entry.PRHistory = append(entry.PRHistory, SparkPoint{T: now, V: entry.ActionablePRs})
				if len(entry.IssueHistory) > sparkMaxPoints {
					entry.IssueHistory = entry.IssueHistory[len(entry.IssueHistory)-sparkMaxPoints:]
				}
				if len(entry.PRHistory) > sparkMaxPoints {
					entry.PRHistory = entry.PRHistory[len(entry.PRHistory)-sparkMaxPoints:]
				}
			}
			// Older spokes omit this field; preserve the last reported name.
			if !hasSaaSRecord && payload.ProjectName == nil {
				entry.ProjectName = h.ProjectName
			}
			// Legacy and degraded beats can omit the field. An explicit empty
			// string from a current spoke clears the stored description.
			if payload.Description == nil {
				entry.Description = h.Description
			}
			// Same nil-preserving rule for the charter (#26148): an older
			// spoke or a cached beat omits it, a current spoke states it.
			if payload.Charter == nil {
				entry.CharterSpoke = h.CharterSpoke
			}
			// The hub operator's charter override survives the verbatim
			// rebuild — a spoke's heartbeat must never revert a fleet-side
			// re-scope or retirement (#26148).
			entry.CharterOverride = h.CharterOverride
			entry.refreshEffectiveCharter()
			s.registry.Hives[i] = entry
			found = true
			// Clear stale "error" status on SaaS hives that are actively heartbeating.
			if strings.HasPrefix(payload.HiveID, "hosted-") {
				if sh := loadSaaSHive(payload.HiveID); sh != nil && sh.Status == "error" {
					sh.Status = "running"
					sh.Error = ""
					_ = saveSaaSHive(sh)
				}
			}
			break
		}
	}
	const maxRegistryEntries = 200
	if !found {
		if strings.HasPrefix(payload.HiveID, "hosted-") || strings.HasPrefix(payload.HiveID, "saas-") {
			if loadSaaSHive(payload.HiveID) == nil {
				s.mu.Unlock()
				http.Error(w, "hosted/saas hive IDs can only be created via provisioning", http.StatusForbidden)
				return
			}
		}
		if len(s.registry.Hives) >= maxRegistryEntries {
			s.mu.Unlock()
			http.Error(w, "registry full", http.StatusServiceUnavailable)
			return
		}
		entry.RegisteredAt = time.Now().UTC().Format(time.RFC3339)
		// A brand-new entry has no override yet, but the effective fields
		// are computed the same way so every reader sees one rule (#26148).
		entry.refreshEffectiveCharter()
		now := time.Now().Unix()
		entry.IssueHistory = []SparkPoint{{T: now, V: entry.ActionableIssues}}
		entry.PRHistory = []SparkPoint{{T: now, V: entry.ActionablePRs}}
		// A brand-new hive whose FIRST heartbeat already reports Upgrading has
		// no previous beat to carry a clock from — stamp it now so the badge
		// never renders without its elapsed counter.
		stampObservedUpgrade(&entry, time.Time{})
		entry.UpgradeDrainUntil = parseUpgradeDrainUntil(payload.UpgradeDrainUntil, entry.UpgradeStartedAt, time.Now())
		s.registry.Hives = append(s.registry.Hives, entry)
	}
	s.registry.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	// Activity digest (#15951): stored only once the beat is authenticated and
	// accepted into the registry. Recorded while still holding s.mu so a
	// concurrent delete (which forgets under s.mu) cannot leave a stale digest
	// behind (#16010). activityStore.mu is a leaf lock, so taking it here is safe.
	activityAck := s.activity.record(payload.HiveID, payload.Activity, time.Now().UTC())
	s.mu.Unlock()

	// Timeline: record whatever changed on this beat. Nothing is written when
	// nothing changed, which is the common case — at ~2 min per beat and 42
	// hives, an event per beat would be pure noise.
	if hadPrev {
		s.recordHeartbeatTransitions(&prevEntry, &entry)
	} else {
		s.recordTimeline(entry.ID, TimelineCameOnline, "hive registered with the hub for the first time", "")
	}

	// Auth-health down-transition notification (#6558): ONE Slack DM to the
	// hive owner the moment auth_health enters "down", reusing the exact
	// notification plumbing notifyOwnerAccessRequest already uses (there is
	// no hub-side email sender). prevEntry is the zero value when hadPrev is
	// false (brand-new hive), whose AuthHealth is "" != down, so a hive that
	// heartbeats "down" on its very FIRST beat (a fresh restart inheriting an
	// already-broken credential) still notifies once, while a hive beating
	// "down" every 2 minutes for hours does not spam.
	if entry.AuthHealth == AuthHealthDown && prevEntry.AuthHealth != AuthHealthDown {
		s.notifyOwnerAuthHealthDown(entry)
	}

	// Sample the fleet-total token trend. Deliberately AFTER s.mu.Unlock():
	// sampleUsageHistory takes s.mu.RLock itself, and s.mu is a
	// non-reentrant sync.RWMutex, so calling it while the write lock is held
	// would deadlock every heartbeat.
	s.sampleUsageHistory(time.Now())

	s.requestSave()

	// Credit per-user "time in hive" from the spoke's active-session report.
	// Deliberately AFTER s.mu.Unlock() (like the timeline/token-trend work above):
	// it does per-user load-modify-write file I/O and must not serialize behind
	// the registry write lock. hadPrev==false (a brand-new hive) credits nothing —
	// there is no prior sample point to measure an interval against.
	s.creditActiveSessionTime(&prevEntry, hadPrev, payload.ActiveSessionUsers, payload.EngagedSessionUsers)

	// Fold the spoke's per-user last-real-action timestamps into the user
	// records. Unlike time crediting this needs no prior beat — a timestamp is
	// absolute — so it runs even on a hive's first heartbeat. Also after
	// Unlock(): per-user file I/O.
	s.applyUserLastActions(payload.UserLastActions)

	// Store heartbeat-reported cluster health so the hub can use it as a
	// fallback when it cannot reach the cluster directly via kubectl.
	if payload.ClusterHealth != nil && entry.ClusterID != "" {
		now := time.Now()
		stored := false
		s.heartbeatHealthMu.Lock()
		prev := s.heartbeatHealth[entry.ClusterID]
		if shouldReplaceHeartbeatHealth(prev, payload.ClusterHealth, now) {
			s.heartbeatHealth[entry.ClusterID] = &HeartbeatHealthEntry{
				Report:     payload.ClusterHealth,
				ReceivedAt: now,
			}
			stored = true
		}
		s.heartbeatHealthMu.Unlock()
		s.logger.Debug("received heartbeat cluster health",
			"hive_id", payload.HiveID,
			"cluster_id", entry.ClusterID,
			"nodes", len(payload.ClusterHealth.Nodes),
			"node_health_error", payload.ClusterHealth.NodeHealthError,
			"stored", stored,
		)
	}

	// Check if a pending webhook matches this heartbeat's pending install flag.
	if payload.PendingGitHubAppInstall {
		s.checkPendingWebhookMatch(payload.Org, payload.HiveID)
	}

	s.logger.Info("audit: hub heartbeat received",
		"hive_id", payload.HiveID,
		"org", payload.Org,
		"acmm_level", payload.ACMMLevel,
		"agents", len(payload.Agents),
	)

	// Build the heartbeat response with version info for all spokes.
	branch := s.upgradeBranchOrDefault(payload.GitBranch)
	latestSHA := getLatestSHAForBranch(branch)
	resp := HeartbeatResponse{
		OK:         true,
		HubGitHash: s.hubGitHash,
		LatestSHA:  latestSHA,
	}
	resp.SelfExperimentFlag = s.selfExperimentFlagForHeartbeat(payload.HiveID, payload.SelfExperimentsOptIn)
	resp.ActivityETag = activityAck
	resp.ActivityEventsAck = s.activity.eventsAck(payload.HiveID)
	resp.Protocol = heartbeatProtocolAckFor(payload.Protocol)
	s.applyPermissionsManifest(&resp, &payload)

	if entry.IsPublic != payload.IsPublic {
		resp.IsPublic = &entry.IsPublic
	}

	// Deliver the hub's authoritative access list so heartbeat-only spokes
	// (which authorize their own logins) stay in sync with Manage Access grants.
	// Only for hives the hub actually has a SaaS record for; a bare non-SaaS
	// spoke gets nothing and keeps its own configured allowlist.
	if authUsers, authNames := authorizedUsersAndNamesForHiveID(payload.HiveID); authUsers != nil {
		resp.AuthorizedUsers = authUsers
		resp.AuthorizedUserNames = authNames
	}

	// Deliver the claimed project's real org/repos/ACMM so a spoke that was
	// assigned a pre-provisioned placeholder reconciles its running project
	// config. Mirrors AuthorizedUsers: the hub keeps sending it every beat
	// until the spoke reports the matching project. This is the ONLY channel
	// that reaches heartbeat-only clusters (the heartbeat-only cluster) — the hub cannot push
	// config there over kubectl. A nil return means "spoke already matches, or
	// no SaaS record / still a placeholder" — send nothing.
	// Org/repos/primary_repo/ACMM are operator-controlled on the spoke dashboard
	// once a hive is claimed, so the spoke's reported values are authoritative:
	// adopt them into meta every beat. This runs BEFORE the reconcile below,
	// which now only delivers the vanity URL. Without it, an operator's dashboard
	// edit (repos or level) is reverted every heartbeat — the spyre / Joe Runde
	// bug. (No-op for unclaimed placeholders and for empty/zero reported values.)
	s.adoptSpokeProjectConfig(payload.HiveID, payload.Org, payload.Repos, payload.PrimaryRepo, clampInt(payload.ACMMLevel, 0, 6))

	// FORGE IS PER-HIVE: a hive's forge comes from its own recorded github_host
	// (empty = public github.com), never from its cluster's default — a cluster
	// hosts hives of both forges. The per-beat blank-fill-from-cluster and the
	// cluster-keyed "GHE guard" that used to run here are gone: on 2026-08-05
	// the guard rewrote github_host on every heartbeat-only-cluster hive whose spoke reported
	// the public App — github.com projects included — and 9 spokes were flipped
	// onto an App that 404'd every token mint.
	//
	// Repair a persisted host that is set but WRONG from the forge the spoke
	// actually reports it runs against (public→GHE only, never demoting a legit
	// public pin, and never trusting a spoke whose App auth is failing). Closes
	// the vllmd-06 class: meta said github.com while the spoke ran api_url
	// github.ibm.com.
	s.reconcileGitHubHostFromSpoke(&payload)
	// Restore a github_host the cluster-keyed guard STOMPED: a claimed hive
	// whose provision request explicitly records public github.com, whose meta
	// now says GHE, and whose spoke is failing App auth on that GHE forge, gets
	// its recorded host set back to github.com — after which the per-hive
	// identity reconcile below re-delivers its public App on this same beat.
	// No-op (and silent) for every hive not in that exact state.
	s.repairMisflippedForgeFromRequest(&payload)

	// Close the FORGE handshake before building the project config, so the beat
	// on which the spoke first reports the requested host is also the beat the
	// push stops. Ordering matters for the same reason it does above: doing this
	// after projectConfigForHiveID would re-send an api_url that has already
	// landed. No-op (and silent) for every hive with no outstanding switch,
	// which is all of them until an operator runs one.
	s.adoptSpokeForgeFromHeartbeat(&payload)

	// Retroactively mint the vanity host for a hive CLAIMED BEFORE the vanity
	// feature existed. VanityURL is otherwise written only at assign time, so
	// those hives would display and open their raw placeholder host forever.
	// No-op for unclaimed placeholders and hives that already have a vanity URL.
	//
	// ASYNC, deliberately. The repair shells out to kubectl against the hive's
	// cluster (existingVanityHost, then addVanityHostToIngress), and on a
	// cluster the hub cannot reach (the heartbeat-only cluster is heartbeat-only/firewalled) each
	// call blocks until its TCP dial times out — ~90s per beat observed live.
	// The spoke's heartbeat client gives up after heartbeatTimeout (10s), so
	// running the repair synchronously here meant EVERY response built below —
	// including the claimed-project config that is the ONLY channel by which an
	// assignment can reach a heartbeat-only spoke — was written to a connection
	// the spoke had already abandoned. The claim never landed, the spoke kept
	// reporting its placeholder org, and the assignStuckResetTimeout sweep
	// auto-reset the assignment at 15m, every time (the vllmd-14 wedge; EPM and
	// vllmd-13 before it). Backgrounding the repair trades the same-beat URL
	// push (the URL now lands on a later beat, once minted) for a response the
	// spoke actually receives — and on unreachable clusters the repair never
	// succeeded anyway.
	s.kickVanityURLRepairAsync(payload.HiveID)

	if projCfg := projectConfigForHiveID(payload.HiveID, payload.Org, payload.Repos, payload.PrimaryRepo, payload.ACMMLevel, payload.DashboardURL, payload.GitHubAPIURL); projCfg != nil {
		resp.ProjectConfig = projCfg
		s.logger.Info("heartbeat: delivering claimed project config to spoke",
			"hive_id", payload.HiveID,
			"org", projCfg.Org,
			"primary_repo", projCfg.PrimaryRepo,
			"acmm_level", projCfg.ACMMLevel,
		)
	}

	// Deliver a funded OpenRouter gateway to a firewalled/heartbeat-only spoke.
	// Re-offered until the spoke REPORTS the gateway back, then cleared. The key
	// value is never logged. Draining on send instead made this at-most-once for
	// something already paid for — see pendingGatewayFor.
	if gw := s.pendingGatewayFor(payload.HiveID, payload.GatewayNames); gw != nil {
		resp.PendingGateway = gw
		s.logger.Info("heartbeat: delivering funded gateway to spoke",
			"hive_id", payload.HiveID, "gateway", gw.Name, "default_model", gw.DefaultModel)
	}

	// Deliver the hub-known cluster id to a spoke that reports none. Spokes
	// provisioned before the template rendered hub.cluster_id / HIVE_CLUSTER_ID
	// (#11432) never attach cluster_health, and on pull_only clusters the hub
	// cannot re-render their Deployments — the heartbeat is the only channel.
	if cid := heartbeatClusterIDToDeliver(saasClusterID, payload.ClusterID); cid != "" {
		resp.ClusterID = cid
		s.logger.Info("heartbeat: delivering cluster_id to spoke that reports none",
			"hive_id", payload.HiveID, "cluster_id", cid)
	}

	// Deliver the cluster's host_aliases on every beat so the spoke converges
	// its own Deployment, including on push-reported clusters the hub cannot
	// patch (#18637). Keyed on the SaaS record's cluster, never the report.
	resp.HostAliases = s.hostAliasesForHeartbeat(saasClusterID)

	// Check if the hive should self-upgrade via heartbeat response.
	//
	// Three upgrade paths, all controlled by a single toggle:
	//   1. Spoke-managed: ConfigMap auto_upgrade=true, hub has no SaaS record.
	//      Hub sends UpgradeTo in every heartbeat when SHA differs.
	//   2. Hub-managed (kubectl reachable): SaaS AutoUpgrade=true.
	//      triggerAutoUpgrades() does "kubectl rollout restart". No UpgradeTo
	//      sent — avoids pod dying before replacement is Ready (503 window).
	//   3. Hub-managed (kubectl unreachable): SaaS AutoUpgrade=true but
	//      kubectl failed. triggerAutoUpgrades() adds hive to
	//      s.heartbeatUpgrade; the next heartbeat sends UpgradeTo as fallback.
	spokeManaged := payload.AutoUpgrade
	saasHive := loadSaaSHive(payload.HiveID)
	if saasHive != nil && saasHive.AutoUpgrade {
		spokeManaged = false
	}

	// Admin kill switch (upgrade_pause.go): while spoke upgrades are paused,
	// this handler must not DELIVER any image change — no UpgradeTo, no
	// SwitchToTag, no tracked-channel re-arm. Completion CLEARING below still
	// runs (a spoke that already landed somewhere must not stay latched), and
	// armed targets are left in place so resuming delivers them again.
	spokePauseSw, spokeUpgradesPausedNow := s.spokeUpgradesPaused()
	// Digest pin (digest_pin.go, #6267): a pinned hive is held at an immutable
	// digest by an operator's explicit decision, independent of the admin
	// pause. Every image directive below - the tracked-channel re-arm, an
	// armed SwitchToTag, an UpgradeTo of either flavour - is withheld while it
	// holds. The pin is lifted only by handleUnpinDigest, never by a beat.
	digestPinnedNow := saasHive.DigestPinned()

	// Pending branch switch (image-tag change) delivered via heartbeat for
	// clusters the hub can't kubectl-reach. Takes precedence over a plain
	// SHA upgrade. Cleared when the spoke reports running that tag's build.
	s.mu.RLock()
	switchTag := s.heartbeatSwitchTag[payload.HiveID]
	hbTarget := s.heartbeatUpgrade[payload.HiveID]
	s.mu.RUnlock()
	// Durable channel tracking: heartbeatSwitchTag is in-memory, so a hub
	// restart mid-switch silently dropped the delivery and stranded the hive
	// on its old tag while the pill kept promising the channel (the persisted
	// tracked_channel survives; the directive did not). Re-arm from the
	// hive record whenever the spoke's REPORTED image tag disagrees with its
	// tracked channel. Guards: a reported ImageRef (unknown means we cannot
	// tell drift from a stale cache — do not roll pods on a guess) and a
	// non-upgrading spoke (mid-roll, the old pod still reports the old tag;
	// re-arming would stamp a fresh restart-at annotation and re-roll the
	// pod every beat). Also self-heals the delivered-upgrade-overwrote-the-
	// channel-tag drift, not just hub restarts.
	// The pause guard leads: a re-arm IS a delivery decision (the very next
	// branch would put the tag on the wire), and the aggressive self-healing
	// here is exactly what an admin reaching for the kill switch needs stopped.
	// The pin guard sits beside the pause guard for the same reason: a
	// digest-pinned Deployment reports no tag at all, so without it every
	// beat of a rolled-back channel hive read as drift and was "healed" back
	// onto the channel head - the rollback silently reverting (#6267).
	if digestPinnedNow && switchTag == "" && isReleaseChannel(saasHive.TrackedChannel) && payload.ImageRef != "" {
		s.logger.Debug("heartbeat: tracked-channel re-arm skipped - hive is pinned to a digest",
			"hive_id", payload.HiveID, "channel", saasHive.TrackedChannel,
			"pinned_digest", saasHive.DigestPin.Digest, "pinned_by", saasHive.DigestPin.By,
			"reported_image", payload.ImageRef)
	}
	// A follower on the SHA tag it was just sent as UpgradeTo is pinned there
	// on purpose: a current spoke pins every instructed upgrade to the target's
	// per-SHA image, whether or not the channel carries it, so a roll never
	// rides the moving channel tag (#10719, #26212). Switching it back now would
	// roll the pod a second time onto that moving tag; the next upgrade patches
	// SHA → SHA in a single roll and never returns to the channel tag. The
	// sent-pin record is in memory only, so after a hub restart this guard is
	// gone and the re-arm below moves a settled follower back onto the channel
	// tag once.
	pinnedToSentTarget := saasHive != nil && isReleaseChannel(saasHive.TrackedChannel) &&
		s.channelPinSentMatches(payload.HiveID, saasHive.TrackedChannel, imageTagOf(sanitizeImageRef(payload.ImageRef)))
	if pinnedToSentTarget && switchTag == "" && !payload.Upgrading {
		s.logger.Debug("heartbeat: tracked-channel re-arm skipped - follower is pinned to the upgrade target it was sent",
			"hive_id", payload.HiveID, "channel", saasHive.TrackedChannel, "reported_image", payload.ImageRef)
	}
	if switchTag == "" && payload.ImageRef != "" {
		// Drop a sent record retained by a digest-only settle once the
		// reported tag has converged, so it cannot vouch for a later switch.
		s.mu.Lock()
		if sent, ok := s.heartbeatSwitchSent[payload.HiveID]; ok && imageTagOf(sanitizeImageRef(payload.ImageRef)) == sent.Tag {
			delete(s.heartbeatSwitchSent, payload.HiveID)
		}
		s.mu.Unlock()
	}
	if !spokeUpgradesPausedNow && !digestPinnedNow && switchTag == "" && saasHive != nil && isReleaseChannel(saasHive.TrackedChannel) &&
		!payload.Upgrading && payload.ImageRef != "" && !pinnedToSentTarget &&
		imageTagOf(sanitizeImageRef(payload.ImageRef)) != saasHive.TrackedChannel &&
		!s.switchSettledByDigest(payload.HiveID, saasHive.TrackedChannel, payload.ImageDigest, time.Now()) {
		switchTag = saasHive.TrackedChannel
		s.mu.Lock()
		s.heartbeatSwitchTag[payload.HiveID] = switchTag
		s.mu.Unlock()
		s.logger.Info("heartbeat: re-armed channel switch from tracked_channel",
			"hive_id", payload.HiveID, "channel", switchTag,
			"reported_image", payload.ImageRef)
	}
	if switchTag != "" {
		// Clear once the spoke reports it runs the target tag. The reported
		// deployment ImageRef is the authoritative signal and works for every
		// switch shape — "<branch>-latest" AND bare channel tags ("stable"),
		// whose completion the branch inference below can never detect: a
		// channel image heartbeats its baked-in branch ("v4"), which maps to
		// "v4-latest", not "stable", so a completed channel switch would be
		// re-instructed forever. The branch inference stays as the fallback
		// for older spokes whose heartbeat omits image_ref.
		switchDone := payload.ImageRef != "" && imageTagOf(payload.ImageRef) == switchTag
		// Digest-verifiable switch completion (#26127): for a release-channel
		// switch, a spoke that reports the digest its pod actually runs
		// settles the switch as soon as that digest matches the digest the
		// channel currently resolves to — the running pod IS the channel's
		// image even while the beat's ImageRef still names the old tag (the
		// old pod answering mid-rollout) or the deployment is mid-switch.
		// Falls back to the tag and branch checks whenever the spoke reports
		// no digest or the channel is unresolved, so an old spoke keeps
		// today's completion behaviour exactly. Reads the resolved channel
		// cache (peekChannelTargets), never a fresh GHCR round-trip: the
		// heartbeat path must not block on a registry.
		switchDigestDone := s.switchSettledByDigest(payload.HiveID, switchTag, payload.ImageDigest, time.Now())
		// git_branch is completion evidence ONLY for a spoke too old to report
		// its image ref. A release-channel image is built from a branch, so a
		// :stable spoke reports git_branch "v4" while its Deployment still
		// tracks :stable; accepting that for a stable→v4 switch declared the
		// switch complete on the first beat, cleared the latch, and left the
		// Deployment on :stable forever (kalantar-msb, 2026-09-09) — the
		// branch tip then looked "27 behind" and could never be reached.
		legacyBranchDone := payload.ImageRef == "" && payload.GitBranch != "" && branchToTag(payload.GitBranch)+"-latest" == switchTag
		if switchDone || switchDigestDone || legacyBranchDone {
			s.mu.Lock()
			delete(s.heartbeatSwitchTag, payload.HiveID)
			// A digest-only settle leaves the reported tag behind. Keep the
			// sent record: it stops the re-arm until switchResendInterval has
			// passed, and then the tag is sent again. It is dropped once the
			// reported tag converges (above).
			if switchDone || legacyBranchDone {
				delete(s.heartbeatSwitchSent, payload.HiveID)
			}
			for i := range s.registry.Hives {
				if s.registry.Hives[i].ID == payload.HiveID {
					s.clearUpgradeLatch(i)
					break
				}
			}
			s.mu.Unlock()
			s.logger.Info("heartbeat: spoke branch switch complete",
				"hive_id", payload.HiveID, "branch", payload.GitBranch)
		} else if spokeUpgradesPausedNow {
			// Kill switch: keep the armed tag but do not put it on the wire.
			s.logger.Debug("heartbeat: switch instruction withheld — spoke upgrades are paused",
				"hive_id", payload.HiveID, "tag", switchTag,
				"paused_by", spokePauseSw.By, "paused_at", spokePauseSw.At)
		} else if digestPinnedNow {
			// A switch armed before the pin would overwrite the digest.
			s.logger.Debug("heartbeat: switch instruction withheld - hive is pinned to a digest",
				"hive_id", payload.HiveID, "tag", switchTag,
				"pinned_digest", saasHive.DigestPin.Digest, "pinned_by", saasHive.DigestPin.By)
		} else if sent, recent := s.switchRecentlySent(payload.HiveID, switchTag, time.Now()); recent {
			// Already on the wire for this tag within the resend window. The
			// spoke that answers this beat is the OLD pod — it reports the old
			// tag until the new pod is Ready and replaces it — so re-sending
			// now would only re-stamp the Deployment and kill the new pod
			// mid-init (see heartbeatSwitchSent). A spoke whose PATCH actually
			// failed gets the tag again once the window elapses.
			s.logger.Debug("heartbeat: switch instruction withheld — sent recently, letting the rollout land",
				"hive_id", payload.HiveID, "tag", switchTag, "sent_at", sent.At, "resend_after", switchResendInterval)
		} else {
			resp.SwitchToTag = switchTag
			s.mu.Lock()
			// Lazily initialised: test fixtures (and any HubServer built
			// outside NewHubServer) leave this map nil.
			if s.heartbeatSwitchSent == nil {
				s.heartbeatSwitchSent = make(map[string]switchSend)
			}
			s.heartbeatSwitchSent[payload.HiveID] = switchSend{Tag: switchTag, At: time.Now()}
			s.mu.Unlock()
			s.logger.Info("heartbeat: instructing spoke to switch branch image",
				"hive_id", payload.HiveID, "tag", switchTag)
		}
	}
	if hbTarget != "" && (sameCommit(payload.GitHash, hbTarget) || (latestSHA != "" && sameCommit(payload.GitHash, latestSHA)) || commitAtOrAheadOfTarget(payload.GitHash, hbTarget, s.logger)) {
		// Spoke already at the target, at latest, or at a commit AHEAD of the
		// target — clear the fallback entry. sameCommit tolerates short/full
		// SHA length mismatch (hub stores a 7-char short SHA; a spoke may
		// report a longer one) so a hive already at HEAD is not told to
		// upgrade forever. The at-or-ahead ancestry check is what actually
		// drains a STALE pin for a floating-tag hive: its re-pull landed past
		// the target while the branch advanced again, so its hash matches
		// neither target nor latest, and without this the hub re-sends the
		// same unreachable UpgradeTo on every beat — the spoke re-rolls its
		// pod and re-latches "Upgrading" forever (the vllmd-13 wedge).
		s.mu.Lock()
		delete(s.heartbeatUpgrade, payload.HiveID)
		s.mu.Unlock()
		hbTarget = ""
	}

	// Delivery-time guard for the hub-managed fallback: whatever armed
	// hbTarget, a spoke on a release channel can only land on the commit its
	// channel tag carries. If the armed target is anything else (a branch tip
	// armed before #6294, or by a path that still reads the tip), re-aim it at
	// the channel's commit — or drain it when the spoke is already there.
	// Without this a :stable spoke armed at the v4 tip re-pulls :stable, comes
	// back on the same commit, and is re-told to upgrade on every beat:
	// "Upgrading" forever, ✓ on the SHA (12 spokes on 2026-09-09).
	var hbReach upgradeReachability
	if hbTarget != "" && payload.GitHash != "" {
		trackedChannel := ""
		if saasHive != nil {
			trackedChannel = saasHive.TrackedChannel
		}
		if channel := spokeReleaseChannel(payload.ImageRef, trackedChannel); channel != "" {
			reach := s.reachableUpgradeTarget(branch, payload.ImageRef, trackedChannel)
			hbReach = reach
			switch {
			case !reach.Resolved || reach.SHA == "":
				// Unknown reachable set: do not deliver a target we cannot vouch for.
				s.logger.Warn("heartbeat: hub-managed upgrade withheld — the spoke's release channel did not resolve to a commit",
					"hive_id", payload.HiveID, "channel", channel, "armed_target", hbTarget)
				hbTarget = ""
			case sameCommit(payload.GitHash, reach.SHA) || commitAtOrAheadOfTarget(payload.GitHash, reach.SHA, s.logger):
				if !sameCommit(payload.GitHash, reach.SHA) {
					// The armed target is being re-aimed at the channel, and the
					// spoke already runs a DESCENDANT of what the channel carries.
					// Delivering the channel commit here would roll the hive
					// backwards. Refuse explicitly — a silent drain left operators
					// reading the resulting roll as "rolled externally" with no
					// record of why.
					s.logger.Warn("heartbeat: refusing to instruct an older target — the spoke is ahead of its release channel's commit; draining the armed upgrade instead of rolling the hive back",
						"hive_id", payload.HiveID, "channel", channel,
						"running", payload.GitHash, "channel_sha", reach.SHA, "armed_target", hbTarget)
				}
				s.logger.Info("heartbeat: draining hub-managed upgrade — spoke is at its release channel's commit",
					"hive_id", payload.HiveID, "channel", channel, "current", payload.GitHash, "armed_target", hbTarget)
				s.mu.Lock()
				delete(s.heartbeatUpgrade, payload.HiveID)
				for i := range s.registry.Hives {
					if s.registry.Hives[i].ID == payload.HiveID {
						s.clearUpgradeLatch(i)
						break
					}
				}
				s.mu.Unlock()
				hbTarget = ""
			case !commitOrderProvenNewer(payload.GitHash, reach.SHA, s.logger):
				// The channel's commit is not provably ahead of what the hive
				// runs, whether or not the armed target already names it, so
				// delivering it could hand the spoke a rollback. Withhold this
				// beat; the resolve this call kicked decides the next one. The
				// armed entry itself is left intact.
				s.logger.Debug("heartbeat: hub-managed upgrade withheld — the channel's commit is not proven newer than the running build",
					"hive_id", payload.HiveID, "channel", channel,
					"running", payload.GitHash, "channel_sha", reach.SHA, "armed_target", hbTarget)
				hbTarget = ""
			default:
				s.logger.Info("heartbeat: re-aiming hub-managed upgrade at the spoke's release channel",
					"hive_id", payload.HiveID, "channel", channel, "armed_target", hbTarget, "reachable", reach.SHA)
				s.mu.Lock()
				s.heartbeatUpgrade[payload.HiveID] = reach.SHA
				for i := range s.registry.Hives {
					if s.registry.Hives[i].ID == payload.HiveID {
						s.registry.Hives[i].UpgradeTarget = reach.SHA
						break
					}
				}
				s.mu.Unlock()
				hbTarget = reach.SHA
			}
		}
	}
	if hbTarget != "" {
		var cluster *ClusterConfig
		if saasHive != nil {
			cluster = s.clusterForHive(saasHive)
		}
		kubectlReachable := cluster != nil && cluster.KubectlReachable()
		s.mu.RLock()
		lastDirectPatch := s.heartbeatFallbackDirectPatch[payload.HiveID]
		s.mu.RUnlock()
		shouldPatch, directPatchReason := shouldPatchHeartbeatFallbackDirectly(heartbeatFallbackDirectPatchInput{
			HubManaged:       saasHive != nil && !spokeManaged,
			Paused:           spokeUpgradesPausedNow,
			DigestPinned:     digestPinnedNow,
			KubectlReachable: kubectlReachable,
			Target:           hbTarget,
			Current:          payload.GitHash,
			UpgradeStarted:   entry.UpgradeStartedAt,
			Now:              time.Now(),
			LastPatch:        lastDirectPatch,
		})
		if shouldPatch {
			attempts := lastDirectPatch.Attempts + 1
			now := time.Now()
			s.mu.Lock()
			if s.heartbeatFallbackDirectPatch == nil {
				s.heartbeatFallbackDirectPatch = make(map[string]heartbeatFallbackDirectPatchRecord)
			}
			s.heartbeatFallbackDirectPatch[payload.HiveID] = heartbeatFallbackDirectPatchRecord{
				Target:   hbTarget,
				At:       now,
				Attempts: attempts,
			}
			s.mu.Unlock()
			s.logger.Info("heartbeat fallback exhausted — patching Deployment image directly",
				"hive_id", payload.HiveID,
				"from", payload.GitHash,
				"to", hbTarget,
				"attempts", attempts)
			if err := s.patchHeartbeatFallbackDirectly(saasHive, cluster, hbTarget); err != nil {
				s.logger.Warn("heartbeat fallback direct Deployment patch failed",
					"hive_id", payload.HiveID,
					"from", payload.GitHash,
					"to", hbTarget,
					"attempts", attempts,
					"reason", directPatchReason,
					"error", err)
			}
		}
	}

	// Chase-latest target for a spoke-managed hive, resolved through the tag
	// its Deployment actually tracks (#5994). A spoke on :stable can only ever
	// land on the digest :stable carries, so answering every beat with branch
	// HEAD told 90 of 97 spokes to reach a commit the soak policy is
	// deliberately withholding — and re-told them on the next beat, forever.
	//
	// resp.LatestSHA above is deliberately NOT changed: it answers "how far has
	// this branch moved", which the dashboard's behind-count needs, and is a
	// different question from "what can this spoke reach".
	//
	// Computed before the chain rather than inside it so the fall-through order
	// is unchanged: a spoke-managed hive that needs no upgrade still yields to
	// the armed kubectl-fallback target below, exactly as it did when this was
	// a single inline condition.
	spokeManagedTarget, spokeManagedChannel := "", ""
	var spokeManagedReach upgradeReachability
	if spokeManaged && !spokeUpgradesPausedNow && !digestPinnedNow && payload.GitHash != "" {
		trackedChannel := ""
		if saasHive != nil {
			trackedChannel = saasHive.TrackedChannel
		}
		reach := s.reachableUpgradeTarget(branch, payload.ImageRef, trackedChannel)
		switch {
		case !reach.Resolved:
			// The spoke tracks a channel we could not resolve. Instruct nothing
			// rather than guessing branch HEAD — see reachableUpgradeTarget.
			s.logger.Warn("heartbeat: upgrade instruction withheld — the spoke's release channel did not resolve to a commit",
				"hive_id", payload.HiveID, "channel", reach.Channel, "branch", branch,
				"image_ref", payload.ImageRef)
		case reach.SHA == "" || sameCommit(payload.GitHash, reach.SHA):
			// Nothing verified to move to, or already there.
		case reach.Channel != "" && !commitOrderProvenNewer(payload.GitHash, reach.SHA, s.logger):
			// Either the spoke is at or ahead of the channel's commit (the
			// instruction would be a downgrade), or the ancestry is not resolved
			// yet. Both withhold: a channel target can move backwards (see
			// channelTargetFloor), so "not resolved yet" must never be read as
			// permission to roll. The resolve this call kicks answers on the next
			// beat, so a genuinely-behind hive is at most one beat late.
			s.logger.Debug("heartbeat: no upgrade — spoke is at or ahead of its release channel, or the comparison is not resolved yet",
				"hive_id", payload.HiveID, "channel", reach.Channel,
				"current", payload.GitHash, "channel_sha", reach.SHA)
		default:
			spokeManagedTarget, spokeManagedChannel = reach.SHA, reach.Channel
			spokeManagedReach = reach
		}
	}

	if spokeUpgradesPausedNow {
		// Kill switch: no UpgradeTo of any flavour — spoke-managed chase-latest
		// or the armed kubectl fallback. Heartbeat is otherwise answered
		// normally; the armed target survives for resume.
		if hbTarget != "" || spokeManaged {
			s.logger.Debug("heartbeat: upgrade instruction withheld — spoke upgrades are paused",
				"hive_id", payload.HiveID,
				"paused_by", spokePauseSw.By, "paused_at", spokePauseSw.At)
		}
	} else if digestPinnedNow {
		// A pinned Deployment must not be told to re-pull: the spoke's
		// self-upgrade rolls the pod onto whatever the image resolves to, and
		// an armed hub-managed target would re-tag it off the digest.
		if hbTarget != "" || spokeManaged {
			s.logger.Debug("heartbeat: upgrade instruction withheld - hive is pinned to a digest",
				"hive_id", payload.HiveID,
				"pinned_digest", saasHive.DigestPin.Digest, "pinned_by", saasHive.DigestPin.By)
		}
	} else if spokeManagedTarget != "" {
		resp.UpgradeTo = spokeManagedTarget
		if req, ok := s.upgradeInterrupts.pending(payload.HiveID, time.Now()); ok && req.appliesTo(spokeManagedTarget) {
			resp.UpgradeInterrupt = true
		}
		resp.UpgradeChannelTag = s.noteChannelUpgradeSent(payload.HiveID, spokeManagedReach, spokeManagedTarget)
		s.logger.Info("heartbeat: instructing spoke-managed hive to upgrade",
			"hive_id", payload.HiveID,
			"from", payload.GitHash,
			"to", spokeManagedTarget,
			"channel", spokeManagedChannel,
			"channel_tag_carries_target", resp.UpgradeChannelTag != "",
		)
	} else if hbTarget != "" && !sameCommit(payload.GitHash, hbTarget) {
		resp.UpgradeTo = hbTarget
		if req, ok := s.upgradeInterrupts.pending(payload.HiveID, time.Now()); ok && req.appliesTo(hbTarget) {
			resp.UpgradeInterrupt = true
		}
		resp.UpgradeChannelTag = s.noteChannelUpgradeSent(payload.HiveID, hbReach, hbTarget)
		s.logger.Info("heartbeat: instructing hub-managed hive to upgrade (kubectl fallback)",
			"hive_id", payload.HiveID,
			"from", payload.GitHash,
			"to", hbTarget,
			"channel_tag_carries_target", resp.UpgradeChannelTag != "",
		)
	}

	// Descriptive upgrade posture for the spoke's dashboard (#7262). Always
	// computed from the same inputs the instruction chain above used, so the
	// spoke's "N behind"/target line agrees with the hub card by construction.
	// Deliberately AFTER the chain: hbTarget here is the re-aimed/drained value.
	resp.UpgradePolicy = s.heartbeatUpgradePolicy(&payload, saasHive, spokeManaged, spokeUpgradesPausedNow, branch, hbTarget)

	if s.restartSpokeForHeartbeat(payload.HiveID) {
		resp.RestartSpoke = true
		s.logger.Info("heartbeat: delivering spoke restart", "hive_id", payload.HiveID, "reporter", payload.Reporter)
	}
	// Intent before the kill (#15788): a hub-managed hive learns here that
	// its pod is being rolled, so its dashboard shows the upgrade animation
	// with the target instead of a bare "reconnecting" once the pod dies.
	resp.UpgradeAnnounce = heartbeatUpgradeAnnounce(heartbeatUpgradeAnnounceInput{
		HubManaged:             saasHive != nil && !spokeManaged,
		LatchOpen:              entry.Upgrading,
		Target:                 entry.UpgradeTarget,
		Current:                payload.GitHash,
		SpokeReportedUpgrading: payload.Upgrading,
		Restart:                resp.RestartSpoke,
	})

	if ghCfg := s.pendingAppIdentityForHeartbeat(&payload); ghCfg != nil {
		resp.GitHubAppConfig = ghCfg
		s.logger.Info("heartbeat: delivering github app config to spoke",
			"hive_id", payload.HiveID,
			"app_id", ghCfg.AppID,
			"installation_id", ghCfg.InstallationID,
		)
	} else if keyCfg := s.appKeySyncForHeartbeat(&payload); keyCfg != nil {
		// No one-shot config queued (webhook install, manual push), so fall
		// through to the standing per-cluster reconcile: a spoke holding the
		// wrong App key — or none — is corrected onto its cluster's key. This is
		// deliberately the LOWER-priority branch: a config queued for a specific
		// hive is a targeted operator/webhook action and must not be displaced
		// by the fleet-wide default.
		resp.GitHubAppConfig = keyCfg
	}

	// Optional SECOND App key (#4815), targeted at this hive alone.
	//
	// Runs INDEPENDENTLY of the two branches above rather than inside either,
	// because the primary reconcile's steady state is "push nothing" — a healthy
	// hive already holding the right primary key gets no GitHubAppConfig at all,
	// and nesting this there would make the secondary key undeliverable to
	// exactly the healthy hives that are supposed to receive it. It attaches to
	// whatever config those branches produced, or creates an otherwise-empty one
	// whose zero AppID/InstallationID and empty PrivateKey the spoke reads as
	// "not speaking to those fields".
	//
	// Every hive without a SecondaryAppID — the whole fleet today — returns nil
	// from the resolver and this block is a no-op: no new field, no new state,
	// no change to the payload.
	if secCfg := s.secondaryAppKeyForHeartbeat(&payload); secCfg != nil {
		if resp.GitHubAppConfig == nil {
			resp.GitHubAppConfig = &HeartbeatGitHubAppConfig{}
		}
		resp.GitHubAppConfig.SecondaryKey = secCfg
	}

	// Per-hive webhook relay key (#17911), attached the same independent way as
	// the secondary key: it rides whatever config the branches above produced,
	// or an otherwise-empty one, and only until the spoke reports holding it.
	if relayKey := s.webhookRelayKeyForHeartbeat(&payload); relayKey != "" {
		if resp.GitHubAppConfig == nil {
			resp.GitHubAppConfig = &HeartbeatGitHubAppConfig{}
		}
		resp.GitHubAppConfig.WebhookRelayKey = relayKey
		s.logger.Info("heartbeat: delivering webhook relay key to spoke",
			"hive_id", payload.HiveID,
			"fingerprint", webhookRelayKeyFingerprint(relayKey),
			"spoke_fingerprint", payload.WebhookRelayKeyFingerprint,
		)
	}

	// SECURITY (C1/N3, CWE-200/639): the fleet-wide additional-key broadcast that
	// once ran here was removed. It attached every OTHER tenant's App private key
	// to every heartbeat, and — because the handler trusts the body-supplied
	// hive_id (all hives share one bearer) — let any caller pull the whole fleet's
	// keys by asserting any hive_id. The spoke's PRIMARY (cluster) key and any
	// targeted operator/webhook identity are delivered above via
	// appKeySyncForHeartbeat and pendingAppIdentityForHeartbeat; a hive is never
	// handed a key for an App it is not currently assigned. See the removed
	// attachMissingAppKeys/additionalAppKeysForSpoke in cluster_app_key.go.

	s.hubBannersMu.RLock()
	if banner, ok := s.hubBanners[payload.HiveID]; ok {
		resp.HubBanner = &HubBanner{
			ID:      banner.ID,
			Message: banner.Message,
			Color:   banner.Color,
		}
	}
	s.hubBannersMu.RUnlock()

	// User-journey nudge. An admin-sent banner always wins: a human took the
	// trouble to target this hive, so an automated reminder must not displace
	// it. Journey nudges therefore only fill an empty slot (or replace a
	// previous journey banner, which is this subsystem's own to update).
	if resp.HubBanner == nil || isJourneyBanner(resp.HubBanner.ID) {
		if jb := s.journeyBannerFor(payload.HiveID, time.Now()); jb != nil {
			resp.HubBanner = jb
		}
	}
	if resets := pendingAgentRestartResetsForHeartbeat(payload.HiveID); len(resets) > 0 {
		resp.ResetAgentRestarts = resets
	}
	resp.Breaker = s.pendingBreakerForHeartbeat(payload.HiveID)
	// Deliver pending owner action for self-service hives (at most once).
	if oa := s.pendingOwnerActionForHeartbeat(payload.HiveID); oa != nil {
		resp.OwnerAction = oa
	}

	// skin_updates callback (RFC #22969 S-35): fold the spoke's installed
	// skin report into the catalogue and answer with available updates.
	if updates := s.noteHeartbeatSkins(payload.HiveID, payload.Skins, payload.SkinApplies, time.Now().UTC()); len(updates) > 0 {
		resp.SkinUpdates = updates
	}

	w.Header().Set("Content-Type", "application/json")
	s.signHeartbeatResponse(w, &resp, payload.HiveID)
	data, _ := json.Marshal(resp)
	_, _ = w.Write(data)
}

const (
	// expectedHeartbeatSecs mirrors cmd/hive's heartbeatSendInterval (2 min). It
	// is redeclared here because that constant lives in package main and cannot be
	// imported; the value is the sampling cadence for session-time accounting.
	expectedHeartbeatSecs = 120.0
	// maxSessionCreditSecs caps how much time a single beat may credit a user, so
	// a hub or spoke outage (a long gap between two beats) never back-credits hours
	// of "time in hive" that nobody was actually logged in for. Two beats' worth is
	// generous enough to absorb ordinary jitter while bounding the fault.
	maxSessionCreditSecs = 2 * expectedHeartbeatSecs
	// maxActiveSessionUsers bounds the per-beat work from a spoke that reports an
	// implausibly large active-session list (defensive; a real hive has a handful).
	maxActiveSessionUsers = 200
)

func shouldReplaceHeartbeatHealth(prev *HeartbeatHealthEntry, next *HeartbeatClusterHealthReport, now time.Time) bool {
	if next == nil {
		return false
	}
	if prev == nil || prev.Report == nil {
		return true
	}
	if len(next.Nodes) > 0 {
		if next.NodeHealthError != "" && len(prev.Report.Nodes) > 0 && prev.Report.NodeHealthError == "" &&
			now.Sub(prev.ReceivedAt) <= heartbeatHealthStaleness {
			return false
		}
		return true
	}
	if len(prev.Report.Nodes) == 0 {
		return true
	}
	return now.Sub(prev.ReceivedAt) > heartbeatHealthStaleness
}

// creditActiveSessionTime accumulates per-user "time in hive" from one heartbeat's
// active-session report. Each distinct, valid username that had a live session on
// this beat is credited the elapsed time since this hive's PREVIOUS beat — the
// sampling interval — clamped so an outage gap is never back-credited.
//
// Correctness:
//   - hadPrev==false (first-ever beat) → no prior sample point → credit nothing.
//   - the interval is (now - prevEntry.LastHeartbeat); keyed off the PERSISTED
//     registry LastHeartbeat, so a hub restart resumes from the last stored beat
//     and the next beat credits only the (clamped) gap — never a giant catch-up.
//   - unknown users (no SaaSUser record) are skipped, never auto-created.
//   - load-modify-write per user so a concurrent contact/quota edit is not clobbered.
//
// engagedUsers is the subset of activeUsers whose browser reported focused,
// recent-input presence (heartbeat EngagedSessionUsers). Those users are
// additionally credited EngagedSeconds and stamped LastEngagedAt — the honest
// engagement signals — while SessionSeconds keeps its back-compat open-tab
// meaning. A nil/empty engagedUsers (old spoke, or genuinely nobody engaged)
// credits engaged time to no one and is never an error.
//
// It runs post-unlock and does its own file I/O; callers must NOT hold s.mu.
func (s *HubServer) creditActiveSessionTime(prevEntry *RegistryEntry, hadPrev bool, activeUsers, engagedUsers []string) {
	// Mark everyone reported active as live NOW, independent of the time-credit
	// path below: the "logged in right now" avatar treatment must light up on the
	// FIRST beat that sees a session (there is no prior sample yet), and must not
	// depend on a valid prevEntry. Freshness is applied on read.
	s.markUsersLive(activeUsers)
	s.markUsersEngaged(engagedUsers)
	if !hadPrev || prevEntry == nil || prevEntry.LastHeartbeat == "" || len(activeUsers) == 0 {
		return
	}
	prev, err := time.Parse(time.RFC3339, prevEntry.LastHeartbeat)
	if err != nil {
		return
	}
	elapsed := time.Since(prev).Seconds()
	if elapsed <= 0 {
		return // clock skew or a duplicate beat at the same instant — credit nothing.
	}
	if elapsed > maxSessionCreditSecs {
		elapsed = maxSessionCreditSecs
	}
	creditSecs := int64(elapsed)
	if creditSecs <= 0 {
		return
	}
	// Dedupe + validate the reported usernames with the same gate the leaderboard
	// path uses, and bound the work.
	engaged := make(map[string]struct{}, len(engagedUsers))
	for _, name := range engagedUsers {
		engaged[name] = struct{}{}
	}
	nowRFC3339 := time.Now().UTC().Format(time.RFC3339)
	seen := make(map[string]struct{}, len(activeUsers))
	for _, name := range activeUsers {
		if len(seen) >= maxActiveSessionUsers {
			break
		}
		if name == "" || !isValidName(name) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		u := loadSaaSUser(name)
		if u == nil {
			continue // an active session for a user the hub has no record of — skip.
		}
		u.SessionSeconds += creditSecs
		// Engaged time accrues ONLY for users whose browser proved a human is
		// there this beat. An idle/hidden tab therefore keeps accumulating
		// session_seconds (back-compat) but never engaged_seconds.
		if _, isEngaged := engaged[name]; isEngaged {
			u.EngagedSeconds += creditSecs
			u.LastEngagedAt = nowRFC3339
		}
		if err := saveSaaSUser(u); err != nil {
			s.logger.Warn("creditActiveSessionTime: save failed", "user", name, "error", err)
		}
	}
}

// applyUserLastActions folds a heartbeat's per-user last-real-action
// timestamps (spoke audit log; see HeartbeatPayload.UserLastActions) into the
// user records, keeping the MAXIMUM per user so an older spoke's replayed log,
// a spoke restart, or a second hive can never move a user's LastActionAt
// backwards. Unknown users are skipped, never auto-created. nil/empty input
// (old spoke) is a no-op. Does per-user file I/O; callers must NOT hold s.mu.
func (s *HubServer) applyUserLastActions(lastActions map[string]string) {
	if len(lastActions) == 0 {
		return
	}
	applied := 0
	for name, ts := range lastActions {
		if applied >= maxActiveSessionUsers {
			break
		}
		if name == "" || !isValidName(name) {
			continue
		}
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			continue
		}
		applied++
		u := loadSaaSUser(name)
		if u == nil {
			continue
		}
		if u.LastActionAt != "" {
			if prev, err := time.Parse(time.RFC3339, u.LastActionAt); err == nil && !t.After(prev) {
				continue
			}
		}
		u.LastActionAt = t.UTC().Format(time.RFC3339)
		if err := saveSaaSUser(u); err != nil {
			s.logger.Warn("applyUserLastActions: save failed", "user", name, "error", err)
		}
	}
}

// liveHiveUserStaleness is how long after a hive's last active-session report a
// user is still considered "logged into their hive". Two beats absorbs one missed
// heartbeat before the avatar treatment drops.
const liveHiveUserStaleness = time.Duration(maxSessionCreditSecs) * time.Second

// markUsersLive stamps each reported active user as live as of now. Cheap map
// write under its own mutex; validation/freshness are applied on read.
func (s *HubServer) markUsersLive(activeUsers []string) {
	if len(activeUsers) == 0 {
		return
	}
	now := time.Now()
	s.liveHiveUsersMu.Lock()
	if s.liveHiveUsers == nil {
		s.liveHiveUsers = make(map[string]time.Time)
	}
	for _, name := range activeUsers {
		if name == "" || !isValidName(name) {
			continue
		}
		s.liveHiveUsers[name] = now
	}
	s.liveHiveUsersMu.Unlock()
}

// markUsersEngaged is markUsersLive's twin for the ENGAGED set (focused tab +
// recent input, per the spoke's presence report). Same mutex, same validation,
// same freshness-on-read model.
func (s *HubServer) markUsersEngaged(engagedUsers []string) {
	if len(engagedUsers) == 0 {
		return
	}
	now := time.Now()
	s.liveHiveUsersMu.Lock()
	if s.engagedHiveUsers == nil {
		s.engagedHiveUsers = make(map[string]time.Time)
	}
	for _, name := range engagedUsers {
		if name == "" || !isValidName(name) {
			continue
		}
		s.engagedHiveUsers[name] = now
	}
	s.liveHiveUsersMu.Unlock()
}

// liveHiveUsernames returns the usernames with a live hive session seen within
// the staleness window, and opportunistically prunes stale entries so the map
// cannot grow without bound. Admin-facing (presence data) — the caller gates it.
func (s *HubServer) liveHiveUsernames() []string {
	cutoff := time.Now().Add(-liveHiveUserStaleness)
	s.liveHiveUsersMu.Lock()
	defer s.liveHiveUsersMu.Unlock()
	out := make([]string, 0, len(s.liveHiveUsers))
	for name, seen := range s.liveHiveUsers {
		if seen.Before(cutoff) {
			delete(s.liveHiveUsers, name)
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// engagedHiveUsernames returns the usernames reported ENGAGED (focused +
// recent input) within the staleness window — liveHiveUsernames' honest
// subset. Same pruning-on-read; admin-facing, the caller gates it.
func (s *HubServer) engagedHiveUsernames() []string {
	cutoff := time.Now().Add(-liveHiveUserStaleness)
	s.liveHiveUsersMu.Lock()
	defer s.liveHiveUsersMu.Unlock()
	out := make([]string, 0, len(s.engagedHiveUsers))
	for name, seen := range s.engagedHiveUsers {
		if seen.Before(cutoff) {
			delete(s.engagedHiveUsers, name)
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// isUserEngagedNow reports whether username has a fresh engaged-presence
// report — the "connected AND a human is actually there" gate for the `live`
// status tier.
func (s *HubServer) isUserEngagedNow(username string) bool {
	cutoff := time.Now().Add(-liveHiveUserStaleness)
	s.liveHiveUsersMu.RLock()
	defer s.liveHiveUsersMu.RUnlock()
	seen, ok := s.engagedHiveUsers[username]
	return ok && !seen.Before(cutoff)
}

func (s *HubServer) storePendingGitHubAppConfig(hiveID string, cfg *HeartbeatGitHubAppConfig) {
	// Queue-time guard: never leave a cross-forge App waiting for a heartbeat.
	// This is the choke point every queueing path shares (assign, webhooks,
	// deferred webhook matches), so the invariant holds even when a caller
	// forgets to check. An unknown hive or unknown forge is silence, not a
	// mismatch; only positive evidence refuses.
	if cfg != nil {
		if h := loadSaaSHive(hiveID); h != nil {
			forge := electedForgeForHive(h, s.clusterForHive(h))
			if forge == "" && hiveClaimed(h) {
				// Empty github_host means public github.com for a CLAIMED hive.
				forge = publicForgeHost
			}
			if msg := crossForgeAppMismatch(forge, cfg.AppID); msg != "" {
				if s.logger != nil {
					s.logger.Warn("refusing to queue a cross-forge GitHub App for this hive — nothing was queued",
						"hive_id", hiveID,
						"hive_forge", forge,
						"mismatch", msg,
						"remedy", "queue the App registered on the hive's own forge",
					)
				}
				return
			}
		}
	}
	s.pendingGitHubAppConfigsMu.Lock()
	defer s.pendingGitHubAppConfigsMu.Unlock()
	// Lazily initialise: some tests and lightweight HubServer literals never
	// build the map, and queueing a (valid) identity must not panic them.
	if s.pendingGitHubAppConfigs == nil {
		s.pendingGitHubAppConfigs = make(map[string]*HeartbeatGitHubAppConfig)
	}
	s.pendingGitHubAppConfigs[hiveID] = cfg
}

func (s *HubServer) consumePendingGitHubAppConfig(hiveID string) *HeartbeatGitHubAppConfig {
	s.pendingGitHubAppConfigsMu.Lock()
	defer s.pendingGitHubAppConfigsMu.Unlock()
	cfg, ok := s.pendingGitHubAppConfigs[hiveID]
	if !ok {
		return nil
	}
	delete(s.pendingGitHubAppConfigs, hiveID)
	return cfg
}

// livePrivateSaaSHiveIDs returns the IDs of the hosted hives whose SaaS
// record is private now. A registry row carries the SaaS visibility only as
// of its last heartbeat; the public rule takes the stricter of the two, so a
// hive made private is hidden at once on every surface (#23626). hives comes
// from listSaaSHives, which reads the SaaS store: call it without s.mu.
func livePrivateSaaSHiveIDs(hives []SaaSHive) map[string]bool {
	private := make(map[string]bool)
	for _, h := range hives {
		if !h.IsPublic {
			private[h.ID] = true
		}
	}
	return private
}

// sweepStaleHives drops rows past staleRemoveAge and refreshes the stored
// Online flag, so the public rule reads current rows.
func (s *HubServer) sweepStaleHives() {
	s.mu.Lock()
	offlineEvents := s.markStaleHives()
	s.mu.Unlock()
	s.flushOfflineEvents(offlineEvents)
}

// publicRegistryHivesLocked is the one rule for which registry rows are
// public. It returns copies of the rows GET /api/registry serves: public
// hives only (the row's flag and the live SaaS record, livePrivate, must
// both say public), without a duplicate offline BYO row of a public hosted
// hive, and without the admin-only fields. The hub MCP's list_registry,
// contributor_trust_tiers and list_hives read the same rows (#23473,
// #23626). Online is the stored flag: run sweepStaleHives first. The caller
// holds s.mu.
func (s *HubServer) publicRegistryHivesLocked(livePrivate map[string]bool) []RegistryEntry {
	public := func(h *RegistryEntry) bool { return h.IsPublic && !livePrivate[h.ID] }
	hostedNames := make(map[string]bool)
	for i := range s.registry.Hives {
		if h := &s.registry.Hives[i]; public(h) && h.HiveType == "hosted" {
			hostedNames[h.Name] = true
		}
	}
	var out []RegistryEntry
	for _, h := range s.registry.Hives {
		if !public(&h) {
			continue
		}
		if h.HiveType != "hosted" && !h.Online && hostedNames[h.Name] {
			continue
		}
		// The compliance profile is admin-only (#11083, #12264): the rollup
		// view is behind requireAdmin and the per-hive row is gated in my-hives,
		// so it must not ride the unauthenticated public registry. h is a copy,
		// so the stored entry (and what saveRegistryNow persists) is untouched.
		h.Compliance = nil
		// The Betty improvement summary carries theme keys derived from
		// attendee questions: same admin-only rule as Compliance.
		h.Improve = nil
		// Fleet provider headroom (#26148, RFC #5691 slice 2) exposes the
		// subscription usage of the operator's provider accounts — the
		// per-hive dashboard gates the same readings behind write access —
		// so it is owner/admin-only on My Hives and never rides the
		// unauthenticated public registry. h is a copy, so the stored entry
		// and what saveRegistryNow persists are untouched.
		h.ProviderHeadroom = nil
		// The GitHub App installation budget reading (#26148, RFC #5691
		// slice 3) exposes how hard the operators' installation budget is
		// being spent — same admin-only rule as ProviderHeadroom, and the
		// fleet rollup is admin-gated — so it never rides the
		// unauthenticated public registry. h is a copy, so the stored entry
		// and what saveRegistryNow persists are untouched.
		h.GitHubAppBudget = nil
		// The charter override's updated_by names the admin who set it: same
		// admin-only rule as Compliance. The value itself is public (the
		// fleet view renders it); only the provenance is withheld. h is a
		// copy, so the stored entry keeps the full override for the admin
		// views and saveRegistryNow.
		if h.CharterOverride != nil {
			o := *h.CharterOverride
			o.UpdatedBy = ""
			h.CharterOverride = &o
		}
		out = append(out, h)
	}
	return out
}

func (s *HubServer) handleRegistry(w http.ResponseWriter, r *http.Request) {
	livePrivate := livePrivateSaaSHiveIDs(listSaaSHives())
	s.sweepStaleHives()
	// urlHealth is a leaf lock: read it before s.mu.
	reach := s.urlHealth.publicReachability()
	s.mu.RLock()
	filtered := Registry{UpdatedAt: s.registry.UpdatedAt, Hives: s.publicRegistryHivesLocked(livePrivate)}
	for i := range filtered.Hives {
		filtered.Hives[i].TunnelContributeURL = s.tunnelContributeURL(filtered.Hives[i])
		if ok, probed := reach[filtered.Hives[i].ID]; probed {
			filtered.Hives[i].PublicReachable = &ok
		}
	}
	// #5691: repo-ownership overlaps, derived from the repo lists already in the
	// response. Computed over the FILTERED set so the answer is consistent with
	// the hives the caller can actually see — naming a conflict with a hive that
	// is not in the payload would be unreadable — and computed at read time
	// rather than stored, which is why it rides a response wrapper instead of
	// Registry itself: Registry is what saveRegistryNow persists, and derived
	// state has no business on disk.
	resp := registryResponse{Registry: filtered, RepoOverlaps: computeRepoOverlaps(filtered.Hives)}
	data, _ := json.Marshal(resp)
	s.mu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (s *HubServer) handleLeaderboard(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	merged := s.mergeLeaderboards()
	s.mu.RUnlock()

	data, _ := json.Marshal(map[string]any{"leaderboard": merged})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (s *HubServer) handleTaskStatus(w http.ResponseWriter, r *http.Request) {
	// Same derived HEARTBEAT sub-key as /api/heartbeat (task-status is the spoke's
	// other beat channel); the master secret is never accepted here.
	//
	// N1: like /api/heartbeat, the bearer is captured here and verified below,
	// once the claimed hive_id is known — the per-hive bearer is derived from it.
	presentedBearer := ""
	if s.hubSecret != "" {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		presentedBearer = strings.TrimPrefix(auth, "Bearer ")
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxPayloadBytes))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	var payload struct {
		HiveID       string             `json:"hive_id"`
		Leaderboard  []LeaderboardEntry `json:"leaderboard"`
		Contributors ContributorSummary `json:"contributors"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	payload.HiveID = sanitizeHeartbeatField(payload.HiveID)
	if payload.HiveID == "" {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	if !isValidName(payload.HiveID) {
		http.Error(w, "invalid hive_id", http.StatusBadRequest)
		return
	}
	// N1: bind the bearer to the claimed hive, same as /api/heartbeat.
	if s.hubSecret != "" {
		if !s.verifyHeartbeatBearer(presentedBearer, payload.HiveID) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// #3234: record WHICH format authenticated. The fleet-wide compat lane is
		// now DELETED (F2), so this can only ever record the per-hive format; it is
		// retained to back GET /api/saas/admin/auth-rollout, where an operator can
		// confirm no hive regressed after the cutover.
		s.noteHeartbeatAuthPath(payload.HiveID, s.heartbeatBearerIsPerHive(presentedBearer, payload.HiveID))
	}
	for i, lb := range payload.Leaderboard {
		payload.Leaderboard[i].GitHubUsername = sanitizeField(lb.GitHubUsername)
		// Same non-negative gate as /api/heartbeat: nil stays unknown, a
		// negative is garbage and becomes unknown, never zero (#8349).
		payload.Leaderboard[i].StagesCompleted = clampFleetCount(lb.StagesCompleted)
		payload.Leaderboard[i].StageCredit = nil
	}

	hiveName := ""
	s.mu.Lock()
	for i, h := range s.registry.Hives {
		if h.ID == payload.HiveID {
			if !h.Online {
				s.mu.Unlock()
				http.Error(w, "hive is offline — heartbeat first", http.StatusForbidden)
				return
			}
			hiveName = h.Name
			s.registry.Hives[i].ContributorCount = payload.Contributors.Registered
			s.registry.Hives[i].ActiveContributors = payload.Contributors.Active
			for j := range payload.Leaderboard {
				payload.Leaderboard[j].HiveName = hiveName
			}
			s.registry.Hives[i].Leaderboard = payload.Leaderboard
			break
		}
	}
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *HubServer) handleStats(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	totalAgents := 0
	totalContributors := 0
	totalIssues := 0
	totalPRs := 0
	onlineCount := 0
	publicCount := 0
	for _, h := range s.registry.Hives {
		if !h.IsPublic {
			continue
		}
		publicCount++
		totalAgents += h.AgentCount
		totalContributors += h.ActiveContributors
		totalIssues += h.ActionableIssues
		totalPRs += h.ActionablePRs
		if h.Online {
			onlineCount++
		}
	}
	s.mu.RUnlock()

	data, _ := json.Marshal(map[string]any{
		"hives":        publicCount,
		"online":       onlineCount,
		"agents":       totalAgents,
		"contributors": totalContributors,
		"issues":       totalIssues,
		"prs":          totalPRs,
	})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

// FleetStats is the aggregated, fleet-wide contribution total exposed at
// GET /api/fleet-stats and rendered by the public landing page's hero-proof
// strip. It sums the spoke-reported counts across every PUBLIC, non-stale
// hive, so the numbers are a true fleet total (every managed repo of every
// live spoke) rather than a single org's figures.
type FleetStats struct {
	ReposManaged int `json:"repos_managed"`
	PRsMerged    int `json:"prs_merged"`
	PRsRejected  int `json:"prs_rejected"`
	CVEsClosed   int `json:"cves_closed"`
	// Hives is the number of ONLINE, ASSIGNED hives fleet-wide (the loop below
	// skips offline and unassigned ones) — i.e. "hives up". TotalHives is every
	// ASSIGNED hive, online or not. The landing page shows "hives up / total"
	// (Hives/TotalHives) so the ratio reflects real fleet uptime rather than the
	// public-list size, and unclaimed inventory doesn't inflate it. AvailableHives
	// is the count of UNASSIGNED placeholders a user could still request. All
	// three are anonymous scalars — no name/org/repo/owner/URL is derivable.
	Hives          int `json:"hives"`
	TotalHives     int `json:"total_hives"`
	AvailableHives int `json:"available_hives"`
	// AgentsRunning and Contributors are fleet-wide ANONYMOUS counts, summed
	// over ALL online hives rather than only the public ones.
	//
	// The landing page used to compute these in the browser from /api/registry,
	// which returns public hives only — so "agents running" and "contributors"
	// silently described about a third of the fleet (roughly 18 of 51 spokes are
	// public). Computing them here counts every hive while disclosing none: like
	// every other field on this struct they are scalars, and no name, org, repo,
	// owner or URL is derivable from them.
	AgentsRunning int `json:"agents_running"`
	Contributors  int `json:"contributors"`
	// ContributorsTotal is the fleet-wide count of REGISTERED (unique) known
	// contributors, summed from each hive's ContributorCount rather than
	// ActiveContributors. Contributors above tracks who is CURRENTLY active,
	// which legitimately drops to 0 whenever nobody happens to be connected —
	// on the hub landing page that reads as "this fleet has no
	// contributors", which is false. ContributorsTotal is stable across quiet
	// periods because a contributor stays registered whether or not they are
	// active right now, so the public tile should prefer it.
	ContributorsTotal int    `json:"contributors_total"`
	UpdatedAt         string `json:"updated_at"`
	// Reporting is the number of eligible hives that actually contributed a
	// fresh count to the totals above; Eligible is how many were considered.
	// Without this pair the totals are indistinguishable from a healthy fleet:
	// summing 2 of 50 hives yields a small, confident, WRONG number and the
	// page has no way to know. The landing page compares the two and refuses
	// to present a total assembled from too little of the fleet.
	Reporting int `json:"reporting"`
	Eligible  int `json:"eligible"`
	// Stale counts eligible hives whose newest successful collect is older
	// than fleetStatsMaxAge — surfaced so a fleet quietly failing to collect
	// is visible as degradation rather than as a shrinking total.
	Stale int `json:"stale"`
	// Trustworthy is false when too little of the fleet reported for the
	// totals to stand as a fleet-wide figure. The landing page shows a
	// "collecting" state instead of the numbers when this is false.
	Trustworthy bool `json:"trustworthy"`
	// Stale is true when the counts above did NOT come from the current
	// collection but from the persisted last-known-good aggregate. The page
	// still shows the numbers — hiding them entirely is what made a
	// recollecting fleet look like a dead one — but it must label them, so
	// this flag and AsOf travel with the payload. Stale-and-says-so is the
	// goal; wrong-and-silent is the thing to avoid.
	StaleData bool `json:"stale_data,omitempty"`
	// AsOf is the RFC3339 time the returned counts were actually collected.
	// Equal to UpdatedAt for a fresh aggregate; older when StaleData is true.
	AsOf string `json:"as_of,omitempty"`
}

// fleetStatsMaxAge is how old a spoke's last successful collect may be and
// still count toward the public total. The spoke recollects every 30 minutes,
// so a contribution older than this means that hive's collector has been
// failing for many consecutive cycles and its number is no longer current.
// Generous enough to ride out a restart or a transient GitHub outage without
// blanking the strip, short enough that a genuinely broken collector drops out
// rather than freezing a stale figure on the public page forever.
const fleetStatsMaxAge = 6 * time.Hour

// isAvailableRegistryEntry reports whether a registry entry is a genuinely
// unclaimed pool placeholder — the "available"/"unassigned" bucket on the
// landing page and dashboard. It mirrors the frontend's isPlaceholderHive and
// drift.go's isPlaceholderEntry EXACTLY:
//
//	provStatus == "available"  OR  org has the "available-" prefix
//
// The "hosted-available-" ID prefix is deliberately NOT consulted. A claimed
// placeholder KEEPS that ID forever (it is minted at pool-creation time and
// never rewritten on assignment), so an ID-prefix fallback counted every
// claimed placeholder as still available — 38 reported vs the true 17. The
// claim paths rewrite the org OFF the "available-" prefix and now set an
// explicit statusAssigned, so both remaining signals flip correctly on claim.
// Keeping this in lockstep with the JS and drift.go is what lets the landing
// tiles, the dashboard's Assigned/Unassigned split, and server-side drift never
// disagree about what is claimed.
//
// statusAssigned short-circuits BEFORE the org-prefix fallback. Org here is
// spoke-reported and keeps reading "available-<id>" until the spoke adopts the
// pushed config on a later heartbeat, so the fallback alone counted a
// freshly-approved hive as inventory for that whole window — parking it under
// "Unassigned hives" right after an approval.
func isAvailableRegistryEntry(h RegistryEntry) bool {
	if h.ProvStatus == statusAvailable {
		return true
	}
	if h.ProvStatus == statusAssigned {
		return false
	}
	return strings.HasPrefix(h.Org, placeholderOrgPrefix)
}

// computeFleetStats aggregates fleet-wide contribution counts across public,
// non-stale hives. A hive that never reported a given count (nil pointer) is
// skipped for that count — the aggregate reflects only hives with real data,
// so a not-yet-computed zero is never fabricated into the total. Distinct
// repos are counted across hives (deduplicated by org/repo reference) so two
// hives on the same repo don't double-count it.
//
// The PR and CVE counters are deduplicated the same way, for the same reason:
// they are ORG-scoped, so several hives in one org each report that org's whole
// output and summing them multiplies it. See fleetCountAccumulator.
//
// Caller must hold s.mu (read or write).
func (s *HubServer) computeFleetStats() FleetStats {
	var fs FleetStats
	var counts fleetCountAccumulator
	repoSet := make(map[string]struct{})
	for _, h := range s.registry.Hives {
		// An UNASSIGNED hive is a pre-provisioned placeholder nobody has claimed
		// yet. It is counted as AVAILABLE and excluded from the assigned totals
		// below: "hives up / total" and the contribution sums are about the
		// working fleet, not idle inventory a user could still request.
		//
		// A placeholder is NOT detectable by an empty Org: an unclaimed slot
		// keeps its "hosted-available-" ID prefix and frequently a leftover pool
		// org (live example: id="hosted-available-oke-01-placeholder-bb95",
		// org="TradingAsBuddies"). Testing Org=="" therefore matched zero
		// placeholders AND counted every one as assigned.
		//
		// The ID/org PREFIX alone over-counts the other way: a CLAIMED placeholder
		// KEEPS its "hosted-available-" ID and pool org after assignment (the ID is
		// minted at pool creation and never changes on claim). ~21 of the 38
		// "hosted-available-" hives are actually claimed, so the prefix reported 38
		// "available" when the truth is 17 unclaimed / 33 assigned.
		//
		// Detect it the way the rest of the codebase does — see isPlaceholderEntry
		// in drift.go and the dashboard's Assigned/Unassigned sections: the
		// authoritative signal is ProvStatus==statusAvailable, with the
		// "hosted-available-" ID prefix / "available-" org prefix used ONLY as a
		// fallback when ProvStatus is unknown (empty — a hive with no SaaSHive
		// record or one that predates the field). A claimed placeholder therefore
		// counts as ASSIGNED, not available.
		if isAvailableRegistryEntry(h) {
			fs.AvailableHives++
			continue
		}
		// TotalHives is every ASSIGNED hive (online or not) — the denominator of
		// "hives up / total". Counted before the online skip below so a down hive
		// still contributes to the total.
		fs.TotalHives++
		// ALL assigned hives count, public and private alike.
		//
		// These totals are ANONYMOUS SUMS: every field on FleetStats is a
		// scalar — counts, a timestamp, booleans. No name, org, repo, owner or
		// URL reaches this struct, and repoSet below is internal with only its
		// len() published. So a private hive contributing to a count discloses
		// nothing about itself.
		//
		// Excluding them made the published figures describe about a THIRD of
		// reality: 51 spokes exist and roughly 18 are public. "Hives", "repos
		// managed" and the PR/CVE counts all understated the fleet by that
		// margin, which is the opposite of what a fleet total is for.
		//
		// The PUBLIC LIST at the bottom of the landing page is a separate
		// concern and is deliberately untouched: it names hives and links to
		// them, so it stays opt-in via IsPublic. Aggregate counts and named
		// listings are different disclosures and are now treated as such.
		if !h.Online {
			continue
		}
		fs.Hives++
		fs.AgentsRunning += h.AgentCount
		fs.Contributors += h.ActiveContributors
		// Registered (not active) so the total does not crater to 0 whenever
		// nobody happens to be connected at collection time.
		fs.ContributorsTotal += h.ContributorCount
		for _, r := range h.Repos {
			if r == "" {
				continue
			}
			// Normalize a bare "repo" to "org/repo" so the same repo reported
			// with and without an org prefix isn't counted twice.
			key := r
			if !strings.Contains(r, "/") && h.Org != "" {
				key = h.Org + "/" + r
			}
			repoSet[key] = struct{}{}
		}
		// Only hives that could meaningfully report are counted as eligible.
		// A placeholder with no repos has nothing to contribute and must not
		// drag the reporting fraction down as though data were missing.
		if len(h.Repos) == 0 {
			continue
		}
		fs.Eligible++

		hasCount := h.PRsMerged90d != nil || h.PRsRejected90d != nil || h.CVEsClosed != nil
		if !hasCount {
			continue
		}
		// Age out contributions whose last successful collect is too old. A
		// zero timestamp means the spoke predates the field, so it is trusted
		// rather than dropped — an upgrade must not blank the strip.
		if !h.FleetStatsCollectedAt.IsZero() && time.Since(h.FleetStatsCollectedAt) > fleetStatsMaxAge {
			fs.Stale++
			continue
		}
		fs.Reporting++
		// Accumulate into the (org, ai-author) group rather than straight into
		// the total. Only the group's MAX is summed at the end, so an org-wide
		// counter reported by several hives lands in the public figure once.
		//
		// Reporting/Eligible/Stale above stay PER-HIVE on purpose: they measure
		// collection coverage ("how much of the fleet answered"), which is a
		// question about hives, not about work. Deduping them would understate
		// how much of the fleet is healthy.
		group := fleetCountGroup(h)
		counts.add(group, h.PRsMerged90d, h.PRsRejected90d, h.CVEsClosed)
	}
	fs.PRsMerged, fs.PRsRejected, fs.CVEsClosed = counts.totals()
	fs.ReposManaged = len(repoSet)
	return fs
}

// fleetCountAccumulator sums org-scoped contribution counters while collapsing
// hives that report the SAME underlying work down to a single contribution.
//
// Needed because FleetStatsCollector counts AI-author PRs across a whole ORG
// (see NewFleetStatsCollector), so every hive in an org reports that org's
// entire output as its own. Summing those with += multiplies one org's number
// by its hive count — measured live, three hives each reported prsMerged90d
// = 3746 and the public landing-page total carried 11238 for work done once.
//
// Grouping is by fleetCountGroup, the same (org, ai-author) key the quadrant's
// population dedupe uses, so the two surfaces cannot drift into disagreeing
// about which hives are duplicates of each other.
type fleetCountAccumulator struct {
	// merged/rejected/cves map a group key to the largest value seen for it.
	// Absent key means no hive in that group has reported that counter, which
	// is NOT the same as a reported zero — see add.
	merged   map[string]int
	rejected map[string]int
	cves     map[string]int
	// ungrouped holds the running sum for hives whose group is unknown. They
	// cannot be shown to duplicate anyone, so each counts on its own.
	ungroupedMerged   int
	ungroupedRejected int
	ungroupedCVEs     int
}

// add folds one reporting hive's counters in. Each counter is handled
// independently because a hive may report some and not others.
//
// nil means "this hive never computed that counter" and is skipped entirely, so
// dedupe can never turn an unreported counter into a participating zero — the
// nil-vs-zero discipline the *int pointers exist to preserve. A group whose
// members are all nil for a counter contributes nothing to it, exactly as
// before dedupe.
func (a *fleetCountAccumulator) add(group string, merged, rejected, cves *int) {
	if group == "" {
		if merged != nil {
			a.ungroupedMerged += *merged
		}
		if rejected != nil {
			a.ungroupedRejected += *rejected
		}
		if cves != nil {
			a.ungroupedCVEs += *cves
		}
		return
	}
	// Keep the MAXIMUM, not the first or the mean. The counter is org-wide and
	// identical by construction, so in the healthy case every choice agrees;
	// they differ only when the group's collectors ran at different moments,
	// and over a fixed trailing window the freshest collect is the largest.
	// Taking the max therefore lets the most complete measurement stand instead
	// of letting collection timing pick the answer.
	//
	// Staleness needs no separate group-level rule: the ageing check above runs
	// PER HIVE before this point, so a stale member is already dropped and the
	// group is represented by its surviving fresh members. A group whose
	// members are ALL stale contributes no value at all and is counted in
	// fs.Stale, which is the conservative reading — the group is excluded
	// exactly when nothing fresh remains to speak for it.
	a.merged = maxInto(a.merged, group, merged)
	a.rejected = maxInto(a.rejected, group, rejected)
	a.cves = maxInto(a.cves, group, cves)
}

// maxInto records v as group's representative if it beats what is already
// stored, lazily allocating m. A nil v records nothing, so an unreported
// counter never creates a zero-valued entry.
func maxInto(m map[string]int, group string, v *int) map[string]int {
	if v == nil {
		return m
	}
	if m == nil {
		m = make(map[string]int)
	}
	if cur, seen := m[group]; !seen || *v > cur {
		m[group] = *v
	}
	return m
}

// totals sums each group's single representative alongside the ungrouped hives.
func (a *fleetCountAccumulator) totals() (merged, rejected, cves int) {
	return a.ungroupedMerged + sumValues(a.merged),
		a.ungroupedRejected + sumValues(a.rejected),
		a.ungroupedCVEs + sumValues(a.cves)
}

func sumValues(m map[string]int) int {
	var total int
	for _, v := range m {
		total += v
	}
	return total
}

// FleetStatsTrustworthy reports whether ANY hive contributed a fresh count.
//
// It used to require half the eligible fleet, on the reasoning that "a total
// built from a small minority is worse than no total at all". That reasoning
// treats the aggregate as an ESTIMATE — a sample you extrapolate from, where
// too small a sample gives a confidently wrong answer.
//
// It is not an estimate. Every hive counts its OWN merged PRs and the loop
// above sums them with +=; ReposManaged is len(repoSet), so shared repos are
// already deduplicated. Seven hives reporting 12,819 PRs is not a guess at a
// fleet total, it is an exact count of what those seven did. The number is
// correct; only its COMPLETENESS is partial.
//
// So the honest presentation is the number plus its coverage, not silence.
// Suppressing it was strictly worse: a blank strip reads as "this fleet did
// nothing", which is the one interpretation that is actually false. The page
// now always renders the coverage alongside, so a partial total can never be
// mistaken for a complete one.
//
// This also removes a trap. The last-known-good fallback was only RECORDED
// when this returned true, and served only when it returned false — so on a
// fleet that had never once cleared the bar it was never written, and the
// fallback designed for exactly that situation had nothing to serve. The
// safety net could only be filled by the condition it existed to protect
// against. Live for months: coverage was 2/18, 7/18 and 10/50 on the day this
// was found, and the strip had been blank throughout.
func (fs FleetStats) FleetStatsTrustworthy() bool {
	return fs.Reporting > 0
}

// fleetStatsLKG returns a copy of the persisted last-known-good aggregate, or
// nil if the fleet has never produced one. A copy (not the pointer) so callers
// cannot mutate registry state they do not hold the write lock for.
func (s *HubServer) fleetStatsLKG() *FleetStatsSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.registry.FleetStatsLKG == nil {
		return nil
	}
	snapshot := *s.registry.FleetStatsLKG
	return &snapshot
}

// recordFleetStatsLKG stores fs as the new last-known-good aggregate and asks
// for a registry flush, so the figure survives a hub restart. Only ever called
// with an aggregate that already cleared the coverage bar — a degraded total
// must never become the fallback, or the cache would launder exactly the
// unbacked number the coverage gate exists to suppress.
func (s *HubServer) recordFleetStatsLKG(fs FleetStats, collectedAt time.Time) {
	s.mu.Lock()
	s.registry.FleetStatsLKG = &FleetStatsSnapshot{
		ReposManaged:      fs.ReposManaged,
		PRsMerged:         fs.PRsMerged,
		PRsRejected:       fs.PRsRejected,
		CVEsClosed:        fs.CVEsClosed,
		Hives:             fs.Hives,
		Reporting:         fs.Reporting,
		Eligible:          fs.Eligible,
		ContributorsTotal: fs.ContributorsTotal,
		CollectedAt:       collectedAt.UTC(),
	}
	s.mu.Unlock()
	s.requestSave()
}

func (s *HubServer) handleFleetStats(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	offlineEvents := s.markStaleHives()
	s.mu.Unlock()
	s.flushOfflineEvents(offlineEvents)

	s.mu.RLock()
	fs := s.computeFleetStats()
	s.mu.RUnlock()
	now := time.Now().UTC()
	fs.UpdatedAt = now.Format(time.RFC3339)
	fs.Trustworthy = fs.FleetStatsTrustworthy()

	// Last-known-good handling. A fleet total does not have to be current to be
	// useful, but it does have to say how current it is. When this collection
	// clears the coverage bar we record it as the new LKG; when it does not, we
	// serve the stored LKG and mark it stale so the page can label it. Only a
	// fleet that has never once reported well enough shows no number at all.
	if fs.Trustworthy {
		fs.AsOf = fs.UpdatedAt
		s.recordFleetStatsLKG(fs, now)
	} else if lkg := s.fleetStatsLKG(); lkg != nil {
		// Keep the LIVE coverage figures (Reporting/Eligible/Stale) so the page
		// can still show recollection progress, but serve the cached counts.
		fs.ReposManaged = lkg.ReposManaged
		fs.PRsMerged = lkg.PRsMerged
		fs.PRsRejected = lkg.PRsRejected
		fs.CVEsClosed = lkg.CVEsClosed
		fs.ContributorsTotal = lkg.ContributorsTotal
		fs.StaleData = true
		fs.AsOf = lkg.CollectedAt.UTC().Format(time.RFC3339)
		s.logger.Warn("fleet stats: serving last-known-good totals; live coverage is below the publish threshold",
			"reporting", fs.Reporting,
			"eligible", fs.Eligible,
			"lkg_collected_at", fs.AsOf,
			"lkg_based_on_reporting", lkg.Reporting,
			"lkg_based_on_eligible", lkg.Eligible,
		)
	}

	// Make the degraded case loud on the server too. The landing page hides the
	// numbers, but a silent hide is how this regressed unnoticed before: with
	// no log line, a fleet-wide collector failure looks identical to a quiet
	// day. This is the operator-visible signal that the data, not the fleet,
	// is what shrank.
	// The total is always published now, so this is no longer a publish gate —
	// it is the operator signal that the DATA shrank, not the fleet. Keep it
	// loud: a silent hide is how the blank strip regressed unnoticed before,
	// where a fleet-wide collector failure looked identical to a quiet day.
	if fs.Eligible > 0 && fs.Reporting*2 < fs.Eligible {
		s.logger.Warn("fleet stats: fewer than half the eligible hives are reporting; the published total is partial",
			"reporting", fs.Reporting,
			"eligible", fs.Eligible,
			"stale", fs.Stale,
		)
	}
	if fs.Reporting == 0 && fs.Eligible > 0 {
		s.logger.Warn("fleet stats: NO hive reported a fresh count; the strip will show nothing",
			"eligible", fs.Eligible,
			"stale", fs.Stale,
		)
	}

	data, _ := json.Marshal(fs)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

// removeRegistryEntry removes a hive from the in-memory registry by ID and
// flushes the registry to disk before returning.
//
// The flush is synchronous rather than going through requestSave because
// requestSave defers the write by registrySaveDelay. A hub restart inside that
// window would reload the pre-delete registry from disk and the deleted hive
// would reappear in "My Hives" — the in-memory removal alone is not durable.
// Deletion is rare and user-initiated, so paying the write cost inline is fine.
func (s *HubServer) removeRegistryEntry(id, by string) {
	// The hive is going away, so its uncollectible-upgrade de-dup entry must go
	// with it. An uncollectible hive is by definition never armed, so this is
	// the ONLY path that can ever retire its entry (see forgetUncollectibleUpgrade).
	s.forgetUncollectibleUpgrade(id)
	s.mu.Lock()
	removed := false
	for i, h := range s.registry.Hives {
		if h.ID == id {
			s.registry.Hives = append(s.registry.Hives[:i], s.registry.Hives[i+1:]...)
			removed = true
			break
		}
	}
	// Memory-only activity digests must not outlive the hive (#16002). Forgotten
	// under s.mu so a heartbeat (which records under s.mu too) cannot slip a
	// digest in between the removal and the purge (#16010).
	s.activity.forget(id)
	s.mu.Unlock()
	if !removed {
		return
	}
	if err := s.saveRegistryNow(); err != nil {
		// The in-memory removal already happened, so the listing is correct for
		// this process. Log loudly: only a restart before the next periodic save
		// would resurrect the entry.
		s.logger.Error("registry entry removed in memory but persist failed", "id", id, "error", err)
		s.requestSave()
	}
	s.logger.Info("audit: registry entry removed", "id", id, "by", by)
}

// regPath returns this server's registry file path: the per-instance field
// captured at construction, or — for servers built directly in tests as bare
// &HubServer{...} literals without one — the package-level default. The
// fallback cannot reintroduce the registryPath data race: only NewHubServer
// starts a saveLoop goroutine (the sole reader that outlives its test), and
// NewHubServer always sets the field, so the global is only ever read from a
// test's own goroutine, synchronously with any test redirecting it.
func (s *HubServer) regPath() string {
	if s.registryPath != "" {
		return s.registryPath
	}
	return registryPath
}

// saveRegistryNow marshals and writes the registry to disk immediately, via a
// temp file plus atomic rename so a crash mid-write cannot truncate it.
func (s *HubServer) saveRegistryNow() error {
	s.mu.RLock()
	data, err := json.MarshalIndent(s.registry, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("marshal hub registry: %w", err)
	}
	path := s.regPath()
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return fmt.Errorf("write hub registry: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename hub registry: %w", err)
	}
	return nil
}

func (s *HubServer) handleRegistryDelete(w http.ResponseWriter, r *http.Request) {
	if !isHubAdmin(s.getAuthUser(r)) {
		http.Error(w, "admin access required", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	s.forgetUncollectibleUpgrade(id)
	s.mu.Lock()
	removed := false
	for i, h := range s.registry.Hives {
		if h.ID == id {
			s.registry.Hives = append(s.registry.Hives[:i], s.registry.Hives[i+1:]...)
			removed = true
			break
		}
	}
	// Memory-only activity digests must not outlive the hive (#16002). Forgotten
	// under s.mu so a heartbeat (which records under s.mu too) cannot slip a
	// digest in between the removal and the purge (#16010).
	s.activity.forget(id)
	s.mu.Unlock()
	if removed {
		// Synchronous flush for the same durability reason as removeRegistryEntry.
		if err := s.saveRegistryNow(); err != nil {
			s.logger.Error("admin registry removal persist failed", "id", id, "error", err)
			s.requestSave()
		}
		s.logger.Info("audit: admin removed registry entry", "id", id, "admin", primaryHubAdmin())
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"removed": removed, "id": id})
}

func (s *HubServer) handleGHRateLimits(w http.ResponseWriter, r *http.Request) {
	// Without a credential GitHub can only report the unauthenticated limit for
	// the hub's own address, which says nothing about hub or spoke usage, and a
	// locked-down egress proxy rejects the call. Skip it and tell the dashboard
	// to hide the panel (#22976).
	if !hubGitHubCredentialConfigured() {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"available": false, "reason": "no_github_credential"})
		return
	}
	limits, err := hubGitHubRateLimitsWithBackoff(r.Context(), time.Now())
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(limits)
}

func (s *HubServer) handleHubVersion(w http.ResponseWriter, r *http.Request) {
	// The hub secret is never returned from this browser-reachable endpoint; the
	// raw shared secret has no legitimate consumer over HTTP.
	// latest_shas is the SPOKE-image-verified target actually advertised to
	// spokes (see the heartbeat response in handleHeartbeat). It legitimately
	// lags head_shas while a new commit's spoke image builds, so a bare
	// "latest_shas is behind HEAD" reading cannot distinguish a healthy
	// mid-build window from a wedged poller. head_shas + image_statuses make
	// that difference explicit:
	//
	//   head == latest                      → fully rolled out
	//   head > latest, status "building"    → normal, transient, no action
	//   head > latest, status "failed"      → the image build failed
	//   head > latest, status "ready"       → poller fault: the image exists
	//                                         but the advertised SHA never
	//                                         advanced
	//   head_shas empty / far behind GitHub → poller not running or erroring
	//
	// latest_hub_shas is the HUB image for the same commits, a SEPARATE build
	// that can land in either order. upgrade_state is computed from it, not
	// from latest_shas, so "upgrade_state: current" beside an older
	// latest_shas is a legitimate state (hub image published, spoke image
	// still building) rather than a contradiction.
	resp := map[string]any{
		"git_hash":         s.hubGitHash,
		"git_branch":       s.hubGitBranch,
		"latest_sha":       getLatestSHA(),
		"latest_shas":      getLatestSHAs(),
		"latest_hub_shas":  getLatestHubSHAs(),
		"head_shas":        getHeadSHAs(),
		"image_statuses":   getImageStatuses(),
		"image_build_urls": getImageBuildURLs(),
		"upgrade_state":    s.hubUpgradeState(),
	}
	if discordRequestNotifications := s.discordRequestsNotificationSnapshot(); discordRequestNotifications != nil {
		resp["discord_request_notifications"] = discordRequestNotifications
	}
	data, _ := json.Marshal(resp)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

// markStaleHives flips Online off for hives that stopped beating and evicts
// ones silent past staleRemoveAge.
//
// It runs with s.mu held, so it does no I/O: online→offline transitions are
// COLLECTED and returned, and the caller appends them to the timeline after
// unlocking (see flushOfflineEvents). This is the only place a hive going
// offline can be observed — a silent hive by definition sends no heartbeat.
func (s *HubServer) markStaleHives() []offlineSweepEvent {
	now := time.Now()
	var offline []offlineSweepEvent
	kept := s.registry.Hives[:0]
	for i := range s.registry.Hives {
		if s.registry.Hives[i].LastHeartbeat == "" {
			s.registry.Hives[i].Online = false
			kept = append(kept, s.registry.Hives[i])
			continue
		}
		t, err := time.Parse(time.RFC3339, s.registry.Hives[i].LastHeartbeat)
		if err != nil {
			s.registry.Hives[i].Online = false
			kept = append(kept, s.registry.Hives[i])
			continue
		}
		age := now.Sub(t)
		if age > staleRemoveAge {
			s.logger.Info("removing stale hive", "id", s.registry.Hives[i].ID, "last_heartbeat", s.registry.Hives[i].LastHeartbeat)
			continue
		}
		wasOnline := s.registry.Hives[i].Online
		s.registry.Hives[i].Online = age <= maxHeartbeatAge
		if wasOnline && !s.registry.Hives[i].Online {
			offline = append(offline, offlineEventFor(&s.registry.Hives[i], age))
		}
		kept = append(kept, s.registry.Hives[i])
	}
	s.registry.Hives = kept
	return offline
}

// LeaderboardStageCreditWeight is how much leaderboard credit one completed
// run stage earns (#8349). Stage credit is displayed beside completed tasks;
// the ranking formula (tasks completed) is unchanged, so the weight only
// scales the stage_credit column.
const LeaderboardStageCreditWeight = 1

// addStageCount sums two optional stage counts: nil + nil stays nil (no hive
// reported), otherwise the known counts are added.
func addStageCount(a, b *int) *int {
	if a == nil && b == nil {
		return nil
	}
	sum := 0
	if a != nil {
		sum += *a
	}
	if b != nil {
		sum += *b
	}
	return &sum
}

// stageCreditFor converts a merged stage count into displayed credit using
// LeaderboardStageCreditWeight. nil (unknown) stays nil.
func stageCreditFor(stages *int) *int {
	if stages == nil {
		return nil
	}
	credit := clampInt(*stages, 0, maxFleetCount/LeaderboardStageCreditWeight) * LeaderboardStageCreditWeight
	return &credit
}

// mergeClankerStats combines one clanker's stats from two hives
// (hivecommons/hive#20604); either side may be absent.
func mergeClankerStats(a, b *spoke.ClankerStats) *spoke.ClankerStats {
	switch {
	case a == nil && b == nil:
		return nil
	case a == nil:
		st := *b
		return &st
	case b == nil:
		return a
	}
	st := spoke.MergeClankerStats(*a, *b)
	return &st
}

func (s *HubServer) mergeLeaderboards() []LeaderboardEntry {
	merged := map[string]*LeaderboardEntry{}
	for _, h := range s.registry.Hives {
		if !h.IsPublic {
			continue
		}
		for _, lb := range h.Leaderboard {
			if lb.GitHubUsername == "" || lb.TrustTier == "agent" {
				continue
			}
			if existing, ok := merged[lb.GitHubUsername]; ok {
				existing.TasksCompleted += lb.TasksCompleted
				existing.TasksFailed += lb.TasksFailed
				existing.StagesCompleted = addStageCount(existing.StagesCompleted, lb.StagesCompleted)
				existing.Abandoned += lb.Abandoned
				existing.ClankerStats = mergeClankerStats(existing.ClankerStats, lb.ClankerStats)
				if lb.Active {
					existing.Active = true
					existing.CurrentTask = lb.CurrentTask
					existing.HiveName = lb.HiveName
				}
			} else {
				entry := lb
				entry.StagesCompleted = addStageCount(nil, lb.StagesCompleted)
				if lb.ClankerStats != nil {
					st := *lb.ClankerStats
					entry.ClankerStats = &st
				}
				merged[lb.GitHubUsername] = &entry
			}
		}
	}
	result := make([]LeaderboardEntry, 0, len(merged))
	for _, v := range merged {
		stages := 0
		if v.StagesCompleted != nil {
			stages = *v.StagesCompleted
		}
		if v.TasksCompleted == 0 && v.TasksFailed == 0 && stages == 0 && v.Abandoned == 0 && !v.Active {
			continue
		}
		v.StageCredit = stageCreditFor(v.StagesCompleted)
		result = append(result, *v)
	}
	return result
}

func (s *HubServer) serveStatic(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := staticFS.ReadFile(path)
		if err != nil {
			s.writeHubErrorPage(w, http.StatusNotFound)
			return
		}
		if ct := mime.TypeByExtension(filepath.Ext(path)); ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		// These files are embedded in the binary (go:embed) with no build-SHA
		// versioning, so a browser's heuristic caching can otherwise serve a
		// pre-upgrade page or stylesheet indefinitely. no-cache forces
		// revalidation on every load; the ETag (hashed from the exact served
		// bytes) turns an unchanged file into a 304 with no body
		// (hivecommons/hive#9674).
		if webstatic.WriteCacheHeaders(w, r, webstatic.ETagFor(data)) {
			return
		}
		_, _ = w.Write(data)
	}
}

func (s *HubServer) handleHubNotFound(w http.ResponseWriter, _ *http.Request) {
	s.writeHubErrorPage(w, http.StatusNotFound)
}

func (s *HubServer) handleHubErrorPage(w http.ResponseWriter, r *http.Request) {
	code, err := strconv.Atoi(r.PathValue("code"))
	if err != nil {
		code = http.StatusServiceUnavailable
	}
	if _, ok := hubErrorPageMessages[code]; !ok {
		code = http.StatusServiceUnavailable
	}
	s.writeHubErrorPage(w, code)
}

func (s *HubServer) writeHubErrorPage(w http.ResponseWriter, code int) {
	msg, ok := hubErrorPageMessages[code]
	if !ok {
		code = http.StatusServiceUnavailable
		msg = hubErrorPageMessages[code]
	}
	loginStyle := ` style="display:none"`
	if msg.ShowLogin {
		loginStyle = ""
	}
	homeStyle := ` style="display:none"`
	if msg.ShowHome {
		homeStyle = ""
	}
	spinnerStyle := ` style="display:none"`
	if msg.ShowSpinner {
		spinnerStyle = ""
	}
	refreshScript := ""
	if msg.AutoRefresh {
		refreshScript = "<script>setTimeout(function(){location.reload()}, 5000);</script>"
	}
	homeURL := hubPublicURL()
	loginURL := homeURL + hubLoginPath

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Hive — %[2]s</title>
  <style>
    *{margin:0;padding:0;box-sizing:border-box}
    body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#0d1117;color:#e6edf3;display:flex;flex-direction:column;align-items:center;justify-content:center;min-height:100vh}
    .container{text-align:center;max-width:520px;padding:40px 24px}
    .bee{font-size:64px;margin-bottom:24px}
    h1{font-size:1.5rem;font-weight:600;margin-bottom:12px}
    p{font-size:.95rem;color:#8b949e;line-height:1.6;margin-bottom:24px}
    .code{font-size:3rem;font-weight:700;color:#f0b429;margin-bottom:8px}
    .spinner{width:32px;height:32px;border:3px solid #30363d;border-top-color:#f0b429;border-radius:50%%;animation:spin 1s linear infinite;margin:0 auto 16px}
    @keyframes spin{to{transform:rotate(360deg)}}
    a{color:#58a6ff;text-decoration:none}
    a:hover{text-decoration:underline}
    .btn{display:inline-block;padding:10px 24px;background:#f0b429;color:#0d1117;border-radius:8px;font-weight:600;text-decoration:none;margin-top:8px}
    .btn:hover{background:#d4a017;text-decoration:none}
    .lf-legal-footer{text-align:center;padding:0 24px 24px;font-size:.8rem}
    .lf-legal-footer p{margin:0}
  </style>
  %[11]s
</head>
<body>
  <div class="container" data-status-code="%[1]d">
    <div class="bee" id="icon">%[4]s</div>
    <div class="code" id="code">%[1]d</div>
    <h1 id="title">%[2]s</h1>
    <div id="spinner" class="spinner"%[8]s></div>
    <p id="msg">%[3]s</p>
    <a id="login-btn" href="%[6]s" class="btn"%[9]s>Login with GitHub</a>
    <a id="home-btn" href="%[5]s" class="btn"%[10]s>Go to Hive Hub</a>
  </div>
  `+lfProjectsLegalFooterHTML+`
</body>
</html>
`,
		code,
		html.EscapeString(msg.Title),
		html.EscapeString(msg.Message),
		html.EscapeString(msg.Icon),
		html.EscapeString(homeURL),
		html.EscapeString(loginURL),
		"", // kept so explicit indexes below stay stable if the template grows.
		spinnerStyle,
		loginStyle,
		homeStyle,
		refreshScript,
	)
}

func (s *HubServer) loadRegistry() {
	data, err := os.ReadFile(s.regPath())
	if err != nil {
		s.logger.Info("no existing hub registry, starting fresh")
		return
	}
	if err := json.Unmarshal(data, &s.registry); err != nil {
		s.logger.Warn("failed to parse hub registry", "error", err)
	} else {
		s.logger.Info("hub registry loaded", "hives", len(s.registry.Hives))
	}
}

// recoverArmedUpgrades rebuilds s.heartbeatUpgrade — the in-memory map that
// actually DELIVERS upgrade instructions on each heartbeat — from the durable
// registry latch (Upgrading/UpgradeTarget), which survives a hub restart.
//
// Without this, a hub restart between arming an upgrade (handleUpgradeHive,
// bulk upgrade, auto-upgrade fallback) and its completion silently dropped the
// instruction: the registry kept saying "Upgrading" while the hub sent the
// spoke nothing, forever, because the map died with the old process (#2476 —
// four hives sat latched 15+ minutes with zero instructions after a hub
// self-upgrade). The heartbeat path clears both the map entry and the registry
// latch when the spoke reports the target SHA, so re-arming here is idempotent
// and self-terminating.
//
// Called from NewHubServer immediately after loadRegistry; takes s.mu like
// every other heartbeatUpgrade writer so it is also safe to invoke later.
func (s *HubServer) recoverArmedUpgrades() {
	type armed struct{ id, target string }
	var recovered []armed
	stamped := 0
	skippedUncollectible := 0
	s.mu.Lock()
	if s.heartbeatUpgrade == nil {
		s.heartbeatUpgrade = make(map[string]string)
	}
	for i := range s.registry.Hives {
		h := &s.registry.Hives[i]
		if !h.Upgrading {
			continue
		}
		// A true Upgrading flag must always carry a start time — the dashboard
		// badge and the stuck-upgrade alert both gate their elapsed clock on a
		// non-zero UpgradeStartedAt. The registry persists the field (json
		// "upgradeStartedAt"), so a normal restart rehydrates the REAL clock
		// and this guard does not fire — re-stamping a live clock here would
		// reset every in-flight upgrade's elapsed time on each hub roll, the
		// exact #2725 reset bug. Only a latch that never had a clock (armed
		// before the field existed, or spoke-reported upgrading persisted
		// before the observed-upgrade stamp) gets one now, instead of the
		// badge rendering without its counter until the next re-arm.
		if h.UpgradeStartedAt.IsZero() {
			h.UpgradeStartedAt = time.Now()
			stamped++
		}
		if h.UpgradeTarget == "" {
			continue
		}
		// A recorded terminal failure must stay terminal — re-arming it would
		// resurrect an upgrade the orphan sweep already gave up on and reported.
		if h.UpgradeFailed {
			continue
		}
		// Do not re-arm an instruction this hive cannot collect. Startup
		// recovery reads the DURABLE registry latch, so an uncollectible
		// upgrade abandoned in memory by triggerAutoUpgrades() would be
		// resurrected by the next hub restart if the latch had not yet been
		// persisted — restoring the wedge across exactly the event (a hub
		// roll) that this function exists to survive. Same predicate as every
		// other arming site.
		if !upgradeCollectible(h.LastHeartbeat, time.Now()) {
			skippedUncollectible++
			continue
		}
		s.heartbeatUpgrade[h.ID] = h.UpgradeTarget
		recovered = append(recovered, armed{id: h.ID, target: h.UpgradeTarget})
	}
	s.mu.Unlock()
	if stamped > 0 {
		// Persist the repaired clocks (saveCh is buffered, so a request made
		// before saveLoop starts is not lost) — otherwise a crash-looping hub
		// would re-stamp them to now on every restart.
		s.requestSave()
	}
	if skippedUncollectible > 0 {
		s.logger.Info("skipped recovering armed upgrades for hives that cannot collect them",
			"count", skippedUncollectible)
	}
	for _, a := range recovered {
		s.logger.Info("recovered armed upgrade from registry after restart",
			"hive_id", a.id, "target", a.target)
	}
}

func (s *HubServer) requestSave() {
	select {
	case s.saveCh <- struct{}{}:
	default:
	}
}

func (s *HubServer) saveLoop() {
	defer close(s.saveLoopDone)
	// Liveness ticker for /readyz (#26022): saves are event-driven, so save
	// timestamps alone cannot tell "nothing to save" from "the loop is
	// wedged". The tick stamps readiness state and re-attempts a failed save
	// (retryFailedRegistrySave, so readiness recovers without inbound
	// traffic); it never flushes a clean state, so an idle hub does no
	// registry writes. A tick that lands while the debounce delay below is
	// running waits in the ticker's one-slot channel and is drained by the
	// next select.
	tick := time.NewTicker(probeSaveLoopTickInterval)
	defer tick.Stop()
	s.stampSaveLoopTick()
	for {
		select {
		case <-s.saveLoopStop:
			// A request already queued when stop wins the select must still be
			// flushed — both channels can be ready at once and select picks
			// randomly, so drain deterministically.
			select {
			case <-s.saveCh:
				s.saveLoopFlush()
			default:
			}
			return
		case <-s.saveCh:
		case <-tick.C:
			s.stampSaveLoopTick()
			s.retryFailedRegistrySave()
			continue
		}
		s.stampSaveLoopTick()
		// Debounce, but stay cancelable: a stop during the delay flushes the
		// pending request synchronously instead of abandoning it, so shutdown
		// keeps the durability the delayed write was promising.
		select {
		case <-s.saveLoopStop:
			s.saveLoopFlush()
			return
		case <-time.After(registrySaveDelay):
		}
		s.saveLoopFlush()
	}
}

// saveLoopFlush is one debounced write, with saveLoop's historical
// warn-and-continue error handling (a failed periodic save is retried by the
// next requestSave; it must not kill the loop). The outcome is recorded for
// /readyz: a failure stays visible there until a later attempt succeeds.
func (s *HubServer) saveLoopFlush() {
	err := s.saveRegistryNow()
	s.recordRegistrySaveResult(err)
	if err != nil {
		s.logger.Warn("hub registry save failed", "path", s.regPath(), "error", err)
	}
}

// StopSaveLoop stops the debounced registry-save goroutine and waits for it to
// exit, flushing any pending save request first (#4774). After it returns, no
// further registry write can come from this server — which is what a test
// holding the registry in a t.TempDir needs before the framework removes it.
// Safe to call multiple times, and a no-op on bare &HubServer{} literals that
// never started the loop.
func (s *HubServer) StopSaveLoop() {
	if s.saveLoopStop == nil {
		return
	}
	s.saveLoopStopOnce.Do(func() { close(s.saveLoopStop) })
	<-s.saveLoopDone
}

func (s *HubServer) findContributeHive() *RegistryEntry {
	// Snapshot the candidates under the read lock and release it before the
	// SSRF guard: isPrivateURL resolves DNS, which can block for seconds, and
	// holding s.mu across it stalls every registry writer on the public
	// contribute endpoints (#28662).
	s.mu.RLock()
	var candidates []RegistryEntry
	for _, h := range s.registry.Hives {
		if h.Online && h.IsPublic && h.DashboardURL != "" && h.Owner != "" {
			candidates = append(candidates, h)
		}
	}
	s.mu.RUnlock()
	for _, h := range candidates {
		if !isPrivateURL(context.Background(), h.DashboardURL) {
			cp := h
			return &cp
		}
	}
	return nil
}

const contributorRelayDocsURL = "https://docs.hivecommons.dev/docs/hive/contributor-relay"

type contributeLandingHive struct {
	ID                 string
	Name               string
	Org                string
	URL                string
	ContributorCount   int
	ActiveContributors int
	ActionableIssues   int
	ActionablePulls    int
}

func (s *HubServer) handleContributeLanding(w http.ResponseWriter, r *http.Request) {
	if !isCanonicalHubRequest(r) {
		s.writeHubErrorPage(w, http.StatusNotFound)
		return
	}

	hives := s.contributeLandingHives()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Hive — Contribute</title>
  <style>
    :root{color-scheme:dark;--bg:#0d1117;--panel:#161b22;--panel2:#0f172a;--text:#e6edf3;--muted:#8b949e;--line:#30363d;--accent:#f0b429;--link:#58a6ff}
    *{box-sizing:border-box}
    body{margin:0;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:radial-gradient(circle at top left,#1f2937 0,#0d1117 42rem);color:var(--text)}
    main{max-width:1080px;margin:0 auto;padding:56px 24px}
    .hero{padding:40px;border:1px solid var(--line);border-radius:24px;background:linear-gradient(135deg,rgba(240,180,41,.16),rgba(22,27,34,.92))}
    .eyebrow{text-transform:uppercase;letter-spacing:.12em;color:var(--accent);font-size:.78rem;font-weight:700;margin:0 0 12px}
    h1{font-size:clamp(2.2rem,6vw,4.5rem);line-height:.95;margin:0 0 18px}
    p{color:var(--muted);line-height:1.65;font-size:1rem}
    .lead{max-width:760px;font-size:1.15rem}
    .actions{display:flex;flex-wrap:wrap;gap:12px;margin-top:26px}
    .btn{display:inline-flex;align-items:center;gap:8px;padding:12px 18px;border-radius:999px;font-weight:700;text-decoration:none;border:1px solid var(--line);color:var(--text);background:rgba(255,255,255,.04)}
    .btn.primary{background:var(--accent);color:#0d1117;border-color:var(--accent)}
    .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:16px;margin-top:28px}
    .card{display:flex;flex-direction:column;gap:12px;padding:22px;border:1px solid var(--line);border-radius:18px;background:rgba(22,27,34,.88)}
    .card h2{font-size:1.1rem;margin:0}
    .meta{display:flex;flex-wrap:wrap;gap:8px;color:var(--muted);font-size:.86rem}
    .pill{border:1px solid var(--line);border-radius:999px;padding:4px 9px;background:rgba(255,255,255,.03)}
    .empty{padding:24px;border:1px dashed var(--line);border-radius:18px;background:rgba(22,27,34,.65)}
    a{color:var(--link)}
    .lf-legal-footer{max-width:1080px;margin:0 auto;padding:0 24px 40px;text-align:center;font-size:.8rem}
  </style>
</head>
<body>
  <main>
    <section class="hero">
      <p class="eyebrow">Contributor relay</p>
      <h1>Contribute compute to public hives</h1>
      <p class="lead">Hive's contributor relay, ClankeR, lets you lend your AI CLI to a public hive. Pick a hive below, open its contributor portal, and it will show live queue status plus setup commands for your backend.</p>
      <div class="actions">
        <a class="btn primary" href="/get-started#contribute">Contributor quickstart</a>
        <a class="btn" href="%[1]s">Relay docs</a>
        <a class="btn" href="https://hivecommons.dev/discord">Discord</a>
        <a class="btn" href="https://www.twitch.tv/hivecommons">Live stream (Twitch)</a>
      </div>
    </section>
    <section aria-labelledby="hive-list-title">
      <h2 id="hive-list-title" style="margin:34px 0 0">Public hives accepting contributions</h2>
      %[2]s
    </section>
    <section class="card" id="apple-mlx" aria-labelledby="apple-mlx-title" style="margin-top:28px">
      <h2 id="apple-mlx-title">Apple MLX: local ClankeR inference</h2>
      <p>Apple Silicon only: macOS 14+, native arm64 Python 3.10+ and Node 22.19+. Intel Macs and Rosetta are unsupported. MLX-LM runs on your Mac; Pi 1.4.0+ supplies the coding tools in the contributor container. This is optional local inference, not Apple sign-in, a hosted Hive backend or an Apple endorsement.</p>
      <p>Choose a hive above and select <strong>Apple MLX</strong> on its contributor page for OS-aware installation and copyable commands. Install just, gh, Pi and MLX-LM in a native Python virtualenv as described in the setup guide. Docker Desktop 4.34+ requires you to enable host networking. Podman machine and Kubernetes cannot use this loopback-only Mac route.</p>
      <pre style="overflow-x:auto"><code># From your Hive source checkout, with HIVE_MLX_PYTHON pointing to your virtualenv:
# Terminal 1: explicitly load your already-downloaded, tool-capable model:
just contribute-mlx-serve /Users/YOU/models/tool-coder
# Terminal 2: explicitly request two bounded tool-call verification turns:
just contribute-mlx-setup /Users/YOU/models/tool-coder --verify-tools
export AGENT_MODEL=mlx//Users/YOU/models/tool-coder
export HIVE_HUB=https://YOUR-CHOSEN-HIVE
just contribute-check pi
just contribute-setup pi
just contribute-mlx</code></pre>
      <p>Download model weights yourself within your shared-RAM budget; the relay container limit does not cap host inference memory. No automatic weight downloads, public listener, cloud fallback or memory-setting changes. Not every model supports tools; the protocol probe is not a coding-quality benchmark. Live Mac inference is not certified by mock CI.</p>
      <a href="%[1]s#apple-mlx-local-inference">Complete installation, model requirements and troubleshooting</a>
    </section>
  </main>
  `+lfProjectsLegalFooterHTML+`
</body>
</html>
`, html.EscapeString(contributorRelayDocsURL), renderContributeLandingHiveList(hives))
}

func isCanonicalHubRequest(r *http.Request) bool {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == hubCanonicalHost()
}

// contributeLandingEligible is the heartbeat gate for the /contribute landing.
// It proves the spoke pod is alive, not that its portal is publicly reachable;
// contributeLandingHives adds the hub-side probe verdict on top.
func contributeLandingEligible(h RegistryEntry) bool {
	return h.Online && h.IsPublic && h.Owner != ""
}

func (s *HubServer) contributeLandingHives() []contributeLandingHive {
	// urlHealth is a leaf lock: read it before s.mu.
	reach := s.urlHealth.publicReachability()
	s.mu.RLock()
	defer s.mu.RUnlock()

	hives := make([]contributeLandingHive, 0, len(s.registry.Hives))
	for _, h := range s.registry.Hives {
		if !contributeLandingEligible(h) {
			continue
		}
		// #23490: a hive whose portal the hub's probe could not reach is not
		// advertised to public contributors. No probe result yet keeps it
		// listed.
		if ok, probed := reach[h.ID]; probed && !ok {
			continue
		}
		contributeURL := registryEntryContributeURL(h)
		if contributeURL == "" {
			continue
		}
		name := strings.TrimSpace(h.ProjectName)
		if name == "" {
			name = strings.TrimSpace(h.Name)
		}
		if name == "" {
			name = strings.TrimSpace(h.Org)
		}
		if name == "" {
			name = h.ID
		}
		hives = append(hives, contributeLandingHive{
			ID:                 h.ID,
			Name:               name,
			Org:                h.Org,
			URL:                contributeURL,
			ContributorCount:   h.ContributorCount,
			ActiveContributors: h.ActiveContributors,
			ActionableIssues:   h.ActionableIssues,
			ActionablePulls:    h.ActionablePRs,
		})
	}
	sort.Slice(hives, func(i, j int) bool {
		if hives[i].Name == hives[j].Name {
			return hives[i].ID < hives[j].ID
		}
		return hives[i].Name < hives[j].Name
	})
	return hives
}

func registryEntryContributeURL(h RegistryEntry) string {
	if dashboardURL := publicDashboardBaseURL(h.DashboardURL); dashboardURL != "" {
		return dashboardURL + "/contribute"
	}
	if h.HiveType == "hosted" && h.ID != "" {
		return (&url.URL{Scheme: "https", Host: h.ID + "." + hubSpokeDomain(), Path: "/contribute"}).String()
	}
	return ""
}

func publicDashboardBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || host == "127.0.0.1" || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}

func renderContributeLandingHiveList(hives []contributeLandingHive) string {
	if len(hives) == 0 {
		return `<div class="empty"><p>No public hives are currently advertising a contributor portal. Check the quickstart or Discord for help finding the next available queue.</p></div>`
	}
	var b strings.Builder
	b.WriteString(`<div class="grid">`)
	for _, h := range hives {
		b.WriteString(`<article class="card">`)
		b.WriteString(`<div><h2>`)
		b.WriteString(html.EscapeString(h.Name))
		b.WriteString(`</h2>`)
		if h.Org != "" {
			b.WriteString(`<p style="margin:.35rem 0 0">`)
			b.WriteString(html.EscapeString(h.Org))
			b.WriteString(`</p>`)
		}
		b.WriteString(`</div><div class="meta">`)
		b.WriteString(fmt.Sprintf(`<span class="pill">%d registered</span>`, h.ContributorCount))
		b.WriteString(fmt.Sprintf(`<span class="pill">%d active</span>`, h.ActiveContributors))
		b.WriteString(fmt.Sprintf(`<span class="pill">%d issues</span>`, h.ActionableIssues))
		b.WriteString(fmt.Sprintf(`<span class="pill">%d PRs</span>`, h.ActionablePulls))
		b.WriteString(`</div><a class="btn primary" href="`)
		b.WriteString(html.EscapeString(h.URL))
		b.WriteString(`">Open contributor portal</a></article>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

func (s *HubServer) handleContributeProxy(w http.ResponseWriter, r *http.Request) {
	hive := s.findContributeHive()
	if hive == nil {
		w.Header().Set("Content-Type", "application/json")
		http.Error(w, `{"error":"no hives available for contribution"}`, http.StatusServiceUnavailable)
		return
	}
	target, err := url.Parse(hive.DashboardURL)
	if err != nil {
		http.Error(w, `{"error":"invalid hive dashboard URL"}`, http.StatusInternalServerError)
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = pinnedOrReplacedDefault(contributeProxyTransport)
	r.URL.Path = "/api/contribute/register"
	r.Host = target.Host
	s.logger.Info("proxying contribute registration", "hive", hive.ID, "target", target.String())
	proxy.ServeHTTP(w, r)
}

func (s *HubServer) handleContributeStatus(w http.ResponseWriter, r *http.Request) {
	hive := s.findContributeHive()
	if hive == nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"available": false,
			"message":   "no hives currently available for contribution",
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"available": true,
		"hive_id":   hive.ID,
		"hive_name": hive.Name,
		"org":       hive.Org,
	})
}

func (s *HubServer) handleContributeWSProxy(w http.ResponseWriter, r *http.Request) {
	hive := s.findContributeHive()
	if hive == nil {
		http.Error(w, "no hives available", http.StatusServiceUnavailable)
		return
	}
	target, err := url.Parse(hive.DashboardURL)
	if err != nil {
		http.Error(w, "invalid hive URL", http.StatusInternalServerError)
		return
	}
	proxy := newContributeWSReverseProxy(target)
	if proxy.Transport == nil {
		proxy.Transport = pinnedOrReplacedDefault(contributeProxyTransport)
	}
	r.URL.Path = "/api/contribute/ws"
	r.Host = target.Host
	s.logger.Info("proxying contribute WS", "hive", hive.ID, "target", target.String())
	proxy.ServeHTTP(w, r)
}

var newContributeWSReverseProxy = httputil.NewSingleHostReverseProxy

// contributeProxyTransport carries the contribute registration and WS proxies
// to the selected hive (#19221, part of #18986). findContributeHive admits a
// hive only when its self-reported DashboardURL passes isPrivateURL, but
// httputil's default transport resolved the name again when it dialled, so a
// DashboardURL whose name rebinds was checked as public and proxied to as
// private. This transport resolves each dial once, checks every answer with
// isPrivateURL, and connects only to an address it checked.
var contributeProxyTransport http.RoundTripper = pinnedFetchTransport(isPrivateURL)

// replacedDefaultTransport reports http.DefaultTransport when it was replaced
// with something other than *http.Transport (tests and instrumented builds
// inject a RoundTripper there). Every pinned call site shares this check so
// they honour the override the same way.
func replacedDefaultTransport() (http.RoundTripper, bool) {
	if _, ok := http.DefaultTransport.(*http.Transport); ok {
		return nil, false
	}
	return http.DefaultTransport, true
}

// pinnedOrReplacedDefault returns pinned, unless http.DefaultTransport was
// replaced; then that replacement is used.
func pinnedOrReplacedDefault(pinned http.RoundTripper) http.RoundTripper {
	if rt, ok := replacedDefaultTransport(); ok {
		return rt
	}
	return pinned
}

// privateURLDNSTimeout bounds DNS resolution inside the SSRF guard so a
// slow or malicious DNS server cannot block the caller indefinitely.
const privateURLDNSTimeout = 5 * time.Second

// hostResolver is the DNS seam used by isPrivateURL. Production ALWAYS uses
// defaultHostResolver — this indirection exists only so tests can supply a
// deterministic resolution result and stay hermetic in a network-isolated CI
// sandbox (audit finding L3, 2026-08-17 security review). Tests that override
// it must restore it via t.Cleanup. The fail-closed contract below (a resolver
// error means "private") is unchanged and must stay that way: swapping the
// resolver changes only WHERE answers come from, never how failures are
// treated. Mirrors the identical seam in pkg/dashboard.
type hostResolver func(ctx context.Context, host string) ([]string, error)

var privateURLResolver hostResolver = defaultHostResolver

func defaultHostResolver(ctx context.Context, host string) ([]string, error) {
	resolveCtx, cancel := context.WithTimeout(ctx, privateURLDNSTimeout)
	defer cancel()
	return (&net.Resolver{}).LookupHost(resolveCtx, host)
}

// isPrivateURL reports whether rawURL targets a destination that is not
// globally routable. It delegates to netguard, the one address classifier
// shared by every isPrivateURL site (#18991): literals in any spelling are
// classified with net/netip, names are resolved through privateURLResolver,
// and a resolver failure fails closed.
func isPrivateURL(ctx context.Context, rawURL string) bool {
	return netguard.IsPrivateURL(ctx, rawURL, netguard.Resolver(privateURLResolver))
}

// pinnedFetchTransport returns the transport for a fetch whose URL a remote
// party chose and that guard already checked (#18992). The pre-fetch guard
// resolves the name, and a default http.Client resolves it again when it
// dials, so a self-reported DashboardURL whose name rebinds passed the guard
// as public and was connected to as private. This transport resolves each
// dial once through privateURLResolver, runs guard on every answer, and
// connects to an address it checked, for every connection including redirect
// hops. guard is called on each dial, not captured, so a test that swaps the
// guard var behind it reaches its loopback server through the same path.
func pinnedFetchTransport(guard func(ctx context.Context, rawURL string) bool) *http.Transport {
	return netguard.PinnedDialer{
		Resolve: func(ctx context.Context, host string) ([]string, error) { return privateURLResolver(ctx, host) },
		Refuse:  func(ctx context.Context, target string) bool { return guard(ctx, "http://"+target) },
	}.Transport()
}

func clampInt(v, min, max int) int {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// maxFleetCount bounds a single hive's reported fleet contribution count, so a
// malicious or buggy spoke can't inflate the public fleet total with an absurd
// value. Ten million PRs from one hive is already far beyond plausible.
const maxFleetCount = 10_000_000
const maxRunWaitSeconds int64 = 365 * 24 * 60 * 60

// maxQuadrantSpend bounds a hive's reported per-window token spend for the same
// reason maxFleetCount bounds counts: quadrant criteria map it onto fixed
// curves and the fleet view takes a median, so one absurd value cannot flatten
// other hives, but it would still render as a nonsense row and feed the
// per-hive Delta. A trillion tokens in one budget window is orders of magnitude
// beyond any real usage.
const maxQuadrantSpend int64 = 1_000_000_000_000

// clampFleetCount validates a spoke-reported fleet count pointer. nil stays nil
// (the hive reported nothing — it must NOT be aggregated as a zero). A negative
// value is treated as nil (garbage → don't count). Otherwise it is clamped to
// [0, maxFleetCount] and returned as a fresh pointer (never aliasing the
// caller's payload).
func clampFleetCount(v *int) *int {
	if v == nil || *v < 0 {
		return nil
	}
	c := clampInt(*v, 0, maxFleetCount)
	return &c
}

func sanitizeRunsSummary(in *RunsSummary) *RunsSummary {
	if in == nil {
		return nil
	}
	out := &RunsSummary{}
	if in.Active != nil && *in.Active >= 0 {
		v := clampInt(*in.Active, 0, maxFleetCount)
		out.Active = &v
	}
	if in.WaitingOnHuman != nil && *in.WaitingOnHuman >= 0 {
		v := clampInt(*in.WaitingOnHuman, 0, maxFleetCount)
		out.WaitingOnHuman = &v
	}
	if in.OldestWaitSeconds != nil && *in.OldestWaitSeconds >= 0 {
		v := clampInt64(*in.OldestWaitSeconds, 0, maxRunWaitSeconds)
		out.OldestWaitSeconds = &v
	}
	if in.LastStageCompletedAt != nil {
		if t := sanitizeHeartbeatTime(*in.LastStageCompletedAt); t != "" {
			out.LastStageCompletedAt = &t
		}
	}
	if out.Active == nil && out.WaitingOnHuman == nil && out.OldestWaitSeconds == nil && out.LastStageCompletedAt == nil {
		return nil
	}
	return out
}

// clampQuadrantSpend sanitises a reported token spend the same way
// clampFleetCount handles counts: a negative is nonsense from the spoke and
// becomes nil ("not reported") rather than zero, so it can never be mistaken
// for a hive that genuinely consumed nothing.
//
// The upper bound is deliberately generous — this is a token count over a
// budget window, not a small tally — but it exists so a corrupt payload cannot
// render as an absurd efficiency reading or skew the fleet median.
func clampQuadrantSpend(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	c := clampInt64(*v, 0, maxQuadrantSpend)
	return &c
}

// maxRemediationAgents bounds the remediation-hint detector collections
// (#5577) per hive, mirroring the maxAgents cap on the agent list itself: no
// hive has more agents than that, so anything larger is a broken or hostile
// payload.
const maxRemediationAgents = 50

// maxAgentErrorStreak bounds a single agent's reported consecutive-failure
// count. The verdict only needs "≥ threshold"; the spoke already caps at
// 10 000, so anything past this is garbage, not a bigger emergency.
const maxAgentErrorStreak = 10_000

// sanitizeAgentErrorStreaks validates a spoke-reported error-streak map. nil
// stays nil ("not measured" — carried forward, never treated as all-clear); a
// non-nil map stays non-nil even when everything inside is dropped, so a
// measured all-clear still overwrites a stale streak. Agent names pass the
// identifier sanitizer, non-positive streaks are dropped (a zero streak is
// simply absence), and both entry count and per-agent value are clamped.
func sanitizeAgentErrorStreaks(in map[string]int) map[string]int {
	if in == nil {
		return nil
	}
	out := make(map[string]int, len(in))
	for name, streak := range in {
		if len(out) >= maxRemediationAgents {
			break
		}
		name = sanitizeHeartbeatField(name)
		if name == "" || streak <= 0 {
			continue
		}
		out[name] = clampInt(streak, 1, maxAgentErrorStreak)
	}
	return out
}

// sanitizeAgentNameList validates a spoke-reported agent-name list with the
// same nil-vs-empty discipline as sanitizeAgentErrorStreaks: nil stays nil,
// a measured empty list stays non-nil. Names pass the identifier sanitizer,
// empties are dropped, and the list is capped.
func sanitizeAgentNameList(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, name := range in {
		if len(out) >= maxRemediationAgents {
			break
		}
		name = sanitizeHeartbeatField(name)
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// parseHeartbeatTime converts an RFC3339 timestamp from a heartbeat into a
// time.Time, yielding the zero time for both an empty string (a spoke too old
// to report it) and an unparseable one. Callers treat the zero time as "not
// reported"; this mirrors how FleetStatsCollectedAt is handled at the upsert.
func parseHeartbeatTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.IsZero() {
		return time.Time{}
	}
	return t
}

func sanitizeHeartbeatTime(s string) string {
	t := parseHeartbeatTime(strings.TrimSpace(s))
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// sanitizeAuditChainHead keeps a heartbeat's audit_chain_head only when it is
// what the spoke writes, a lowercase hex SHA-256, and drops anything else.
func sanitizeAuditChainHead(s string) string {
	if len(s) != 64 {
		return ""
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return s
}

func clampInt64(v, min, max int64) int64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func sanitizeHeartbeatField(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '/' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// maxProseFieldRunes bounds a sanitized prose field. Prose fields carry full
// sentences (an App-permission diagnosis, an upgrade failure cause), so the cap
// is generous — but a hostile or broken spoke must still not be able to bloat
// the registry with megabytes of "detail".
const maxProseFieldRunes = 500

// sanitizeProseField sanitizes a spoke-reported HUMAN-READABLE string — a
// sentence the dashboard renders verbatim to a person, such as
// GitHubAppPermIssue, UpgradeError, AdvisoryError, a leaderboard task title, or
// a health-check detail.
//
// This is DELIBERATELY separate from sanitizeHeartbeatField. That allowlist is
// for identifiers (hive IDs, branches, owners, agent states) where a space is
// never legal — but applied to prose it deletes every space and renders
// "The GitHub App is configured but has no installation." as
// "TheGitHubAppisconfiguredbuthasnoinstallation.", which is exactly the
// mangling this variant exists to end. Identifiers keep the strict sanitizer;
// only fields whose value is a sentence go through this one.
//
// What it keeps: letters, digits, spaces, and normal punctuation — the text
// stays a readable sentence.
//
// What it still neutralizes:
//   - '<', '>' and '&' are dropped, so no tag and no entity can ever be formed
//     even if a future render path forgets to escape;
//   - backticks are dropped (they are fenced-code/template metacharacters in
//     every surface this text could be pasted into);
//   - newlines, carriage returns and tabs become single spaces (these fields
//     are one-line UI strings and log fields);
//   - all other control characters (including ESC, so ANSI sequences cannot
//     ride along) are dropped;
//   - runs of whitespace collapse to one space and the result is trimmed;
//   - length is capped at maxProseFieldRunes.
func sanitizeProseField(s string) string {
	var b strings.Builder
	for _, c := range s {
		switch {
		case c == '\n' || c == '\r' || c == '\t':
			b.WriteRune(' ')
		case c < 0x20 || c == 0x7f:
			// Other control characters (incl. ESC): dropped entirely.
		case c == '<' || c == '>' || c == '&' || c == '`':
			// HTML/markup-dangerous: dropped.
		default:
			b.WriteRune(c)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if runes := []rune(out); len(runes) > maxProseFieldRunes {
		out = string(runes[:maxProseFieldRunes])
	}
	return out
}

func sanitizePublicURLSelfCheck(in *PublicURLSelfCheck) *PublicURLSelfCheck {
	if in == nil {
		return nil
	}
	status := sanitizeHeartbeatField(in.Status)
	if status != PublicURLSelfCheckOK && status != PublicURLSelfCheckFail && status != PublicURLSelfCheckUnknown {
		return nil
	}
	out := &PublicURLSelfCheck{
		Status:     status,
		CheckedAt:  sanitizeHeartbeatField(in.CheckedAt),
		Error:      sanitizeProseField(in.Error),
		HTTPStatus: clampInt(in.HTTPStatus, 0, 599),
	}
	return out
}

func sanitizeRouteExistenceCheck(in *RouteExistenceCheck) *RouteExistenceCheck {
	if in == nil {
		return nil
	}
	status := sanitizeHeartbeatField(in.Status)
	if status != RouteExistenceFound && status != RouteExistenceMissing && status != RouteExistenceUnknown {
		return nil
	}
	return &RouteExistenceCheck{
		Status:    status,
		CheckedAt: sanitizeHeartbeatField(in.CheckedAt),
		Host:      sanitizeHeartbeatField(in.Host),
		Kind:      sanitizeHeartbeatField(in.Kind),
		Error:     sanitizeProseField(in.Error),
	}
}

// sanitizeImageRef sanitizes a container image reference reported by a spoke.
//
// This is DELIBERATELY separate from sanitizeHeartbeatField rather than a
// widening of it. That allowlist is applied to roughly a dozen fields — hive
// IDs, versions, branches, governor mode, owner, agent names and states,
// leaderboard usernames — none of which may legally contain a colon, so
// admitting one globally would loosen all of them at once to fix a single
// field.
//
// An image ref is the one heartbeat field where a colon is structural: it
// separates repo from tag ("hive:v2-latest"), introduces a digest algorithm
// ("@sha256:..."), and delimits a registry port ("registry:5000/..."). The
// shared sanitizer stripped it, turning "ghcr.io/hivecommons/hive:v2-latest"
// into "ghcr.io/hivecommons/hivev2-latest" — a ref with no tag separator,
// which the pinned-image drift rule then reported as a CRITICAL pin on eleven
// perfectly healthy rolling hives.
//
// The allowlist is exactly the character set legal in an OCI reference:
// alphanumerics plus the "-_./" of a repository path, ":" for tag/port/digest
// algorithm, and "@" for a digest. Everything else — quotes, angle brackets,
// whitespace, control characters — is still dropped, so a hostile spoke cannot
// inject markup into a hub-rendered string.
func sanitizeImageRef(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '/' || c == ':' || c == '@' {
			b.WriteRune(c)
		}
	}
	return b.String()
}

// sanitizeImageDigest sanitizes a spoke-reported running image digest
// (#26127). Unlike an image ref, a digest is a closed shape — "sha256:" plus
// exactly 64 hex characters — so the whole value is VALIDATED rather than
// filtered character by character: a truncated, mangled or hostile value
// becomes empty instead of a plausible-looking digest. Empty means the spoke
// reported nothing usable, which every consumer reads as no-signal.
func sanitizeImageDigest(s string) string {
	d := strings.ToLower(strings.TrimSpace(s))
	if d == "" {
		return ""
	}
	// A spoke may report the full pullable form "repo@sha256:…"; the digest
	// is everything after the last "@".
	if at := strings.LastIndex(d, "@"); at >= 0 {
		d = d[at+1:]
	}
	const prefix = "sha256:"
	if !strings.HasPrefix(d, prefix) {
		return ""
	}
	hex := d[len(prefix):]
	if len(hex) != 64 {
		return ""
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return d
}

// sanitizeRepoEntry makes a repo entry satisfy isValidRepoRef.
//
// A repo may legitimately be a bare name ("cuga-agent") or a cross-org
// reference ("laredo/cuga-agent") — both are supported config. What is NOT
// valid is a pasted URL ("github.ibm.com/enricom-ibm/jackrabbit"), which has
// two slashes: the hub rejects the spoke's heartbeat with "invalid repo name",
// /api/livez then fails on the stale heartbeat, and the pod crash-loops.
//
// Strip the scheme and a leading hostname (a first segment containing a dot),
// then keep at most the last two segments so a valid cross-org ref survives.
func sanitizeRepoEntry(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	// Drop a leading hostname: "github.ibm.com/org/repo" -> "org/repo".
	if len(parts) > 2 && strings.Contains(parts[0], ".") {
		parts = parts[1:]
	}
	// Anything still deeper than owner/repo keeps only its last two segments.
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

// forgeAPIURLForHost turns a forge kind and host into the API base URL the
// spoke should use. GitHub Enterprise serves its v3 API at
// https://<host>/api/v3 — the working reference is hosted-open-source-osscar,
// which runs against github.ibm.com with exactly that value.
//
// GitLab and Gitea deliberately return an empty URL. Their adapters own the
// /api/v4 and /api/v1 suffixes respectively, so adding either suffix here would
// duplicate the API-path contract. More importantly, treating either host as
// GitHub Enterprise would aim the spoke at a nonexistent /api/v3 endpoint.
//
// Public github.com (and an empty host) return "", meaning "leave the spoke's
// github.api_url alone" — its own default is already https://api.github.com,
// and pushing a value here would overwrite a hand-tuned config. An empty or
// legacy kind retains the original host-based GitHub/GHE inference.
func forgeAPIURLForHost(kind, host string) string {
	switch ForgeKind(strings.ToLower(strings.TrimSpace(kind))) {
	case ForgeGitLab, ForgeGitea, ForgeForgejo:
		return ""
	}
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" || host == "github.com" || host == "api.github.com" {
		return ""
	}
	return "https://" + host + "/api/v3"
}

// registryResponse is the /api/registry wire shape: the persisted Registry plus
// read-time derivations. The embedding is deliberate — it flattens, so every
// existing field keeps its exact place and an old client sees no change.
type registryResponse struct {
	Registry
	// RepoOverlaps lists work items claimed by more than one spoke (#5691).
	// Omitted entirely when the fleet is clean, so its presence is the signal.
	RepoOverlaps []RepoOverlap `json:"repoOverlaps,omitempty"`
}
