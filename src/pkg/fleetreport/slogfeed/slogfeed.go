// Package slogfeed tees WARN and ERROR log records into the fleet-report
// runtime tracker as fleetreport.ClassUnclassifiedRepeated observations, so a
// log line that keeps repeating becomes a self-report even when no hook site
// was ever written for it. The incident that motivated it: a relay watcher
// retried eleven malformed request files for six hours, logging the same
// warning 175 times, and the self-report system — an allow-list fed only by
// hand-placed Observe calls — never noticed.
//
// The handler wraps the process's root slog.Handler. It never blocks or
// fails logging: the wrapped handler runs first and its error is returned
// unchanged; the observation is a bounded, lock-free-on-the-hot-path extra
// that only runs for WARN and above.
package slogfeed

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

const (
	// maxKeyBytes bounds the normalised message used as the condition key so
	// a pathological log line cannot bloat the tracker.
	maxKeyBytes = 200
	// maxDiagnosticsBytes bounds the attribute excerpt attached to the
	// observation; the tracker scrubs and bounds again on storage.
	//
	// Sized to outlive agent.manager's "pane content at timeout" WARN
	// (src/crux/agent/manager.go), whose head_500/tail_500 attrs are each up
	// to 500 runes and can run ~1500 bytes apiece when the pane is full of
	// multi-byte box-drawing characters (❯, ╰─, ...). diagnostics below
	// writes attrs in record order and stops at the first one that would
	// cross this cap, so a value too small for head_500 alone drops tail_500
	// — the pane's CURRENT state, and the only field useful for diagnosing a
	// stuck CLI — every single time. That is exactly what happened at 512
	// bytes: hivecommons/hive#14586 and #15311 both self-reported this WARN
	// with no usable excerpt attached. 4096 comfortably fits both fields plus
	// the preceding flags with room to spare, while staying well under the
	// tracker's own 8KiB storage bound.
	maxDiagnosticsBytes = 4096
	// minLevel is the lowest level the feed observes.
	minLevel = slog.LevelWarn
)

// Observer is the tracker entry point the feed reports into; it matches
// fleetreport.Observe.
type Observer func(class, key, message, diagnostics string)

// Handler is a slog.Handler that forwards every record to the wrapped handler
// and additionally observes WARN+ records on the fleet-report tracker.
type Handler struct {
	next    slog.Handler
	observe Observer
	// attrs are the attributes bound via WithAttrs, so a logger built as
	// logger.With("agent", name) still contributes them to diagnostics.
	attrs []slog.Attr
}

// New wraps next so WARN+ records are observed on the default tracker.
func New(next slog.Handler) *Handler {
	return NewWithObserver(next, fleetreport.Observe)
}

// NewWithObserver is New with an explicit observer (tests).
func NewWithObserver(next slog.Handler, observe Observer) *Handler {
	if observe == nil {
		observe = fleetreport.Observe
	}
	return &Handler{next: next, observe: observe}
}

// Enabled defers to the wrapped handler.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle forwards the record, then observes it when it is WARN or above.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	err := h.next.Handle(ctx, r)
	if r.Level >= minLevel {
		h.feed(r)
	}
	return err
}

// WithAttrs returns a handler that carries attrs on every record.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)
	return &Handler{next: h.next.WithAttrs(attrs), observe: h.observe, attrs: merged}
}

// WithGroup returns a handler that groups subsequent attributes.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(name), observe: h.observe, attrs: h.attrs}
}

// Key is the condition key the feed derives from a log message: the
// normalised message (numbers, hashes, paths and quoted strings collapsed),
// bounded. Empty when the message should not be observed at all.
func Key(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" || fleetreport.IsBenignMessage(msg) || fleetreport.MatchesExplicitClass(msg) {
		return ""
	}
	key := fleetreport.NormalizeMessage(msg)
	if len(key) > maxKeyBytes {
		key = key[:maxKeyBytes]
	}
	return key
}

func (h *Handler) feed(r slog.Record) {
	// The startup check reports an operator configuration gap with its own
	// remedy (review.fixer_agent), also surfaced by hive doctor. Repeating
	// the warning for several agents or restarts is not a fleet defect (#25231).
	if reviewFixerConfigWarning(r) {
		return
	}
	if classifierBudgetExhausted(r) {
		return
	}
	if canceledError(r, h.attrs) || expectedKickHold(r) || expectedKickPromptNotReady(r) || rateLimitedError(r) || sentinelPacingSkip(r) || workerRouteTransientFailure(r) || upstreamUnavailableError(r) || failClosedStatus500(r) || laneGateDeadline(r) || checkRunsTransportDrop(r) || quorumStreamRefused(r) || hubHeartbeatUnavailable(r) || hubHeartbeatCachedFallback(r) || reviewCommentCapped(r) || inferenceBlockedStall(r) || automergeMergeGuardSkip(r) || unresolvedConversationsSkip(r) || reviewRetryServerError(r) || stageLabelServerError(r) || stageDampenerSuppression(r) || lastGoodEnumerationServed(r) || noPusherBaseRepair(r) || signedCommitOwnershipSkip(r) || claudeCredentialRebridged(r) || claudeFirstRunSeedUnreadable(r) || ghcrTransientTimeout(r) || unauthorizedLoginRejected(r) || prRequestPolicyRejected(r) || appTokenRefreshTimeoutFallback(r) || trajectoryReviewTimeout(r) || prGateStatusPostTimeout(r) || prGateRereadTimeout(r) || forgePRStateReadTimeout(r) || forgeMergedListTimeout(r) || selfUpgradeBoundedRetry(r) || unidentifiedWriterDeploymentShape(r) || taskMCPLeaseScopeRefusal(r) || inferenceRefusalNotReportable(r) || privateTunnelRefused(r) || hubTunnelExpectedFailure(r) || meetingJoinBlocked(r) || selfReportUpstreamUnavailable(r) || selfReportClearedSuspended(r) {
		return
	}
	if kind := diskPressureError(r, h.attrs); kind != "" {
		h.observe(fleetreport.ClassDataDiskPressure, fleetreport.LogFedKeyPrefix+kind, r.Message, diagnostics(r, h.attrs))
		return
	}
	// A message an explicit class already owns (agent token refresh ->
	// github_app_token_mint_failed) keeps that class; this only catches the
	// per-call-site fetch warnings that would otherwise go unclassified. The
	// transient-fetch class is the exception: it groups degraded-but-working
	// reads, and a 401 on one of them is still the operator's credential
	// problem, local-only, never a transient fetch (hivecommons/hive#21060).
	// The open-PR guard's message is keyword-owned by
	// open_pr_guard_listing_failed yet reaches the transient-fetch class
	// through its error attribute (openPRGuardTransportDrop below), so that
	// grouping joins the exception: without it a suspended App installation
	// skipped the credential checks here and was filed as a transient fetch
	// (hivecommons/hive#28949) instead of the one local-only credentials
	// condition every call site shares (hivecommons/hive#27498).
	msg := strings.TrimSpace(r.Message)
	ownedByClass := fleetreport.MatchesExplicitClass(msg) &&
		fleetreport.LogFedClass(msg) != fleetreport.ClassGitHubFetchTransient &&
		!openPRGuardTransportDrop(r)
	if !ownedByClass && githubBadCredentials(r, h.attrs) {
		h.observe(fleetreport.ClassGitHubCredentialsRejected, fleetreport.LogFedKeyPrefix+githubBadCredentialsKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if !ownedByClass && githubInstallationSuspended(r, h.attrs) {
		h.observe(fleetreport.ClassGitHubCredentialsRejected, fleetreport.LogFedKeyPrefix+githubInstallationSuspendedKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if stageLabelGitHubDNSFailure(r, h.attrs) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+"stage labels github dns", r.Message, diagnostics(r, h.attrs))
		return
	}
	if key := unparkListingGitHubFailureKey(r, h.attrs); key != "" {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+key, r.Message, diagnostics(r, h.attrs))
		return
	}
	if contributorFetchTimeout(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+contributorFetchTimeoutKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if forkSweepFetchTimeout(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+forkSweepFetchTimeoutKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if prMergeabilityFetchTimeout(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+prMergeabilityFetchTimeoutKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if advisoryLookupTimeout(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+advisoryLookupTimeoutKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if prBatchGraphQLTransportDrop(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+prBatchGraphQLTransportDropKey, r.Message, diagnostics(r, h.attrs))
		return
	}
	if sentinelListingTransportDrop(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+"sentinel listing transport drop", r.Message, diagnostics(r, h.attrs))
		return
	}
	if openPRGuardTransportDrop(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+"open pr guard transport drop", r.Message, diagnostics(r, h.attrs))
		return
	}
	if issueActivityTransportDrop(r) {
		h.observe(fleetreport.ClassGitHubFetchTransient, fleetreport.LogFedKeyPrefix+"issue activity transport drop", r.Message, diagnostics(r, h.attrs))
		return
	}
	class := fleetreport.ClassUnclassifiedRepeated
	key := Key(r.Message)
	if key == "" {
		if fleetreport.IsBenignMessage(msg) {
			return
		}
		if class = fleetreport.LogFedClass(msg); class == "" {
			return
		}
		key = fleetreport.NormalizeMessage(msg)
		if len(key) > maxKeyBytes {
			key = key[:maxKeyBytes]
		}
	}
	h.observe(class, key, r.Message, diagnostics(r, h.attrs))
}

// diskPressureError returns the condition key suffix when the record's error
// attribute says the write failed because the disk is full (ENOSPC) or the
// quota is exhausted (EDQUOT), or "" otherwise. Every call site that writes to
// a full or over-quota volume logs its own message ("failed to mark bead
// synthesis skipped", ...), so one disk-pressure episode would otherwise file
// one unclassified_error_repeated issue per caller (hivecommons/hive#20339).
// Disk pressure is a real operator signal, so it is reported under
// ClassDataDiskPressure keyed by the errno kind rather than dropped. The key
// is distinct from crux/agent's statfs probe ("data") so that probe's clear
// does not erase a quota the statfs check cannot see; instead the class
// idle-clears log-fed keys once the error stops recurring.
func diskPressureError(r slog.Record, bound []slog.Attr) string {
	kind := ""
	check := func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		text := strings.ToLower(a.Value.String())
		switch {
		case strings.Contains(text, "disk quota exceeded"):
			kind = "disk quota exceeded"
		case strings.Contains(text, "no space left on device"):
			kind = "no space left on device"
		default:
			return true
		}
		return false
	}
	for _, a := range bound {
		if !check(a) {
			return kind
		}
	}
	r.Attrs(check)
	return kind
}

// githubBadCredentialsKey is the condition key suffix for every GitHub
// "401 Bad credentials" record, whichever call site logged it.
const githubBadCredentialsKey = "github 401 bad credentials" // #nosec G101 -- a condition key, not a credential

// githubBadCredentials reports whether the record's error attribute is a
// GitHub API "401 Bad credentials" answer. Call sites log their own message
// ("failed to fetch issues", ...), so a revoked or wrong token would otherwise
// file an unclassified_error_repeated issue per caller upstream
// (hivecommons/hive#20621). It is an operator credential problem on that
// spoke, reported under the local-only ClassGitHubCredentialsRejected.
func githubBadCredentials(r slog.Record, bound []slog.Attr) bool {
	match := false
	check := func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		if strings.Contains(strings.ToLower(a.Value.String()), "401 bad credentials") {
			match = true
			return false
		}
		return true
	}
	for _, a := range bound {
		if !check(a) {
			return true
		}
	}
	r.Attrs(check)
	return match
}

// githubInstallationSuspendedKey is the condition key suffix for every record
// GitHub refused because the App installation is suspended.
const githubInstallationSuspendedKey = "github app installation suspended"

// githubInstallationSuspended reports whether the record carries GitHub's
// "403 This installation has been suspended" refusal to mint an installation
// token. Every GitHub call then fails under its own call site's message
// ("failed to fetch check runs", ...), so one suspension would otherwise file
// an unclassified_error_repeated issue per caller (hivecommons/hive#27498).
// Only the installation's owner can lift it, so it is reported under the
// local-only ClassGitHubCredentialsRejected. Some callers log the cause as err
// or detail rather than error.
func githubInstallationSuspended(r slog.Record, bound []slog.Attr) bool {
	match := false
	check := func(a slog.Attr) bool {
		switch a.Key {
		case "error", "err", "detail":
			match = strings.Contains(strings.ToLower(a.Value.String()), "this installation has been suspended")
		}
		return !match
	}
	for _, a := range bound {
		if !check(a) {
			return true
		}
	}
	r.Attrs(check)
	return match
}

// reviewFixerConfigMessage must match the startup warning in src/cmd/hive/main.go.
const reviewFixerConfigMessage = "review fixer config"

func reviewFixerConfigWarning(r slog.Record) bool {
	return r.Level == slog.LevelWarn && r.Message == reviewFixerConfigMessage
}

// signedCommitOwnershipSkip is the reconciler's deliberate refusal to rewrite
// a foreign or merge commit. The warning and PR remedy remain visible; repeated
// skips across PRs are not a runtime defect.
func signedCommitOwnershipSkip(r slog.Record) bool {
	return r.Level == slog.LevelWarn && strings.TrimSpace(r.Message) == "signed-commit reconciler: skipped; the PR keeps an unsigned commit"
}

// claudeCredentialRebridgedMessage is the WARN crux/agent logs after it has
// SUCCESSFULLY restored a per-agent Claude credential symlink that a token
// refresh replaced (src/crux/agent/claude_credential_bridge.go). Keep the two
// strings in sync.
const claudeCredentialRebridgedMessage = "claude credential bridge: a private credential file had replaced the shared-login symlink; re-bridged"

// claudeCredentialRebridged is the credential bridge's completed repair. Claude
// Code renames a fresh file over the shared-login symlink on every token
// refresh, every agent shares one access token and so refreshes within the same
// minute or two, and the watchdog checks each link every 5s: a burst of one
// re-bridge per agent is the designed recovery, already recorded in the audit
// log, not a defect (hivecommons/hive#18107). The WARN stays in local logs; a
// failed or refused repair logs a different message and stays reportable.
func claudeCredentialRebridged(r slog.Record) bool {
	return r.Level == slog.LevelWarn && strings.TrimSpace(r.Message) == claudeCredentialRebridgedMessage
}

// claudeFirstRunSeedSkippedMessage is the WARN the claude first-run seed logs
// when it leaves an agent's ~/.claude.json alone
// (src/crux/agent/claude_first_run_seed.go). Keep the strings in sync.
const claudeFirstRunSeedSkippedMessage = "claude first-run seed skipped; Claude Code may show its onboarding and trust screens on this launch"

// claudeFirstRunSeedUnreadable is the first-run seed skipping an agent's
// ~/.claude.json that the hive process may not read: on a hive that does not
// run as root the file is the agent's own 0600 sign-in, which the seed is
// designed to leave untouched, and the trust watcher still answers the screens
// (see docs/troubleshooting.md). That layout is expected, not a defect, so the
// WARN stays in local logs (hivecommons/hive#22067). Other skip reasons (a file
// that does not parse, a symlink, a failed replace) stay reportable.
func claudeFirstRunSeedUnreadable(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != claudeFirstRunSeedSkippedMessage {
		return false
	}
	reason := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "reason" {
			reason = a.Value.String()
			return false
		}
		return true
	})
	return strings.HasPrefix(reason, "read: ") && strings.HasSuffix(reason, ": permission denied")
}

// selfUpgradeRetryMessage and selfUpgradeRetryDeferredMessage are the WARNs
// cmd/hive's heartbeat UpgradeCallback logs while a failed self-upgrade is
// still inside its bounded retry budget (src/cmd/hive/main.go). Keep the
// strings in sync.
const (
	selfUpgradeRetryMessage         = "self-upgrade retrying after a failed attempt (image unchanged)"
	selfUpgradeRetryDeferredMessage = "self-upgrade retry deferred: backing off after a failed attempt"
)

// selfUpgradeBoundedRetry is the self-upgrade working through its bounded
// retry budget. The heartbeat re-logs it on every tick until the backoff and
// the minimum-uptime floor clear, so it crossed the repeat threshold within
// minutes of any failed attempt and filed as unclassified_error_repeated
// (hivecommons/hive#20168). The terminal outcome stays reportable: exhausting
// the budget logs "self-upgrade FAILED: giving up ..." at ERROR, which this
// does not match. The WARNs stay in local logs.
func selfUpgradeBoundedRetry(r slog.Record) bool {
	if r.Level != slog.LevelWarn {
		return false
	}
	switch strings.TrimSpace(r.Message) {
	case selfUpgradeRetryMessage, selfUpgradeRetryDeferredMessage:
		return true
	}
	return false
}

// selfReportWriteFailedMessage is the WARN cmd/hive's self-report publisher
// logs when an upstream write (issue create/join/comment, or the hub relay)
// fails (src/cmd/hive/selfreport_publish.go). Keep the two strings in sync.
const selfReportWriteFailedMessage = "fleet report: upstream write failed"

// selfReportLookupFailedMessage is the publisher's WARN when it cannot look up
// the issue of a cleared condition (src/cmd/hive/selfreport_publish.go). Keep
// the two strings in sync.
const selfReportLookupFailedMessage = "fleet report: recovery lookup failed"

// selfReportInstallationSuspended is GitHub's refusal to mint a token for a
// suspended App installation. Only the installation's owner can lift it, so it
// is not a hive defect (hivecommons/hive#27475).
const selfReportInstallationSuspended = "this installation has been suspended"

// selfReportUpstreamTransientSubstrings are the upstream failures that are
// not hive defects: transport errors, the hub answering 502, 503 or 504 (a
// restarting hub or hive answers 502 "hive unavailable ... retry shortly" and
// did not apply the request), and a suspended App installation. A 500 or any
// other 4xx stays reportable. Lower-case; matched against the record's error
// attribute.
var selfReportUpstreamTransientSubstrings = []string{
	"connection refused",
	"connection reset by peer",
	"no route to host",
	"network is unreachable",
	"i/o timeout",
	"context deadline exceeded",
	"client.timeout exceeded",
	"tls handshake timeout",
	"unexpected eof",
	"no such host",
	"temporary failure in name resolution",
	"server misbehaving",
	"broken pipe",
	"hub answered 502",
	"hub answered 503",
	"hub answered 504",
	selfReportInstallationSuspended,
}

// selfReportUpstreamUnavailable reports whether r is the self-report
// publisher failing to look up or deliver a report because the App
// installation is suspended or because the upstream (the hub relay
// or the report repo) was briefly unreachable, including a restarting hub
// answering 502, 503 or 504 (hivecommons/hive#22968). The publisher retries with
// exponential backoff and the report itself stays pending, so this is
// delivery noise, not a hive defect; filing it upstream is impossible while
// the upstream is down and useless once it is back.
//
// It used to cross the repeat threshold on its own: the message is constant
// across every report, and the feed keys on the message alone, so six
// fingerprint-distinct reports failing in one governor cycle became one
// unclassified_error_repeated issue (hivecommons/hive#21807). Non-transient
// failures (a hub that rejects the credential, answers 4xx or 500) are not
// filtered here and are reported under ClassSelfReportWriteFailed. The WARN
// stays in local logs.
func selfReportUpstreamUnavailable(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case selfReportWriteFailedMessage, selfReportLookupFailedMessage:
	default:
		return false
	}
	transient := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" && a.Key != "err" {
			return true
		}
		text := strings.ToLower(a.Value.String())
		for _, sub := range selfReportUpstreamTransientSubstrings {
			if strings.Contains(text, sub) {
				transient = true
				return false
			}
		}
		return true
	})
	return transient
}

// selfReportClearedFailedPrefix starts the WARNs cmd/hive's self-report
// publisher logs when it cannot post a "cleared" comment; the terminal one
// appends "; giving up" (src/cmd/hive/selfreport_publish.go). Keep the two
// strings in sync.
const selfReportClearedFailedPrefix = "fleet report: cleared comment failed"

// selfReportClearedSuspended is the self-report publisher failing to post a
// "cleared" comment because GitHub will not mint a token for a suspended App
// installation. Only the installation's owner can lift the suspension, so it is
// not a hive defect. The publisher gives up once per fingerprint, but several
// conditions clearing together share the one message and crossed the repeat
// threshold (hivecommons/hive#27489). The WARN stays in local logs; any other
// refusal is still reported under ClassSelfReportClearedFailed.
func selfReportClearedSuspended(r slog.Record) bool {
	if r.Level != slog.LevelWarn || !strings.HasPrefix(strings.TrimSpace(r.Message), selfReportClearedFailedPrefix) {
		return false
	}
	suspended := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		suspended = strings.Contains(strings.ToLower(a.Value.String()), "this installation has been suspended")
		return false
	})
	return suspended
}

// unidentifiedWriterMessagePrefix is the start of the WARN crux/proxy logs
// when it blocks a write from a caller it could not attribute to an agent
// (src/crux/proxy/github_proxy_mitm.go); its "reason" attribute carries one
// of the unidentified* constants in src/crux/proxy/github_proxy_identity.go.
// Keep the strings in sync.
const unidentifiedWriterMessagePrefix = "proxy: agent could not be identified"

// unidentifiedWriterDeploymentShape is the proxy blocking an unattributed write
// on a hive whose deployment has no per-agent UID attribution at all:
// no_uid_map (no uid-map.json loaded at proxy start: a native install, local
// dev, or a container booted with no agents) or shared_uid_mode (every process
// shares one UID). Every such write fails the same way until the operator
// restarts with agents configured, sets HIVE_PROXY_ADVISORY_OK or grants
// per-agent UIDs, and the startup log already says so; a code change cannot fix
// it, so filing it upstream was noise (hivecommons/hive#20496). The WARN stays
// in local logs. Per-request misses (no_peer_port, port_not_in_socket_table,
// uid_not_in_map) can be attribution bugs and stay reportable.
func unidentifiedWriterDeploymentShape(r slog.Record) bool {
	if r.Level != slog.LevelWarn || !strings.HasPrefix(strings.TrimSpace(r.Message), unidentifiedWriterMessagePrefix) {
		return false
	}
	shape := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "reason" {
			return true
		}
		switch a.Value.String() {
		case "no_uid_map", "shared_uid_mode":
			shape = true
		}
		return false
	})
	return shape
}

// classifierBudgetExhaustedMessage is the scheduler's once-per-pass WARN when
// the ioscan classifier per-pass call limit is spent and untrusted text is
// withheld for the rest of that pass (src/pkg/scheduler/ioscan_enforce.go).
// Keep the string in sync.
const classifierBudgetExhaustedMessage = "ioscan classifier per-pass call limit reached; untrusted text withheld for the rest of this pass"

// classifierBudgetExhausted reports whether r is the per-pass call-limit
// WARN. A spent limit is the configured defense working as designed: every
// string past the limit already gets a budget_exhausted audit skip and the
// first one in a pass warns so operators can raise
// ioscan.classifier.endpoint_calls_per_eval or
// ioscan.classifier.cli_budget_per_eval. A hive running several passes in ten
// minutes crossed the repeat threshold with that one-per-pass line and filed
// unclassified_error_repeated for the cap (hivecommons/hive#24236). The WARN
// stays in local logs; an ERROR with the same text and classifier failures
// stay reportable.
func classifierBudgetExhausted(r slog.Record) bool {
	return r.Level == slog.LevelWarn && strings.TrimSpace(r.Message) == classifierBudgetExhaustedMessage
}

// taskMCPLeaseScopeRefusalMessage is the WARN the dashboard's task MCP
// provider logs when a lease-authenticated agent asks for a task or repository
// its lease does not cover (src/pkg/dashboard/task_mcp.go). Keep the strings
// in sync.
const taskMCPLeaseScopeRefusalMessage = "[task-mcp] lease scope refusal"

// taskMCPLeaseScopeRefusal is the task MCP lease boundary refusing an
// out-of-scope call, for example an agent passing another repo to ci_health.
// The refusal is the designed security outcome and the agent receives a
// structured outside_lease_scope answer, so repeats are agent behaviour, not a
// hive defect to file upstream (hivecommons/hive#20816). The WARN stays in
// local logs; an ERROR with the same message stays reportable.
func taskMCPLeaseScopeRefusal(r slog.Record) bool {
	return r.Level == slog.LevelWarn && strings.TrimSpace(r.Message) == taskMCPLeaseScopeRefusalMessage
}

// inferenceRefusalNotReportable is the inference translator refusing a caller
// for a reason no code change can address:
//
//   - proxy_uid_claims_isolated_agent: a caller at the shared proxy UID
//     asserting the name of an agent owning its own UID. The refusal is the
//     designed defence against borrowing that agent's inference route (#18115)
//     and the caller is a misconfigured or hostile process, not a gateway
//     defect (hivecommons/hive#21335).
//   - no_uid_map: no uid-map.json was loaded at proxy start, so without
//     HIVE_PROXY_ADVISORY_OK every translator caller is refused. That is the
//     same deployment shape unidentifiedWriterDeploymentShape covers for the
//     GitHub write path (hivecommons/hive#20496): the startup log already tells
//     the operator to restart with agents configured or set
//     HIVE_PROXY_ADVISORY_OK, and filing it upstream was noise
//     (hivecommons/hive#24122).
//
// The WARN stays in local logs. Other identification failures stay reportable.
func inferenceRefusalNotReportable(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != "inference request from unidentified caller refused" {
		return false
	}
	skip := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "reason" {
			return true
		}
		switch a.Value.String() {
		case "proxy_uid_claims_isolated_agent", "no_uid_map":
			skip = true
		}
		return false
	})
	return skip
}

// privateTunnelRefused is the proxy's destination guard refusing a CONNECT or
// transparent tunnel, or a plain HTTP forward, to a private address
// (class=private, for example an agent dialling the cluster's API service or
// an in-cluster MCP server). The refusal is the designed boundary (#16785):
// hive code cannot change it without loosening the guard, so filing it
// upstream was noise (hivecommons/hive#21308, hivecommons/hive#22499). The
// WARN stays in local logs and the proxy still counts the violation. Other
// address classes (link-local, which covers cloud metadata, carrier-grade
// NAT, multicast, unspecified) stay reportable. Messages and the
// "class" value come from src/crux/proxy/github_proxy_connect.go and
// plain_forward_guard.go; keep them in sync.
func privateTunnelRefused(r slog.Record) bool {
	if r.Level != slog.LevelWarn {
		return false
	}
	// Prefixes stop before the dash in the proxy's message.
	msg := strings.TrimSpace(r.Message)
	if !strings.HasPrefix(msg, "proxy: CONNECT refused ") && !strings.HasPrefix(msg, "proxy: transparent tunnel refused ") && !strings.HasPrefix(msg, "proxy: plain HTTP forward refused ") {
		return false
	}
	private := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "class" {
			return true
		}
		private = a.Value.String() == "private"
		return false
	})
	return private
}

// hubTunnelExpectedFailure is the hub logging a tunnel request it could not
// serve because the owner's hive is not connected, or refused at the hive
// host's gate (#28070). Neither is a hub defect; an unreachable connected
// tunnel stays reportable. The message and reasons come from
// src/pkg/hub/tunnel.go and src/pkg/hubtunnel/hub.go; keep them in sync.
func hubTunnelExpectedFailure(r slog.Record) bool {
	if r.Level != slog.LevelWarn || r.Message != "hub tunnel request failed" {
		return false
	}
	expected := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "reason" {
			return true
		}
		v := a.Value.String()
		expected = v == "tunnel_offline" || v == "gate_rejected"
		return false
	})
	return expected
}

// unauthorizedLoginRejected is the dashboard refusing a GitHub user who is not
// on the hive's allowlist (device-flow login or SSO handoff). The denial is
// the designed, user-caused outcome and is already recorded in the audit log
// as login_denied, so repeats are not a hive defect (hivecommons/hive#19195).
// The WARN stays in local logs.
func unauthorizedLoginRejected(r slog.Record) bool {
	if r.Level != slog.LevelWarn {
		return false
	}
	switch strings.TrimSpace(r.Message) {
	case "device-flow login rejected: user not authorized for this hive",
		"sso handoff: user not authorized for this hive":
		return true
	}
	return false
}

// prRequestPolicyRejected is the pr-request watcher refusing a request at a
// policy gate (claim, base, ...) and quarantining it as .rejected. The refusal
// is the gate working as designed, is returned to the agent in the PR result
// file, and retrying cannot change it, so repeats are not a hive defect
// (hivecommons/hive#20959). The WARN stays in local logs.
func prRequestPolicyRejected(r slog.Record) bool {
	return r.Level == slog.LevelWarn && strings.TrimSpace(r.Message) == "pr-request watcher: REJECTED (policy)"
}

// ghcrTransientTimeout reports whether the record's error attribute is a
// timeout talking to the GHCR token endpoint. Every release-channel, SHA-poll
// and self-upgrade resolver logs its own "GHCR token request failed" WARN and
// retries on its next tick serving the previous answer, so a slow registry is
// not a hive defect (hivecommons/hive#18824). The WARN stays in local logs;
// non-timeout failures (auth, DNS, malformed responses) stay reportable.
func ghcrTransientTimeout(r slog.Record) bool {
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		text := a.Value.String()
		if strings.Contains(text, "ghcr.io/token") && isTimeoutText(text) {
			timedOut = true
			return false
		}
		return true
	})
	return timedOut
}

// appTokenRefreshFallbackMessage is the WARN pkg/github's AppAuth.Token logs
// when a proactive installation-token refresh fails while the cached token is
// still valid (src/pkg/github/app.go). Keep the two strings in sync.
const appTokenRefreshFallbackMessage = "github app token proactive refresh failed; serving still-valid cached token" // #nosec G101 -- a log message to match, not a credential

// appTokenRefreshTimeoutFallback reports whether r is that fallback caused by
// the mint timing out. The cached token keeps every caller working and the
// refresh is retried on a backoff long before the token expires, so a slow or
// unreachable GitHub API is not a hive defect (hivecommons/hive#19706). If the
// outage outlasts the token, callers fail with their own errors. The WARN
// stays in local logs; non-timeout refresh failures (a 401 from a revoked key,
// a 404 from an uninstalled App) stay reportable as early warnings.
func appTokenRefreshTimeoutFallback(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != appTokenRefreshFallbackMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		text := a.Value.String()
		timedOut = isTimeoutText(text)
		return false
	})
	return timedOut
}

// trajectoryReviewErrorMessage is the WARN crux/trajectory's lane logs when a
// trajectory review call fails (src/crux/trajectory/lane.go). Keep the two
// strings in sync.
const trajectoryReviewErrorMessage = "trajectory review error"

// trajectoryReviewTimeout reports whether r is that WARN caused by the
// reviewer's LLM endpoint timing out or answering 502/503/504. The review
// fails open (a reviewer outage must not pause working agents) and runs
// again on the next pass, so a slow or unavailable operator-configured
// endpoint is a local condition, not a hive defect (hivecommons/hive#20552,
// hivecommons/hive#28465). The WARN stays in local logs; other review
// failures (auth, malformed responses) stay reportable.
func trajectoryReviewTimeout(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != trajectoryReviewErrorMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "error" {
			return true
		}
		text := a.Value.String()
		timedOut = isTimeoutText(text) || reviewerUnavailableText(text)
		return false
	})
	return timedOut
}

// reviewerUnavailableText reports whether text is the trajectory reviewer
// answering 502, 503 or 504 (crux/trajectory: "reviewer returned <code>"), a
// transient endpoint outage that fails open and retries on the next pass
// (hivecommons/hive#28465).
func reviewerUnavailableText(text string) bool {
	for _, code := range []string{"502", "503", "504"} {
		if strings.Contains(text, "reviewer returned "+code) {
			return true
		}
	}
	return false
}

// prGateStatusPostFailedMessage is the WARN pkg/prgate logs when a commit
// status write fails for a reason other than a 403 (src/pkg/prgate/gate.go).
// Keep the two strings in sync.
const prGateStatusPostFailedMessage = "pr-gate: status post failed"

// prGateCanaryWriteFailedMessage is the WARN the fork-head canary logs for the
// same failed write (src/pkg/github/pr_gate_canary.go). Keep the two strings
// in sync.
const prGateCanaryWriteFailedMessage = "pr-gate: canary: a gate status write failed"

// prGateRereadFailedMessage is the WARN pkg/prgate logs when the fresh PR read
// that must confirm the event's head fails, so nothing is posted
// (src/pkg/prgate/gate.go). Keep the two strings in sync.
const prGateRereadFailedMessage = "pr-gate: could not re-read the PR head, nothing posted"

// prGateStatusPostTimeout reports whether r is one of those WARNs caused by
// the GitHub status write timing out. A failed post is not recorded as sent,
// so the next gate pass writes the same verdict again; a slow GitHub API is
// transient, not a hive defect (hivecommons/hive#22098, #22160). The WARN
// stays in local logs; other post failures (422 on a stale head, 5xx bodies,
// auth) stay reportable.
func prGateStatusPostTimeout(r slog.Record) bool {
	if r.Level != slog.LevelWarn {
		return false
	}
	if msg := strings.TrimSpace(r.Message); msg != prGateStatusPostFailedMessage && msg != prGateCanaryWriteFailedMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "error" {
			return true
		}
		timedOut = isTimeoutText(a.Value.String())
		return false
	})
	return timedOut
}

func isTimeoutText(text string) bool {
	return strings.Contains(text, "context deadline exceeded") || strings.Contains(text, "Client.Timeout exceeded")
}

// prGateRereadTimeout reports whether r is the gate's re-read WARN caused by
// the GitHub PR read timing out. Nothing is posted for the head, so the next
// pull_request event retries the read and the backstop sweep posts the gate on
// open heads the event path missed (src/pkg/prgate/backstop.go); a slow GitHub
// API is transient, not a hive defect (hivecommons/hive#26039, the read-side
// twin of the status-post timeout #22098). The WARN stays in local logs; other
// read failures (4xx, 5xx bodies, auth) stay reportable.
func prGateRereadTimeout(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != prGateRereadFailedMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "error" {
			return true
		}
		timedOut = isTimeoutText(a.Value.String())
		return false
	})
	return timedOut
}

// forgePRStateReadFailedMessage is the WARN forge enumeration logs when a pull
// request's CI or mergeability read fails (src/cmd/hive/forge_enumerate.go).
// Keep the two strings in sync.
const forgePRStateReadFailedMessage = "forge enumeration: could not read pull request CI or mergeability; leaving it unknown"

// forgePRStateReadTimeout reports whether r is that WARN caused by the forge
// read timing out. The PR stays "CI unknown", which the merge classifier fails
// closed on, and the next enumeration pass reads it again; a slow forge is
// transient, not a hive defect (hivecommons/hive#27593). The WARN stays in
// local logs; other read failures (HTTP status, auth, decode) stay reportable.
func forgePRStateReadTimeout(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != forgePRStateReadFailedMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "error" {
			return true
		}
		timedOut = isTimeoutText(a.Value.String())
		return false
	})
	return timedOut
}

// forgeMergedListFailedMessage is the WARN the forge close-on-merge sweep logs
// when listing merged pull requests fails (src/pkg/forgesweep/forgesweep.go).
// Keep the two strings in sync.
const forgeMergedListFailedMessage = "forgejo close-on-merge: listing merged pull requests failed"

// forgeMergedListTimeout reports whether r is that WARN caused by the forge
// read timing out. The sweep closes nothing for that repo and lists again on
// its next pass, so a slow forge is transient, not a hive defect
// (hivecommons/hive#27609). The WARN stays in local logs; other list failures
// (HTTP status, auth, decode) stay reportable.
func forgeMergedListTimeout(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.TrimSpace(r.Message) != forgeMergedListFailedMessage {
		return false
	}
	timedOut := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "err" && a.Key != "error" {
			return true
		}
		timedOut = isTimeoutText(a.Value.String())
		return false
	})
	return timedOut
}

// canceledError applies the existing cancellation exclusion to structured
// errors too. An accompanying different error must remain reportable.
func canceledError(r slog.Record, bound []slog.Attr) bool {
	found, other := false, false
	check := func(a slog.Attr) bool {
		if a.Key == "error" {
			value := a.Value.Resolve()
			err, ok := value.Any().(error)
			if ok && errors.Is(err, context.Canceled) {
				found = true
			} else if text := value.String(); text == context.Canceled.Error() || strings.HasSuffix(text, ": "+context.Canceled.Error()) {
				found = true
			} else {
				other = true
			}
		}
		return true
	}
	for _, a := range bound {
		check(a)
	}
	r.Attrs(check)
	return found && !other
}

// expectedKickPromptNotReady reports whether a "failed to send kick" record's
// error is the input-prompt wait giving up ("CLI did not reach input prompt",
// "pane not at a ready input prompt"). crux/agent already owns that
// condition: every such kick is counted by the busy-undeliverable tracker,
// a wedged CLI is restarted by the busy-no-activity stall (#12505, #12916),
// and only kicks that keep failing after that restart self-report as
// kick_failed_repeatedly (#12860) — before the restart they are a
// dashboard/log warning only. The generic lifecycle feed would otherwise
// file a second, ungated issue while that recovery is still working
// (hivecommons/hive#28545); other kick send failures stay reportable.
func expectedKickPromptNotReady(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "failed to send kick" {
		return false
	}
	notReady := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			text := a.Value.String()
			if strings.Contains(text, "CLI did not reach input prompt") ||
				strings.Contains(text, "pane not at a ready input prompt") {
				notReady = true
				return false
			}
		}
		return true
	})
	return notReady
}

// expectedKickHold reports whether a "failed to send kick" record carries the
// deliberate post-restart kick cooldown refusal (#7363). The hold is the
// breaker working as designed, not a repeated runtime defect (#14422); other
// kick send failures stay reportable.
func expectedKickHold(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "failed to send kick" {
		return false
	}
	held := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" && strings.Contains(a.Value.String(), "kick held after restart") {
			held = true
			return false
		}
		return true
	})
	return held
}

// rateLimitedError reports whether the record's error attribute is a GitHub
// rate-limit refusal or a pacing shed (fleetreport.IsGitHubRateLimited). The
// message names the caller ("failed to fetch check runs", "stage labels:
// check digest failed", ...) and differs per call site, so one rate-limit
// episode would otherwise file one unclassified issue per caller
// (hivecommons/hive#15106). The client backs off and callers retry on their
// next tick; the WARN stays in local logs.
func rateLimitedError(r slog.Record) bool {
	limited := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" && fleetreport.IsGitHubRateLimited(a.Value.String()) {
			limited = true
			return false
		}
		return true
	})
	return limited
}

// sentinelPacingSkip handles the sentinel's per-item errors, which are logged
// as detail rather than error, so the shared rate-limit and GitHub 502/503/504
// filters (which read error) miss them. The sweep reads the repository again
// next pass, so a pacing refusal or a gateway-class answer is not a hive
// defect (hivecommons/hive#25641). Other skipped PRs remain reportable.
func sentinelPacingSkip(r slog.Record) bool {
	if r.Message != "sentinel sweep: PR skipped" {
		return false
	}
	limited := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "detail" && (fleetreport.IsGitHubRateLimited(a.Value.String()) || fleetreport.IsGitHubUpstreamUnavailable(a.Value.String())) {
			limited = true
			return false
		}
		return true
	})
	return limited
}

// workerRouteTransientFailure handles the worker-route guard's 5xx log
// (src/pkg/dashboard/worker_route_guard.go), whose underlying error is logged
// as detail rather than error, so the shared rate-limit and GitHub 502/503/504
// filters (which read error) miss it. A GitHub pacing refusal or gateway-class
// answer behind a route's 502 is self-limiting — the verdict client holds its
// finished verdict across 5xx and redelivers with backoff, and the caution
// window ends — so one window overlapping a reviewer farm's deliveries (every
// attempt answered 502) must not file unclassified_error_repeated
// (hivecommons/hive#26236). A panic, a missing reader or any other 5xx cause
// stays reportable.
func workerRouteTransientFailure(r slog.Record) bool {
	if r.Message != "worker route answered 5xx" {
		return false
	}
	transient := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "detail" && (fleetreport.IsGitHubRateLimited(a.Value.String()) || fleetreport.IsGitHubUpstreamUnavailable(a.Value.String())) {
			transient = true
			return false
		}
		return true
	})
	return transient
}

// upstreamUnavailableError reports whether the record's error attribute is a
// GitHub 502/503/504 (fleetreport.IsGitHubUpstreamUnavailable) or the same
// answer from a Gitea, Forgejo or GitLab forge
// (fleetreport.IsForgeUpstreamUnavailable, hivecommons/hive#27657). Callers
// such as the self-authored automerge sweep ("fetch-pr") and forge enumeration
// log a per-site message and retry on their next tick, so a forge-side blip is
// not a hive defect (hivecommons/hive#15365). The record stays in local logs.
func upstreamUnavailableError(r slog.Record) bool {
	unavailable := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" && (fleetreport.IsGitHubUpstreamUnavailable(a.Value.String()) || fleetreport.IsForgeUpstreamUnavailable(a.Value.String())) {
			unavailable = true
			return false
		}
		return true
	})
	return unavailable
}

// inferenceBlockedStall reports whether r is the watchdog's "agent not
// producing" warning raised because the provider refused inference
// ("blocked: inference (<class>)": 429 rate limit, budget_exceeded, ...). The
// cause is upstream and already shown as a blocked agent on the dashboard, so
// the stall is not a hive defect to file as unclassified_error_repeated
// (hivecommons/hive#15986). A stall with any other detail stays reportable.
func inferenceBlockedStall(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "watchdog: agent not producing" {
		return false
	}
	blocked := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "detail" {
			blocked = strings.HasPrefix(a.Value.String(), "blocked: inference (")
			return false
		}
		return true
	})
	return blocked
}

// lastGoodEnumerationMessage is the GitHub client's WARN when a repo's
// enumeration fails transiently and the previous successful snapshot is
// served in its place (src/pkg/github/client.go serveLastGood).
const lastGoodEnumerationMessage = "GitHub refused repo enumeration transiently; serving last-good snapshot for this repo (marked stale)"

// lastGoodEnumerationServed reports whether r is the GitHub client serving a
// repo's last-good enumeration snapshot after a transient failure (connection
// refused, 5xx, rate limit, a state cache not ready). The client only logs it
// after isTransientEnumerationError accepted the error and a snapshot was
// available; the repo is marked stale and re-enumerated next pass, so the
// condition is already handled and not a hive defect
// (hivecommons/hive#20853). The WARN stays in local logs; the "skipping repo"
// path with no snapshot stays reportable.
func lastGoodEnumerationServed(r slog.Record) bool {
	return strings.TrimSpace(r.Message) == lastGoodEnumerationMessage
}

// noPusherBaseRepairMessage is the merge-eligibility sweep's WARN when no
// agent of this hive can push a conflicted PR's base repair
// (src/cmd/hive/merge_eligibility.go, hivecommons/hive#20677).
const noPusherBaseRepairMessage = "no push-capable agent for base repair; leaving the conflict to a person"

// noPusherBaseRepair reports whether r is the merge-eligibility sweep leaving
// a conflicted PR to a person because no agent of this hive can push its base
// repair. It is a deliberate, handled outcome: the row is listed for nobody,
// the escalation sweep labels it for a person, and the WARN is already logged
// once per PR head. Several distinct PRs each logging it once used to trip the
// generic catch-all, though it is not a hive defect
// (hivecommons/hive#20874). The WARN stays in local logs; the match is exact,
// so other conflict hand-off lines keep their own handling.
func noPusherBaseRepair(r slog.Record) bool {
	return strings.TrimSpace(r.Message) == noPusherBaseRepairMessage
}

// stageDampenerSuppression reports whether r is a stage guard refusing a
// flapping transition: the stage-label store's dampener ("stage transition
// suppressed by dampener", hivecommons/hive#17103) or the stage engine's
// same-head reversal guard ("stage flap suppressed", hivecommons/hive#17142).
// Both are the guard working as designed, not a runtime error; the WARN stays
// in local logs.
func stageDampenerSuppression(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "stage transition suppressed by dampener", "stage flap suppressed":
		return true
	}
	return false
}

const contributorFetchTimeoutKey = "contributor lane fetch timeout"

// contributorFetchTimeout keeps repeated timed-out contributor lane reads
// visible as transient fetch failures instead of unclassified runtime errors.
func contributorFetchTimeout(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "contributor-lane automerge sweep skipped PR" {
		return false
	}
	reason, err := "", ""
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "reason":
			reason = a.Value.String()
		case "error":
			err = a.Value.String()
		}
		return true
	})
	return reason == "fetch-pr" && isTimeoutText(err)
}

const forkSweepFetchTimeoutKey = "fork-pr sweep fetch timeout"

// forkSweepFetchTimeout reports whether r is the fork-pr automation sweep
// failing because a GitHub read (listing a repo's open PRs) timed out. The
// listing retries a transient transport failure with backoff before the
// pass gives up on the repo (hivecommons/hive#29269), and the sweep runs
// again on its next tick, so a timeout that survived the retries is a
// transient fetch failure rather than an unclassified runtime error
// (hivecommons/hive#22068). Any other sweep error stays unclassified.
func forkSweepFetchTimeout(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "fork-pr automation sweep failed" {
		return false
	}
	err := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			err = a.Value.String()
			return false
		}
		return true
	})
	return isTimeoutText(err)
}

const prMergeabilityFetchTimeoutKey = "pr mergeability fetch timeout"

// prMergeabilityFetchTimeout reports whether r is the PR poller's "failed to
// fetch PR mergeability" warning caused by the GitHub read timing out
// (client timeout awaiting headers, context deadline). enrichPRCI leaves the
// PR's mergeability unread for that pass and re-reads it next tick, so the
// stall is a transient fetch failure rather than an unclassified runtime
// error (hivecommons/hive#22566). HTTP status failures stay unclassified.
func prMergeabilityFetchTimeout(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "failed to fetch PR mergeability" {
		return false
	}
	err := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			err = a.Value.String()
			return false
		}
		return true
	})
	return isTimeoutText(err)
}

const advisoryLookupTimeoutKey = "advisory lookup timeout"

// advisoryLookupTimeout reports whether r is the advisory digest's per-ref
// GitHub read (a cited issue's state, or a cited path's existence at the
// pinned commit) failing because the request timed out. The digest treats
// the read as inconclusive (the finding stays open, the path counts as
// existing) and re-reads it next cycle, so the stall is a transient fetch
// failure, not an unclassified runtime error (hivecommons/hive#24560). HTTP
// status failures stay unclassified.
func advisoryLookupTimeout(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "advisory: issue state lookup failed", "advisory: path existence check failed":
	default:
		return false
	}
	err := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			err = a.Value.String()
			return false
		}
		return true
	})
	return isTimeoutText(err)
}

const prBatchGraphQLTransportDropKey = "pr batch graphql transport drop"

// prBatchGraphQLTransportDrop reports whether r is the GitHub client's open-PR
// GraphQL batch prefetch failing because the connection to GitHub dropped
// mid-response (unexpected EOF, EOF, connection reset) or the request timed
// out. The client already falls back to per-PR REST enrichment and batches
// again on its next pass, so the blip is a transient GitHub fetch, not an
// unclassified runtime error (hivecommons/hive#24652). HTTP status and
// GraphQL errors stay unclassified.
func prBatchGraphQLTransportDrop(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "github GraphQL PR batch failed; falling back to REST enrichment" {
		return false
	}
	err := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			err = strings.TrimSpace(a.Value.String())
			return false
		}
		return true
	})
	if isTimeoutText(err) {
		return true
	}
	for _, tail := range []string{"unexpected EOF", "EOF", "connection reset by peer"} {
		if err == tail || strings.HasSuffix(err, ": "+tail) {
			return true
		}
	}
	return false
}

// automergeMergeGuardSkip reports whether r is an automerge sweep lane
// (queued, self-authored, trusted-author or contributor) declining to refresh
// a PR's base while a merge to that destination is already in flight (reason
// base-refresh:merge-guard). The guard is self-limiting and the PR is retried
// next tick (hivecommons/hive#16520). Any other sweep skip stays reportable.
func automergeMergeGuardSkip(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "automerge sweep skipped PR",
		"self-authored automerge sweep skipped PR",
		"trusted-author automerge sweep skipped PR",
		"contributor-lane automerge sweep skipped PR":
	default:
		return false
	}
	reason, err := "", ""
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "reason":
			reason = a.Value.String()
		case "error":
			err = a.Value.String()
		}
		return true
	})
	return reason == "base-refresh:merge-guard" && strings.Contains(err, "destination merge already in progress")
}

// unresolvedConversationsSkip reports whether r is the contributor-lane
// automerge sweep skipping a PR because GitHub refused the native merge queue
// enqueue with "All comments must be resolved". Unresolved conversations are a
// normal not-ready state that clears when the author resolves them
// (hivecommons/hive#19407). Any other skip stays reportable.
func unresolvedConversationsSkip(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "contributor-lane automerge sweep skipped PR" {
		return false
	}
	reason, err := "", ""
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "reason":
			reason = a.Value.String()
		case "error":
			err = a.Value.String()
		}
		return true
	})
	return reason == "native-merge-queue-enqueue" && strings.Contains(err, "All comments must be resolved")
}

// failClosedStatus500 reports whether r is one of the callers that fail closed
// when GitHub answers the combined-status read with a 500: the merge-eligible
// lane gate, the trusted-author and contributor-lane automerge sweep skips and
// the stage-label check digest. The PR is retried next tick, so the transient
// 5xx is expected behaviour (hivecommons/hive#15785, #15786, #16778, #16779).
// A 500 elsewhere stays reportable.
func failClosedStatus500(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "merge-eligible lane gate could not evaluate PR; leaving it listed",
		"trusted-author automerge sweep skipped PR",
		"contributor-lane automerge sweep skipped PR",
		"stage labels: check digest failed":
	default:
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String() + " "
			match = strings.Contains(e, "/status") && strings.Contains(e, ": 500 ")
			return false
		}
		return true
	})
	return match
}

// laneGateDeadline reports whether r is the merge-eligible lane gate failing
// closed because its evidence read hit a context deadline. The PR stays listed
// and is re-evaluated next tick, so a slow GitHub read is not a hive defect
// (hivecommons/hive#21207). Other errors stay reportable.
func laneGateDeadline(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "merge-eligible lane gate could not evaluate PR; leaving it listed" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String()
			match = strings.Contains(e, "lane evidence unavailable") && strings.HasSuffix(e, ": context deadline exceeded")
			return false
		}
		return true
	})
	return match
}

// checkRunsTransportDrop reports whether r is the PR poller's "failed to fetch
// check runs" warning caused by the connection to GitHub dropping mid-response
// (unexpected EOF, connection reset). The poller leaves the PR's CI pending and
// re-reads the check runs on its next tick, so the transport blip is not a hive
// defect (hivecommons/hive#20818). HTTP status failures stay reportable.
func checkRunsTransportDrop(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "failed to fetch check runs" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String()
			match = strings.Contains(e, "/check-runs") &&
				(strings.HasSuffix(e, ": unexpected EOF") || strings.HasSuffix(e, ": EOF") || strings.HasSuffix(e, ": connection reset by peer"))
			return false
		}
		return true
	})
	return match
}

// sentinelListingTransportDrop reports whether r is a sentinel "PR skipped"
// record whose detail is the per-repo open-PR listing failing because the
// connection to GitHub dropped mid-response (unexpected EOF, connection
// reset). The sweep moves on to the next repository and lists this one again
// next pass, so the blip is a transient GitHub fetch, not an unclassified
// runtime error (hivecommons/hive#22125). Other skips stay reportable.
func sentinelListingTransportDrop(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "sentinel sweep: PR skipped" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "detail" {
			d := a.Value.String()
			match = strings.Contains(d, "listing open PRs for supersession sweep in ") &&
				strings.Contains(d, `"https://api.github.com/repos/`) &&
				(strings.HasSuffix(d, ": unexpected EOF") || strings.HasSuffix(d, ": EOF") || strings.HasSuffix(d, ": connection reset by peer"))
			return false
		}
		return true
	})
	return match
}

// issueActivityTransportDrop reports whether r is the dashboard's hourly
// issue-activity rollup skipping a repository because the connection to
// GitHub dropped (unexpected EOF, connection reset) or the listing timed out.
// The rollup keeps the previous snapshot and lists the repository again on its
// next refresh, so the blip is a transient GitHub fetch, not an unclassified
// runtime error (hivecommons/hive#26231). HTTP status failures stay
// unclassified.
func issueActivityTransportDrop(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "issue activity fetch skipped" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String()
			match = strings.Contains(e, `"https://api.github.com/repos/`) &&
				(isTimeoutText(e) || strings.HasSuffix(e, ": unexpected EOF") || strings.HasSuffix(e, ": EOF") || strings.HasSuffix(e, ": connection reset by peer"))
			return false
		}
		return true
	})
	return match
}

// openPRGuardTransportDrop reports whether r is the open-PR guard's "could not
// list open PRs" warning caused by the connection to GitHub failing (network
// unreachable, connection refused or reset, i/o timeout, DNS failure, context
// deadline; reason open-pr-listing-timeout). The guard already fails open and
// the next claim lists again, so the drop is a transient GitHub fetch, not a
// hive defect (hivecommons/hive#23523). Other failures (an HTTP status body)
// stay reportable under open_pr_guard_listing_failed. The shared substring
// list also names a suspended App installation: such a record must match here
// so the credential gate in feed (which this grouping exempts from
// ownedByClass, hivecommons/hive#28949) routes it to
// github_credentials_rejected before the transient observation below — do not
// prune it from the list without moving that check.
func openPRGuardTransportDrop(r slog.Record) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Message)), "open-pr guard: could not list open prs") {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "reason":
			if a.Value.String() == "open-pr-listing-timeout" {
				match = true
			}
		case "error":
			e := strings.ToLower(a.Value.String())
			for _, s := range selfReportUpstreamTransientSubstrings {
				if strings.HasPrefix(s, "hub answered") {
					continue
				}
				if strings.Contains(e, s) {
					match = true
					break
				}
			}
		}
		return true
	})
	return match
}

// quorumStreamRefused reports whether r is a meetings SSE reconnect warning
// (the all-meetings request stream in src/pkg/meetings/requests.go or a
// meeting's event stream in src/pkg/meetings/manager.go) for a Quorum that is
// down or restarting: the dial was refused, or the meetings client dropped the
// request because the supervisor had already marked that Quorum as ended
// (errQuorumGone in src/pkg/meetings/client.go, hivecommons/hive#27769). The
// quorumproc supervisor restarts it and logs its own "[meetings] quorum child
// stopped; restarting" WARN with the child's exit error, which stays
// reportable. The stream reconnects with backoff on its own, so filing the
// symptom as well only split the evidence (hivecommons/hive#21200). The WARN
// stays in local logs; other drop causes (an HTTP status, a stream cut
// mid-response) stay reportable.
func quorumStreamRefused(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "[meetings] request stream dropped; reconnecting", "[meetings] event stream dropped; reconnecting":
	default:
		return false
	}
	down := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		e := a.Value.String()
		down = strings.Contains(e, "connect: connection refused") || strings.HasSuffix(e, ": quorum stopped")
		return false
	})
	return down
}

// meetingJoinBlocked reports whether r is a join-request approval that Quorum
// answered with its "blocked" tool code: the platform refused the bot, for
// example a Discord channel missing View Channel. The operator has to fix it,
// the request stays pending with the reason on it for another approval, and a
// code change cannot grant the permission (hivecommons/hive#21438). The WARN
// stays in local logs; other join failures stay reportable. Keep the messages
// in sync with src/pkg/meetings/requests.go.
func meetingJoinBlocked(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "[meetings] approving a platform join request failed", "[meetings] auto-approving join request":
	default:
		return false
	}
	blocked := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "error" {
			return true
		}
		blocked = strings.HasPrefix(a.Value.String(), "quorum meeting.join: blocked: ")
		return false
	})
	return blocked
}

// reviewRetryServerError reports whether r is the review-request watcher's
// "review failed, will retry with backoff" warning caused by a GitHub 5xx on
// the review POST. The retry with backoff is the designed behaviour and the
// request is quarantined with an Error at the horizon, so a transient upstream
// 5xx on the write is not a hive defect (hivecommons/hive#16844). 4xx and
// non-5xx errors, and the quarantine Error, stay reportable.
func reviewRetryServerError(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "review-request watcher: review failed, will retry with backoff" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String() + " "
			match = (strings.Contains(e, "/reviews") || strings.Contains(e, "/pulls/")) &&
				(strings.Contains(e, ": 500 ") || fleetreport.IsGitHubUpstreamUnavailable(e))
			return false
		}
		return true
	})
	return match
}

// stageLabelGitHubDNSFailure classifies resolver SERVFAIL during the stage
// sweep's GitHub issue read. The next sweep retries; persistent DNS failures
// remain visible as GitHub connectivity observations and in the local log.
func stageLabelGitHubDNSFailure(r slog.Record, bound []slog.Attr) bool {
	switch strings.TrimSpace(r.Message) {
	case "stage labels: write failed", "issue stage labels: write failed":
	default:
		return false
	}
	return githubDNSServerMisbehaving(r, bound)
}

// The unpark sweep retries failed listings on its next pass. Resolver SERVFAIL
// and TLS handshake timeouts are transient GitHub fetches (#22042, #24833).
func unparkListingGitHubFailureKey(r slog.Record, bound []slog.Attr) string {
	if strings.TrimSpace(r.Message) != "unpark sweep: listing open issues failed, continuing with the next repository" {
		return ""
	}
	if githubDNSServerMisbehaving(r, bound) {
		return "unpark listing github dns"
	}
	if githubRepoGETErrorMatches(r, bound, func(e string) bool {
		return strings.HasSuffix(e, `": net/http: TLS handshake timeout`)
	}) {
		return "unpark listing github tls timeout"
	}
	return ""
}

// githubDNSServerMisbehaving reports whether the record's error attribute is a
// GitHub REST GET that failed because the resolver answered SERVFAIL for
// api.github.com ("server misbehaving"). Other DNS failures do not match.
func githubDNSServerMisbehaving(r slog.Record, bound []slog.Attr) bool {
	return githubRepoGETErrorMatches(r, bound, func(e string) bool {
		return strings.Contains(e, "lookup api.github.com on ") &&
			strings.HasSuffix(e, ": server misbehaving")
	})
}

func githubRepoGETErrorMatches(r slog.Record, bound []slog.Attr, matches func(string) bool) bool {
	check := func(a slog.Attr) bool {
		if a.Key != "error" {
			return false
		}
		e := a.Value.String()
		return strings.Contains(e, `Get "https://api.github.com/repos/`) && matches(e)
	}
	for _, a := range bound {
		if check(a) {
			return true
		}
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		match = check(a)
		return !match
	})
	return match
}

// stageLabelServerError reports whether r is a stage-label sweep's "write
// failed" warning (the PR sweep's "stage labels: write failed" or the issue
// sweep's "issue stage labels: write failed") caused by a GitHub 5xx on a
// label write (POST/PUT/DELETE .../issues/<n>/labels). The stage engine marks
// the effect uncertain and the next sweep re-reads the item and reconciles its
// stage labels, so a transient upstream 5xx is not a hive defect
// (hivecommons/hive#19889, hivecommons/hive#19887). 4xx, non-label and
// non-HTTP errors stay reportable.
func stageLabelServerError(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "stage labels: write failed", "issue stage labels: write failed":
	default:
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			e := a.Value.String() + " "
			match = strings.Contains(e, "/labels") &&
				(strings.Contains(e, ": 500 ") || fleetreport.IsGitHubUpstreamUnavailable(e))
			return false
		}
		return true
	})
	return match
}

// hubHeartbeatUnavailable reports whether r is a spoke heartbeat the hub
// answered with 502/503/504 (restarting or temporarily unreachable). The
// heartbeat retries on the next beat, so this is expected transient behaviour
// (hivecommons/hive#15789). 401/403 (bad HIVE_HUB_SECRET) stay reportable.
func hubHeartbeatUnavailable(r slog.Record) bool {
	if strings.TrimSpace(r.Message) != "hub heartbeat rejected" {
		return false
	}
	match := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "status" {
			switch a.Value.String() {
			case "502", "503", "504":
				match = true
			}
			return false
		}
		return true
	})
	return match
}

// hubHeartbeatCachedFallback is the outcome notice for a bounded collector
// timeout: sending stale stats, a minimal liveness beat, skipping a beat before
// identity is known, or dropping the fresh agent overlay is the liveness
// safeguard working as designed (#16507, #16516). Keep the WARN in local logs,
// but do not file a second defect for the fallback itself. The collector
// timeout and its slow-section breakdown, collector panics, and heartbeat send
// failures remain reportable.
func hubHeartbeatCachedFallback(r slog.Record) bool {
	switch strings.TrimSpace(r.Message) {
	case "hub heartbeat collect timed out — sending LAST-GOOD cached stats (marked stale) so the hub keeps this hive online; loop keeps ticking so liveness stays green",
		"hub heartbeat collect timed out with no cached payload — sending MINIMAL liveness beat (identity only, no stats) so the hub keeps this hive online; loop keeps ticking so liveness stays green",
		"hub heartbeat collect timed out and hive identity not yet known — skipping this beat; loop keeps ticking so liveness stays green",
		"hub heartbeat fresh stats collect timed out; sending stale cached stats without fresh agent overlay":
		return true
	}
	return false
}

// reviewCommentCapped reports whether r is the review-request watcher noting
// that the per-head review cap suppressed a duplicate comment while the
// verdict was still recorded. That is the cap working as designed, not a
// runtime defect (hivecommons/hive#15906); the WARN stays in local logs.
func reviewCommentCapped(r slog.Record) bool {
	return strings.TrimSpace(r.Message) == "review-request watcher: comment suppressed by per-head cap, verdict recorded"
}

// Classifier errors stay in local logs only: transport errors can expose the
// private endpoint in both the URL and the nested DNS/dial error.
func redactClassifierError(a slog.Attr) slog.Attr {
	if a.Key == "error" || a.Key == "classifier_error" {
		return slog.String(a.Key, "[withheld: see local logs]")
	}
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		attrs := append([]slog.Attr(nil), a.Value.Group()...)
		for i := range attrs {
			attrs[i] = redactClassifierError(attrs[i])
		}
		a.Value = slog.GroupValue(attrs...)
	}
	return a
}

// diagnostics renders bounded attributes for WARN+ records that passed the filters.
func diagnostics(r slog.Record, bound []slog.Attr) string {
	classifier := fleetreport.LogFedClass(r.Message) == fleetreport.ClassIOScanClassifierUnavail
	var b strings.Builder
	b.WriteString(r.Level.String())
	write := func(a slog.Attr) bool {
		if b.Len() >= maxDiagnosticsBytes {
			return false
		}
		if classifier {
			a = redactClassifierError(a)
		}
		b.WriteByte(' ')
		b.WriteString(a.Key)
		b.WriteByte('=')
		b.WriteString(a.Value.String())
		return true
	}
	for _, a := range bound {
		if !write(a) {
			break
		}
	}
	r.Attrs(write)
	out := b.String()
	if len(out) > maxDiagnosticsBytes {
		out = out[:maxDiagnosticsBytes]
	}
	return out
}
