package slogfeed

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

type observed struct {
	class, key, message, diagnostics string
}

func newFeed(t *testing.T) (*slog.Logger, *[]observed, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	var seen []observed
	h := NewWithObserver(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo}), func(class, key, message, diagnostics string) {
		seen = append(seen, observed{class, key, message, diagnostics})
	})
	return slog.New(h), &seen, &out
}

func TestHandlerForwardsAndObservesWarnPlus(t *testing.T) {
	logger, seen, out := newFeed(t)
	logger.Info("issue-request watcher started", "dir", "/var/run/x")
	logger.Warn("relay response write failed, will retry with backoff", "repo", "owner/repo", "error", "boom 42")
	logger.Error("kick failed: tmux send-keys exit 1")
	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Fatalf("wrapped handler saw %d records, want 3: %s", n, out.String())
	}
	if len(*seen) != 1 {
		t.Fatalf("observed = %+v, want exactly the WARN (the ERROR matches kick_failed_repeatedly keywords)", *seen)
	}
	got := (*seen)[0]
	if got.class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("class = %q", got.class)
	}
	if got.key != fleetreport.NormalizeMessage("relay response write failed, will retry with backoff") {
		t.Fatalf("key = %q", got.key)
	}
	if !strings.Contains(got.diagnostics, "WARN") || !strings.Contains(got.diagnostics, "repo=owner/repo") || !strings.Contains(got.diagnostics, "error=boom 42") {
		t.Fatalf("diagnostics = %q", got.diagnostics)
	}
}

func TestHandlerSkipsBenignAndExplicitClasses(t *testing.T) {
	logger, seen, _ := newFeed(t)
	logger.Warn("read tcp 10.0.0.1:443: i/o timeout")
	logger.Warn("relay fetch aborted: context canceled")
	logger.Warn("restart storm detected for agent quality")
	logger.Error("advisory post failed: 502")
	// The relay watcher's own retry line is covered by issue_request_stuck.
	logger.Warn("issue-request watcher: request failed, will retry with backoff")
	logger.Warn("")
	if len(*seen) != 0 {
		t.Fatalf("observed = %+v, want none", *seen)
	}
}

func TestAgentTokenRefreshWarningUsesExplicitCondition(t *testing.T) {
	logger, seen, out := newFeed(t)
	for range 5 {
		logger.Warn("agent token refresh failed", "agent", "quality", "error", "creating scoped token: POST /app/installations/123/access_tokens: 401 Bad credentials")
	}
	if len(*seen) != 0 {
		t.Fatalf("refresh warning duplicated the explicit condition: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 5 {
		t.Fatalf("wrapped handler saw %d records, want 5", n)
	}
}

func TestReviewFixerConfigWarningStaysLocal(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "review fixer config"
	const issue = `red PRs owned by agent "supervisor" cannot be repaired: its mode ADVISORY cannot push and no push-capable fixer is configured; set review.fixer_agent to an enabled agent in mode ISSUES_AND_PRS or above`
	for range 5 {
		logger.Warn(msg, "issue", issue)
	}
	if len(*seen) != 0 {
		t.Fatalf("configuration warnings produced fleet observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "review.fixer_agent"); n != 5 {
		t.Fatalf("local logs lost the configuration remedy: %s", out.String())
	}
	logger.Warn("review fixer config load failed", "error", "unexpected failure")
	logger.Error(msg, "error", "unexpected failure")
	if len(*seen) != 2 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated || (*seen)[1].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

func TestSignedCommitOwnershipSkipStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "signed-commit reconciler: skipped; the PR keeps an unsigned commit"
	for range 6 {
		logger.Warn(msg, "repo", "o/r", "pr", 1403, "reason", "commit is authored by another account")
	}
	if len(*seen) != 0 {
		t.Fatalf("expected ownership skips produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), msg); n != 6 || !strings.Contains(out.String(), "another account") {
		t.Fatalf("local logs lost the warning or its reason: %s", out.String())
	}
	logger.Warn("signed-commit reconciler: listing PR commits failed", "err", "unexpected failure")
	logger.Error(msg, "reason", "unexpected failure")
	if len(*seen) != 2 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated || (*seen)[1].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#24236: the scheduler logs one WARN per pass when the
// ioscan classifier per-pass call limit is spent and untrusted text is
// withheld for the rest of that pass. A busy hive runs several passes in ten
// minutes, so that one-per-pass line crossed the repeat threshold and filed
// unclassified_error_repeated for the configured cap. The WARN stays in
// local logs; an ERROR with the same text and classifier failures remain
// reportable.
func TestClassifierBudgetExhaustedWarningStaysInLogs(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "ioscan classifier per-pass call limit reached; untrusted text withheld for the rest of this pass"
	for range 5 {
		logger.Warn(msg, "limit", 8, "fail_mode", "open", "fix", "raise ioscan.classifier.endpoint_calls_per_eval (model endpoint) or ioscan.classifier.cli_budget_per_eval (CLI backend)")
	}
	if len(*seen) != 0 {
		t.Fatalf("per-pass call limit warnings produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), msg); n != 5 || !strings.Contains(out.String(), `"limit":8`) {
		t.Fatalf("local logs lost the warning or its context: %s", out.String())
	}
	logger.Error(msg, "limit", 8)
	logger.Warn("ioscan classifier failed closed; text withheld", "error", "connection refused")
	if len(*seen) != 2 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated || (*seen)[1].class != fleetreport.ClassIOScanClassifierUnavail {
		t.Fatalf("an ERROR and a classifier outage must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#24331: the pr-request watcher refuses a request whose
// file set another hive agent's open PR already edits, leaving the agent's
// branch on the remote. The refusal is the duplicate guard coordinating
// agents, and the outcome is already told to the blocking PR, the blocked
// issues and the agent's result file. A surge-mode hive had several
// requests land on one open PR inside ten minutes, so the WARN crossed the
// repeat threshold and filed unclassified_error_repeated. It stays in local
// logs; other pr-request watcher failures remain reportable.
func TestPRRequestOverlappingFilesRefusalStaysInLogs(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "pr-request watcher: no PR opened - another hive agent's open PR edits an overlapping set of files; the branch stays on the remote"
	for i := range 5 {
		logger.Warn(msg, "repo", "o/r", "head", fmt.Sprintf("ci-gate%d/verify-action-suite", i), "agent", "ci-maintainer", "blocking_pr", 1443, "issues", []int{})
	}
	if len(*seen) != 0 {
		t.Fatalf("overlapping-files refusals produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), msg); n != 5 || !strings.Contains(out.String(), `"blocking_pr":1443`) {
		t.Fatalf("local logs lost the warning or its context: %s", out.String())
	}
	logger.Warn("pr-request watcher: PR opened but failed to apply hold label (hold-gated level)", "repo", "o/r", "number", 1450, "error", "boom")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("a real watcher failure must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#18230: the proxy warns once per distinct (agent, method,
// path) it refuses, so one agent probing several forbidden endpoints crossed
// the repeat threshold. The refusals stay in local logs; proxy transport
// failures remain reportable.
func TestProxyRequestBlockedStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "proxy request blocked"
	for i := range 6 {
		logger.Warn(msg, "agent", "quality", "method", "PUT", "path", fmt.Sprintf("/repos/o/r/pulls/%d/update-branch", 700+i))
	}
	if len(*seen) != 0 {
		t.Fatalf("proxy policy refusals produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), msg); n != 6 || !strings.Contains(out.String(), "/repos/o/r/pulls/705/update-branch") {
		t.Fatalf("local logs lost the warning or its path: %s", out.String())
	}
	logger.Warn("proxy client TLS handshake failed", "agent", "quality", "error", "unexpected failure")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassProxyTLSHandshakeFailed {
		t.Fatalf("proxy transport failures must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#18763: the MITM proxy's upstream dial to api.github.com
// failed with EOF (9 in 10m) and, matching no class, filed as
// unclassified_error_repeated. Both MITM dial sites file under the existing
// proxy_connect_dial_failed network-path class instead: still reported and
// still in local logs, but routed to the operator's network remedy.
func TestProxyUpstreamDialFailedFilesAsConnectDialClass(t *testing.T) {
	logger, seen, out := newFeed(t)
	logger.Error("proxy upstream dial failed", "host", "api.github.com:443", "error", "EOF")
	logger.Error("transparent proxy upstream dial failed", "host", "api.github.com", "error", "read tcp 10.0.0.1:4242->140.82.112.6:443: read: connection reset by peer")
	if len(*seen) != 2 {
		t.Fatalf("observations = %+v, want both dial failures", *seen)
	}
	for _, o := range *seen {
		if o.class != fleetreport.ClassProxyUpstreamDegraded {
			t.Fatalf("class = %q for %q, want %q", o.class, o.message, fleetreport.ClassProxyUpstreamDegraded)
		}
	}
	if !strings.Contains((*seen)[0].diagnostics, "error=EOF") || !strings.Contains((*seen)[0].diagnostics, "host=api.github.com:443") {
		t.Fatalf("diagnostics lost the host or error: %q", (*seen)[0].diagnostics)
	}
	if n := strings.Count(out.String(), "upstream dial failed"); n != 2 {
		t.Fatalf("local logs lost a dial failure: %s", out.String())
	}
}

// hivecommons/hive#18239: the eval cycle warns every cycle while an agent is
// held for provider quota, so a long hold crossed the repeat threshold
// (21 in 10m). The notices stay in local logs; other failures stay reportable.
func TestProviderKickWithholdStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "provider quota exhausted: withholding agent kicks"
	for range 21 {
		logger.Warn(msg, "withheld", []string{"reviewer-2"}, "probe", []string{}, "probe_interval", "30m0s")
	}
	for range 6 {
		logger.Warn("provider spending limit: withholding agent kicks", "withheld", []string{"worker"}, "rebuffs", 3)
	}
	if len(*seen) != 0 {
		t.Fatalf("kick withhold notices produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), msg); n != 21 || !strings.Contains(out.String(), "reviewer-2") {
		t.Fatalf("local logs lost the warning or its agent: %s", out.String())
	}
	// Failures around the gate are not the complete notice, so the generic
	// feed still reports them.
	logger.Warn(msg+": status snapshot failed", "error", "unexpected failure")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("gate failures must remain reportable: %+v", *seen)
	}
	// Probe kick delivery failures are owned by kick_failed_repeatedly, so the
	// generic feed skips them; they must not be swallowed as benign.
	const probeFail = "provider quota probe kick failed"
	if fleetreport.IsBenignMessage(probeFail) || !fleetreport.MatchesExplicitClass(probeFail) {
		t.Fatalf("probe kick failures must stay on the kick_failed_repeatedly path")
	}
}

func TestClaudeCredentialRebridgeStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn(claudeCredentialRebridgedMessage, "agent", "reviewer", "trigger", "watchdog", "kept", "shared")
	}
	if len(*seen) != 0 {
		t.Fatalf("completed re-bridges produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "re-bridged"); n != 6 {
		t.Fatalf("local logs lost the re-bridge warning: got %d, want 6: %s", n, out.String())
	}
	logger.Warn("claude credential bridge: repair failed", "agent", "reviewer", "error", "restore credential symlink: file exists")
	logger.Error(claudeCredentialRebridgedMessage, "agent", "reviewer")
	if len(*seen) != 2 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated || (*seen)[1].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("failed repairs must remain reportable: %+v", *seen)
	}
}

func TestClaudeFirstRunSeedUnreadableStaysInLogsWithoutFleetReport(t *testing.T) {
	const path = "/data/home/agents/strategist/.claude.json"
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn(claudeFirstRunSeedSkippedMessage, "agent", "strategist", "path", path, "reason", "read: open "+path+": permission denied")
	}
	if len(*seen) != 0 {
		t.Fatalf("unreadable agent-owned file produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "first-run seed skipped"); n != 6 {
		t.Fatalf("local logs lost the seed warning: got %d, want 6: %s", n, out.String())
	}
	logger.Warn(claudeFirstRunSeedSkippedMessage, "agent", "strategist", "path", path, "reason", "not parseable as a JSON object: unexpected end of JSON input")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other seed skip reasons must remain reportable: %+v", *seen)
	}
}

func TestSelfUpgradeBoundedRetryStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn(selfUpgradeRetryMessage, "target", "69abb14", "current", "42ac801", "attempt", 2, "max_attempts", 5, "last_error", "")
		logger.Warn(selfUpgradeRetryDeferredMessage, "target", "69abb14", "current", "42ac801", "attempts", 1, "retry_in", "30s", "last_error", "")
	}
	if len(*seen) != 0 {
		t.Fatalf("bounded self-upgrade retries produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "self-upgrade retr"); n != 12 {
		t.Fatalf("local logs lost the retry warnings: got %d, want 12: %s", n, out.String())
	}
	// Exhausting the budget is the defect and must stay reportable.
	logger.Error("self-upgrade FAILED: giving up after repeated attempts (image never changed)", "target", "69abb14")
	logger.Error(selfUpgradeRetryMessage, "target", "69abb14")
	if len(*seen) != 2 {
		t.Fatalf("self-upgrade give-up and ERROR-level retries must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#26494: the trust-prompt watcher WARNs every time it finds
// a Claude Code permission dialog on a pane that is meant to run with
// --dangerously-skip-permissions (five in 10m on a production spoke), and the
// operator-launch variant WARNs while deliberately leaving the dialog alone.
// Both belong to the claude_permission_dialog class — a launch-posture
// failure worth a named report — not to unclassified_error_repeated.
func TestClaudePermissionDialogWarnFeedsOwnClass(t *testing.T) {
	logger, seen, out := newFeed(t)
	logger.Warn("Claude Code permission dialog on screen; the agent is meant to run with --dangerously-skip-permissions — answering option 1",
		"agent", "telemetry", "dialog", "Do you want to proceed?", "option", "1")
	logger.Warn("Claude Code permission dialog on screen; launch_cmd does not declare --dangerously-skip-permissions, leaving it for the operator",
		"agent", "telemetry", "dialog", "Do you want to proceed?")
	if len(*seen) != 2 {
		t.Fatalf("observations = %+v, want both dialog warnings", *seen)
	}
	for _, o := range *seen {
		if o.class != fleetreport.ClassClaudePermissionDialog {
			t.Fatalf("class = %q for %q, want %q", o.class, o.message, fleetreport.ClassClaudePermissionDialog)
		}
	}
	if !strings.Contains((*seen)[0].diagnostics, "agent=telemetry") || !strings.Contains((*seen)[0].diagnostics, "dialog=Do you want to proceed?") {
		t.Fatalf("diagnostics lost the agent or dialog: %q", (*seen)[0].diagnostics)
	}
	if n := strings.Count(out.String(), "permission dialog on screen"); n != 2 {
		t.Fatalf("local logs lost a dialog warning: %s", out.String())
	}
}

// #21807: the self-report publisher's own delivery failure is not a hive
// defect. A transient transport error (the upstream is briefly unreachable;
// the publisher retries it with backoff) stays in local logs, and a
// fingerprint-distinct batch of them must not become one repeated defect. A
// non-transient answer is reported under its own class, never as
// unclassified_error_repeated.
func TestSelfReportUpstreamWriteFailureFeedClass(t *testing.T) {
	cases := []struct {
		name  string
		err   string
		class string
	}{
		{"connection refused", `Post "http://host.containers.internal:3021/api/selfreport/ingest": dial tcp 192.168.127.254:3021: connect: connection refused`, ""},
		{"deadline", `Post "http://hub/api/selfreport/ingest": context deadline exceeded`, ""},
		{"dns", `Post "http://hub/api/selfreport/ingest": dial tcp: lookup hub.example: no such host`, ""},
		{"unexpected eof", `Post "http://hub/api/selfreport/ingest": unexpected EOF`, ""},
		{"hub restarting 502", `hub answered 502: {"ok":false,"error":"hive unavailable","detail":"This hive is restarting or its API is temporarily unreachable. The request was NOT applied - retry shortly."}`, ""},
		{"hub 503", "hub answered 503: service unavailable", ""},
		{"hub 504", "hub answered 504: gateway timeout", ""},
		{"hub internal error", "hub answered 500: internal error", fleetreport.ClassSelfReportWriteFailed},
		{"hub rejected credential", "hub answered 401: invalid bearer", fleetreport.ClassSelfReportWriteFailed},
		{"hub forbidden", "hub answered 403: forbidden", fleetreport.ClassSelfReportWriteFailed},
		{"undecodable body", "invalid character '<' looking for beginning of value", fleetreport.ClassSelfReportWriteFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			// Six fingerprint-distinct reports failing in one cycle: the
			// condition key is the message alone, so this was the shape that
			// crossed the repeat threshold (#21807).
			for _, fp := range []string{"fp-1", "fp-2", "fp-3", "fp-4", "fp-5", "fp-6"} {
				logger.Warn(selfReportWriteFailedMessage, "fingerprint", fp, "class", "github_app_token_mint_failed", "error", tc.err)
			}
			if n := strings.Count(out.String(), "\n"); n != 6 {
				t.Fatalf("wrapped handler saw %d records, want 6", n)
			}
			if tc.class == "" {
				if len(*seen) != 0 {
					t.Fatalf("transient delivery failures produced observations: %+v", *seen)
				}
				return
			}
			// Every record is observed; they all carry the one class and the
			// one message key, so the tracker counts them as a single
			// condition instead of merging unrelated report fingerprints.
			if len(*seen) != 6 {
				t.Fatalf("observations = %d, want one per record (6)", len(*seen))
			}
			for _, o := range *seen {
				if o.class != tc.class {
					t.Fatalf("class = %q, want %q (never unclassified_error_repeated)", o.class, tc.class)
				}
				if o.key != fleetreport.NormalizeMessage(selfReportWriteFailedMessage) {
					t.Fatalf("key = %q, want the message key", o.key)
				}
			}
		})
	}
}

// #27489: several conditions clearing at once on a hive whose App installation
// is suspended each log one terminal WARN. That is the installation owner's to
// lift and stays in local logs; any other refusal keeps its class.
func TestSelfReportClearedCommentSuspendedInstallation(t *testing.T) {
	const msg = "fleet report: cleared comment failed; giving up"
	cases := []struct {
		name  string
		err   string
		class string
	}{
		{"suspended installation", `reading fleet report issue: Get "https://api.github.com/repos/hivecommons/hive/issues/1": getting app token: creating installation token: POST https://api.github.com/app/installations/1/access_tokens: 403 This installation has been suspended []`, ""},
		{"no write access", "POST https://api.github.com/repos/hivecommons/hive/issues/1/comments: 403 Resource not accessible by integration []", fleetreport.ClassSelfReportClearedFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for _, fp := range []string{"fp-1", "fp-2", "fp-3", "fp-4", "fp-5", "fp-6"} {
				logger.Warn(msg, "fingerprint", fp, "issue", 1, "attempts", 1, "error", errors.New(tc.err))
			}
			if n := strings.Count(out.String(), "\n"); n != 6 {
				t.Fatalf("wrapped handler saw %d records, want 6", n)
			}
			if tc.class == "" {
				if len(*seen) != 0 {
					t.Fatalf("suspended installation produced observations: %+v", *seen)
				}
				return
			}
			if len(*seen) != 6 {
				t.Fatalf("observations = %d, want 6", len(*seen))
			}
			for _, o := range *seen {
				if o.class != tc.class {
					t.Fatalf("class = %q, want %q", o.class, tc.class)
				}
			}
		})
	}
}

func TestUnauthorizedLoginRejectedStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "device-flow login rejected: user not authorized for this hive"
	for range 6 {
		logger.Warn(msg, "username", "mallory")
	}
	if len(*seen) != 0 {
		t.Fatalf("unauthorized logins produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "not authorized"); n != 6 {
		t.Fatalf("local logs lost the rejection: got %d, want 6: %s", n, out.String())
	}
	logger.Error(msg, "username", "mallory")
	if len(*seen) != 1 {
		t.Fatalf("error-level records must remain reportable: %+v", *seen)
	}
}

// An agent asking the task MCP for a repo or task outside its lease is refused
// by design and answered with outside_lease_scope; the WARN is not a fleet
// defect (hivecommons/hive#20816).
func TestTaskMCPLeaseScopeRefusalStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn(taskMCPLeaseScopeRefusalMessage, "lease_id", "TjFKP_tNfsDG_Cb5IBYNEA", "tool", "ci_health", "repo", "o/other")
	}
	if len(*seen) != 0 {
		t.Fatalf("lease scope refusals produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "lease scope refusal"); n != 6 {
		t.Fatalf("local logs lost the refusal: got %d, want 6: %s", n, out.String())
	}
	logger.Error(taskMCPLeaseScopeRefusalMessage, "tool", "ci_health")
	if len(*seen) != 1 {
		t.Fatalf("error-level records must remain reportable: %+v", *seen)
	}
}

// A hive with no per-agent UID attribution (no uid-map.json, or one shared
// UID) blocks every agent write the same way until the operator changes the
// deployment; that is not a fleet defect (hivecommons/hive#20496). A
// per-request attribution miss stays reportable.
func TestUnidentifiedWriterDeploymentShapeStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = unidentifiedWriterMessagePrefix + ": defaulting to ADVISORY and blocking a write"
	for range 6 {
		logger.Warn(msg, "method", "POST", "path", "/repos/o/r/commits/b7009e81", "reason", "no_uid_map", "peer_uid", -1)
		logger.Warn(msg, "method", "POST", "path", "/repos/o/r/issues", "reason", "shared_uid_mode", "peer_uid", -1)
	}
	if len(*seen) != 0 {
		t.Fatalf("deployment-shape unidentified writes produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "agent could not be identified"); n != 12 {
		t.Fatalf("local logs lost the warnings: got %d, want 12: %s", n, out.String())
	}
	for _, reason := range []string{"no_peer_port", "port_not_in_socket_table", "uid_not_in_map"} {
		logger.Warn(msg, "method", "POST", "path", "/repos/o/r/issues", "reason", reason, "peer_uid", 1001)
	}
	if len(*seen) != 3 {
		t.Fatalf("per-request attribution misses must remain reportable: %+v", *seen)
	}
	for _, o := range *seen {
		if o.class != fleetreport.ClassProxyWriterUnidentified {
			t.Fatalf("class = %q, want %q", o.class, fleetreport.ClassProxyWriterUnidentified)
		}
	}
}

func TestCanceledStageDigestStaysLocal(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "stage labels: check digest failed"
	for range 6 {
		logger.Warn(msg, "repo", "utah", "pr", 1194, "error", context.Canceled)
	}
	logger.Warn(msg, "error", errors.New("GET checks: context canceled"))
	if len(*seen) != 0 {
		t.Fatalf("canceled reads produced fleet observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 7 {
		t.Fatalf("local log records = %d, want 7", n)
	}
	logger.Warn(msg, "error", errors.New("context deadline exceeded"))
	logger.Warn(msg, "error", errors.New("permission denied"))
	logger.Warn("another failure", "error", context.Canceled)
	if len(*seen) != 2 {
		t.Fatalf("unexpected errors must remain reportable: %+v", *seen)
	}
}

func TestCanceledAdoptionReadStaysInLog(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "stage labels: could not read maintainer_can_modify; keeping in-place adoption this sweep"
	for range 8 {
		logger.Warn(msg, "repo", "server", "pr", 649, "error", &url.Error{Op: "GET", URL: "https://api.github.com", Err: context.Canceled})
	}
	logger.Warn(msg, "error", "context canceled")
	if len(*seen) != 0 || strings.Count(out.String(), "\n") != 9 {
		t.Fatalf("canceled reads: observations=%+v, log=%s", *seen, out.String())
	}
	logger.Warn(msg, "error", errors.New("permission denied"))
	logger.Warn(msg, "error", context.DeadlineExceeded)
	logger.Warn("another operation failed", "error", context.Canceled)
	if len(*seen) != 2 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

func TestStructuredCancellationDoesNotCreateFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "stage labels reconcile failed"
	for range 10 {
		logger.Warn(msg, "error", context.Canceled, "items", 6, "writes", 0)
	}
	logger.With("error", context.Canceled).Warn(msg)
	logger.Warn("stage labels: check digest failed", "error", fmt.Errorf("GET checks: %w", context.Canceled))
	logger.Warn("stage labels: check digest failed", "error", "GET checks: context canceled")
	logger.With("error", fmt.Errorf("listing PRs: %w", context.Canceled)).Warn(msg, "error", context.Canceled)
	logger.Warn(msg, "error", &url.Error{Op: "GET", URL: "https://api.github.com", Err: context.Canceled})
	if len(*seen) != 0 || strings.Count(out.String(), "\n") != 15 {
		t.Fatalf("observed=%+v logs=%s", *seen, out.String())
	}
	logger.Warn(msg, "error", context.DeadlineExceeded)
	logger.Warn(msg, "error", "permission denied")
	logger.With("error", context.Canceled).Warn(msg, "error", "permission denied")
	logger.With("error", fmt.Errorf("listing PRs: %w", context.Canceled)).Warn(msg, "error", "permission denied")
	logger.Warn(msg, "error", "context canceled: permission denied")
	logger.Warn(msg, "error", fmt.Errorf("request: %w", context.DeadlineExceeded))
	if len(*seen) != 6 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

// #16510: polling an exhausted rebase episode must keep warning locally
// without turning the intentional handoff into a repeated runtime defect.
func TestRebaseAttemptsExhaustedLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "rebase attempts exhausted; leaving the conflict to a person"
	for i := 0; i < 10; i++ {
		logger.Warn(msg, "repo", "projectbluefin/fsdk-containers", "number", 491,
			"head", "c0ad5df0927de888c373ccf9b5caead751ef9a6f", "attempts", 2,
			"max", 2, "timed_out", 2, "mergeable_state", "dirty")
	}
	if len(*seen) != 0 {
		t.Fatalf("expected rebase handoff produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	if !strings.Contains(out.String(), msg) || !strings.Contains(out.String(), `"timed_out":2`) {
		t.Fatal("local logs lost the warning or its diagnostics")
	}
	logger.Warn("rebase failed", "error", "unexpected failure")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("rebase failure must remain reportable: %+v", *seen)
	}
}

// #16795: a routine prose-only recovery notice must remain visible locally
// without feeding the generic repeated-error tracker, even across many kicks.
func TestActionNudgeLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "inference agent answered kick with prose only, sending action nudge"
	for i := 1; i <= 10; i++ {
		logger.Warn(msg, "name", "reviewer", "minutes_since_kick", 7,
			"total_action_nudges", i)
	}
	if len(*seen) != 0 {
		t.Fatalf("routine action nudges produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	if !strings.Contains(out.String(), msg) || !strings.Contains(out.String(), `"total_action_nudges":10`) {
		t.Fatal("local logs lost the warning or its diagnostics")
	}
	logger.Error("inference action nudge delivery failed", "error", "unexpected failure")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("action nudge failure must remain reportable: %+v", *seen)
	}
}

func TestHandlerWithAttrsCarriesBoundAttrsIntoDiagnostics(t *testing.T) {
	logger, seen, _ := newFeed(t)
	logger.With("agent", "quality").WithGroup("req").Warn("ledger write failed", "path", "/data/x.json")
	if len(*seen) != 1 {
		t.Fatalf("observed = %+v", *seen)
	}
	d := (*seen)[0].diagnostics
	if !strings.Contains(d, "agent=quality") || !strings.Contains(d, "path=/data/x.json") {
		t.Fatalf("diagnostics = %q", d)
	}
}

// TestDiagnosticsKeepsBothPaneTimeoutExcerpts regression-tests
// hivecommons/hive#14586 and #15311: the "pane content at timeout" WARN
// (src/crux/agent/manager.go) logs head_500 before tail_500, each up to 500
// runes. At the old 512-byte cap, head_500 alone (worse with multi-byte
// box-drawing characters) filled the budget and diagnostics() dropped
// tail_500 — the pane's current state and the only field useful for
// diagnosing a stuck CLI — before it was ever written.
func TestDiagnosticsKeepsBothPaneTimeoutExcerpts(t *testing.T) {
	logger, seen, _ := newFeed(t)
	head := strings.Repeat("❯", 500) // worst case: 500 runes, 3 bytes each
	tail := strings.Repeat("z", 480) + "TAIL-MARKER-PRESENT"
	logger.Warn("pane content at timeout",
		"agent", "quality",
		"len", 28517,
		"has_goose_ready", false,
		"has_enter", false,
		"has_arrow", true,
		"has_question_form", false,
		"has_bob_placeholder", false,
		"has_codex_ready", false,
		"head_500", head,
		"tail_500", tail,
	)
	if len(*seen) != 1 {
		t.Fatalf("observed = %+v, want exactly one", *seen)
	}
	got := (*seen)[0]
	if got.class != fleetreport.ClassAgentPaneTimeout {
		t.Fatalf("class = %q, want %q", got.class, fleetreport.ClassAgentPaneTimeout)
	}
	d := got.diagnostics
	if !strings.Contains(d, "has_codex_ready=false") {
		t.Fatalf("diagnostics dropped a flag before head_500: %q", d)
	}
	if !strings.Contains(d, "head_500=") {
		t.Fatalf("diagnostics missing head_500 entirely: %q", d)
	}
	if !strings.Contains(d, "TAIL-MARKER-PRESENT") {
		t.Fatalf("diagnostics dropped tail_500 (the pane's current state): %q", d)
	}
}

func TestKeyBoundsAndNormalises(t *testing.T) {
	a := Key("request failed for owner/repo-1 after 3 attempts (id 0123456789abcdef)")
	b := Key("request failed for owner/other-9 after 17 attempts (id fedcba9876543210)")
	if a == "" || a != b {
		t.Fatalf("keys differ: %q vs %q", a, b)
	}
	long := Key(strings.Repeat("x", 10*maxKeyBytes))
	if len(long) != maxKeyBytes {
		t.Fatalf("key not bounded: %d", len(long))
	}
	if Key("   ") != "" {
		t.Fatal("blank message produced a key")
	}
}

func TestFeedIntoTrackerQualifiesAtThresholdAndIdleClears(t *testing.T) {
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	tr := fleetreport.NewRuntimeTracker(clock)
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	for i := 0; i < 4; i++ {
		logger.Warn("relay response write failed, will retry with backoff", "attempt", i)
		now = now.Add(time.Minute)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("4 repeats produced evidence: %+v", ev)
	}
	logger.Warn("relay response write failed, will retry with backoff", "attempt", 99)
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated || ev[0].Count != 5 {
		t.Fatalf("evidence = %+v", ev)
	}
	// Silence for 2× the window clears the condition and records it so the
	// publisher posts exactly one "cleared" comment.
	now = now.Add(21 * time.Minute)
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("idle condition still reported: %+v", ev)
	}
	cleared := tr.TakeCleared()
	if len(cleared) != 1 || cleared[0].Class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("TakeCleared = %+v", cleared)
	}
}

func TestPaneTimeoutWarnsClassifyAsAgentPaneTimeout(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	for i := 0; i < 5; i++ {
		logger.Warn("prompt timeout — dumping pane", "attempt", i)
		logger.Warn("pane content at timeout", "attempt", i)
		logger.Warn("startup kick dropped: CLI never reached input prompt", "attempt", i)
		now = now.Add(time.Minute)
	}
	// Evidence is keyed per message, so each of the three WARN texts yields
	// its own entry; all of them must land under the pane-timeout class.
	ev := tr.Evidence()
	if len(ev) != 3 {
		t.Fatalf("evidence = %+v", ev)
	}
	for _, e := range ev {
		if e.Class != fleetreport.ClassAgentPaneTimeout {
			t.Fatalf("evidence class = %q, want %q: %+v", e.Class, fleetreport.ClassAgentPaneTimeout, e)
		}
	}
}

func TestHandlerEnabledDefersToWrapped(t *testing.T) {
	var out bytes.Buffer
	h := New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if h.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("INFO enabled on a WARN-level wrapped handler")
	}
	if !h.Enabled(context.Background(), slog.LevelError) {
		t.Fatal("ERROR not enabled")
	}
}

func TestReviewPendingExpiryLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 10, 23, 17, 39, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	// Five unrelated first expiries in one cycle meet the generic feed's
	// threshold, even when the governor warns only once per PR (#13850).
	for i := 0; i < 5; i++ {
		logger.Warn("review pending expired", "repo", "owner/repo", "pr", 90+i,
			"perspective", "docs-currency", "agent", "reviewer", "age", "49m30s", "expiries", 1)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("bounded review retries produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 5 {
		t.Fatalf("wrapped handler saw %d expiry records, want 5: %s", n, out.String())
	}
	if !strings.Contains(out.String(), `"msg":"review pending expired"`) || !strings.Contains(out.String(), `"expiries":1`) {
		t.Fatalf("expiry log lost its message or diagnostics: %s", out.String())
	}
	// Exhausting the retry budget is still actionable, and must still cross
	// the report threshold instead of being swallowed by the retry filter.
	const exhausted = "review dispatch exhausted; holding PR for a human"
	for i := 0; i < 5; i++ {
		logger.Warn(exhausted, "repo", "owner/repo", "pr", 90+i)
	}
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated || ev[0].Message != exhausted || ev[0].Count != 5 {
		t.Fatalf("exhausted reviews should still produce fleet evidence: %+v", ev)
	}
}

func TestPolicySeedDivergenceLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 10, 24, 17, 9, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "policies: seeded policy differs from the embedded default with no seed record; leaving it in place — resave it from the dashboard to take a new edit, or delete it to pick up the embedded default"
	// A hive whose /data/policies predates the seed-manifest tracking
	// (#9428) has every embedded template diverge on its first reconcile:
	// up to one WARN per template within a single boot, all carrying this
	// same constant message text (#14005).
	names := []string{"supervisor-nogithub.md", "scanner.md", "guide.md", "quality.md", "reviewer-queue.md"}
	for _, name := range names {
		logger.Warn(msg, "name", name, "path", "/data/policies/"+name)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("burst across unrelated policy templates produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != len(names) {
		t.Fatalf("wrapped handler saw %d records, want %d: %s", n, len(names), out.String())
	}
	if !strings.Contains(out.String(), `"name":"supervisor-nogithub.md"`) || !strings.Contains(out.String(), `"path":"/data/policies/quality.md"`) {
		t.Fatalf("seed-divergence log lost its diagnostics: %s", out.String())
	}
}

func TestCopilotModelFallbackLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 10, 24, 17, 37, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "copilot CLI substituted the configured model"
	// Each copilot agent warns once per substitution tuple (#13659), so a
	// hive whose agents all share a model the account cannot use emits one
	// WARN per agent in the same boot, all with this constant text (#14020).
	agents := []string{"guide", "scanner", "quality", "reviewer", "supervisor", "outreach"}
	for _, name := range agents {
		logger.Warn(msg, "agent", name, "requested_model", "claude-sonnet-4.6", "running_model", "auto")
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("burst across copilot agents produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != len(agents) {
		t.Fatalf("wrapped handler saw %d records, want %d: %s", n, len(agents), out.String())
	}
	if !strings.Contains(out.String(), `"agent":"guide"`) || !strings.Contains(out.String(), `"running_model":"auto"`) {
		t.Fatalf("model-substitution log lost its diagnostics: %s", out.String())
	}
}

func TestRequiredChecksOverrideMismatchLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 10, 26, 6, 22, 45, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "automerge required_checks override does not match repo protection"
	// Reproduce the reported five warnings in ten minutes. The notice must
	// stay visible to operators without qualifying as a runtime defect.
	for i := 0; i < 5; i++ {
		logger.Warn(msg, "repo", "kubestellar/console-kb", "declared", "[build-gate]",
			"actual", "[]", "using", "actual", "mismatch", "[build-gate]")
		now = now.Add(time.Minute)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("configuration drift produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 5 {
		t.Fatalf("wrapped handler saw %d records, want 5: %s", n, out.String())
	}
	if !strings.Contains(out.String(), `"msg":"`+msg+`"`) || !strings.Contains(out.String(), `"using":"actual"`) || !strings.Contains(out.String(), `"mismatch":"[build-gate]"`) {
		t.Fatalf("configuration warning lost its diagnostics: %s", out.String())
	}
	const failure = "automerge failed to read repo protection"
	for i := 0; i < 5; i++ {
		logger.Warn(failure)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated || ev[0].Message != failure || ev[0].Count != 5 {
		t.Fatalf("protection lookup failure should still produce fleet evidence: %+v", ev)
	}
}

func TestMissingAlertsPermissionReportsOperatorCondition(t *testing.T) {
	now := time.Date(2026, 11, 12, 15, 40, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "scoped token mint with vulnerability_alerts:read failed; retrying without it — the sec-check Dependabot alerts call will 403 until the App grants Dependabot alerts read-only and the installation re-accepts it; see docs/github-app-setup.md"
	for range 5 {
		logger.Warn(msg, "tier", "sec-check", "error", "permissions requested are not granted")
		now = now.Add(time.Minute)
	}
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassGitHubAppAlertsPermission || ev[0].Count != 5 {
		t.Fatalf("missing permission evidence = %+v", ev)
	}
	now = now.Add(21 * time.Minute)
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("quiet condition did not clear: %+v", ev)
	}
}

func TestFeedLogFedPath(t *testing.T) {
	tests := []struct {
		name      string
		level     slog.Level
		message   string
		wantClass string
		wantKey   string
	}{
		{
			name:    "benign message is dropped",
			level:   slog.LevelWarn,
			message: "github REST 404 cached; suppressing repeated fetches",
		},
		{
			name:    "message matching no class is dropped by the log-fed path",
			level:   slog.LevelWarn,
			message: "advisory post failed: 502",
		},
		{
			name:      "log-fed keyword observes under its class",
			level:     slog.LevelWarn,
			message:   "tmux has-session failed for session 42",
			wantClass: fleetreport.ClassTmuxSessionCheckFailed,
			wantKey:   fleetreport.NormalizeMessage("tmux has-session failed for session 42"),
		},
		{
			name:      "open-PR guard listing failure observes under its class",
			level:     slog.LevelWarn,
			message:   "open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone",
			wantClass: fleetreport.ClassOpenPRGuardListingFailed,
			wantKey:   fleetreport.NormalizeMessage("open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone"),
		},
		{
			name:      "feedback issue refresh failure observes under its class",
			level:     slog.LevelWarn,
			message:   "feedback: issue refresh failed",
			wantClass: fleetreport.ClassFeedbackIssueRefreshFailed,
			wantKey:   fleetreport.NormalizeMessage("feedback: issue refresh failed"),
		},
		{
			name:      "surrounding whitespace is trimmed before matching",
			level:     slog.LevelError,
			message:   "  tmux has-session failed  ",
			wantClass: fleetreport.ClassTmuxSessionCheckFailed,
			wantKey:   fleetreport.NormalizeMessage("tmux has-session failed"),
		},
		{
			name:      "very long log-fed message key is truncated",
			level:     slog.LevelWarn,
			message:   "tmux has-session failed " + strings.Repeat("because the socket is gone ", 10*maxKeyBytes),
			wantClass: fleetreport.ClassTmuxSessionCheckFailed,
			wantKey:   fleetreport.NormalizeMessage("tmux has-session failed " + strings.Repeat("because the socket is gone ", 10*maxKeyBytes))[:maxKeyBytes],
		},
		{
			name:      "unmatched message still observes as unclassified",
			level:     slog.LevelWarn,
			message:   "relay response write failed, will retry with backoff",
			wantClass: fleetreport.ClassUnclassifiedRepeated,
			wantKey:   fleetreport.NormalizeMessage("relay response write failed, will retry with backoff"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, _ := newFeed(t)
			logger.Log(context.Background(), tc.level, tc.message)
			if tc.wantClass == "" {
				if len(*seen) != 0 {
					t.Fatalf("observed = %+v, want none", *seen)
				}
				return
			}
			if len(*seen) != 1 {
				t.Fatalf("observed = %+v, want exactly one", *seen)
			}
			got := (*seen)[0]
			if got.class != tc.wantClass {
				t.Fatalf("class = %q, want %q", got.class, tc.wantClass)
			}
			if got.key != tc.wantKey {
				t.Fatalf("key = %q, want %q", got.key, tc.wantKey)
			}
			if len(got.key) > maxKeyBytes {
				t.Fatalf("key not bounded: %d", len(got.key))
			}
		})
	}
}

func TestStartupKickInterruptedFeedThresholdAndClear(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "startup kick dropped: agent restarted or stopped while waiting"
	// One normal stop must not report a fault; repeated interruptions should
	// carry their own attribution rather than a timeout or restart storm.
	for i := 0; i < 4; i++ {
		logger.Warn(msg, "name", "scanner", "trigger", "startup")
		now = now.Add(time.Minute)
		if ev := tr.Evidence(); len(ev) != 0 {
			t.Fatalf("below threshold produced evidence: %+v", ev)
		}
	}
	logger.Warn(msg, "name", "scanner", "trigger", "startup")
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassStartupKickInterrupted || ev[0].Count != 5 || ev[0].Severity != "low" {
		t.Fatalf("repeated interruptions = %+v", ev)
	}
	if !strings.Contains(ev[0].Diagnostics, "scanner") || !strings.Contains(ev[0].Diagnostics, "startup") {
		t.Fatalf("interruption diagnostics = %q", ev[0].Diagnostics)
	}
	now = now.Add(21 * time.Minute)
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("idle interruptions still reported: %+v", ev)
	}
	cleared := tr.TakeCleared()
	if len(cleared) != 1 || cleared[0].Class != fleetreport.ClassStartupKickInterrupted {
		t.Fatalf("cleared interruptions = %+v", cleared)
	}
}

func TestAgentGitHubBudgetLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for _, msg := range []string{
		"agent GitHub API hourly cap reached",
		"agent GitHub API hourly budget above soft threshold",
	} {
		for i := 0; i < 8; i++ {
			logger.Warn(msg, "agent", "reviewer", "count", 300, "cap", 300, "retry_after", 83, "reason", "cap")
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("expected quota backpressure produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 16 {
		t.Fatalf("wrapped handler saw %d budget records, want 16: %s", n, out.String())
	}
	if !strings.Contains(out.String(), `"retry_after":83`) || !strings.Contains(out.String(), `"reason":"cap"`) {
		t.Fatalf("budget log lost its diagnostics: %s", out.String())
	}
	// Suppress only the known enforcement notifications, not budget failures.
	logger.Error("agent GitHub API hourly budget accounting failed")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("budget accounting failure must remain reportable: %+v", *seen)
	}
}

func TestPostRestartKickHoldLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 8; i++ {
		logger.Warn("failed to send kick", "agent", "reviewer-2", "error", "kick held after restart: agent reviewer-2 was restarted while producing a turn; kicks are held for 40s more (#7363)")
	}
	if len(*seen) != 0 {
		t.Fatalf("expected post-restart kick hold produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 8 {
		t.Fatalf("wrapped handler saw %d hold records, want 8", n)
	}
	// Other kick send failures must remain reportable.
	logger.Warn("failed to send kick", "agent", "reviewer-2", "error", "tmux send-keys exit 1")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassAgentLifecycleRepeated {
		t.Fatalf("other kick failures must remain reportable: %+v", *seen)
	}
}

// A kick whose input-prompt wait gave up is owned by crux/agent: the
// busy-undeliverable tracker counts it, the busy-no-activity stall restarts a
// wedged CLI, and only kicks still failing after that restart self-report as
// kick_failed_repeatedly. The generic lifecycle feed must not file a second,
// ungated issue while that recovery is still working (hivecommons/hive#28545).
func TestKickPromptNotReadyLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 8; i++ {
		logger.Warn("failed to send kick", "agent", "sec-check",
			"error", fmt.Errorf("agent sec-check CLI did not reach input prompt"))
	}
	for i := 0; i < 8; i++ {
		logger.Warn("failed to send kick", "agent", "reviewer-2",
			"error", fmt.Errorf("agent reviewer-2 pane not at a ready input prompt: prompt-not-ready: menu footer \"esc back\""))
	}
	if len(*seen) != 0 {
		t.Fatalf("expected prompt-not-ready kick failures produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 16 {
		t.Fatalf("wrapped handler saw %d kick records, want 16: %s", n, out.String())
	}
	// Other kick send failures must remain reportable.
	logger.Warn("failed to send kick", "agent", "sec-check", "error", "tmux send-keys exit 1")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassAgentLifecycleRepeated {
		t.Fatalf("other kick failures must remain reportable: %+v", *seen)
	}
}

// A write that fails on a full or over-quota disk is logged by whichever call
// site hit it. One episode must land under data_disk_pressure with one key,
// not as an unclassified issue per call site (hivecommons/hive#20339).
func TestDiskPressureErrorsReportAsDataDiskPressure(t *testing.T) {
	logger, seen, out := newFeed(t)
	logger.Warn("failed to mark bead synthesis skipped", "bead_id", "8b635c6a-b95", "agent", "scanner",
		"error", "closing tmp beads: close /data/beads/scanner/beads.json.2300697510.tmp: disk quota exceeded")
	logger.Warn("failed to save bead", "agent", "quality",
		"error", errors.New("write /data/beads/quality/beads.json.1.tmp: Disk Quota Exceeded"))
	logger.With("error", "open /data/x: no space left on device").Error("failed to persist state")
	if n := strings.Count(out.String(), "\n"); n != 3 {
		t.Fatalf("wrapped handler saw %d records, want 3: %s", n, out.String())
	}
	if len(*seen) != 3 {
		t.Fatalf("observed = %+v, want three", *seen)
	}
	want := []string{"log-fed: disk quota exceeded", "log-fed: disk quota exceeded", "log-fed: no space left on device"}
	for i, got := range *seen {
		if got.class != fleetreport.ClassDataDiskPressure || got.key != want[i] {
			t.Fatalf("observed[%d] = %+v, want class %q key %q", i, got, fleetreport.ClassDataDiskPressure, want[i])
		}
	}
	if !strings.Contains((*seen)[0].diagnostics, "disk quota exceeded") {
		t.Fatalf("diagnostics lost the error: %q", (*seen)[0].diagnostics)
	}
	// Other write failures at the same call site stay unclassified.
	logger.Warn("failed to mark bead synthesis skipped", "error", "permission denied")
	if len(*seen) != 4 || (*seen)[3].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("non-disk errors must stay unclassified: %+v", *seen)
	}
}

// A revoked or wrong GitHub token makes every call site log its own WARN with
// a "401 Bad credentials" error. It must land under the local-only
// github_credentials_rejected class, not as unclassified_error_repeated
// (hivecommons/hive#20621).
func TestGitHubBadCredentialsReportAsCredentialsRejected(t *testing.T) {
	logger, seen, _ := newFeed(t)
	logger.Warn("failed to fetch issues", "repo", "runner-images",
		"error", "listing issues for acme/runner-images: GET https://api.github.com/repos/acme/runner-images/issues?page=1&per_page=100&state=open: 401 Bad credentials []")
	logger.With("error", errors.New("GET https://api.github.com/repos/acme/x/pulls: 401 Bad credentials []")).Warn("failed to fetch PRs")
	if len(*seen) != 2 {
		t.Fatalf("observed = %+v, want two", *seen)
	}
	for i, got := range *seen {
		if got.class != fleetreport.ClassGitHubCredentialsRejected || got.key != fleetreport.LogFedKeyPrefix+githubBadCredentialsKey {
			t.Fatalf("observed[%d] = %+v, want class %q", i, got, fleetreport.ClassGitHubCredentialsRejected)
		}
	}
	// Other fetch failures stay unclassified.
	logger.Warn("failed to fetch issues", "repo", "runner-images", "error", "GET https://api.github.com/x: 404 Not Found []")
	if len(*seen) != 3 || (*seen)[2].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("non-401 errors must stay unclassified: %+v", *seen)
	}
}

// #27498: a suspended App installation fails every GitHub call under its own
// call site's message. All of them share one local-only condition; any other
// 403 stays reportable.
func TestGitHubInstallationSuspendedReportsAsCredentialsRejected(t *testing.T) {
	logger, seen, out := newFeed(t)
	const suspended = `Get "https://api.github.com/repos/o/r/commits/51cc63091c11bf3bfd5d1d75488347fbd06e4551/check-runs?per_page=100": getting app token: creating installation token: POST https://api.github.com/app/installations/1/access_tokens: 403 This installation has been suspended []`
	logger.Warn("failed to fetch check runs", "repo", "r", "pr", 52, "error", errors.New(suspended))
	logger.Warn("some sweep failed", "err", errors.New(suspended))
	logger.Warn("sentinel sweep: PR skipped", "detail", suspended)
	logger.With("error", errors.New(suspended)).Warn("failed to fetch PRs")
	if n := strings.Count(out.String(), "\n"); n != 4 {
		t.Fatalf("wrapped handler saw %d records, want 4", n)
	}
	if len(*seen) != 4 {
		t.Fatalf("observed = %+v, want four", *seen)
	}
	for i, got := range *seen {
		if got.class != fleetreport.ClassGitHubCredentialsRejected || got.key != fleetreport.LogFedKeyPrefix+githubInstallationSuspendedKey {
			t.Fatalf("observed[%d] = %+v, want class %q", i, got, fleetreport.ClassGitHubCredentialsRejected)
		}
	}
	logger.Warn("failed to fetch check runs", "repo", "r", "pr", 52, "error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 403 Resource not accessible by integration []")
	if len(*seen) != 5 || (*seen)[4].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other 403s must stay unclassified: %+v", *seen)
	}
}

func TestMergeCIRefusalLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 10, 26, 14, 30, 19, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "merge-request watcher: REFUSED to merge, CI not confirmed"
	const reason = "ci gate: required status check has not succeeded (required-check-pending:build-gate)"
	// Reproduce the issue's twelve refusals in ten minutes without changing
	// the gate decision or losing its operator-facing diagnostics.
	for i := 0; i < 12; i++ {
		logger.Warn(msg, "repo", "kubestellar/console", "number", 24617,
			"agent", "scanner", "verdict", "red", "reason", reason)
		now = now.Add(30 * time.Second)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("CI safety refusals produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 12 {
		t.Fatalf("wrapped handler saw %d records, want 12: %s", n, out.String())
	}
	if !strings.Contains(out.String(), `"msg":"`+msg+`"`) ||
		!strings.Contains(out.String(), `"verdict":"red"`) ||
		!strings.Contains(out.String(), `"reason":"`+reason+`"`) {
		t.Fatalf("CI refusal warning lost its diagnostics: %s", out.String())
	}
	const failure = "merge-request watcher: failed to read request"
	for i := 0; i < 5; i++ {
		logger.Warn(failure)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated || ev[0].Message != failure || ev[0].Count != 5 {
		t.Fatalf("watcher failure should still produce fleet evidence: %+v", ev)
	}
}

func TestAgentsMdInjectionCapLogsWithoutFleetReport(t *testing.T) {
	now := time.Date(2026, 11, 8, 20, 0, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	for i := 0; i < 6; i++ {
		logger.Warn("agentsmd: AGENTS.md exceeded the injection cap; sections dropped whole",
			"root", "/data/agentsmd-cache/projectbluefin/utah-packages", "cap_bytes", 16384,
			"whole_file", false,
			"omitted_sections", []string{"Conventions worth not rediscovering", "Sibling repository", "Canonical sources"},
			"omitted_bytes", 5031)
		now = now.Add(time.Minute)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("AGENTS.md injection cap produced fleet evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 6 {
		t.Fatalf("wrapped handler saw %d records, want 6: %s", n, out.String())
	}
	if !strings.Contains(out.String(), `"omitted_bytes":5031`) {
		t.Fatalf("cap warning lost its diagnostics: %s", out.String())
	}
	const failure = "agentsmd: parse failed, skipping injection"
	for i := 0; i < 5; i++ {
		logger.Warn(failure)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated || ev[0].Message != failure || ev[0].Count != 5 {
		t.Fatalf("parse failure should still produce fleet evidence: %+v", ev)
	}
}

func TestHandlerSkipsContributorTierLimits(t *testing.T) {
	for _, msg := range []string{
		"[contribute-ws] refusing task: concurrency limit reached",
		"[contribute-ws] refusing task: hourly rate limit reached",
		"[contribute-ws] refusing task: daily rate limit reached",
		"  [CONTRIBUTE-WS] REFUSING TASK: HOURLY RATE LIMIT REACHED  ",
	} {
		t.Run(msg, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for i := 0; i < 5; i++ {
				logger.Warn(msg, "tier", "newcomer", "assigned_last_hour", 3, "max_per_hour", 3)
			}
			if len(*seen) != 0 {
				t.Fatalf("policy refusals observed as runtime errors: %+v", *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 5 {
				t.Fatalf("wrapped handler saw %d records, want 5", n)
			}
		})
	}
	for _, msg := range []string{
		"[contribute-ws] refusing task: lease could not be persisted — try again",
		"[contribute-ws] hourly rate limit store write failed",
		"[contribute-ws] refusing task: hourly rate limit reached: enforcement failed",
	} {
		logger, seen, _ := newFeed(t)
		logger.Warn(msg)
		if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
			t.Errorf("failure %q should remain reportable: %+v", msg, *seen)
		}
	}
}

func TestClassifierErrorsStayInLocalLogs(t *testing.T) {
	const host = "private-inference.internal"
	err := &url.Error{Op: "Post", URL: "https://" + host + "/v1/chat/completions", Err: errors.New("dial tcp: lookup " + host + ": no such host")}
	for _, msg := range []string{
		"ioscan classifier failed closed; text withheld",
		"ioscan classifier failed open; text passes on unclassified",
		"ioscan fail-closed blocked kick",
	} {
		for _, key := range []string{"error", "classifier_error"} {
			for _, placement := range []string{"record", "bound", "group"} {
				t.Run(msg+"/"+key+"/"+placement, func(t *testing.T) {
					now := time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)
					tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
					var out bytes.Buffer
					logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
					attr := slog.Any(key, err)
					if key == "classifier_error" {
						attr = slog.String(key, err.Error())
					}
					args := []any{"agent", "reviewer", "fix", "check ioscan.classifier.model"}
					switch placement {
					case "record":
						args = append(args, attr)
					case "bound":
						logger = logger.With(attr)
					case "group":
						logger = logger.With(slog.Group("classifier", slog.Group("transport", attr)))
					}
					logger.Warn(msg, args...)
					if !strings.Contains(out.String(), host) || !strings.Contains(out.String(), "no such host") {
						t.Fatalf("local log lost the original error: %s", out.String())
					}
					ev := tr.Evidence()
					if len(ev) != 1 || ev[0].Class != fleetreport.ClassIOScanClassifierUnavail {
						t.Fatalf("classifier warning lost its report: %+v", ev)
					}
					report := fleetreport.BuildRuntimeReport(fleetreport.Observation{}, ev[0], "fp", "inst", "hive", "v5", "commit", now)
					if strings.Contains(report.Body, host) || strings.Contains(report.Body, "no such host") || strings.Contains(report.Body, "/v1/chat/completions") {
						t.Fatalf("public report leaked classifier error: %s", report.Body)
					}
					if !strings.Contains(report.Body, msg) || !strings.Contains(report.Body, "agent=reviewer") || !strings.Contains(report.Body, "fix=check ioscan.classifier.model") {
						t.Fatalf("public report lost actionable context: %s", report.Body)
					}
				})
			}
		}
	}
}

// One GitHub rate-limit episode made every caller log its own WARN, and each
// distinct message was filed as its own unclassified_error_repeated issue
// (hivecommons/hive#15106 and siblings). The WARNs stay in local logs; none
// is observed by the generic feed.
func TestGitHubRateLimitStormLogsWithoutFleetReport(t *testing.T) {
	const secondary = ": 403 API secondary rate limit exceeded until 2026-10-28 17:42:28 -0400 EDT, not making remote request."
	const shed = ": github pacing: request shed while rate-limit caution window is engaged (class low, queue 8.209s ahead, limit 5s)"
	cases := []struct {
		issue int
		msg   string
		args  []any
	}{
		{15110, "stage labels: check digest failed", []any{"repo", "utah-packages", "pr", 797, "error", "GET https://api.github.com/repos/o/r/commits/abc/status?per_page=100" + secondary}},
		{15111, "GitHub refused repo enumeration transiently; serving last-good snapshot for this repo (marked stale)", []any{"repo", "website", "side", "issues", "error", "listing issues for o/website: GET https://api.github.com/repos/o/website/issues?page=1" + secondary}},
		{15112, "failed to fetch check runs", []any{"repo", "testsuite", "pr", 1037, "error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs?per_page=100" + secondary}},
		{15113, "could not check watched repo has_issues", []any{"repo", "o/website", "error", `Get "https://api.github.com/repos/o/website"` + shed}},
		{15114, "advisory: issue state lookup failed", []any{"ref", "o/bluefin#961", "error", `reading o/bluefin#961: Get "https://api.github.com/repos/o/bluefin/issues/961"` + shed}},
		{15115, "stage labels: could not read the author's repository permission; adoption deferred", []any{"repo", "utah-packages", "pr", 798, "error", "GET https://api.github.com/repos/o/r/collaborators/u/permission" + secondary}},
		{15107, "github pacing: low-priority work shed while rate-limit caution window is engaged", []any{"caller", "review-request-watcher", "queue_eta", "6.882s", "budget", "5s"}},
		{15106, "stage labels: could not read maintainer_can_modify; keeping in-place adoption this sweep", []any{"repo", "utah-packages", "pr", 798, "error", "GET https://api.github.com/repos/o/r/pulls/798" + secondary}},
		{15109, "advisory: path existence check failed", []any{"path", "a/b.sh", "repo", "common", "error", `checking o/common/a/b.sh@abc: Get "https://api.github.com/repos/o/common/contents/a/b.sh?ref=abc"` + shed}},
		{0, "failed to fetch check runs", []any{"error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 429 Too Many Requests"}},
		{0, "failed to fetch check runs", []any{"error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 403 API rate limit of 5000 still exceeded until 2026-10-28 17:42:28 -0400 EDT, not making remote request."}},
		{16784, "issue activity fetch skipped", []any{"repo", "xfce-linux", "error", "github REST budget below reserve 500; skipping issue activity for xfce-linux"}},
		{16784, "CI trail fetch skipped", []any{"error", "github REST budget below reserve 500; skipping CI trail for org/repo#1"}},
		{21714, "skipping MTTR issue fetch; GitHub REST budget below reserve", []any{"issue", 1639, "reserve", 500}},
		// hivecommons/hive#26218: below github.api_critical the transport
		// refuses the stage pass's commit read without reaching GitHub; the
		// DCO check WARNs once per pass until the reset and self-reported as
		// unclassified_error_repeated.
		{26218, "stage labels: dco commit check failed", []any{"repo", "quorum", "pr", 297, "error", `listing commits for hivecommons/quorum#297: Get "https://api.github.com/repos/hivecommons/quorum/pulls/297/commits?per_page=100": github pacing: request refused below the GitHub API critical reserve (caller hive:stage_labels, 248 core calls left, critical 250, reset in 8m59s)`}},
		// hivecommons/hive#26461: the same reserve refusal reached the
		// fork-pr automation sweep's PR listing on a hive built before
		// #26240 (the sweep's reads are PacingNormal, so below
		// github.api_critical the transport refuses them); the sweep
		// WARNed once per tick until the reset and self-reported as
		// unclassified_error_repeated.
		{26461, "fork-pr automation sweep failed", []any{"error", `listing open PRs for hivecommons/spektacular: Get "https://api.github.com/repos/hivecommons/spektacular/pulls?per_page=100&state=open": github pacing: request refused below the GitHub API critical reserve (caller hive, 249 core calls left, critical 250, reset in 4s)`, "cause", "tick"}},
		// hivecommons/hive#26600: the transport itself WARNs once per caller
		// per minute while the core budget sits below github.api_critical
		// (logShedOnce in apibudget_reserve.go) — the same stand-down whose
		// refusal string #26218 classified. The shed notice stayed
		// unclassified and self-reported on a hive that already had #26240.
		{26600, "github api budget below the critical reserve: only enumeration may spend until the reset", []any{"caller", "reserve:dashboard:stage-tracker", "path", "/repos/projectbluefin/utah/issues/23808", "remaining", 249, "critical", 250, "reset_in", 24 * time.Second}},
	}
	for _, tc := range cases {
		logger, seen, out := newFeed(t)
		for i := 0; i < 8; i++ {
			logger.Warn(tc.msg, tc.args...)
		}
		if len(*seen) != 0 {
			t.Errorf("#%d %q: rate-limited WARN produced observations: %+v", tc.issue, tc.msg, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 8 {
			t.Errorf("#%d %q: wrapped handler saw %d records, want 8", tc.issue, tc.msg, n)
		}
	}

	// The same callers failing for any other reason must remain reportable,
	// including a plain 403 permission refusal.
	logger, seen, _ := newFeed(t)
	logger.Warn("failed to fetch check runs", "error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 403 Resource not accessible by integration")
	logger.Warn("stage labels: check digest failed", "error", "GET https://api.github.com/repos/o/r/commits/abc/status: 403 Resource not accessible by integration")
	logger.Warn("issue activity fetch skipped", "repo", "xfce-linux", "error", "listing issues: 403 Resource not accessible by integration")
	if len(*seen) != 3 {
		t.Fatalf("non-rate-limit failures must remain reportable: %+v", *seen)
	}
}

// #15365: a GitHub 502/503/504 on a fetch is transient and retried next tick.
func TestGitHubUpstreamUnavailableLogsWithoutFleetReport(t *testing.T) {
	cases := []struct {
		msg  string
		args []any
	}{
		{"fetch failed: GET https://api.github.com/repos/o/r/pulls/1336: 503  []", nil},
		{"fetch failed: GET https://api.github.com/repos/o/r: 502 Bad Gateway []", nil},
		{"fetch failed: GET https://api.github.com/repos/o/r: 504 Gateway Timeout []", nil},
		{"self-authored automerge sweep skipped PR", []any{"repo", "kubestellar-mcp", "pr", 1336, "reason", "fetch-pr", "error", "GET https://api.github.com/repos/o/r/pulls/1336: 503  []"}},
		{"failed to fetch check runs", []any{"error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 502 Bad Gateway []"}},
		{"failed to fetch check runs", []any{"error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 504 Gateway Timeout []"}},
	}
	for _, tc := range cases {
		logger, seen, out := newFeed(t)
		for i := 0; i < 8; i++ {
			logger.Warn(tc.msg, tc.args...)
		}
		if len(*seen) != 0 {
			t.Errorf("%q: upstream-unavailable WARN produced observations: %+v", tc.msg, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 8 {
			t.Errorf("%q: wrapped handler saw %d records, want 8", tc.msg, n)
		}
	}

	logger, seen, _ := newFeed(t)
	logger.Warn("self-authored automerge sweep skipped PR", "error", "GET https://api.github.com/repos/o/r/pulls/1336: 500 Internal Server Error []")
	logger.Warn("self-authored automerge sweep skipped PR", "error", "GET https://api.github.com/repos/o/r/pulls/1336: 403 Resource not accessible by integration")
	logger.Warn("fetch failed: GET https://api.github.com/repos/o/r/pulls/503: 404 Not Found")
	logger.Warn("fetch failed: GET https://api.github.com/repos/o/r: 500 Internal Server Error")
	if len(*seen) != 4 {
		t.Fatalf("non-gateway failures must remain reportable: %+v", *seen)
	}
}

// #27657: a Forgejo, Gitea or GitLab 502/503/504 fails one enumeration pass and
// is retried on the next. One pass logs it twice (per repo, then for the whole
// hive), and neither line is a hive defect.
func TestForgeUpstreamUnavailableLogsWithoutFleetReport(t *testing.T) {
	const (
		repoMsg = "forge enumeration failed for repo; skipping it this pass (marked stale)"
		allMsg  = "failed to enumerate actionable items"
		forgejo = "listing issues for guinea-pig: forgejo: list issues for \"o/guinea-pig\": forgejo API /repos/o/guinea-pig/issues returned status 503: <html>\n  <head>..."
		gitlab  = `listing issues for widget: gitlab: list issues for "o/widget": gitlab API /projects/o%2Fwidget/issues returned status 503: upstream down`
	)
	for _, cause := range []string{forgejo, gitlab} {
		for _, code := range []string{"502", "503", "504"} {
			err := errors.New(strings.Replace(cause, "status 503", "status "+code, 1))
			logger, seen, out := newFeed(t)
			for range 5 {
				logger.Warn(repoMsg, "repo", "guinea-pig", "error", err)
				logger.Error(allMsg, "error", fmt.Errorf("all 1 repos failed to enumerate on their forge (last error: %w)", err))
			}
			if len(*seen) != 0 {
				t.Errorf("forge %s was observed for fleet reporting: %+v", code, *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 10 {
				t.Errorf("wrapped handler saw %d records for %s, want 10", n, code)
			}
		}
	}

	logger, seen, _ := newFeed(t)
	for _, cause := range []string{
		"forgejo API /repos/o/r/issues returned status 500: internal error",
		"forgejo API /repos/o/r/issues returned status 401: token is invalid",
		"forgejo API /repos/o/r/issues/503 returned status 404: not found",
	} {
		logger.Error(allMsg, "error", errors.New(cause))
	}
	if len(*seen) != 3 {
		t.Fatalf("other forge failures must stay reportable, observed %+v", *seen)
	}
}

// #20853: the GitHub client serving a repo's last-good snapshot after a
// transient enumeration failure (here a refused connection) has already
// handled the failure, so it is not reported as unclassified.
func TestLastGoodEnumerationServedLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 9; i++ {
		logger.Warn("GitHub refused repo enumeration transiently; serving last-good snapshot for this repo (marked stale)",
			"repo", "runner-images", "side", "issues", "last_good_at", "2026-12-01T14:47:57Z",
			"error", `listing issues for o/runner-images: Get "https://api.github.com/repos/o/runner-images/issues?page=1&per_page=100&state=open": dial tcp 140.82.121.5:443: connect: connection refused`)
	}
	if len(*seen) != 0 {
		t.Errorf("last-good snapshot WARN produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 9 {
		t.Errorf("wrapped handler saw %d records, want 9", n)
	}

	logger, seen, _ = newFeed(t)
	logger.Warn("forgestate: repo cache not ready; skipping repo this pass", "repo", "runner-images", "error", "dial tcp 140.82.121.5:443: connect: connection refused")
	if len(*seen) != 1 {
		t.Fatalf("a repo skipped without a snapshot must remain reportable: %+v", *seen)
	}
}

// #21200: a meetings stream whose dial to the loopback Quorum child is refused
// is the child being down or restarting; the supervisor's own WARN reports
// that, so the reconnect warnings must not be filed as unclassified.
func TestQuorumStreamRefusedLogsWithoutFleetReport(t *testing.T) {
	refused := errors.New(`quorum events: Get "http://127.0.0.1:8765/events": dial tcp 127.0.0.1:8765: connect: connection refused`)
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn("[meetings] request stream dropped; reconnecting", "error", refused, "backoff", "30s")
		logger.Warn("[meetings] event stream dropped; reconnecting", "meeting", "m-1", "error", refused, "backoff", "30s")
	}
	if len(*seen) != 0 {
		t.Errorf("refused Quorum stream WARN produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 12 {
		t.Errorf("wrapped handler saw %d records, want 12", n)
	}

	// Other drop causes and the supervisor's own restart WARN stay reportable.
	logger, seen, _ = newFeed(t)
	logger.Warn("[meetings] request stream dropped; reconnecting", "error", errors.New("quorum events: HTTP 500"), "backoff", "1s")
	logger.Warn("[meetings] event stream dropped; reconnecting", "meeting", "m-1", "error", errors.New("quorum events: unexpected EOF"), "backoff", "1s")
	logger.Warn("[meetings] quorum child stopped; restarting", "error", errors.New("quorum exited: exit status 1"), "backoff", "1m0s")
	if len(*seen) != 3 {
		t.Fatalf("non-refused stream drops and the supervisor restart must remain reportable: %+v", *seen)
	}
}

// #27769: once the supervisor has marked Quorum as ended, the meetings client
// drops the request before dialing, so the same outage reads "quorum stopped"
// instead of "connection refused". It must not be filed either.
func TestQuorumStreamStoppedLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for range 6 {
		logger.Warn("[meetings] request stream dropped; reconnecting", "error", errors.New(`quorum events: Get "http://127.0.0.1:8765/events": quorum stopped`), "backoff", "30s")
		logger.Warn("[meetings] event stream dropped; reconnecting", "meeting", "m-1", "error", errors.New("quorum events: quorum stopped"), "backoff", "30s")
	}
	if len(*seen) != 0 {
		t.Errorf("stopped Quorum stream WARN produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 12 {
		t.Errorf("wrapped handler saw %d records, want 12", n)
	}

	// The same error on any other line stays reportable.
	logger, seen, _ = newFeed(t)
	logger.Warn("[meetings] recording join request", "error", errors.New("quorum: quorum stopped"))
	if len(*seen) != 1 {
		t.Fatalf("a stopped Quorum on another line must remain reportable: %+v", *seen)
	}
}

// #20874: the merge-eligibility sweep leaving a conflict to a person because no
// agent can push the base repair is a handled outcome, logged once per PR head,
// so several distinct PRs logging it must not be reported as unclassified.
func TestNoPusherBaseRepairLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "no push-capable agent for base repair; leaving the conflict to a person"
	for i := 0; i < 9; i++ {
		logger.Warn(msg, "repo", fmt.Sprintf("o/repo-%d", i), "number", 100+i,
			"head", fmt.Sprintf("%040x", i), "owner", "")
	}
	if len(*seen) != 0 {
		t.Errorf("no-pusher base-repair WARN produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 9 {
		t.Errorf("wrapped handler saw %d records, want 9", n)
	}

	// The match is exact, not a substring: a different line that merely
	// contains the message stays reportable.
	logger, seen, _ = newFeed(t)
	logger.Warn(msg+": unexpected routing state", "repo", "o/r", "number", 1)
	if len(*seen) != 1 {
		t.Fatalf("a non-exact variant must remain reportable: %+v", *seen)
	}
	// The sibling rebase hand-off keeps its own (#16510) handling.
	logger, seen, _ = newFeed(t)
	logger.Warn("rebase attempts exhausted; leaving the conflict to a person", "repo", "o/r", "number", 1)
	if len(*seen) != 0 {
		t.Fatalf("rebase hand-off handling changed: %+v", *seen)
	}
}

// #22693: the token-restart heal's give-up WARN means the affected agents
// need an interactive login the shared credential cannot provide. The heal
// has already stopped (the give-up latch plus the 24h window), so the report
// is the operator alert: it must carry its own class and remedy rather than
// filing as unclassified_error_repeated, which triage treats as a code
// defect.
func TestTokenRestartGiveUpFeedClass(t *testing.T) {
	const msg = "giving up on token-triggered restart: the agent is still at a login prompt"
	logger, seen, out := newFeed(t)
	logger.Warn(msg,
		"agent", "telemetry",
		"attempts", 3,
		"restarts_24h", 3,
		"window_max", 3,
		"diagnosis", "still at a login prompt after 3 restarts with a valid shared credential present; restarting does not clear it, so the agent needs an interactive login",
	)
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassAgentLoginRestartGaveUp {
		t.Fatalf("observations=%+v, want one %s observation", *seen, fleetreport.ClassAgentLoginRestartGaveUp)
	}
	if !strings.Contains(out.String(), msg) {
		t.Errorf("local log lost warning: %s", out.String())
	}
}

// #20818: the connection dropping mid-read of the check runs is retried on the
// poller's next tick, so it is not reported as unclassified.
func TestCheckRunsTransportDropLogsWithoutFleetReport(t *testing.T) {
	const url = "Get \"https://api.github.com/repos/o/r/commits/abc/check-runs?per_page=100\""
	for _, tail := range []string{": unexpected EOF", ": EOF", ": read tcp 10.0.0.1:4242->140.82.112.6:443: read: connection reset by peer"} {
		logger, seen, out := newFeed(t)
		for i := 0; i < 10; i++ {
			logger.Warn("failed to fetch check runs", "repo", "r", "pr", 455, "error", url+tail)
		}
		if len(*seen) != 0 {
			t.Errorf("%q: transport drop produced observations: %+v", tail, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 10 {
			t.Errorf("%q: wrapped handler saw %d records, want 10", tail, n)
		}
	}

	logger, seen, _ := newFeed(t)
	logger.Warn("failed to fetch check runs", "error", "GET https://api.github.com/repos/o/r/commits/abc/check-runs: 404 Not Found []")
	logger.Warn("failed to fetch pull request", "error", url+": unexpected EOF")
	if len(*seen) != 2 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

func TestContributorFetchTimeoutFeedClass(t *testing.T) {
	const msg = "contributor-lane automerge sweep skipped PR"
	for _, tc := range []struct {
		reason string
		err    string
		class  string
	}{
		{"fetch-pr", `Get "https://api.github.com/repos/o/r/pulls/219": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`, fleetreport.ClassGitHubFetchTransient},
		{"fetch-pr", "context deadline exceeded", fleetreport.ClassGitHubFetchTransient},
		{"fetch-pr", "connection refused", fleetreport.ClassUnclassifiedRepeated},
		{"merge-failed", "context deadline exceeded", fleetreport.ClassUnclassifiedRepeated},
	} {
		logger, seen, out := newFeed(t)
		logger.Warn(msg, "reason", tc.reason, "error", tc.err)
		if len(*seen) != 1 || (*seen)[0].class != tc.class {
			t.Errorf("reason=%q error=%q: observations=%+v, want %s", tc.reason, tc.err, *seen, tc.class)
		}
		if !strings.Contains(out.String(), msg) {
			t.Errorf("local log lost warning: %s", out.String())
		}
	}
}

// #22068: a fork-pr automation sweep whose GitHub read timed out is retried on
// the next tick, so it is a transient fetch, not an unclassified error.
func TestForkSweepFetchTimeoutFeedClass(t *testing.T) {
	const msg = "fork-pr automation sweep failed"
	for _, tc := range []struct {
		err   string
		class string
	}{
		{`listing open PRs for o/r: Get "https://api.github.com/repos/o/r/pulls?per_page=100&state=open": context deadline exceeded`, fleetreport.ClassGitHubFetchTransient},
		{`listing open PRs for o/r: Get "https://api.github.com/repos/o/r/pulls": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`, fleetreport.ClassGitHubFetchTransient},
		{"listing open PRs for o/r: GET https://api.github.com/repos/o/r/pulls: 404 Not Found []", fleetreport.ClassUnclassifiedRepeated},
	} {
		logger, seen, out := newFeed(t)
		logger.Warn(msg, "error", tc.err, "cause", "tick")
		if len(*seen) != 1 || (*seen)[0].class != tc.class {
			t.Errorf("error=%q: observations=%+v, want %s", tc.err, *seen, tc.class)
		}
		if !strings.Contains(out.String(), msg) {
			t.Errorf("local log lost warning: %s", out.String())
		}
	}
}

// #22566: a PR mergeability read that times out is re-read next poll, so it
// is a transient GitHub fetch; HTTP status failures stay unclassified.
func TestPRMergeabilityFetchTimeoutFeedClass(t *testing.T) {
	const msg = "failed to fetch PR mergeability"
	for _, tc := range []struct {
		err   string
		class string
	}{
		{`Get "https://api.github.com/repos/o/r/pulls/1896": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`, fleetreport.ClassGitHubFetchTransient},
		{`Get "https://api.github.com/repos/o/r/pulls/1896": context deadline exceeded`, fleetreport.ClassGitHubFetchTransient},
		{"GET https://api.github.com/repos/o/r/pulls/1896: 404 Not Found []", fleetreport.ClassUnclassifiedRepeated},
	} {
		logger, seen, out := newFeed(t)
		logger.Warn(msg, "repo", "o/r", "pr", 1896, "error", tc.err)
		if len(*seen) != 1 || (*seen)[0].class != tc.class {
			t.Errorf("error=%q: observations=%+v, want %s", tc.err, *seen, tc.class)
		}
		if !strings.Contains(out.String(), msg) {
			t.Errorf("local log lost warning: %s", out.String())
		}
	}
}

// #24560: an advisory digest ref read (issue state, path existence) that times
// out is inconclusive and re-read next cycle, so it is a transient GitHub
// fetch; HTTP status failures stay unclassified.
func TestAdvisoryLookupTimeoutFeedClass(t *testing.T) {
	for _, tc := range []struct {
		msg   string
		err   string
		class string
	}{
		{"advisory: issue state lookup failed", `reading o/r#2022: Get "https://api.github.com/repos/o/r/issues/2022": context deadline exceeded`, fleetreport.ClassGitHubFetchTransient},
		{"advisory: issue state lookup failed", `reading o/r#2022: Get "https://api.github.com/repos/o/r/issues/2022": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`, fleetreport.ClassGitHubFetchTransient},
		{"advisory: path existence check failed", `checking o/r/a.sh@abc: Get "https://api.github.com/repos/o/r/contents/a.sh?ref=abc": context deadline exceeded`, fleetreport.ClassGitHubFetchTransient},
		{"advisory: issue state lookup failed", "reading o/r#2022: GET https://api.github.com/repos/o/r/issues/2022: 404 Not Found []", fleetreport.ClassUnclassifiedRepeated},
	} {
		logger, seen, out := newFeed(t)
		logger.Warn(tc.msg, "ref", "o/r#2022", "error", tc.err)
		if len(*seen) != 1 || (*seen)[0].class != tc.class {
			t.Errorf("%q error=%q: observations=%+v, want %s", tc.msg, tc.err, *seen, tc.class)
		}
		if !strings.Contains(out.String(), tc.msg) {
			t.Errorf("local log lost warning: %s", out.String())
		}
	}
}

// #24652: the open-PR GraphQL batch losing its connection or timing out
// already falls back to REST enrichment and retries next pass, so it is a
// transient GitHub fetch; HTTP status and GraphQL errors stay unclassified.
func TestPRBatchGraphQLTransportDropFeedClass(t *testing.T) {
	const msg = "github GraphQL PR batch failed; falling back to REST enrichment"
	const post = `Post "https://api.github.com/graphql"`
	for _, tc := range []struct {
		err   string
		class string
	}{
		{"unexpected EOF", fleetreport.ClassGitHubFetchTransient},
		{post + ": unexpected EOF", fleetreport.ClassGitHubFetchTransient},
		{post + ": EOF", fleetreport.ClassGitHubFetchTransient},
		{post + ": read tcp 10.0.0.1:4242->140.82.112.6:443: read: connection reset by peer", fleetreport.ClassGitHubFetchTransient},
		{post + ": context deadline exceeded", fleetreport.ClassGitHubFetchTransient},
		{post + ": net/http: request canceled (Client.Timeout exceeded while awaiting headers)", fleetreport.ClassGitHubFetchTransient},
		{"POST https://api.github.com/graphql: 404 Not Found []", fleetreport.ClassUnclassifiedRepeated},
		{"decoding graphql data: json: cannot unmarshal string into Go value of type int", fleetreport.ClassUnclassifiedRepeated},
	} {
		logger, seen, out := newFeed(t)
		logger.Warn(msg, "repo", "o/r", "error", tc.err)
		if len(*seen) != 1 || (*seen)[0].class != tc.class {
			t.Errorf("error=%q: observations=%+v, want %s", tc.err, *seen, tc.class)
		}
		if !strings.Contains(out.String(), msg) {
			t.Errorf("local log lost warning: %s", out.String())
		}
	}
}

// #15785, #15786, #16778: fail-closed gates hitting a GitHub 500 on the status read
// are expected and retried, so they are not reported as unclassified.
func TestFailClosedStatus500LogsWithoutFleetReport(t *testing.T) {
	const statusErr = "GET https://api.github.com/repos/o/r/commits/abc/status?per_page=100: 500  []"
	cases := []struct {
		msg  string
		args []any
	}{
		{"merge-eligible lane gate could not evaluate PR; leaving it listed", []any{"repo", "o/r", "number", 3929, "error", "o/r#3929 lane evidence unavailable (status-check; fail closed): " + statusErr}},
		{"trusted-author automerge sweep skipped PR", []any{"repo", "hive", "pr", 15763, "reason", "release-hold-check", "error", statusErr}},
		{"contributor-lane automerge sweep skipped PR", []any{"repo", "flatpak-index", "pr", 216, "reason", "status-check", "error", statusErr}},
		{"stage labels: check digest failed", []any{"repo", "hive", "pr", 797, "error", statusErr}},
	}
	for _, tc := range cases {
		logger, seen, out := newFeed(t)
		for i := 0; i < 8; i++ {
			logger.Warn(tc.msg, tc.args...)
		}
		if len(*seen) != 0 {
			t.Errorf("%q: produced observations: %+v", tc.msg, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 8 {
			t.Errorf("%q: wrapped handler saw %d records, want 8", tc.msg, n)
		}
	}

	logger, seen, _ := newFeed(t)
	logger.Warn("trusted-author automerge sweep skipped PR", "error", "GET https://api.github.com/repos/o/r/pulls/1: 404 Not Found")
	logger.Warn("merge-eligible lane gate could not evaluate PR; leaving it listed", "error", "boom")
	logger.Warn("contributor-lane automerge sweep skipped PR", "reason", "status-check", "error", "GET https://api.github.com/repos/o/r/commits/abc/status: 403 Forbidden")
	logger.Warn("contributor-lane automerge sweep skipped PR", "reason", "fetch-pr", "error", "GET https://api.github.com/repos/o/r/pulls/216: 500 Internal Server Error")
	if len(*seen) != 4 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

// #21207: a lane gate evidence read that hits a context deadline is retried next tick.
func TestLaneGateDeadlineLogsWithoutFleetReport(t *testing.T) {
	const msg = "merge-eligible lane gate could not evaluate PR; leaving it listed"
	logger, seen, _ := newFeed(t)
	for i := 0; i < 8; i++ {
		logger.Warn(msg, "repo", "o/r", "number", 1, "error", "o/r#1 lane evidence unavailable (contributor-lane:auto-promote-history; fail closed): context deadline exceeded")
	}
	if len(*seen) != 0 {
		t.Fatalf("deadline produced observations: %+v", *seen)
	}
	logger.Warn(msg, "error", "boom")
	if len(*seen) != 1 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

// #16520, #17400: the base-refresh merge guard is a self-limiting skip, not a defect.
func TestAutomergeMergeGuardSkipLogsWithoutFleetReport(t *testing.T) {
	guard := []any{"repo", "hive", "pr", 16511, "reason", "base-refresh:merge-guard", "error", "destination merge already in progress"}
	cases := []struct {
		name string
		msg  string
		args []any
		want int
	}{
		{"merge guard", "automerge sweep skipped PR", guard, 0},
		{"self-authored lane merge guard", "self-authored automerge sweep skipped PR", []any{"start", "6b1dd23f", "repo", "console", "pr", 24909, "reason", "base-refresh:merge-guard", "error", errors.New("destination merge already in progress")}, 0},
		{"trusted lane merge guard", "trusted-author automerge sweep skipped PR", guard, 0},
		{"contributor lane merge guard", "contributor-lane automerge sweep skipped PR", guard, 0},
		{"other reason", "automerge sweep skipped PR", []any{"repo", "hive", "pr", 16511, "reason", "base-refresh", "error", "update branch: 422 conflict"}, 8},
		{"guard reason other error", "automerge sweep skipped PR", []any{"repo", "hive", "pr", 16511, "reason", "base-refresh:merge-guard", "error", "boom"}, 8},
		{"self-authored other reason", "self-authored automerge sweep skipped PR", []any{"reason", "base-refresh", "error", "destination merge already in progress"}, 8},
		{"self-authored guard other error", "self-authored automerge sweep skipped PR", []any{"reason", "base-refresh:merge-guard", "error", "merge destination changed under lease"}, 8},
		{"self-authored missing reason", "self-authored automerge sweep skipped PR", []any{"error", "destination merge already in progress"}, 8},
		{"self-authored missing error", "self-authored automerge sweep skipped PR", []any{"reason", "base-refresh:merge-guard"}, 8},
		{"other message", "unrelated sweep skipped PR", guard, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for i := 0; i < 8; i++ {
				logger.Warn(tc.msg, tc.args...)
			}
			if len(*seen) != tc.want {
				t.Errorf("produced %d observations, want %d: %+v", len(*seen), tc.want, *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 8 {
				t.Errorf("wrapped handler saw %d records, want 8", n)
			}
		})
	}
}

// #15789: a hub that is restarting answers the heartbeat 5xx and the spoke
// retries on the next beat; auth rejections stay reportable.
func TestHubHeartbeatUnavailableLogsWithoutFleetReport(t *testing.T) {
	body := `{"ok":false,"error":"hive unavailable"}`
	for _, status := range []int{502, 503, 504} {
		logger, seen, out := newFeed(t)
		for i := 0; i < 8; i++ {
			logger.Warn("hub heartbeat rejected", "status", status, "body", body)
		}
		if len(*seen) != 0 {
			t.Errorf("status %d: produced observations: %+v", status, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 8 {
			t.Errorf("status %d: wrapped handler saw %d records, want 8", status, n)
		}
	}

	for _, status := range []int{401, 403} {
		logger, seen, _ := newFeed(t)
		logger.Warn("hub heartbeat rejected", "status", status, "body", "unauthorized")
		if len(*seen) != 1 {
			t.Errorf("status %d must remain reportable: %+v", status, *seen)
		}
	}
}

// #16507: using last-good stats after a bounded collect timeout is the
// liveness safeguard working, not another defect distinct from the timeout.
func TestHubHeartbeatCachedFallbackLogsWithoutFleetReport(t *testing.T) {
	for _, msg := range []string{
		"hub heartbeat collect timed out — sending LAST-GOOD cached stats (marked stale) so the hub keeps this hive online; loop keeps ticking so liveness stays green",
		"hub heartbeat collect timed out with no cached payload — sending MINIMAL liveness beat (identity only, no stats) so the hub keeps this hive online; loop keeps ticking so liveness stays green",
		"hub heartbeat collect timed out and hive identity not yet known — skipping this beat; loop keeps ticking so liveness stays green",
		"hub heartbeat fresh stats collect timed out; sending stale cached stats without fresh agent overlay",
	} {
		t.Run(msg, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for i := 0; i < 8; i++ {
				logger.Warn(msg)
			}
			if len(*seen) != 0 {
				t.Fatalf("outcome notice produced observations: %+v", *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 8 {
				t.Errorf("wrapped handler saw %d records, want 8", n)
			}
			if !strings.Contains(out.String(), msg) {
				t.Error("outcome notice missing from local logs")
			}
		})
	}

	// Preserve the underlying timeout diagnostics and actual heartbeat failures.
	for _, failure := range []string{
		"hub heartbeat collect timed out; loop keeps ticking so liveness stays green",
		"hub heartbeat collect budget exceeded — slowest collectors (in-flight = still running at timeout)",
		"hub heartbeat collect panicked",
		"hub heartbeat fresh stats collect panicked",
		"hub heartbeat fresh stats collect timed out",
		"hub heartbeat failed",
		"hub heartbeat rejected",
	} {
		t.Run(failure, func(t *testing.T) {
			logger, seen, _ := newFeed(t)
			logger.Warn(failure)
			if len(*seen) != 1 || (*seen)[0].message != failure {
				t.Fatalf("heartbeat failure must remain reportable: %+v", *seen)
			}
		})
	}
}

// #16100: branch drift is an expected safety refusal, even when an own-only
// write-back gate leaves the snapshot in place and it repeats every poll.
func TestHoldGuardDriftLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "hold guard: branch moved while hold-gated — blocking auto-merge, requiring fresh review"
	for i := 0; i < 20; i++ {
		logger.Warn(msg, "repo", "o/r", "pr", 509,
			"recorded_head", "49cef2e430cdd0b83fabe235c84fce35a6a7c35e",
			"current_head", "2e709797e6a28d874e0b94413a9b3f712304fb9b",
			"new_commits", 1, "new_authors", "contributor")
	}
	if len(*seen) != 0 {
		t.Fatalf("expected safety refusal produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 20 {
		t.Errorf("wrapped handler saw %d records, want 20", n)
	}
	if !strings.Contains(out.String(), msg) {
		t.Error("hold guard warning missing from local logs")
	}

	// Do not blanket-suppress the guard: failures to verify provenance or
	// explain/reapply the hold still need fleet visibility.
	for _, failure := range []string{
		"hold guard: could not read gate-lift provenance; treating moved head as drift",
		"hold guard: drift comment failed; will retry next pass",
		"hold guard: re-applying hold label failed; will retry next pass",
	} {
		logger.Warn(failure, "error", "unexpected failure")
	}
	if len(*seen) != 3 {
		t.Fatalf("hold guard failures must remain reportable: %+v", *seen)
	}
}

// #16112: a sentinel finding on a PR is the sweep working as designed (it
// flags the PR for a human), not a hive runtime defect, even when several
// PRs or sweeps cross the repeat threshold in one window.
func TestSentinelAlertLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 10; i++ {
		logger.Warn("sentinel alert", "repo", "server", "pr", 583+i,
			"author", "contributor", "rules", "sensitive_path,security_policy_edit")
	}
	if len(*seen) != 0 {
		t.Fatalf("sentinel findings produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Errorf("wrapped handler saw %d records, want 10", n)
	}
	if !strings.Contains(out.String(), "sentinel alert") {
		t.Error("sentinel alert warning missing from local logs")
	}

	// Do not blanket-suppress the sentinel: a failing sweep or a PR it could
	// not evaluate still needs fleet visibility.
	logger.Warn("sentinel sweep failed", "error", "unexpected failure")
	logger.Warn("sentinel sweep: PR skipped", "detail", "o/r#1: unexpected failure")
	if len(*seen) != 2 {
		t.Fatalf("sentinel sweep failures must remain reportable: %+v", *seen)
	}
}

// #22125: the connection to GitHub dropping while the sentinel lists one
// repository's open PRs is a transient GitHub fetch; other skips still report.
func TestSentinelListingTransportDropFeedClass(t *testing.T) {
	const msg = "sentinel sweep: PR skipped"
	const eof = `runner-images: list PRs: listing open PRs for supersession sweep in example-org/runner-images: Get "https://api.github.com/repos/example-org/runner-images/pulls?per_page=100&state=open": unexpected EOF`
	for _, tc := range []struct {
		name, msg, detail, class string
	}{
		{"unexpected eof", msg, eof, fleetreport.ClassGitHubFetchTransient},
		{"connection reset", msg, strings.Replace(eof, "unexpected EOF", "read tcp 10.0.0.2:5555->140.82.112.6:443: read: connection reset by peer", 1), fleetreport.ClassGitHubFetchTransient},
		{"other message", "other failure", eof, fleetreport.ClassUnclassifiedRepeated},
		{"other host", msg, strings.ReplaceAll(eof, "api.github.com", "example.com"), fleetreport.ClassUnclassifiedRepeated},
		{"other error", msg, strings.Replace(eof, "unexpected EOF", "permission denied", 1), fleetreport.ClassUnclassifiedRepeated},
		{"other skip", msg, "o/r#1: unexpected EOF", fleetreport.ClassUnclassifiedRepeated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			logger.Warn(tc.msg, "detail", tc.detail)
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observations = %+v, want class %s", *seen, tc.class)
			}
			if !strings.Contains(out.String(), tc.msg) || !strings.Contains((*seen)[0].diagnostics, tc.detail) {
				t.Fatalf("lost detail: log=%s observation=%+v", out.String(), (*seen)[0])
			}
		})
	}
}

// #26231: the issue-activity rollup losing its GitHub connection is a
// transient fetch; HTTP failures and other hosts stay unclassified.
func TestIssueActivityTransportDropFeedClass(t *testing.T) {
	const msg = "issue activity fetch skipped"
	const reset = `listing issues for flux since 2026-11-10T12:07:18-05:00: Get "https://api.github.com/repos/o/flux/issues?direction=desc&per_page=100&since=2026-11-10T17%3A07%3A18Z&sort=updated&state=all": read tcp 10.0.0.2:49750->140.82.112.6:443: read: connection reset by peer`
	for _, tc := range []struct {
		name, msg, err, class string
	}{
		{"connection reset", msg, reset, fleetreport.ClassGitHubFetchTransient},
		{"unexpected eof", msg, strings.Replace(reset, "read tcp 10.0.0.2:49750->140.82.112.6:443: read: connection reset by peer", "unexpected EOF", 1), fleetreport.ClassGitHubFetchTransient},
		{"timeout", msg, strings.Replace(reset, "read tcp 10.0.0.2:49750->140.82.112.6:443: read: connection reset by peer", "context deadline exceeded (Client.Timeout exceeded while awaiting headers)", 1), fleetreport.ClassGitHubFetchTransient},
		{"other message", "other failure", reset, fleetreport.ClassUnclassifiedRepeated},
		{"other host", msg, strings.ReplaceAll(reset, "api.github.com", "example.com"), fleetreport.ClassUnclassifiedRepeated},
		{"http status", msg, "listing issues: GET https://api.github.com/repos/o/flux/issues: 500 Internal Server Error []", fleetreport.ClassUnclassifiedRepeated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			logger.Warn(tc.msg, "repo", "flux", "error", tc.err)
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observations = %+v, want class %s", *seen, tc.class)
			}
			if !strings.Contains(out.String(), tc.msg) {
				t.Fatalf("local log lost warning: %s", out.String())
			}
		})
	}
}

func TestOpenPRGuardTransportDropFeedClass(t *testing.T) {
	const msg = "open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone"
	for _, tc := range []struct {
		name, reason, err, class string
	}{
		{"network unreachable", "open-pr-listing-failed", `Get "https://api.github.com/repos/o/r/pulls?state=open": dial tcp: read: network is unreachable`, fleetreport.ClassGitHubFetchTransient},
		{"timeout reason", "open-pr-listing-timeout", "context deadline exceeded", fleetreport.ClassGitHubFetchTransient},
		{"http status", "open-pr-listing-failed", "GET https://api.github.com/repos/o/r/pulls: 500 Internal Server Error []", fleetreport.ClassOpenPRGuardListingFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			logger.Warn(msg, "repo", "o/r", "issue", 1, "reason", tc.reason, "error", tc.err)
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observations = %+v, want class %s", *seen, tc.class)
			}
			if !strings.Contains(out.String(), "could not list open PRs") {
				t.Fatalf("local log lost warning: %s", out.String())
			}
		})
	}
}

// #28949: the App installation's suspension fails the open-PR guard's listing
// under the guard's own message, which open_pr_guard_listing_failed keyword-
// owns, so the feed's credential gate used to skip the suspended-installation
// check and the transport-drop grouping filed the suspension as
// github_fetch_transient. It must land under the one local-only credentials
// condition every call site shares (#27498); a plain transport drop on the
// same message stays a transient fetch.
func TestOpenPRGuardSuspendedInstallationReportsAsCredentialsRejected(t *testing.T) {
	logger, seen, out := newFeed(t)
	const suspended = `listing open PRs linking cc-deck/cc-deck#13: listing open PRs for supersession sweep in cc-deck/cc-deck: Get "https://api.github.com/repos/cc-deck/cc-deck/pulls?per_page=100&state=open": getting app token: creating installation token: POST https://api.github.com/app/installations/155109481/access_tokens: 403 This installation has been suspended []`
	logger.Warn("open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone",
		"repo", "cc-deck/cc-deck", "issue", 13, "reason", "open-pr-listing-failed", "error", errors.New(suspended))
	if len(*seen) != 1 {
		t.Fatalf("observed = %+v, want one", *seen)
	}
	if got := (*seen)[0]; got.class != fleetreport.ClassGitHubCredentialsRejected ||
		got.key != fleetreport.LogFedKeyPrefix+githubInstallationSuspendedKey {
		t.Fatalf("observed = %+v, want class %q key %q", got,
			fleetreport.ClassGitHubCredentialsRejected, githubInstallationSuspendedKey)
	}
	if !strings.Contains(out.String(), "could not list open PRs") {
		t.Fatalf("local log lost warning: %s", out.String())
	}
	logger.Warn("open-PR guard: could not list open PRs, admitting the claim on ledger evidence alone",
		"repo", "cc-deck/cc-deck", "issue", 13, "reason", "open-pr-listing-failed",
		"error", `Get "https://api.github.com/repos/cc-deck/cc-deck/pulls?state=open": dial tcp: read: network is unreachable`)
	if len(*seen) != 2 || (*seen)[1].class != fleetreport.ClassGitHubFetchTransient ||
		(*seen)[1].key != fleetreport.LogFedKeyPrefix+"open pr guard transport drop" {
		t.Fatalf("transport drop = %+v, want a transient fetch", *seen)
	}
}

func TestSentinelPacingSkipLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const detail = `website: list PRs: listing open PRs for supersession sweep in projectbluefin/website: Get "https://api.github.com/repos/projectbluefin/website/pulls?per_page=100&state=open": github pacing: slot would miss request deadline: context deadline exceeded`
	for range 16 {
		logger.Warn("sentinel sweep: PR skipped", "detail", detail)
	}
	if len(*seen) != 0 {
		t.Fatalf("pacing skips produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 16 {
		t.Fatalf("wrapped handler saw %d records, want 16", n)
	}
	logger.Warn("sentinel sweep: PR skipped", "detail", "website: permission denied")
	logger.Warn("another warning", "detail", detail)
	if len(*seen) != 2 {
		t.Fatalf("other failures must remain reportable: %+v", *seen)
	}
}

// #25641: GitHub answering 502/503/504 while the sentinel lists a repository's
// open PRs stays in local logs; a 500 or another skip still reports.
func TestSentinelUpstreamUnavailableSkipLogsWithoutFleetReport(t *testing.T) {
	const detail = `buzzsaw: list PRs: listing open PRs for supersession sweep in example-org/buzzsaw: GET https://api.github.com/repos/example-org/buzzsaw/pulls?per_page=100&state=open: 503  []`
	for _, code := range []string{"502", "503", "504"} {
		logger, seen, out := newFeed(t)
		for range 16 {
			logger.Warn("sentinel sweep: PR skipped", "detail", strings.Replace(detail, ": 503 ", ": "+code+" ", 1))
		}
		if len(*seen) != 0 {
			t.Fatalf("%s skips produced observations: %+v", code, *seen)
		}
		if n := strings.Count(out.String(), "\n"); n != 16 {
			t.Fatalf("%s: wrapped handler saw %d records, want 16", code, n)
		}
	}
	logger, seen, _ := newFeed(t)
	logger.Warn("sentinel sweep: PR skipped", "detail", strings.Replace(detail, ": 503 ", ": 500 ", 1))
	logger.Warn("sentinel sweep: PR skipped", "detail", "o/r#503: permission denied")
	if len(*seen) != 2 {
		t.Fatalf("other skips must remain reportable: %+v", *seen)
	}
}

// #26236: the worker-route guard logs a route's 5xx with the underlying error
// under detail, so a GitHub pacing refusal or a gateway 502/503/504 behind the
// verdict route's 502 stays in local logs; a panic or another 5xx cause still
// reports. The pacing detail is the one the guard logged live (502 answers in
// 10 minutes during one caution window).
func TestWorkerRouteTransientFailureLogsWithoutFleetReport(t *testing.T) {
	const pacing = `could not read the PR: Get "https://api.github.com/repos/hivecommons/pluk/pulls/712": github pacing: slot would miss request deadline: context deadline exceeded`
	const gateway = `could not read the PR: Get "https://api.github.com/repos/hivecommons/pluk/pulls/712": 502 Bad Gateway []`
	for _, tc := range []struct{ name, detail string }{
		{"pacing refusal", pacing},
		{"gateway 502", gateway},
		{"gateway 503", strings.Replace(gateway, ": 502 ", ": 503 ", 1)},
		{"gateway 504", strings.Replace(gateway, ": 502 ", ": 504 ", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for range 16 {
				logger.Error("worker route answered 5xx",
					"route", "POST /api/contribute/review-verdict", "status", 502,
					"reason", "record_failed", "detail", tc.detail,
					"instance", "clanker-reviewer-worker-1", "login", "someone", "duration_ms", 0.319)
			}
			if len(*seen) != 0 {
				t.Fatalf("transient %s answers produced observations: %+v", tc.name, *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 16 {
				t.Fatalf("%s: wrapped handler saw %d records, want 16", tc.name, n)
			}
		})
	}
	logger, seen, _ := newFeed(t)
	logger.Error("worker route answered 5xx",
		"route", "POST /api/contribute/review-verdict", "status", 502,
		"reason", "record_failed", "detail", "no PR reader configured",
		"instance", "clanker-reviewer-worker-1", "login", "someone", "duration_ms", 0.1)
	logger.Error("worker route answered 5xx",
		"route", "POST /api/contribute/worker-presence", "status", 500,
		"reason", "internal_error", "detail", "panic: runtime error: index out of range [3] with length 1",
		"instance", "clanker-reviewer-worker-1", "login", "someone", "duration_ms", 1.2)
	logger.Error("worker route answered 5xx",
		"route", "GET /api/contribute/role-work", "status", 500,
		"reason", "review_state_unreadable", "detail", "review-verdicts.json: permission denied",
		"instance", "clanker-reviewer-worker-1", "login", "someone", "duration_ms", 2.5)
	logger.Error("another error", "detail", pacing)
	if len(*seen) != 4 {
		t.Fatalf("other worker-route failures must remain reportable: %+v", *seen)
	}
}

// #15906: the per-head review cap suppressing a duplicate comment is expected.
func TestReviewCommentCappedLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 8; i++ {
		logger.Warn("review-request watcher: comment suppressed by per-head cap, verdict recorded",
			"agent", "reviewer", "repo", "hivecommons/hive", "number", 15895,
			"reason", "head 20854a8 already carries 1 hive review(s) (limit 1)")
	}
	if len(*seen) != 0 {
		t.Errorf("produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 8 {
		t.Errorf("wrapped handler saw %d records, want 8", n)
	}
}

// #21060: the review-verdict relay's PR read failing repeatedly is a transient
// GitHub fetch (low, log-fed), not unclassified_error_repeated. The WARN now
// carries the error, so the shared filters still run first: a throttled 403/429
// stays local and a 401 stays local under github_credentials_rejected.
func TestReviewVerdictPRFetchFailureFeedClass(t *testing.T) {
	const msg = "review-request watcher: could not fetch PR to bind verdict head and body digest"
	cases := []struct {
		name  string
		err   string
		class string
	}{
		{"404 not found", "GET https://api.github.com/repos/projectbluefin/ps-printer-app/pulls/272: 404 Not Found []", fleetreport.ClassGitHubFetchTransient},
		{"credentials", "GET https://api.github.com/repos/o/r/pulls/1: 401 Bad credentials []", fleetreport.ClassGitHubCredentialsRejected},
		{"rate limited", "GET https://api.github.com/repos/o/r/pulls/1: 403 API rate limit exceeded for installation ID 1. []", ""},
		{"gateway 502", "GET https://api.github.com/repos/o/r/pulls/1: 502 Bad Gateway []", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, _ := newFeed(t)
			logger.Warn(msg, "repo", "projectbluefin/ps-printer-app", "number", 272, "error", tc.err)
			if tc.class == "" {
				if len(*seen) != 0 {
					t.Fatalf("produced observations: %+v", *seen)
				}
				return
			}
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observed = %+v, want one %s observation", *seen, tc.class)
			}
			if !strings.Contains((*seen)[0].diagnostics, "error=") {
				t.Errorf("diagnostics %q drop the error detail", (*seen)[0].diagnostics)
			}
		})
	}
}

func TestWatchedRepoIssuesProbeFailureFeedClass(t *testing.T) {
	const msg = "could not check watched repo has_issues"
	cases := []struct {
		name  string
		err   string
		class string
	}{
		{"unexpected EOF", `Get "https://api.github.com/repos/o/r": unexpected EOF`, fleetreport.ClassGitHubFetchTransient},
		{"credentials", "GET https://api.github.com/repos/o/r: 401 Bad credentials []", fleetreport.ClassGitHubCredentialsRejected},
		{"rate limited", "GET https://api.github.com/repos/o/r: 403 API rate limit exceeded for installation ID 1. []", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			logger.Warn(msg, "repo", "o/r", "error", tc.err)
			if !strings.Contains(out.String(), msg) {
				t.Fatalf("local log lost warning: %s", out.String())
			}
			if tc.class == "" {
				if len(*seen) != 0 {
					t.Fatalf("produced observations: %+v", *seen)
				}
				return
			}
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observed = %+v, want one %s observation", *seen, tc.class)
			}
			if !strings.Contains((*seen)[0].diagnostics, "error=") {
				t.Errorf("diagnostics %q drop the error detail", (*seen)[0].diagnostics)
			}
		})
	}
}

// #21087: the review-thread monitor's per-PR fetch WARN is a transient GitHub
// fetch (low, log-fed), not unclassified_error_repeated. The shared filters
// still run first: a 401 stays local under github_credentials_rejected and a
// throttled answer is dropped. (A PR that is simply gone no longer reaches the
// feed at all: CollectReviewThreads skips it before logging.)
func TestReviewThreadMonitorFetchFailureFeedClass(t *testing.T) {
	const msg = "review-thread monitor: thread fetch failed, PR skipped this pass"
	cases := []struct {
		name  string
		err   string
		class string
	}{
		{"graphql not found", "graphql: NOT_FOUND: Could not resolve to a PullRequest with the number of 91.", fleetreport.ClassGitHubFetchTransient},
		{"graphql internal", "graphql: INTERNAL: Something went wrong while executing your query.", fleetreport.ClassGitHubFetchTransient},
		{"credentials", "POST https://api.github.com/graphql: 401 Bad credentials []", fleetreport.ClassGitHubCredentialsRejected},
		{"rate limited", "POST https://api.github.com/graphql: 403 API rate limit exceeded for installation ID 1. []", ""},
		{"gateway 502", "POST https://api.github.com/graphql: 502 Bad Gateway []", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, _ := newFeed(t)
			logger.Warn(msg, "repo", "hivecommons/hive", "number", 91, "error", tc.err)
			if tc.class == "" {
				if len(*seen) != 0 {
					t.Fatalf("produced observations: %+v", *seen)
				}
				return
			}
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observed = %+v, want one %s observation", *seen, tc.class)
			}
		})
	}
}

// hivecommons/hive#21335: a proxy-UID caller claiming a UID-isolated agent is a
// designed refusal and must not file a gateway issue, while other refusal
// reasons keep reporting.
func TestInferenceProxyUIDClaimRefusalNotReported(t *testing.T) {
	now := time.Date(2026, 12, 4, 11, 10, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&bytes.Buffer{}, nil), tr.Observe))
	const msg = "inference request from unidentified caller refused"
	for i := 0; i < 10; i++ {
		logger.Warn(msg, "remote", "127.0.0.1:44102", "method", "POST", "path", "/v1/messages", "reason", "proxy_uid_claims_isolated_agent", "uid", 1001, "claimed", "reviewer", "has_api_key", true)
		now = now.Add(time.Second)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("designed proxy-uid claim refusal produced evidence: %+v", ev)
	}
	for i := 0; i < 5; i++ {
		logger.Warn(msg, "remote", "127.0.0.1:44102", "method", "POST", "path", "/v1/messages", "reason", "uid_not_mapped", "uid", 1001, "has_api_key", true)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassInferenceCallerUnknown {
		t.Fatalf("uid_not_mapped refusals = %+v", ev)
	}
}

// hivecommons/hive#24122: a translator refusal because no UID map was loaded is
// a deployment shape (as for the GitHub write path, #20496) and must not file a
// gateway issue, while per-request reasons keep reporting.
func TestInferenceNoUIDMapRefusalNotReported(t *testing.T) {
	now := time.Date(2026, 12, 15, 15, 12, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "inference request from unidentified caller refused"
	for i := 0; i < 10; i++ {
		logger.Warn(msg, "remote", "127.0.0.1:53712", "method", "POST", "path", "/v1/messages", "reason", "no_uid_map", "has_api_key", true)
		now = now.Add(time.Second)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("no_uid_map refusal produced evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	for i := 0; i < 5; i++ {
		logger.Warn(msg, "remote", "127.0.0.1:53712", "method", "POST", "path", "/v1/messages", "reason", "socket_owner_unresolved", "error", "port not found", "has_api_key", true)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassInferenceCallerUnknown || ev[0].Count != 5 {
		t.Fatalf("socket_owner_unresolved refusals = %+v", ev)
	}
}

// hivecommons/hive#21308: the destination guard refusing a tunnel to a private
// address is designed policy and must not file a fleet issue, while refusals of
// other address classes keep reporting.
func TestPrivateTunnelRefusalNotReported(t *testing.T) {
	for _, msg := range []string{
		"proxy: CONNECT refused — destination is not globally routable",
		"proxy: transparent tunnel refused — destination is not globally routable",
	} {
		now := time.Date(2026, 12, 4, 4, 40, 0, 0, time.UTC)
		tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
		var out bytes.Buffer
		logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
		for i := 0; i < 10; i++ {
			logger.Warn(msg, "agent", "scanner", "host", "172.30.0.1:443", "target", "172.30.0.1:443", "class", "private")
			now = now.Add(time.Second)
		}
		if ev := tr.Evidence(); len(ev) != 0 {
			t.Fatalf("%q: private refusal produced evidence: %+v", msg, ev)
		}
		if n := strings.Count(out.String(), "\n"); n != 10 {
			t.Fatalf("%q: wrapped handler saw %d records, want 10", msg, n)
		}
		for i := 0; i < 5; i++ {
			logger.Warn(msg, "agent", "scanner", "host", "169.254.169.254:80", "target", "169.254.169.254:80", "class", "link-local")
		}
		if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassProxyTunnelRefused || ev[0].Count != 5 {
			t.Fatalf("%q: link-local refusals = %+v", msg, ev)
		}
	}
}

// hivecommons/hive#22499: a plain HTTP forward refused for a private address
// (an in-cluster host the operator wired up) is designed policy and must not
// file a fleet issue, while link-local refusals (cloud metadata) keep
// reporting.
func TestPrivatePlainForwardRefusalNotReported(t *testing.T) {
	const msg = "proxy: plain HTTP forward refused \u2014 destination is not globally routable"
	now := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	for i := 0; i < 10; i++ {
		logger.Warn(msg, "agent", "scanner", "method", "GET", "url", "http://10.0.0.5:8080/mcp", "target", "10.0.0.5:8080", "class", "private")
		now = now.Add(time.Second)
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("private plain-forward refusal produced evidence: %+v", ev)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	for i := 0; i < 5; i++ {
		logger.Warn(msg, "agent", "scanner", "method", "GET", "url", "http://169.254.169.254/latest/meta-data/", "target", "169.254.169.254:80", "class", "link-local")
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassProxyPlainForwardRefused || ev[0].Count != 5 {
		t.Fatalf("link-local plain-forward refusals = %+v", ev)
	}
}

// #15333: keep repeated translator identity refusals visible under their own
// gateway class, without treating them as backend credential failures.
func TestInferenceCallerUnidentifiedFeedThresholdAndClear(t *testing.T) {
	now := time.Date(2026, 10, 29, 6, 26, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	const msg = "inference request from unidentified caller refused"
	warn := func() {
		logger.Warn(msg, "remote", "127.0.0.1:47724", "method", "POST", "path", "/v1/messages")
	}
	for i := 0; i < 4; i++ {
		warn()
		now = now.Add(time.Minute)
		if ev := tr.Evidence(); len(ev) != 0 {
			t.Fatalf("below threshold produced evidence: %+v", ev)
		}
	}
	warn()
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassInferenceCallerUnknown || ev[0].Count != 5 || ev[0].Severity != "medium" || ev[0].Component != "inference-gateway" {
		t.Fatalf("repeated identity refusals = %+v", ev)
	}
	for _, want := range []string{"remote=127.0.0.1:47724", "method=POST", "path=/v1/messages"} {
		if !strings.Contains(ev[0].Diagnostics, want) {
			t.Errorf("diagnostics %q missing %q", ev[0].Diagnostics, want)
		}
	}
	if n := strings.Count(out.String(), "\n"); n != 5 {
		t.Fatalf("wrapped handler saw %d records, want 5", n)
	}
	now = now.Add(21 * time.Minute)
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("idle identity refusals still reported: %+v", ev)
	}
	cleared := tr.TakeCleared()
	if len(cleared) != 1 || cleared[0].Class != fleetreport.ClassInferenceCallerUnknown {
		t.Fatalf("cleared = %+v", cleared)
	}
	// Other translator failures must still reach their existing classes.
	logger2, seen, _ := newFeed(t)
	logger2.Warn("inference upstream failed")
	logger2.Warn("inference no route", "agent", "scanner")
	if len(*seen) != 2 || (*seen)[0].class != fleetreport.ClassInferenceUpstreamError || (*seen)[1].class != fleetreport.ClassInferenceNoRoute {
		t.Fatalf("unrelated inference failures = %+v", *seen)
	}
}

func TestInferenceBackendAuthFailureFeed(t *testing.T) {
	now := time.Date(2026, 11, 16, 22, 4, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	for i := range 5 {
		logger.Warn("inference backend auth failure", "agent", "scanner", "backend", "litellm", "status", 401)
		if ev := tr.Evidence(); i < 4 && len(ev) != 0 {
			t.Fatalf("premature report: %+v", ev)
		}
		now = now.Add(time.Minute)
	}
	ev := tr.Evidence()
	if len(ev) != 1 || ev[0].Class != fleetreport.ClassInferenceBackendAuthFailure || ev[0].Count != 5 || ev[0].Severity != "high" || ev[0].Component != "backend-auth" {
		t.Fatalf("auth failure evidence = %+v", ev)
	}
	now = now.Add(21 * time.Minute)
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("idle auth failure still reported: %+v", ev)
	}
	if cleared := tr.TakeCleared(); len(cleared) != 1 || cleared[0].Class != fleetreport.ClassInferenceBackendAuthFailure {
		t.Fatalf("cleared = %+v", cleared)
	}
}

// #15986: a watchdog stall caused by a provider inference block (429
// budget_exceeded) is upstream backpressure, not an unclassified defect.
func TestInferenceBlockedStallLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	for i := 0; i < 10; i++ {
		logger.Warn("watchdog: agent not producing", "agent", "dedupe",
			"detail", `blocked: inference (rate_limit): API Error: Request rejected (429) {"error":{"type":"budget_exceeded"}}`)
	}
	if len(*seen) != 0 {
		t.Errorf("produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Errorf("wrapped handler saw %d records, want 10", n)
	}

	logger, seen, _ = newFeed(t)
	logger.Warn("watchdog: agent not producing", "agent", "dedupe", "detail", "no production evidence for 2h0m0s")
	if len(*seen) != 1 {
		t.Fatalf("other stalls must remain reportable: %+v", *seen)
	}
}

// #16844: a GitHub 5xx on the review POST is retried with backoff by design.
func TestReviewRetryServerErrorLogsWithoutFleetReport(t *testing.T) {
	const msg = "review-request watcher: review failed, will retry with backoff"
	errOf := func(code string) string {
		return "effect outcome uncertain, reconciliation required: POST https://api.github.com/repos/hivecommons/hive/pulls/16830/reviews: " + code + "  []"
	}
	cases := []struct {
		name string
		msg  string
		err  string
		want int
	}{
		{"500", msg, errOf("500"), 0},
		{"502", msg, errOf("502"), 0},
		{"503", msg, errOf("503"), 0},
		{"403", msg, errOf("403"), 8},
		{"422", msg, errOf("422"), 8},
		{"non-http error", msg, "boom", 8},
		{"other message", "review-request watcher: review quarantined", errOf("500"), 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for i := 0; i < 8; i++ {
				logger.Warn(tc.msg, "repo", "hivecommons/hive", "number", 16830, "error", tc.err)
			}
			if tc.want == 0 && len(*seen) != 0 {
				t.Errorf("produced observations: %+v", *seen)
			}
			if tc.want != 0 && len(*seen) == 0 {
				t.Errorf("must remain reportable")
			}
			if n := strings.Count(out.String(), "\n"); n != 8 {
				t.Errorf("wrapped handler saw %d records, want 8", n)
			}
		})
	}
}

func TestStageLabelGitHubDNSFailureFeedClass(t *testing.T) {
	const pr = "stage labels: write failed"
	const issue = "issue stage labels: write failed"
	const dns = `stage engine: write tuna-os/Tavern#414: Get "https://api.github.com/repos/tuna-os/Tavern/issues/414": dial tcp: lookup api.github.com on 10.89.0.1:53: server misbehaving`
	for _, tc := range []struct {
		name, msg, err, class string
		bound                 bool
	}{
		{"pr", pr, dns, fleetreport.ClassGitHubFetchTransient, false},
		{"issue bound error", issue, dns, fleetreport.ClassGitHubFetchTransient, true},
		{"other message", "other failure", dns, fleetreport.ClassUnclassifiedRepeated, false},
		{"other host", pr, strings.ReplaceAll(dns, "api.github.com", "example.com"), fleetreport.ClassUnclassifiedRepeated, false},
		{"other dns failure", pr, strings.Replace(dns, "server misbehaving", "no such host", 1), fleetreport.ClassUnclassifiedRepeated, false},
		{"other error", issue, "write failed", fleetreport.ClassUnclassifiedRepeated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			if tc.bound {
				logger = logger.With("error", tc.err)
				logger.Warn(tc.msg)
			} else {
				logger.Warn(tc.msg, "error", tc.err)
			}
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observations = %+v, want class %s", *seen, tc.class)
			}
			if !strings.Contains(out.String(), tc.msg) || !strings.Contains((*seen)[0].diagnostics, tc.err) {
				t.Fatalf("lost error detail: log=%s observation=%+v", out.String(), (*seen)[0])
			}
		})
	}
}

func TestUnparkListingGitHubFailureFeedClass(t *testing.T) {
	const msg = "unpark sweep: listing open issues failed, continuing with the next repository"
	const dns = `listing open issues for hanthor/tuna-installer-xfce: Get "https://api.github.com/repos/hanthor/tuna-installer-xfce/issues?per_page=100&state=open": dial tcp: lookup api.github.com on 10.89.0.1:53: server misbehaving`
	const tlsTimeout = `listing open issues for o/r: Get "https://api.github.com/repos/o/r/issues?per_page=100&state=open": net/http: TLS handshake timeout`
	for _, tc := range []struct {
		name, msg, err, class string
		bound                 bool
	}{
		{"dns servfail", msg, dns, fleetreport.ClassGitHubFetchTransient, false},
		{"bound error", msg, dns, fleetreport.ClassGitHubFetchTransient, true},
		{"tls handshake timeout", msg, tlsTimeout, fleetreport.ClassGitHubFetchTransient, false},
		{"bound tls handshake timeout", msg, tlsTimeout, fleetreport.ClassGitHubFetchTransient, true},
		{"tls timeout on other host", msg, strings.Replace(tlsTimeout, "api.github.com", "example.com", 1), fleetreport.ClassUnclassifiedRepeated, false},
		{"tls timeout in other warning", "other failure", tlsTimeout, fleetreport.ClassUnclassifiedRepeated, false},
		{"tls certificate error", msg, strings.Replace(tlsTimeout, "net/http: TLS handshake timeout", "tls: failed to verify certificate: x509: certificate signed by unknown authority", 1), fleetreport.ClassUnclassifiedRepeated, false},
		{"other message", "other failure", dns, fleetreport.ClassUnclassifiedRepeated, false},
		{"other host", msg, strings.ReplaceAll(dns, "api.github.com", "example.com"), fleetreport.ClassUnclassifiedRepeated, false},
		{"other dns failure", msg, strings.Replace(dns, "server misbehaving", "no such host", 1), fleetreport.ClassUnclassifiedRepeated, false},
		{"other error", msg, "listing open issues for hanthor/tuna-installer-xfce: GET https://api.github.com/repos/hanthor/tuna-installer-xfce/issues: 404 Not Found []", fleetreport.ClassUnclassifiedRepeated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			if tc.bound {
				logger = logger.With("error", tc.err)
				logger.Warn(tc.msg, "repo", "tuna-installer-xfce")
			} else {
				logger.Warn(tc.msg, "repo", "tuna-installer-xfce", "error", tc.err)
			}
			if len(*seen) != 1 || (*seen)[0].class != tc.class {
				t.Fatalf("observations = %+v, want class %s", *seen, tc.class)
			}
			if !strings.Contains(out.String(), tc.msg) || !strings.Contains((*seen)[0].diagnostics, tc.err) {
				t.Fatalf("lost error detail: log=%s observation=%+v", out.String(), (*seen)[0])
			}
		})
	}
}

// #19889 / #19887: a GitHub 5xx on a PR or issue stage-label write is
// reconciled on the next sweep.
func TestStageLabelServerErrorLogsWithoutFleetReport(t *testing.T) {
	const prMsg = "stage labels: write failed"
	const issueMsg = "issue stage labels: write failed"
	errOf := func(code string) string {
		return "stage engine: write projectbluefin/finpilot#794: effect outcome uncertain, reconciliation required: DELETE https://api.github.com/repos/projectbluefin/finpilot/issues/794/labels/stage%2F090-ready-for-human-merge: " + code + "  []"
	}
	cases := []struct {
		name string
		msg  string
		err  string
		want int
	}{
		{"pr 500", prMsg, errOf("500"), 0},
		{"pr 502", prMsg, errOf("502"), 0},
		{"pr 503", prMsg, errOf("503"), 0},
		{"issue 500", issueMsg, errOf("500"), 0},
		{"issue 504", issueMsg, errOf("504"), 0},
		{"pr 403", prMsg, errOf("403"), 8},
		{"pr 422", prMsg, errOf("422"), 8},
		{"issue 404", issueMsg, errOf("404"), 8},
		{"non-label 500", prMsg, "stage engine: read: GET https://api.github.com/repos/o/r/issues/1: 500  []", 8},
		{"non-http error", prMsg, "boom", 8},
		{"other message", "stage labels: sweep interrupted", errOf("500"), 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for i := 0; i < 8; i++ {
				logger.Warn(tc.msg, "repo", "projectbluefin/finpilot", "pr", 794, "stage", "050-review-pending", "error", tc.err)
			}
			if tc.want == 0 && len(*seen) != 0 {
				t.Errorf("produced observations: %+v", *seen)
			}
			if tc.want != 0 && len(*seen) == 0 {
				t.Errorf("must remain reportable")
			}
			if n := strings.Count(out.String(), "\n"); n != 8 {
				t.Errorf("wrapped handler saw %d records, want 8", n)
			}
		})
	}
}

// #17103 / #17142: the stage dampener and the stage engine's reversal guard
// suppressing a flap are designed behaviour.
func TestStageDampenerSuppressionLogsWithoutFleetReport(t *testing.T) {
	cases := []struct {
		msg   string
		attrs []any
	}{
		{"stage transition suppressed by dampener", []any{"key", "hivecommons/hive#17073", "head", "abc",
			"from", "071-needs-author", "to", "050-review-pending", "reason", "base-refresh:queued-behind#17048"}},
		{"stage flap suppressed", []any{"ref", "hivecommons/hive#17139", "head", "16a0c0c",
			"from", "060-reviewed", "to", "050-review-pending", "reason", "base-refresh:queued-behind#17109"}},
	}
	for _, tc := range cases {
		t.Run(tc.msg, func(t *testing.T) {
			logger, seen, out := newFeed(t)
			for range 12 {
				logger.Warn(tc.msg, tc.attrs...)
			}
			if len(*seen) != 0 {
				t.Errorf("produced observations: %+v", *seen)
			}
			if n := strings.Count(out.String(), "\n"); n != 12 {
				t.Errorf("wrapped handler saw %d records, want 12", n)
			}
		})
	}
}

func TestGHCRTokenTimeoutStaysInLog(t *testing.T) {
	logger, seen, out := newFeed(t)
	timeout := `Get "https://ghcr.io/token?scope=repository:hivecommons/hive:pull": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`
	for i := 0; i < 10; i++ {
		logger.Warn("channel resolve: GHCR token request failed", "repo", "hivecommons/hive", "error", timeout)
	}
	if len(*seen) != 0 {
		t.Fatalf("GHCR token timeout was observed for fleet reporting (#18824): %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn("channel resolve: GHCR token request failed", "repo", "hivecommons/hive", "error", `Get "https://ghcr.io/token?scope=repository:hivecommons/hive:pull": dial tcp: lookup ghcr.io: no such host`)
	if len(*seen) != 1 {
		t.Fatalf("non-timeout GHCR failure must stay reportable, observed %+v", *seen)
	}
}

// #19706: a proactive App-token refresh that times out while the cached token
// is still valid is retried on a backoff; it is not a hive defect.
func TestAppTokenRefreshTimeoutStaysInLog(t *testing.T) {
	const msg = "github app token proactive refresh failed; serving still-valid cached token"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "expires_at", "2026-11-24T15:10:55Z", "installation_id", 148549259,
			"error", errors.New("creating installation token: context deadline exceeded"))
	}
	if len(*seen) != 0 {
		t.Fatalf("App token refresh timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "installation_id", 148549259, "error", "creating installation token: POST https://api.github.com/app/installations/148549259/access_tokens: 401 A JSON web token could not be decoded []")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout refresh failure must stay reportable, observed %+v", *seen)
	}
}

// #20552: a trajectory review whose LLM endpoint times out fails open and is
// retried on the next pass; it is not a hive defect.
func TestTrajectoryReviewTimeoutStaysInLog(t *testing.T) {
	const msg = "trajectory review error"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "agent", "ci-maintainer",
			"err", `review request failed: Post "https://llm.example/v1/chat/completions": context deadline exceeded`)
	}
	if len(*seen) != 0 {
		t.Fatalf("trajectory review timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	for _, code := range []string{"502", "503", "504"} {
		for range 10 {
			logger.Warn(msg, "agent", "operations", "err", "reviewer returned "+code)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("trajectory reviewer 502/503/504 was observed for fleet reporting: %+v", *seen)
	}
	logger.Warn(msg, "agent", "ci-maintainer", "err", "review request failed: status 401: invalid api key")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout trajectory review failure must stay reportable, observed %+v", *seen)
	}
}

// #22098: a pr-gate commit status write that times out is retried on the next
// gate pass; it is not a hive defect.
func TestPRGateStatusPostTimeoutStaysInLog(t *testing.T) {
	const msg = "pr-gate: status post failed"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "repo", "o/r", "head", "9c755730ec6c4bbe88180cb80d5bbf2ad3fe23b7",
			"context", "verify PR contents", "error", errors.New("context deadline exceeded"))
	}
	if len(*seen) != 0 {
		t.Fatalf("pr-gate status post timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "repo", "o/r", "head", "abc", "context", "verify PR contents",
		"error", "POST https://api.github.com/repos/o/r/statuses/abc: 422 No commit found for SHA: abc []")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout pr-gate status post failure must stay reportable, observed %+v", *seen)
	}
}

// #22160: the fork-head canary logs the same timed-out gate write; it is
// retried on the next gate pass like the gate's own WARN.
func TestPRGateCanaryWriteTimeoutStaysInLog(t *testing.T) {
	const msg = "pr-gate: canary: a gate status write failed"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "origin", "same-repo", "repo", "o/r", "number", 1, "head", "d7bb00216941e510765914e924f2979f07db38a1",
			"context", "verify PR contents", "error", errors.New("context deadline exceeded"))
	}
	if len(*seen) != 0 {
		t.Fatalf("pr-gate canary write timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "origin", "fork", "repo", "o/r", "number", 1, "head", "abc", "context", "verify PR contents",
		"error", "POST https://api.github.com/repos/o/r/statuses/abc: 422 No commit found for SHA: abc []")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout pr-gate canary write failure must stay reportable, observed %+v", *seen)
	}
}

// #26039: a gate PR re-read that times out posts nothing, and the next event
// or the backstop sweep covers the head; it is not a hive defect.
func TestPRGateRereadTimeoutStaysInLog(t *testing.T) {
	const msg = "pr-gate: could not re-read the PR head, nothing posted"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "repo", "hivecommons/hive", "number", 26035, "error", errors.New("context deadline exceeded"))
	}
	if len(*seen) != 0 {
		t.Fatalf("pr-gate re-read timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "repo", "hivecommons/hive", "number", 26035,
		"error", "GET https://api.github.com/repos/hivecommons/hive/pulls/26035: 404 Not Found []")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout pr-gate re-read failure must stay reportable, observed %+v", *seen)
	}
}

// #27593: a forge CI read that times out leaves the PR "CI unknown" (fail
// closed) and the next enumeration pass reads it again; it is not a hive defect.
func TestForgePRStateReadTimeoutStaysInLog(t *testing.T) {
	const msg = "forge enumeration: could not read pull request CI or mergeability; leaving it unknown"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "repo", "guinea-pig", "pr", 13188, "error",
			errors.New(`forgejo: commit statuses guinea-pig@abc: Get "https://forge.example/api/v1/repos/o/r/commits/abc/status": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`))
	}
	if len(*seen) != 0 {
		t.Fatalf("forge CI read timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "repo", "guinea-pig", "pr", 13188, "error",
		"forgejo: commit statuses guinea-pig@abc: unexpected status 500 Internal Server Error")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout forge read failure must stay reportable, observed %+v", *seen)
	}
}

// #27609: a forge merged-PR list that times out is retried by the next
// close-on-merge sweep; it is not a hive defect.
func TestForgeMergedListTimeoutStaysInLog(t *testing.T) {
	const msg = "forgejo close-on-merge: listing merged pull requests failed"
	logger, seen, out := newFeed(t)
	for range 10 {
		logger.Warn(msg, "repo", "guinea-pig", "error",
			errors.New(`forgejo: list closed pull requests guinea-pig: request to /repos/o/r/pulls: Get "https://forge.example/api/v1/repos/o/r/pulls?state=closed": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`))
	}
	if len(*seen) != 0 {
		t.Fatalf("forge merged-PR list timeout was observed for fleet reporting: %+v", *seen)
	}
	if n := strings.Count(out.String(), "\n"); n != 10 {
		t.Fatalf("wrapped handler saw %d records, want 10", n)
	}
	logger.Warn(msg, "repo", "guinea-pig", "error",
		"forgejo: list closed pull requests guinea-pig: unexpected status 500 Internal Server Error")
	if len(*seen) != 1 {
		t.Fatalf("non-timeout list failure must stay reportable, observed %+v", *seen)
	}
}

// #19407: an unresolved-conversation refusal of the native enqueue is a normal not-ready state.
func TestUnresolvedConversationsSkipLogsWithoutFleetReport(t *testing.T) {
	const refusal = "effect outcome uncertain, reconciliation required: graphql: UNPROCESSABLE: Pull request All comments must be resolved."
	cases := []struct {
		name string
		args []any
		want int
	}{
		{"unresolved comments", []any{"repo", "ps-printer-app", "pr", 221, "reason", "native-merge-queue-enqueue", "error", refusal}, 0},
		{"other enqueue error", []any{"repo", "ps-printer-app", "pr", 221, "reason", "native-merge-queue-enqueue", "error", "graphql: boom"}, 8},
		{"other reason", []any{"repo", "ps-printer-app", "pr", 221, "reason", "status-check", "error", refusal}, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, seen, _ := newFeed(t)
			for i := 0; i < 8; i++ {
				logger.Warn("contributor-lane automerge sweep skipped PR", tc.args...)
			}
			if len(*seen) != tc.want {
				t.Fatalf("observations = %d, want %d: %+v", len(*seen), tc.want, *seen)
			}
		})
	}
}

func TestPRRequestPolicyRejectedStaysInLogsWithoutFleetReport(t *testing.T) {
	logger, seen, out := newFeed(t)
	const msg = "pr-request watcher: REJECTED (policy)"
	for range 6 {
		logger.Warn(msg, "gate", "claim", "reason", "title claims test but diff contains no test file")
	}
	if len(*seen) != 0 {
		t.Fatalf("policy rejections produced observations: %+v", *seen)
	}
	if n := strings.Count(out.String(), "REJECTED (policy)"); n != 6 {
		t.Fatalf("local logs lost the rejection: got %d, want 6: %s", n, out.String())
	}
	logger.Error(msg, "gate", "claim")
	if len(*seen) != 1 {
		t.Fatalf("error-level records must remain reportable: %+v", *seen)
	}
}

// hivecommons/hive#21438: a platform refusing the bot's join (a missing Discord
// permission) is the operator's to fix and must not file an issue, while other
// join failures keep reporting.
func TestMeetingJoinBlockedStaysInLogs(t *testing.T) {
	now := time.Date(2026, 12, 4, 20, 24, 0, 0, time.UTC)
	tr := fleetreport.NewRuntimeTracker(func() time.Time { return now })
	var out bytes.Buffer
	logger := slog.New(NewWithObserver(slog.NewJSONHandler(&out, nil), tr.Observe))
	messages := []string{"[meetings] approving a platform join request failed", "[meetings] auto-approving join request"}
	for _, msg := range messages {
		for i := 0; i < 10; i++ {
			logger.Warn(msg, "error", errors.New("quorum meeting.join: blocked: the bot has no permission to connect to that voice channel: missing View Channel"))
			now = now.Add(time.Second)
		}
	}
	if ev := tr.Evidence(); len(ev) != 0 {
		t.Fatalf("blocked join produced evidence: %+v", ev)
	}
	if !strings.Contains(out.String(), "missing View Channel") {
		t.Fatalf("blocked join warning missing from local log: %s", out.String())
	}
	for i := 0; i < 10; i++ {
		logger.Warn(messages[0], "error", errors.New("quorum meeting.join: upstream_error: tool reported failure without an error"))
		now = now.Add(time.Second)
	}
	if ev := tr.Evidence(); len(ev) != 1 || ev[0].Class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other join failures = %+v", ev)
	}
}

// #27475: a suspended App installation is the owner's to lift, so neither the
// publisher's write nor its recovery lookup is filed as a defect.
func TestSelfReportSuspendedInstallationStaysInLogs(t *testing.T) {
	logger, seen, out := newFeed(t)
	const suspended = "getting app token: creating installation token: 403 This installation has been suspended []"
	for _, msg := range []string{selfReportLookupFailedMessage, selfReportWriteFailedMessage} {
		for range 6 {
			logger.Warn(msg, "fingerprint", "fp-1", "error", suspended)
		}
	}
	if n := strings.Count(out.String(), "\n"); n != 12 {
		t.Fatalf("wrapped handler saw %d records, want 12", n)
	}
	if len(*seen) != 0 {
		t.Fatalf("suspended installation produced observations: %+v", *seen)
	}
	// Any other lookup failure stays reportable.
	logger.Warn(selfReportLookupFailedMessage, "fingerprint", "fp-1", "error", "403 Resource not accessible by integration []")
	if len(*seen) != 1 || (*seen)[0].class != fleetreport.ClassUnclassifiedRepeated {
		t.Fatalf("other lookup failures = %+v", *seen)
	}
}

// #28070: a tunnelled hive that is off, or a request its host's gate refuses,
// is not a hub defect; an unreachable connected tunnel stays reportable.
func TestHubTunnelExpectedFailureNotReported(t *testing.T) {
	logger, seen, _ := newFeed(t)
	const msg = "hub tunnel request failed"
	logger.Warn(msg, "hive", "byo-alice--home", "reason", "tunnel_offline", "error", nil)
	logger.Warn(msg, "hive", "byo-alice--home", "reason", "gate_rejected", "error", errors.New("no valid gate cookie"))
	if len(*seen) != 0 {
		t.Fatalf("expected tunnel failures produced observations: %+v", *seen)
	}
	logger.Warn(msg, "hive", "byo-alice--home", "reason", "tunnel_unreachable", "error", errors.New("EOF"))
	if len(*seen) != 1 {
		t.Fatalf("unreachable tunnel observations = %+v", *seen)
	}
}
