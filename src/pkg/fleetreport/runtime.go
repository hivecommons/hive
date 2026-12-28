package fleetreport

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/config"
)

// TriggerRuntimeError is the fleet-report trigger for the "unusual runtime
// error" allow-list below (hivecommons/hive#11868). Unlike the ACMM-shortfall
// trigger it needs no unmet criterion: the class itself is the attribution.
const TriggerRuntimeError = "runtime-error"

// Runtime error classes. Each is an explicit allow-list entry: an error site
// opts in by calling Observe with one of these, so an arbitrary logged error
// never becomes an upstream issue by accident.
//
// The classes the agent runtime and its watchdog emit are declared in
// the crux root (the runtime reports through crux.ConditionReporter and
// must not import this package); they are aliased here so the allow-list
// below and every host-side caller keep one name.
const (
	ClassRestartStorm             = crux.ClassRestartStorm
	ClassKickFailedRepeatedly     = crux.ClassKickFailedRepeatedly
	ClassPanicRecovered           = "panic_recovered"
	ClassModelDiscoveryDegraded   = "model_discovery_degraded"
	ClassInferenceAuthFailed      = "inference_auth_failed"
	ClassAdvisoryPostFailed       = "advisory_post_failed"
	ClassUpgradeStalled           = "upgrade_stalled"
	ClassDataDiskPressure         = crux.ClassDataDiskPressure
	ClassGitHubAppTokenMintFailed = crux.ClassGitHubAppTokenMintFailed
	ClassGitHubAppNotInstalled    = crux.ClassGitHubAppNotInstalled
	ClassForgeUnreachable         = crux.ClassForgeUnreachable
	ClassUnexpectedHub5xx         = "unexpected_http_5xx_from_hub"
	ClassUnclassifiedRepeated     = "unclassified_error_repeated"
	// ClassAgentStall, ClassAgentCrashLoop and ClassCIPollNudge replace the
	// retired hive-code-defect trigger (hivecommons/hive#13470): the harness
	// counters that used to be synthesised into a bare "Fleet report: …
	// hive-code defect" issue are now observed at the hook site that owns
	// them, so the report carries kick/pane context like every other class.
	ClassAgentStall           = crux.ClassAgentStall
	ClassAgentCrashLoop       = crux.ClassAgentCrashLoop
	ClassCIPollNudge          = crux.ClassCIPollNudge
	ClassCavemanPluginMissing = crux.ClassCavemanPluginMissing
	// ClassSandboxJobNeverStarted: a Job-runtime kick pod was placed but its
	// sandbox never started (hivecommons/hive#22253); the manager reports it
	// once per (agent, node, pod-start detail) instead of the kick failing as
	// an ordinary timeout.
	ClassSandboxJobNeverStarted = crux.ClassSandboxJobNeverStarted
	// ClassSandboxJobStartStalled: a Job-runtime kick pod kept pulling its
	// images past the extended start grace (hivecommons/hive#22507).
	ClassSandboxJobStartStalled = crux.ClassSandboxJobStartStalled
	// ClassSandboxJobDeadlineExceeded and ClassSandboxVerifyFailed: a sandbox
	// Job hit its deadline, or the publish.verify commands keep failing, so
	// kicks end without a PR. Observed by the agent manager.
	ClassSandboxJobDeadlineExceeded = crux.ClassSandboxJobDeadlineExceeded
	ClassSandboxVerifyFailed        = crux.ClassSandboxVerifyFailed
	// ClassIssueRequestStuck and ClassEffectLedgerOpStuck are queue-health
	// classes: a relay request that keeps failing or a journaled external
	// effect that stays Unknown is work the hive is silently not doing. Both
	// are fed by the owning component once ITS stuck threshold is crossed
	// (pkg/github issue-request watcher, pkg/convergence/mutation boundary),
	// so the class itself fires on the first observation.
	ClassIssueRequestStuck   = "issue_request_stuck"
	ClassEffectLedgerOpStuck = "effect_ledger_op_stuck"
	// ClassCruxRuntimeUnavailable: the sidecar `crux serve` the hive was
	// built against is unreachable (hivecommons/hive#14138 stage 4). Raised
	// by cmd/hive's runtime watcher on the first failed probe and cleared
	// on the first success; while it holds, kicks are refused with
	// crux.ErrRuntimeUnavailable rather than queued.
	ClassCruxRuntimeUnavailable = crux.ClassRuntimeUnavailable
)

// Log-fed classes: faults that have no dedicated hook site and are recognised
// from their WARN+ log line by the slog feed (see LogFedClass).
const (
	ClassTmuxSessionCheckFailed = "tmux_session_check_failed"
	ClassAgentPaneTimeout       = "agent_pane_timeout"
	// ClassClaudePermissionDialog: the trust-prompt watcher found a Claude
	// Code permission dialog on an agent pane that is meant to run with
	// --dangerously-skip-permissions (hivecommons/hive#26494). The watcher
	// answers option 1 and restores the bypass posture per dialog, but the
	// dialog itself means the flag did not take effect on that launch — a
	// launch-posture defect worth its own report, not an unclassified error.
	ClassClaudePermissionDialog     = "claude_permission_dialog"
	ClassProxyTLSHandshakeFailed    = "proxy_tls_handshake_failed"
	ClassAgentDirSetupFailed        = "agent_dir_setup_failed"
	ClassReviewEvidenceWriteFail    = "review_evidence_write_failed"
	ClassFeedbackIssueRefreshFailed = "feedback_issue_refresh_failed"
	ClassBeadFactIngestFailed       = "bead_fact_ingest_failed"
	ClassSelfReportClearedFailed    = "selfreport_cleared_comment_failed"
	ClassGitHubAppRepoNotCovered    = "github_app_repo_not_covered"
	ClassProxyConnectDialFailed     = "proxy_connect_dial_failed"
	ClassProxyPlainForwardRefused   = "proxy_plain_forward_refused"
	ClassProxyTunnelRefused         = "proxy_tunnel_refused"
	// ClassSandboxRelayRefused: the sandbox read relay keeps refusing Job
	// requests with 407, 403 or 503 (a stale per-kick key, a policy refusal or
	// an unavailable read credential). The WARN carries the running totals.
	ClassSandboxRelayRefused     = "sandbox_relay_refused"
	ClassInferenceUpstreamError  = "inference_upstream_error"
	ClassInferenceCallerUnknown  = "inference_caller_unidentified"
	ClassInferenceNoRoute        = "inference_no_route"
	ClassProxyWriterUnidentified = "proxy_writer_unidentified"
	// ClassProxyUpstreamDegraded: the MITM/transparent proxy's TLS dial to a
	// GitHub-family host keeps failing (hivecommons/hive#18867). A burst is
	// environment degradation (a flaky egress path), kept in the hive's logs
	// and not filed; only a failure that persists past proxyUpstreamSustained
	// is reportable, and then as an operator action on that spoke.
	ClassProxyUpstreamDegraded       = "proxy_upstream_degraded"
	ClassInferenceBackendAuthFailure = "inference_backend_auth_failure"
	ClassSHAPollCommitMsgUnavail     = "sha_poll_commit_message_unavailable"
	ClassKickFreshnessWithheld       = "kick_freshness_withheld"
	ClassOpenPRGuardLabelFailed      = "open_pr_guard_label_failed"
	ClassOpenPRGuardListingFailed    = "open_pr_guard_listing_failed"
	ClassModelsEndpointEmpty         = "models_endpoint_empty"
	ClassAgentLoginRequired          = "agent_login_required"
	// ClassAgentLoginRestartGaveUp: the token-restart heal exhausted its
	// per-agent cap while the agent still sits at a login prompt
	// (hivecommons/hive#22693). The WARN is latched to once per agent per
	// episode by the heal's own give-up latch plus the 24h window (#17483),
	// so the repeat threshold is only crossed when SEVERAL agents gave up
	// inside the window, all pointing at the same dead shared credential the
	// file-level probe cannot refute (the #18732 revoked-grant shape, on a
	// backend with no live verifier). Unlike agent_login_required this is
	// filed upstream: the login detector defers to the heal exactly when the
	// credential file looks valid, so the report IS the operator alert.
	ClassAgentLoginRestartGaveUp = "agent_login_restart_gave_up"
	ClassPRRequestHeadUnpushed   = "pr_request_head_unpushed"
	ClassPRRequestHeadInvalid    = "pr_request_head_invalid"
	// ClassPushBranchLeaseRejected: the push relay's --force-with-lease could
	// not be verified because the remote branch moved after the agent last
	// fetched (hivecommons/hive#21225). The watcher recovers the recoverable
	// case itself (fetch, then retry with a refreshed lease) and logs that at
	// INFO; this class covers the named refusal (the remote holds a commit the
	// lane did not author) and an exhausted refresh, so they are not filed as
	// unclassified_error_repeated.
	ClassPushBranchLeaseRejected = "push_branch_lease_rejected"
	ClassIOScanClassifierUnavail = "ioscan_classifier_unavailable"
	ClassGitHubFetchTransient    = "github_fetch_transient"
	ClassLabelProvisioningFailed = "label_provisioning_failed"
	ClassAgentCLIRestartLoop     = "agent_cli_restart_loop"
	ClassAgentGitHubCapReached   = "agent_github_api_cap_reached"
	ClassCopilotCLIHung          = "copilot_cli_hung"
	ClassTranscriptScanSlow      = "transcript_scan_slow"
	ClassSharedCIRerunForbidden  = "shared_ci_rerun_forbidden"
	ClassIssueClaimEffectFailed  = "issue_claim_effect_failed"
	// ClassGFILabellingForbidden: the good-first-issue sweep's GitHub App
	// installation cannot write a repository in the project's repos (GitHub
	// answered 403 "Resource not accessible by integration";
	// hivecommons/hive#22598). The sweep records the refusal once per
	// repository and stops retrying, and the WARN names the remedy: install
	// the App on the repository or drop it from the project's repos. Only
	// the owner can act on it, so it is local-only (localOnlyCondition,
	// hivecommons/hive#24213).
	ClassGFILabellingForbidden       = "gfi_labelling_forbidden"
	ClassGitHubAppAlertsPermission   = "github_app_alerts_permission_missing"
	ClassGitHubAppStatusesPermission = "github_app_statuses_permission_missing"
	ClassHubHeartbeatUnprovisioned   = "hub_heartbeat_rejected_unprovisioned"
	ClassProxyPlainForwardFailed     = "proxy_plain_forward_failed"
	ClassAgentLifecycleRepeated      = "agent_lifecycle_repeated"
	// ClassTerminalProxyUnreachable: the dashboard's /terminal reverse proxy
	// could not reach ttyd at all — a refused loopback connection, or a
	// missing Unix socket in socket mode (hivecommons/hive#24093). The
	// dashboard answers its own 502 "Terminal unavailable" and the
	// entrypoint respawns ttyd, so this is an operator condition on that
	// spoke, not a defect in the proxy; without the class a user retrying a
	// dead terminal (6 times in 10 min) was filed as
	// unclassified_error_repeated.
	ClassTerminalProxyUnreachable = "terminal_proxy_unreachable"
	// ClassGitHubCredentialsRejected: GitHub answered a hive API call with
	// 401 Bad credentials (hivecommons/hive#20621). The token the hive
	// uses was revoked, expired or is wrong, which is an operator credential
	// problem on that spoke, not a fleet defect, so it is local-only. Also
	// covers a suspended App installation (hivecommons/hive#27498).
	ClassGitHubCredentialsRejected = "github_credentials_rejected" // #nosec G101 -- a class name, not a credential
	// ClassSpekStreamUnavailable: a Spektacular live meeting child
	// (`spektacular meeting`) keeps exiting and is restarted with backoff
	// (hivecommons/hive#18630). A spektacular without the command is
	// detected once and never restarted, so it does not reach this class.
	ClassSpekStreamUnavailable = "spek_stream_unavailable"
	// A restart or normal stop can invalidate a pending bootstrap without
	// indicating a restart storm; only repeated interruptions are reportable.
	ClassStartupKickInterrupted = "startup_kick_interrupted"
)

// ClassSelfReportWriteFailed: the self-report publisher's own upstream write
// (issue create/join/comment, or the hub relay) failed with a non-transient
// error: a hub that rejects the credential, answers 4xx or 500, or returns a
// body the relay cannot decode. Transient failures (connection refused,
// timeouts, DNS, and the hub answering 502, 503 or 504 while it or the hive
// restarts) never reach the feed: the publisher retries them with backoff and
// the slogfeed filter keeps them local (#21807, #22968). Without this
// class the constant message "fleet report: upstream write failed" is keyed
// alone, so six fingerprint-distinct reports failing in one cycle read as one
// repeated unclassified defect.
const ClassSelfReportWriteFailed = "selfreport_upstream_write_failed"

const (
	// unclassifiedRepeatCount / unclassifiedRepeatWindow: the same unclassified
	// error string must recur this many times inside the window before it
	// qualifies as unusual.
	// sandboxFailureRepeatCount / sandboxFailureWindow / sandboxFailureIdleClear:
	// a sandbox Job deadline or publish.verify failure must repeat this many
	// times inside a day before it is reported, and clears after 1.5 quiet days.
	sandboxFailureRepeatCount = 3
	sandboxFailureWindow      = 24 * time.Hour
	sandboxFailureIdleClear   = 36 * time.Hour
	unclassifiedRepeatCount   = 5
	unclassifiedRepeatWindow  = 10 * time.Minute
	// unclassifiedIdleClear: an unclassified error that has not recurred for
	// this long (2× its window) is cleared, so a "cleared" comment follows
	// once the symptom stops instead of the condition idling until the TTL.
	unclassifiedIdleClear = 2 * unclassifiedRepeatWindow
	// proxyUpstreamSustained is how long upstream dial failures must persist
	// (no quiet gap of proxyUpstreamIdleClear) before they stop being treated
	// as a transient egress blip and become reportable.
	proxyUpstreamSustained = time.Hour
	// proxyUpstreamIdleClear: a quiet gap this long ends the episode and
	// restarts the persistence clock, so repeated short bursts never add up
	// to "sustained".
	proxyUpstreamIdleClear = 30 * time.Minute
	// diskPressureIdleClear: a log-fed data_disk_pressure key (a write that
	// failed with ENOSPC/EDQUOT) that has not recurred for this long is
	// cleared, so recovery is reported once writes succeed again instead of
	// the condition idling until runtimeEventTTL drops it silently.
	diskPressureIdleClear = time.Hour
	// kickFailureStreak is the consecutive-failure count that makes repeated
	// kick failures reportable.
	kickFailureStreak = 3
	// degradedMinDuration is how long model discovery must stay degraded.
	degradedMinDuration = time.Hour
	// forgeUnreachableSustained is how long a forge_unreachable condition must
	// stay open before it is reportable (hivecommons/hive#19403). A single
	// launch-time mint that timed out is an egress blip, cleared by the next
	// successful mint — the token refresh tick runs every 40m by default — so
	// only an outage that outlives a refresh is filed upstream.
	forgeUnreachableSustained = time.Hour
	// forgeUnreachableSandboxIdleClear ends a forge_unreachable condition
	// observed by a failed sandbox kick after this much quiet. Those
	// conditions are keyed "forge_unreachable|repo|phase"
	// (crux/agent auditSandboxFailed) and have no clear site: the mint
	// recovery paths clear by agent name, and a later successful kick for the
	// same repo never clears the key. Without an idle clear the 1h persistence
	// gate above files every single clone-token mint blip an hour after it
	// happened, reachability long since restored (hivecommons/hive#27365).
	// 30m matches proxyUpstreamIdleClear, the egress-blip quiet gap, and stays
	// under forgeUnreachableSustained so a blip can never age into a report:
	// Evidence() idle-clears before it qualifies. A real outage keeps failing
	// kicks, each observation refreshing the condition's LastSeen, and still
	// files after the hour.
	forgeUnreachableSandboxIdleClear = 30 * time.Minute
	// hub5xxStreak is how many consecutive 5xx answers from the hub (the
	// condition is cleared on the next accepted request) make it reportable,
	// so a single blip during a hub rollout is not filed upstream.
	hub5xxStreak = 3
	// AgentStallNudgeStreak is how many "continue" nudges an inference agent
	// must swallow without the pane moving before the stall is reportable; a
	// single nudge is the designed self-recovery working. A recovery (the pane
	// moved after a nudge) clears the condition, so the count is consecutive
	// unrecovered nudges — the same bar the retired dashboard synthesis
	// applied as StallNudges − StallRecoveries.
	AgentStallNudgeStreak = 3
	// ciPollNudgeWindow is the window a CI-poll nudge report claims: the
	// harness caps the nudge at one per kick, so recurrence is per day.
	ciPollNudgeWindow = 24 * time.Hour
	// runtimeEventTTL bounds how long an ordinary condition that is never
	// cleared keeps producing evidence; UntilCleared classes are exempt.
	runtimeEventTTL = 24 * time.Hour
	// maxDiagnosticsBytes caps the scrubbed diagnostics excerpt attached to a
	// report so an issue body stays readable.
	maxDiagnosticsBytes = 8 * 1024
	// maxTrackedConditions bounds the tracker so a misbehaving caller cannot
	// grow memory without limit.
	maxTrackedConditions = 256
)

// forgeUnreachableSandboxKeyPrefix is the key prefix of the forge_unreachable
// conditions a failed sandbox kick observes: crux/agent's auditSandboxFailed
// keys them "forge_unreachable|repo|phase", which no agent name looks like, so
// the class's IdleClear reaches exactly those keys and leaves the per-agent
// mint conditions (keyed by agent name, cleared by the next successful mint)
// on their explicit clear. crux may not import this package, so the key shape
// is pinned on the crux side by crux/agent
// TestAuditSandboxFailedForgeKeyPrefixStable.
const forgeUnreachableSandboxKeyPrefix = ClassForgeUnreachable + "|"

// ClassSpec describes one runtime error class.
type ClassSpec struct {
	// Component is the hive-owned component the class is attributed to.
	Component string
	Severity  string
	// MinCount is how many observations (within TTL) are needed before the
	// condition is reportable. 1 = immediately.
	MinCount int
	// MinDuration is how long the condition must persist before it is
	// reportable; zero = no persistence requirement.
	MinDuration time.Duration
	// UntilCleared keeps a stateful condition beyond the observation TTL;
	// its reporting site must explicitly clear it when recovery is confirmed.
	UntilCleared bool
	// Window, when set, requires MinCount observations inside this window
	// rather than cumulatively.
	Window time.Duration
	// IdleClear, when set, clears a condition that has had no observation
	// for this long on the next snapshot (recorded as cleared when it had
	// qualified), instead of letting it idle until the TTL drops it.
	IdleClear time.Duration
	// IdleClearKeyPrefix, when set, limits IdleClear to condition keys with
	// this prefix; other keys of the class are cleared only explicitly.
	IdleClearKeyPrefix string
	// Keywords are the human phrasings used to find an existing issue about
	// the same symptom (join-first search). Lower-case.
	Keywords []string
	// LogFed marks a class observed by the slog feed: a log line containing
	// one of its Keywords is counted under the class instead of
	// ClassUnclassifiedRepeated.
	LogFed bool
}

// LogFedKeyPrefix prefixes condition keys the slog feed derives from an
// error attribute rather than a message (e.g. data_disk_pressure's
// "log-fed: disk quota exceeded"). No other reporter clears these keys, so
// their class idle-clears them (IdleClearKeyPrefix).
const LogFedKeyPrefix = "log-fed: "

// Classes is the runtime error allow-list.
var Classes = map[string]ClassSpec{
	ClassRestartStorm:             {Component: "agent-runtime", Severity: "high", MinCount: 1, Keywords: []string{"restart storm", "restart-storm"}},
	ClassKickFailedRepeatedly:     {Component: "agent-runtime", Severity: "medium", MinCount: kickFailureStreak, Keywords: []string{"kick failed", "undeliverable kick", "kicks undeliverable", "re-kick backed off"}},
	ClassPanicRecovered:           {Component: "dashboard", Severity: "high", MinCount: 1, Keywords: []string{"panic recovered", "recovered panic"}},
	ClassModelDiscoveryDegraded:   {Component: "inference-gateway", Severity: "medium", MinCount: 1, MinDuration: degradedMinDuration, Keywords: []string{"model discovery degraded", "model discovery failed"}},
	ClassInferenceAuthFailed:      {Component: "backend-auth", Severity: "high", MinCount: 1, Keywords: []string{"litellm 401", "inference 401", "inference 403", "authentication failure"}},
	ClassAdvisoryPostFailed:       {Component: "github-client", Severity: "medium", MinCount: 1, Keywords: []string{"advisory post failed", "advisory digest"}},
	ClassUpgradeStalled:           {Component: "agent-lifecycle", Severity: "high", MinCount: 1, Keywords: []string{"upgrade stalled", "upgrade stall"}},
	ClassDataDiskPressure:         {Component: "agent-runtime", Severity: "high", MinCount: 1, IdleClear: diskPressureIdleClear, IdleClearKeyPrefix: LogFedKeyPrefix, Keywords: []string{"disk full", "disk pressure", "no space left", "disk quota exceeded"}},
	ClassGitHubAppTokenMintFailed: {Component: "github-client", Severity: "high", MinCount: 1, Keywords: []string{"token mint failed", "installation token", "agent token refresh failed"}},
	ClassGitHubAppNotInstalled:    {Component: "github-client", Severity: "medium", MinCount: 1, Keywords: []string{"github app installation id is unset", "github app has no installation"}},
	ClassUnexpectedHub5xx:         {Component: "dashboard", Severity: "medium", MinCount: hub5xxStreak, Keywords: []string{"hub 5", "hub returned 5"}},
	ClassUnclassifiedRepeated:     {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear},
	ClassAgentStall:               {Component: "agent-runtime", Severity: "medium", MinCount: AgentStallNudgeStreak, Keywords: []string{"agent stall", "stalled after kick", "continue nudge"}},
	ClassAgentCrashLoop:           {Component: "agent-runtime", Severity: "high", MinCount: 1, Keywords: []string{"crash loop", "crash-loop", "crash looping"}},
	ClassCIPollNudge:              {Component: "agent-runtime", Severity: "low", MinCount: 1, Window: ciPollNudgeWindow, Keywords: []string{"ci-poll nudge", "polling ci", "stop-polling nudge"}},
	ClassCavemanPluginMissing:     {Component: "agent-runtime", Severity: "low", MinCount: 1, UntilCleared: true, Keywords: []string{"caveman plugin hook missing", "caveman plugin is not registered after install"}},
	ClassIssueRequestStuck:        {Component: "github-relay", Severity: "medium", MinCount: 1, Keywords: []string{"issue-request stuck", "issue request stuck", "issue-request watcher", "relay request stuck"}},
	ClassCruxRuntimeUnavailable:   {Component: "agent-runtime", Severity: "high", MinCount: 1, Keywords: []string{"crux runtime unavailable", "crux server unreachable"}},
	ClassEffectLedgerOpStuck:      {Component: "mutation-ledger", Severity: "medium", MinCount: 1, Keywords: []string{"effect ledger stuck", "ledger op stuck", "needs reconciliation", "mutation journal unknown"}},
	ClassTmuxSessionCheckFailed:   {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"tmux has-session failed"}},
	ClassStartupKickInterrupted:   {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"startup kick dropped: agent restarted or stopped while waiting"}},
	ClassAgentPaneTimeout:         {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"prompt timeout — dumping pane", "pane content at timeout", "startup kick dropped: cli never became ready", "startup kick dropped: cli never reached input prompt", "kick undeliverable"}},
	// The watcher answers the dialog itself (option 1) or leaves it for the
	// operator on an explicit launch_cmd without the flag, so either variant
	// is self-healed or parked at the pane; the recurrence is what files:
	// the bypass posture failed on that launch and every dialog that pops
	// gets the same WARN (hivecommons/hive#26494, five in 10m on a
	// production spoke filed as unclassified_error_repeated).
	ClassClaudePermissionDialog:      {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"claude code permission dialog on screen"}},
	ClassProxyTLSHandshakeFailed:     {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy client tls handshake failed", "transparent proxy tls handshake failed", "copilot sniff: client tls handshake failed"}},
	ClassAgentDirSetupFailed:         {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"failed to create per-agent xdg dir", "failed to restore per-agent dir mode", "failed to restore interactive home mode", "failed to tighten per-agent dir mode", "failed to tighten interactive home mode", "failed to restore inference home mode", "failed to tighten inference home mode"}},
	ClassReviewEvidenceWriteFail:     {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"review evidence: could not write bundle"}},
	ClassFeedbackIssueRefreshFailed:  {Component: "dashboard", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"feedback: issue refresh failed"}},
	ClassBeadFactIngestFailed:        {Component: "knowledge", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"failed to ingest bead fact"}},
	ClassSelfReportClearedFailed:     {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"fleet report: cleared comment failed"}},
	ClassSelfReportWriteFailed:       {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"fleet report: upstream write failed"}},
	ClassGitHubAppRepoNotCovered:     {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"installation does not cover every configured repo", "state=repo-not-covered"}},
	ClassProxyConnectDialFailed:      {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy: connect dial failed", "copilot sniff: upstream dial failed"}},
	ClassProxyUpstreamDegraded:       {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, MinDuration: proxyUpstreamSustained, IdleClear: proxyUpstreamIdleClear, LogFed: true, Keywords: []string{"proxy upstream dial failed"}},
	ClassProxyPlainForwardRefused:    {Component: "github-proxy", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy: plain http forward refused"}},
	ClassProxyTunnelRefused:          {Component: "github-proxy", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy: connect refused", "proxy: transparent tunnel refused"}},
	ClassInferenceCallerUnknown:      {Component: "inference-gateway", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"inference request from unidentified caller refused"}},
	ClassProxyWriterUnidentified:     {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy: agent could not be identified"}},
	ClassInferenceNoRoute:            {Component: "inference-gateway", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"inference no route"}},
	ClassInferenceBackendAuthFailure: {Component: "backend-auth", Severity: "high", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"inference backend auth failure"}},
	ClassInferenceUpstreamError:      {Component: "inference-gateway", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"inference upstream error", "inference upstream failed", "inference translate request failed"}},
	ClassSHAPollCommitMsgUnavail:     {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"sha poll: commit message fetch non-200"}},
	ClassKickFreshnessWithheld:       {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"kick withheld: every ref failed the freshness check"}},
	ClassOpenPRGuardLabelFailed:      {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"open-pr guard: could not label issue", "open-pr guard: could not ensure label"}},
	ClassOpenPRGuardListingFailed:    {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"open-pr guard: could not list open prs"}},
	ClassModelsEndpointEmpty:         {Component: "dashboard", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"no models found from any endpoint"}},
	ClassAgentLoginRequired:          {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"login required detected", "watchdog: agent credential failure"}},
	ClassAgentLoginRestartGaveUp:     {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"giving up on token-triggered restart"}},
	ClassPRRequestHeadUnpushed:       {Component: "github-relay", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"head branch is not on the remote"}},
	ClassPRRequestHeadInvalid:        {Component: "github-relay", Severity: "medium", MinCount: 1, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"head is not a pushable branch"}},
	ClassPushBranchLeaseRejected:     {Component: "github-relay", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"push-branch-request watcher: lease rejected"}},
	ClassIOScanClassifierUnavail:     {Component: "inference-gateway", Severity: "medium", MinCount: 1, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"ioscan classifier failed closed", "ioscan classifier failed open", "ioscan fail-closed blocked kick", "ioscan fail-closed blocked held-pr coordination kick"}},
	ClassAgentGitHubCapReached:       {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"agent github api hourly cap reached"}},
	ClassGitHubFetchTransient:        {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"channel commit date: fetch failed", "review-request watcher: could not fetch pr to bind verdict head and body digest", "review-thread monitor: thread fetch failed, pr skipped this pass", "could not check watched repo has_issues"}},
	ClassGitHubCredentialsRejected:   {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"401 bad credentials"}},
	ClassLabelProvisioningFailed:     {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"issue stage labels: provisioning failed"}},
	ClassAgentCLIRestartLoop:         {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"agent cli crashed or stuck on consent screen"}},
	ClassCopilotCLIHung:              {Component: "agent-runtime", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"copilot hung with no cli prompt", "diagnostic: timed out waiting for copilot error output"}},
	ClassSharedCIRerunForbidden:      {Component: "github-client", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"shared-ci rerun forbidden"}},
	// The 403-by-integration refusal is permanent for the repository and the
	// sweep logs it once per repository per process, so the first observation
	// is the whole episode (#22598); the messages carry the remedy.
	ClassGFILabellingForbidden:       {Component: "github-client", Severity: "medium", MinCount: 1, LogFed: true, Keywords: []string{"gfi: labelling forbidden", "gfi: welcome comment skipped"}},
	ClassIssueClaimEffectFailed:      {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"issue-claims: github side effect failed"}},
	ClassSpekStreamUnavailable:       {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"[spektacular] stream child exited; restarting", "[spektacular] stream child keeps exiting; giving up", "[spektacular] stream child did not restart"}},
	ClassTranscriptScanSlow:          {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"transcript activity scan outlived its interval"}},
	ClassForgeUnreachable:            {Component: "network", Severity: "medium", MinCount: 1, MinDuration: forgeUnreachableSustained, IdleClear: forgeUnreachableSandboxIdleClear, IdleClearKeyPrefix: forgeUnreachableSandboxKeyPrefix, Keywords: []string{"github host unreachable", "forge unreachable"}},
	ClassHubHeartbeatUnprovisioned:   {Component: "agent-runtime", Severity: "medium", MinCount: 1, IdleClear: 3 * time.Hour, LogFed: true, Keywords: []string{"hub heartbeat rejected: hive id is not provisioned"}},
	ClassGitHubAppAlertsPermission:   {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"scoped token mint with vulnerability_alerts:read failed; retrying without it"}},
	ClassGitHubAppStatusesPermission: {Component: "github-client", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"could not set the prow/lgtm commit status: the github app lacks the statuses: write permission", "pr-gate: verify pr contents is missing on recent heads: the github app lacks the statuses: write permission"}},
	ClassProxyPlainForwardFailed:     {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"proxy: plain http forward failed"}},
	ClassTerminalProxyUnreachable:    {Component: "dashboard", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"terminal proxy: ttyd unreachable"}},
	ClassAgentLifecycleRepeated:      {Component: "agent-runtime", Severity: "low", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"failed to send kick", "agent cli crashed (bare shell detected)", "tmux kill-session before restart failed", "agent tmux session missing", "would restart dead agent"}},
	// A kick pod that never started is reported on the first observation: the
	// grace already waited, and the manager keys it per (agent, node, pod-start
	// detail), so one issue covers a bad node or storage backend (#22253).
	ClassSandboxJobNeverStarted: {Component: "agent-runtime", Severity: "medium", MinCount: 1, Keywords: []string{"did not start its sandbox", "job_never_started", "sandbox job never started"}},
	ClassSandboxJobStartStalled: {Component: "agent-runtime", Severity: "medium", MinCount: 1, Keywords: []string{"still pulling its images", "job_start_stalled", "sandbox job start stalled"}},
	// A deadline or a verify failure can be one unlucky kick, so these need a
	// repeat inside a day; the key carries no agent, so one issue covers the fleet.
	ClassSandboxJobDeadlineExceeded: {Component: "agent-runtime", Severity: "medium", MinCount: sandboxFailureRepeatCount, Window: sandboxFailureWindow, IdleClear: sandboxFailureIdleClear, Keywords: []string{"sandbox job deadline exceeded"}},
	ClassSandboxVerifyFailed:        {Component: "agent-runtime", Severity: "medium", MinCount: sandboxFailureRepeatCount, Window: sandboxFailureWindow, IdleClear: sandboxFailureIdleClear, Keywords: []string{"sandbox publish verify failed", "publish.verify failed"}},
	ClassSandboxRelayRefused:        {Component: "github-proxy", Severity: "medium", MinCount: unclassifiedRepeatCount, Window: unclassifiedRepeatWindow, IdleClear: unclassifiedIdleClear, LogFed: true, Keywords: []string{"sandbox read relay: refused job request"}},
}

// LogFedClass returns the LogFed class whose Keyword msg contains, or "".
func LogFedClass(msg string) string {
	msg = strings.ToLower(msg)
	for class, spec := range Classes {
		if !spec.LogFed {
			continue
		}
		for _, kw := range spec.Keywords {
			if kw != "" && strings.Contains(msg, kw) {
				return class
			}
		}
	}
	return ""
}

// MatchesExplicitClass reports whether msg (lower-cased) contains a Keyword
// of any class other than ClassUnclassifiedRepeated. The generic repeated-
// error feed skips such messages: the owning hook site already reports them
// under their class, and a second low-severity report would only split the
// evidence.
func MatchesExplicitClass(msg string) bool {
	msg = strings.ToLower(msg)
	for class, spec := range Classes {
		if class == ClassUnclassifiedRepeated {
			continue
		}
		for _, kw := range spec.Keywords {
			if kw != "" && strings.Contains(msg, kw) {
				return true
			}
		}
	}
	return false
}

// IsKnownClass reports whether class is on the allow-list.
func IsKnownClass(class string) bool {
	_, ok := Classes[strings.TrimSpace(class)]
	return ok
}

// RuntimeCondition is one tracked (class, key) condition.
type RuntimeCondition struct {
	Class       string
	Key         string
	Message     string
	Diagnostics string
	FirstSeen   time.Time
	LastSeen    time.Time
	Count       int
	// Repo and Ref are the most recent triggering item (see ObserveItem).
	Repo   string
	Ref    string
	events []time.Time
	// qualified records that the condition met its threshold on some
	// snapshot, so an idle clear after the window emptied still posts.
	qualified bool
}

// RuntimeTracker accumulates runtime error observations and turns the ones
// that meet their class thresholds into Evidence. It is safe for concurrent
// use; the clock is injectable so tests never sleep.
type RuntimeTracker struct {
	mu    sync.Mutex
	now   func() time.Time
	conds map[string]*RuntimeCondition
	// cleared records conditions that were active and then cleared, so the
	// publisher can post a single "cleared" comment.
	cleared map[string]RuntimeCondition
}

// NewRuntimeTracker returns a tracker using now (nil = time.Now).
func NewRuntimeTracker(now func() time.Time) *RuntimeTracker {
	if now == nil {
		now = time.Now
	}
	return &RuntimeTracker{now: now, conds: map[string]*RuntimeCondition{}, cleared: map[string]RuntimeCondition{}}
}

var (
	defaultTrackerMu sync.RWMutex
	defaultTracker   = NewRuntimeTracker(nil)
)

// DefaultTracker is the process-wide tracker the hook sites report into.
func DefaultTracker() *RuntimeTracker {
	defaultTrackerMu.RLock()
	defer defaultTrackerMu.RUnlock()
	return defaultTracker
}

// SetDefaultTrackerForTest swaps the process-wide tracker for the lifetime
// of t.
func SetDefaultTrackerForTest(t interface {
	Helper()
	Cleanup(func())
}, tr *RuntimeTracker) {
	t.Helper()
	defaultTrackerMu.Lock()
	old := defaultTracker
	defaultTracker = tr
	defaultTrackerMu.Unlock()
	t.Cleanup(func() {
		defaultTrackerMu.Lock()
		defaultTracker = old
		defaultTrackerMu.Unlock()
	})
}

// Observe records one occurrence of class on the default tracker. key scopes
// the condition (agent name, backend, repo…); message is the error text;
// diagnostics is an optional excerpt (scrubbed and bounded before storage).
func Observe(class, key, message, diagnostics string) {
	DefaultTracker().Observe(class, key, message, diagnostics)
}

// ObserveItem is Observe for an error scoped to one repository item: repo is
// the owner/repo and ref the issue/PR reference ("#123", may be empty). The
// item is carried in the report's evidence table and affected-repos union
// (#12338); it never enters the fingerprint.
func ObserveItem(class, key, message, diagnostics, repo, ref string) {
	DefaultTracker().ObserveItem(class, key, message, diagnostics, repo, ref)
}

// Clear marks a condition as no longer present on the default tracker.
func Clear(class, key string) { DefaultTracker().Clear(class, key) }

// DefaultReporter is the crux.ConditionReporter the host hands the agent
// runtime (Manager.SetConditionReporter) and the watchdog. It forwards to
// the package-level Observe and Clear rather than capturing DefaultTracker
// at wiring time, so a test that swaps the default tracker with
// SetDefaultTrackerForTest sees the runtime's observations too.
type DefaultReporter struct{}

var _ crux.ConditionReporter = DefaultReporter{}

func (DefaultReporter) Observe(class, key, message, diagnostics string) {
	Observe(class, key, message, diagnostics)
}

func (DefaultReporter) Clear(class, key string) { Clear(class, key) }

func condKey(class, key string) string {
	return strings.TrimSpace(class) + "\x00" + strings.TrimSpace(key)
}

// Observe records one occurrence. Unknown classes are ignored: the allow-list
// is the contract.
func (t *RuntimeTracker) Observe(class, key, message, diagnostics string) {
	t.ObserveItem(class, key, message, diagnostics, "", "")
}

// ObserveItem records one occurrence scoped to a repository item; see the
// package-level ObserveItem. Empty repo/ref leave the previous item in place.
func (t *RuntimeTracker) ObserveItem(class, key, message, diagnostics, repo, ref string) {
	if t == nil || !IsKnownClass(class) {
		return
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	ck := condKey(class, key)
	c, ok := t.conds[ck]
	if !ok {
		if len(t.conds) >= maxTrackedConditions {
			t.evictOldestLocked()
		}
		c = &RuntimeCondition{Class: strings.TrimSpace(class), Key: safeToken(key), FirstSeen: now}
		t.conds[ck] = c
	}
	delete(t.cleared, ck)
	c.LastSeen = now
	c.Count++
	c.events = append(c.events, now)
	if len(c.events) > unclassifiedRepeatCount*2 {
		c.events = c.events[len(c.events)-unclassifiedRepeatCount*2:]
	}
	if msg := safeToken(logscrub.RedactPaneTokens(message)); msg != "" {
		c.Message = msg
	}
	if d := boundDiagnostics(diagnostics); d != "" {
		c.Diagnostics = d
	}
	if r := NormalizeRepo(repo); r != "" {
		c.Repo = r
		c.Ref = safeToken(ref)
	}
}

// Clear removes a condition; if it was active it is remembered as cleared.
func (t *RuntimeTracker) Clear(class, key string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ck := condKey(class, key)
	c, ok := t.conds[ck]
	if !ok {
		return
	}
	t.clearLocked(ck, c, t.now())
}

// clearLocked removes c; if it qualifies now, or ever did, it is remembered
// as cleared. Callers hold t.mu.
func (t *RuntimeTracker) clearLocked(ck string, c *RuntimeCondition, now time.Time) {
	if c.qualified || t.qualifiesLocked(c, now) {
		snap := *c
		snap.events = nil
		snap.LastSeen = now
		t.cleared[ck] = snap
	}
	delete(t.conds, ck)
}

// TakeCleared returns and forgets the conditions that cleared since the last
// call, so a "cleared" comment is posted exactly once.
func (t *RuntimeTracker) TakeCleared() []RuntimeCondition {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]RuntimeCondition, 0, len(t.cleared))
	for _, c := range t.cleared {
		out = append(out, c)
	}
	t.cleared = map[string]RuntimeCondition{}
	sort.Slice(out, func(i, j int) bool { return out[i].Class+out[i].Key < out[j].Class+out[j].Key })
	return out
}

func (t *RuntimeTracker) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for k, c := range t.conds {
		if oldestKey == "" || c.LastSeen.Before(oldest) {
			oldestKey, oldest = k, c.LastSeen
		}
	}
	delete(t.conds, oldestKey)
}

func (t *RuntimeTracker) qualifiesLocked(c *RuntimeCondition, now time.Time) bool {
	spec, ok := Classes[c.Class]
	if !ok {
		return false
	}
	if !spec.UntilCleared && now.Sub(c.LastSeen) > runtimeEventTTL {
		return false
	}
	if spec.MinDuration > 0 && now.Sub(c.FirstSeen) < spec.MinDuration {
		return false
	}
	min := spec.MinCount
	if min < 1 {
		min = 1
	}
	if spec.Window > 0 {
		inWindow := 0
		for _, at := range c.events {
			if now.Sub(at) <= spec.Window {
				inWindow++
			}
		}
		return inWindow >= min
	}
	return c.Count >= min
}

// Evidence returns one Evidence per condition that currently meets its class
// threshold. Stale conditions are dropped unless explicitly held until clear.
func (t *RuntimeTracker) Evidence() []Evidence {
	if t == nil {
		return nil
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Evidence
	for ck, c := range t.conds {
		spec := Classes[c.Class]
		if !spec.UntilCleared && now.Sub(c.LastSeen) > runtimeEventTTL {
			delete(t.conds, ck)
			continue
		}
		if spec.IdleClear > 0 && strings.HasPrefix(c.Key, spec.IdleClearKeyPrefix) && now.Sub(c.LastSeen) >= spec.IdleClear {
			// Only a condition that qualified while it was live has a
			// recovery to record. Re-judging it here, as an explicit Clear
			// does, would count the quiet gap itself towards MinDuration
			// and turn a dropped blip into a "cleared" outage (#27365).
			if c.qualified {
				t.clearLocked(ck, c, now)
			} else {
				delete(t.conds, ck)
			}
			continue
		}
		if !t.qualifiesLocked(c, now) {
			continue
		}
		c.qualified = true
		window := spec.Window
		if window == 0 {
			window = now.Sub(c.FirstSeen).Round(time.Second)
		}
		out = append(out, Evidence{
			Component:    spec.Component,
			Agent:        c.Key,
			ErrorClass:   c.Class,
			Count:        c.Count,
			Window:       window,
			Severity:     spec.Severity,
			Attributable: true,
			Class:        c.Class,
			Message:      c.Message,
			Diagnostics:  c.Diagnostics,
			FirstSeen:    c.FirstSeen,
			Repo:         c.Repo,
			Ref:          c.Ref,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Class != out[j].Class {
			return out[i].Class < out[j].Class
		}
		return out[i].Agent < out[j].Agent
	})
	return out
}

// NormalizeMessage collapses the volatile parts of an error message (numbers,
// hex ids, quoted paths/URLs) so the same defect produces the same fingerprint
// across agents and runs.
func NormalizeMessage(msg string) string {
	msg = strings.ToLower(strings.TrimSpace(logscrub.ScrubString(msg)))
	var b strings.Builder
	runes := []rune(msg)
	for i := 0; i < len(runes); {
		r := runes[i]
		switch {
		case r >= '0' && r <= '9' || (r >= 'a' && r <= 'f' && runOfHex(runes, i) >= 8):
			j := i
			for j < len(runes) && ((runes[j] >= '0' && runes[j] <= '9') || (runes[j] >= 'a' && runes[j] <= 'f') || runes[j] == '-' || runes[j] == '.') {
				j++
			}
			b.WriteString("N")
			i = j
		case r == '/' && i+1 < len(runes) && runes[i+1] != ' ':
			// Filesystem paths and URL paths: one placeholder for the whole
			// run so per-agent/per-file directories do not split fingerprints.
			j := i
			for j < len(runes) && runes[j] != ' ' && runes[j] != ',' && runes[j] != ';' && runes[j] != ')' && runes[j] != ']' && runes[j] != ':' && runes[j] != '\n' && runes[j] != '\t' {
				j++
			}
			b.WriteString("P")
			i = j
		case r == '"' || r == '`' || (r == '\'' && !midWordApostrophe(runes, i)):
			j := i + 1
			for j < len(runes) && runes[j] != r {
				j++
			}
			b.WriteString("Q")
			if j < len(runes) {
				j++
			}
			i = j
		case r == '\n' || r == '\t':
			b.WriteByte(' ')
			i++
		default:
			b.WriteRune(r)
			i++
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// midWordApostrophe reports whether the apostrophe at i sits between two
// letters ("agent's", "don't"). That is a contraction or possessive, not an
// opening quote: treating it as one swallowed the rest of the message into a
// single Q placeholder (#16969's scope read "… — the agentQ"), so unrelated
// messages sharing a prefix collapsed into one fingerprint.
func midWordApostrophe(runes []rune, i int) bool {
	return i > 0 && i+1 < len(runes) && unicode.IsLetter(runes[i-1]) && unicode.IsLetter(runes[i+1])
}

func runOfHex(runes []rune, i int) int {
	n := 0
	for i+n < len(runes) {
		r := runes[i+n]
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			n++
			continue
		}
		break
	}
	return n
}

// RuntimeFingerprint is class + normalised message. The hive version is
// deliberately NOT part of it: a fingerprint names a defect, not a build.
// When it did include the version (before #14256), every spoke on a
// different build, and the same spoke after every upgrade, got a fresh
// fingerprint for the same message — so a closed issue's cooldown never
// applied, the join-first search never matched, and a hive on a daily
// channel re-filed the same warning as a brand-new issue each day.
func RuntimeFingerprint(class, message string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{TriggerRuntimeError, strings.ToLower(strings.TrimSpace(class)), NormalizeMessage(message)}, "|")))
	return hex.EncodeToString(h[:])[:24]
}

// SimilarityPhrase is the title phrase the join-first search uses when the
// class alone does not identify the defect (the catch-all
// unclassified_error_repeated and any other class without keywords): the
// leading words of the short message, cut at the first clause separator
// and bounded so GitHub's search accepts it as one quoted phrase. Empty
// when the message has no usable words.
func SimilarityPhrase(message string) string {
	msg := ShortMessage(message)
	if msg == "unusual error" {
		return ""
	}
	if i := strings.IndexAny(msg, ";—…\n"); i >= 0 {
		msg = msg[:i]
	}
	msg = strings.NewReplacer("\"", " ", "`", " ", "'", " ", ":", " ", "(", " ", ")", " ", "[", " ", "]", " ").Replace(msg)
	words := strings.Fields(msg)
	const maxWords = 8
	if len(words) > maxWords {
		words = words[:maxWords]
	}
	return strings.Join(words, " ")
}

// ShortMessage trims a message for an issue title.
func ShortMessage(msg string) string {
	msg = strings.Join(strings.Fields(safeToken(msg)), " ")
	const max = 80
	if len(msg) > max {
		return msg[:max-1] + "…"
	}
	if msg == "" {
		return "unusual error"
	}
	return msg
}

// boundDiagnostics scrubs credential shapes (including the sk- API keys
// logscrub.ScrubString leaves alone) and keeps the newest maxDiagnosticsBytes.
func boundDiagnostics(d string) string {
	d = strings.TrimSpace(logscrub.RedactPaneTokens(logscrub.ScrubString(d)))
	if len(d) > maxDiagnosticsBytes {
		d = "…\n" + d[len(d)-maxDiagnosticsBytes:]
	}
	return d
}

// Markers used in issue bodies and comments. The legacy
// hive-fleet-fingerprint marker is kept alongside so older hives still find
// the issue.
const (
	SelfReportMarkerPrefix     = "<!-- hive:selfreport "
	SelfReportSeenMarkerPrefix = "<!-- hive:selfreport-seen "
	AffectedBlockStart         = "<!-- hive:selfreport-affected -->"
	AffectedBlockEnd           = "<!-- /hive:selfreport-affected -->"
	// LabelSelfReport is the self-report joiner's dedupe search key. As a
	// provenance marker it is deprecated in favour of LabelOriginSelfReport
	// (the origin/<source> axis); every report carries both.
	LabelSelfReport       = "hive/selfreport"
	LabelOriginSelfReport = config.OriginLabelPrefix + config.OriginSourceSelfReport
	LabelKindBug          = "kind/bug"
	LabelNeedsTriage      = "needs-triage"
	LabelFleetReport      = "fleet-report"
	LabelObservation      = "hive-observation"
)

// SelfReportMarker is the body marker a runtime-error report carries.
func SelfReportMarker(fp, hive string) string {
	return fmt.Sprintf("%sfp=%s hive=%s -->", SelfReportMarkerPrefix, safeToken(fp), labelValue(hive))
}

// MarkerHive is the normalised hive value the self-report and seen markers
// carry (`hive=<value>`), so a reader can build the needle for a given hive.
func MarkerHive(hive string) string { return labelValue(hive) }

// SeenMarker is the comment marker a joining hive leaves.
func SeenMarker(fp, hive string) string {
	return fmt.Sprintf("%shive=%s fp=%s -->", SelfReportSeenMarkerPrefix, labelValue(hive), safeToken(fp))
}

// SelfReportLabels is the label set every hive-filed report carries: the
// fleet-report / self-report / origin / kind / triage labels that exist in
// the report repo, plus the per-report severity, trigger and (when set)
// class. Sorted so bodies and tests are stable.
func SelfReportLabels(trigger, severity, class string) []string {
	labels := []string{LabelFleetReport, LabelSelfReport, LabelOriginSelfReport, LabelKindBug, LabelNeedsTriage, "severity:" + labelValue(severity), "trigger:" + labelValue(trigger)}
	if strings.TrimSpace(class) != "" {
		labels = append(labels, "class:"+labelValue(class))
	}
	sort.Strings(labels)
	return labels
}

// CoreSelfReportLabels is the subset of SelfReportLabels that is known to
// exist in the report repo; a creator that cannot create labels falls back
// to it rather than filing an unlabelled issue.
func CoreSelfReportLabels() []string {
	return []string{LabelFleetReport, LabelSelfReport, LabelOriginSelfReport, LabelKindBug, LabelNeedsTriage}
}

// BuildRuntimeReport renders a runtime-error report. hive is the display
// identity (hub slug for hosted spokes, anonymous instance otherwise); the
// owner logins come from obs.Owners unless obs.OwnersHidden.
func BuildRuntimeReport(obs Observation, ev Evidence, fp, instance, hive, version, commit string, now time.Time) Report {
	if strings.TrimSpace(hive) == "" {
		hive = instance
	}
	labels := SelfReportLabels(TriggerRuntimeError, ev.Severity, ev.Class)
	title := fmt.Sprintf("[selfreport] %s: %s", ev.Class, ShortMessage(ev.Message))
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- hive-fleet-fingerprint:%s -->\n<!-- hive-fleet-instance:%s -->\n%s\n\n", fp, instance, SelfReportMarker(fp, hive))
	fmt.Fprintf(&b, "A hive hit an unusual runtime error (class `%s`) and is reporting it so the same defect across the fleet lands in one issue.\n\n", ev.Class)
	b.WriteString("## Evidence\n\n| Field | Value |\n|---|---|\n")
	name, spokeURL := writeIdentityRows(&b, obs, hive, instance, version, commit)
	fmt.Fprintf(&b, "| component | %s |\n", ev.Component)
	fmt.Fprintf(&b, "| scope | %s |\n", emptyDash(ev.Agent))
	fmt.Fprintf(&b, "| message | %s |\n", emptyDash(strings.ReplaceAll(ev.Message, "|", "\\|")))
	fmt.Fprintf(&b, "| count + window | %s |\n", countWindow(ev.Count, ev.Window))
	fmt.Fprintf(&b, "| first seen | %s |\n", ev.FirstSeen.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "| reported at | %s |\n", now.UTC().Format(time.RFC3339))
	watched := NormalizeRepos(obs.Repos)
	fmt.Fprintf(&b, "| repos | %s |\n", repoListCell(watched))
	fmt.Fprintf(&b, "| owners | %s |\n", repoListCell(OwnersOf(watched)))
	itemRepo := NormalizeRepo(ev.Repo)
	fmt.Fprintf(&b, "| repo | %s |\n", emptyDash(itemRepo))
	fmt.Fprintf(&b, "| ref | %s |\n", emptyDash(itemRef(itemRepo, ev.Ref)))
	b.WriteString("| self-recovered | no |\n\n")
	repos := watched
	if itemRepo != "" {
		repos = NormalizeRepos(append(append([]string(nil), watched...), itemRepo))
	}
	owners := reportOwners(obs)
	b.WriteString(AffectedBlock{Hives: []AffectedHive{{Hive: hive, Name: name, URL: spokeURL, Instance: instance, Owners: owners, OwnersHidden: obs.OwnersHidden, Seen: 1, Last: now}}, Repos: repos, Seen: 1}.Render())
	if ev.Diagnostics != "" {
		fmt.Fprintf(&b, "\n\n<details><summary>Diagnostics (scrubbed)</summary>\n\n```\n%s\n```\n</details>\n", ev.Diagnostics)
	}
	return Report{Fingerprint: fp, InstanceID: instance, Title: safeText(title), Body: safeText(b.String()), Labels: labels, Trigger: TriggerRuntimeError, Class: ev.Class, Hive: hive, HiveName: name, SpokeURL: spokeURL, Evidence: []Evidence{ev}, Repos: repos, Owners: owners, OwnersHidden: obs.OwnersHidden, HiveState: obs.HiveState}
}

// writeIdentityRows writes the WHO rows of an evidence table — hive, hive
// name, spoke link, anonymous instance, owner(s), version, commit, cluster,
// mode — and returns the normalised hive name and spoke URL. Every hive-filed
// report shares them (#13211, #12529, #13470).
func writeIdentityRows(b *strings.Builder, obs Observation, hive, instance, version, commit string) (name, spokeURL string) {
	for _, row := range IdentityRows(obs, hive, instance, version, commit) {
		fmt.Fprintf(b, "| %s | %s |\n", row.Label, row.Value)
	}
	return NormalizeHiveName(obs.HiveName), NormalizeSpokeURL(obs.SpokeURL)
}

// reportOwners is the owner login list a report names: obs.Owners
// normalised, or nil when the operator hid them.
func reportOwners(obs Observation) []string {
	if obs.OwnersHidden {
		return nil
	}
	return NormalizeLogins(obs.Owners)
}

// maxReposInTable bounds the repos / owners cells of the evidence table; the
// affected block below the table always carries the full union.
const maxReposInTable = 20

// repoListCell renders "N: a/b, c/d" for the evidence table, "—" when empty.
func repoListCell(list []string) string {
	if len(list) == 0 {
		return "—"
	}
	shown := list
	more := 0
	if len(shown) > maxReposInTable {
		more = len(shown) - maxReposInTable
		shown = shown[:maxReposInTable]
	}
	cell := fmt.Sprintf("%d: %s", len(list), strings.Join(shown, ", "))
	if more > 0 {
		cell += fmt.Sprintf(", +%d more", more)
	}
	return cell
}

// itemRef renders the triggering item's reference as owner/repo#N when both
// halves are known, the bare ref otherwise.
func itemRef(repo, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if repo != "" && strings.HasPrefix(ref, "#") {
		return repo + ref
	}
	return ref
}

// NormalizeRepo lower-cases and validates an owner/repo name; anything that
// is not exactly two non-empty path segments of GitHub-safe characters
// renders as "" so a stray URL or token can never reach the issue body.
func NormalizeRepo(repo string) string {
	repo = strings.ToLower(strings.TrimSpace(logscrub.ScrubString(repo)))
	repo = strings.TrimPrefix(repo, "https://github.com/")
	repo = strings.TrimSuffix(repo, ".git")
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return ""
	}
	for _, p := range parts {
		if p == "" {
			return ""
		}
		for _, r := range p {
			ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.'
			if !ok {
				return ""
			}
		}
	}
	return repo
}

// NormalizeRepos normalises, dedupes and sorts a repo list.
func NormalizeRepos(repos []string) []string {
	uniq := map[string]bool{}
	var out []string
	for _, r := range repos {
		r = NormalizeRepo(r)
		if r == "" || uniq[r] {
			continue
		}
		uniq[r] = true
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// OwnersOf returns the distinct, sorted owners (orgs or users) of repos.
func OwnersOf(repos []string) []string {
	uniq := map[string]bool{}
	var out []string
	for _, r := range repos {
		r = NormalizeRepo(r)
		if r == "" {
			continue
		}
		owner := r[:strings.Index(r, "/")]
		if uniq[owner] {
			continue
		}
		uniq[owner] = true
		out = append(out, owner)
	}
	sort.Strings(out)
	return out
}

// RenderAffectedBlock renders the affected block for hives known by name
// only; see AffectedBlock.Render.
func RenderAffectedBlock(hives []string, seen int) string {
	return RenderAffectedBlockWithRepos(hives, nil, seen)
}

// RenderAffectedBlockWithRepos renders the affected block for hives known by
// name only plus the union of the repos they watch.
func RenderAffectedBlockWithRepos(hives, repos []string, seen int) string {
	return AffectedBlock{Hives: affectedByName(hives), Repos: repos, Seen: seen}.Render()
}

func affectedByName(hives []string) []AffectedHive {
	out := make([]AffectedHive, 0, len(hives))
	for _, h := range hives {
		out = append(out, AffectedHive{Hive: h})
	}
	return out
}

// ParseAffectedBlock extracts the hive names and seen_count from a body; ok
// is false when the body has no block.
func ParseAffectedBlock(body string) (hives []string, seen int, ok bool) {
	hives, _, seen, ok = ParseAffectedBlockWithRepos(body)
	return hives, seen, ok
}

// ParseAffectedBlockWithRepos extracts the hive names, repos and seen_count
// from a body; ok is false when the body has no block. See ParseAffected for
// the per-hive owner / instance / seen details.
func ParseAffectedBlockWithRepos(body string) (hives, repos []string, seen int, ok bool) {
	blk, ok := ParseAffected(body)
	if !ok {
		return nil, nil, 0, false
	}
	for _, h := range blk.Hives {
		hives = append(hives, h.Hive)
	}
	return hives, blk.Repos, blk.Seen, true
}

// affectedLineItems splits the comma list after the ":**" of an affected line.
func affectedLineItems(line string) []string {
	i := strings.Index(line, ":**")
	if i < 0 {
		return nil
	}
	var items []string
	for _, h := range strings.Split(line[i+3:], ",") {
		if h = strings.TrimSpace(h); h != "" {
			items = append(items, h)
		}
	}
	return items
}

// UpdateAffectedBlock returns body with hive added to the affected block (and
// seen_count bumped), appending a block when the body has none. changed is
// false when the body already lists the hive and no bump is requested.
func UpdateAffectedBlock(body, hive string, bump bool) (string, bool) {
	return UpdateAffectedBlockWithRepos(body, hive, nil, bump)
}

// UpdateAffectedBlockWithRepos is UpdateAffectedBlock that also merges repos
// into the block's union. See UpdateAffected for the owner-aware form.
func UpdateAffectedBlockWithRepos(body, hive string, repos []string, bump bool) (string, bool) {
	return UpdateAffected(body, AffectedHive{Hive: hive}, repos, bump)
}

// SeenComment renders the "also seen" comment a joining hive posts.
func SeenComment(fp, hive, version, cluster string, ev Evidence, now time.Time) string {
	var b strings.Builder
	b.WriteString(SeenMarker(fp, hive))
	fmt.Fprintf(&b, "\nAlso seen on **%s** (%s, %s) at %s", labelValue(hive), displayVersion(version), emptyDash(safeToken(cluster)), now.UTC().Format(time.RFC3339))
	if ev.Class != "" {
		fmt.Fprintf(&b, " — class `%s`, %s", ev.Class, countWindow(ev.Count, ev.Window))
	}
	if ev.Message != "" {
		fmt.Fprintf(&b, "\n\n> %s", strings.ReplaceAll(ev.Message, "\n", " "))
	}
	if ev.Diagnostics != "" {
		fmt.Fprintf(&b, "\n\n<details><summary>Diagnostics (scrubbed)</summary>\n\n```\n%s\n```\n</details>", ev.Diagnostics)
	}
	return safeText(b.String())
}

// SeenLogMarker heads the single "also seen" comment a poster keeps per
// fleet-report issue (hivecommons/hive#18608). Joins edit that comment in
// place instead of posting a new one per sighting: an edit notifies nobody,
// and the issue body's Affected-hives block already counts every sighting.
const SeenLogMarker = "<!-- hive:selfreport-seen-log -->"

// seenLogMaxHives bounds the sections one seen-log comment keeps.
const seenLogMaxHives = 25

// seenLogMaxBytes bounds the seen-log comment body below GitHub's 65536-char
// comment limit. Sections can carry up to maxDiagnosticsBytes of diagnostics
// each, so the section count alone does not keep the body under the limit.
const seenLogMaxBytes = 60000

const seenLogHeader = SeenLogMarker + "\n**Also seen on other hives.** One section per hive, newest first; edited in place as sightings arrive. The Affected hives block in the issue body keeps the counts."

// SeenLog folds sighting (a SeenComment, or any body that starts with
// SeenMarker) into the seen-log comment body previous ("" when none exists
// yet) and returns the new body. The hive's earlier section is replaced, the
// new one goes first, and other hives' sections are kept in order.
func SeenLog(previous, sighting string) string {
	sighting = strings.TrimSpace(sighting)
	key := seenSectionHive(sighting)
	sections := []string{sighting}
	if strings.Contains(previous, SeenLogMarker) {
		for _, s := range seenSections(previous) {
			if key != "" && seenSectionHive(s) == key {
				continue
			}
			if len(sections) >= seenLogMaxHives {
				break
			}
			sections = append(sections, s)
		}
	}
	body := safeText(seenLogHeader + "\n\n" + strings.Join(sections, "\n\n"))
	// Drop the oldest sections (always keeping the newest) until the body fits.
	for len(body) > seenLogMaxBytes && len(sections) > 1 {
		sections = sections[:len(sections)-1]
		body = safeText(seenLogHeader + "\n\n" + strings.Join(sections, "\n\n"))
	}
	return body
}

// seenSections splits a seen-log body into its per-hive sections, each
// starting at a SeenMarker.
func seenSections(body string) []string {
	var out []string
	rest := body
	idx := strings.Index(rest, SelfReportSeenMarkerPrefix)
	for idx >= 0 {
		rest = rest[idx:]
		next := strings.Index(rest[len(SelfReportSeenMarkerPrefix):], SelfReportSeenMarkerPrefix)
		section := rest
		if next >= 0 {
			section = rest[:len(SelfReportSeenMarkerPrefix)+next]
			rest = rest[len(SelfReportSeenMarkerPrefix)+next:]
			idx = 0
		} else {
			idx = -1
		}
		if s := strings.TrimSpace(section); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// seenSectionHive returns the hive=<value> a section's leading seen marker
// names, or "" when it has none.
func seenSectionHive(section string) string {
	if !strings.HasPrefix(section, SelfReportSeenMarkerPrefix) {
		return ""
	}
	marker, _, ok := strings.Cut(section[len(SelfReportSeenMarkerPrefix):], "-->")
	if !ok {
		return ""
	}
	for _, field := range strings.Fields(marker) {
		if v, found := strings.CutPrefix(field, "hive="); found {
			return v
		}
	}
	return ""
}

// ClearedComment renders the one-time "condition cleared" comment.
func ClearedComment(fp, hive, version string, now time.Time) string {
	return safeText(fmt.Sprintf("%s\nCleared on **%s** (%s) at %s — the condition is no longer observed there. Leaving the issue open for a human to confirm the fix.", SeenMarker(fp, hive), labelValue(hive), displayVersion(version), now.UTC().Format(time.RFC3339)))
}

// FilingLimits are the rate limits applied to NEW issue creation.
type FilingLimits struct {
	MaxPerDay      int
	MinGap         time.Duration
	ClosedCooldown time.Duration
	SeenGap        time.Duration
}

// DefaultFilingLimits: 5 new issues per hive per day, 1h between filings of
// different classes, a fingerprint whose issue was closed upstream is not
// re-filed until the condition has been absent for 7 days (see
// ClosedSuppressed), and a hive adds itself to an existing issue — or posts
// a "cleared" comment on it — at most once per 24h.
var DefaultFilingLimits = FilingLimits{MaxPerDay: 5, MinGap: time.Hour, ClosedCooldown: 7 * 24 * time.Hour, SeenGap: 24 * time.Hour}

// WithMaxPerDay returns limits with MaxPerDay overridden when n > 0.
func (l FilingLimits) WithMaxPerDay(n int) FilingLimits {
	if n > 0 {
		l.MaxPerDay = n
	}
	return l
}

// AllowNewFiling reports whether a NEW issue may be created now, with the
// reason when it may not. It does not mutate state.
func AllowNewFiling(st State, now time.Time, limits FilingLimits) (bool, string) {
	recent := 0
	var last time.Time
	for _, at := range st.Filings {
		if now.Sub(at) < 24*time.Hour {
			recent++
		}
		if at.After(last) {
			last = at
		}
	}
	if limits.MaxPerDay > 0 && recent >= limits.MaxPerDay {
		return false, fmt.Sprintf("daily cap reached (%d/%d)", recent, limits.MaxPerDay)
	}
	if limits.MinGap > 0 && !last.IsZero() && now.Sub(last) < limits.MinGap {
		return false, fmt.Sprintf("last filing %s ago < min gap %s", now.Sub(last).Round(time.Second), limits.MinGap)
	}
	return true, ""
}

// RecordFiling appends a new-issue creation to state and prunes entries
// older than a day.
func RecordFiling(st *State, now time.Time) {
	var keep []time.Time
	for _, at := range st.Filings {
		if now.Sub(at) < 24*time.Hour {
			keep = append(keep, at)
		}
	}
	st.Filings = append(keep, now.UTC())
}

// AllowSeenComment reports whether this hive may add itself to issue open
// again (once per SeenGap).
func AllowSeenComment(open OpenIssue, now time.Time, limits FilingLimits) bool {
	return open.LastSeenCommentAt.IsZero() || now.Sub(open.LastSeenCommentAt) >= limits.SeenGap
}

// ClosedRecently reports whether a fingerprint's issue closed inside the
// cooldown: treat as known/fixed-pending-rollout and do not re-file.
func ClosedRecently(closedAt time.Time, now time.Time, limits FilingLimits) bool {
	return !closedAt.IsZero() && now.Sub(closedAt) < limits.ClosedCooldown
}

// ClosedSuppressed reports whether a fingerprint whose issue was found
// closed upstream must not be re-filed now. The cooldown runs from the later
// of the close and the last time THIS hive observed the condition while the
// issue was closed (OpenIssue.ClosedObservedAt): a condition that persists on
// this build keeps the suppression alive for as long as it persists, however
// many builds the hive moves through, and only a condition that was absent
// for the whole cooldown and then came back — a regression, not the same
// unfixed instance — is filed again. Whoever closed the issue (maintainer,
// scanner, close-on-merge) therefore silences this reporter for it.
func ClosedSuppressed(open OpenIssue, now time.Time, limits FilingLimits) bool {
	if open.ClosedAt.IsZero() {
		return false
	}
	since := open.ClosedAt
	if open.ClosedObservedAt.After(since) {
		since = open.ClosedObservedAt
	}
	return now.Sub(since) < limits.ClosedCooldown
}

// AllowClearedComment reports whether a runtime "cleared" comment may be
// posted for open now: never on an issue known to be closed, and at most
// once per SeenGap so a condition that flaps between observed and cleared
// does not post "Cleared on …" every cycle (hivecommons/hive#13825 collected
// 79 of them in a day).
func AllowClearedComment(open OpenIssue, now time.Time, limits FilingLimits) bool {
	if !open.ClosedAt.IsZero() {
		return false
	}
	return open.ClearedPostedAt.IsZero() || now.Sub(open.ClearedPostedAt) >= limits.SeenGap
}

// displayVersion renders a version with exactly one leading "v".
func displayVersion(v string) string {
	v = safeToken(v)
	if v == "" {
		return "vunknown"
	}
	return "v" + strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
}
