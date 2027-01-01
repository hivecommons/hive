package agent

import (
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
)

// loginPromptPatterns are substrings that indicate an agent is stuck on a
// login/authentication screen (Copilot text prompts, Claude Code OAuth flow,
// GitHub device flow). Each must be distinctive enough to never appear in
// ordinary agent output.
var loginPromptPatterns = []string{
	// A BARE "/login" is deliberately NOT here — it is handled separately by
	// lineHasLoginDirective below. "/login" alone is a substring of ordinary
	// agent output (an agent reviewing an auth route writes "POST /login"; a
	// CLI printing its slash-command list renders "/login" beside "/help"), and
	// matching it painted the 🔑 badge on agents that were authenticated and
	// mid-work.
	"sign in to use",
	"Sign in to use",
	"authenticate to use",
	"Authenticate to use",
	"log in to use",
	"Log in to use",
	"Not logged in",
	"not logged in",
	// Claude Code OAuth sign-in screen
	"Use the url below to sign in",
	"Paste code here if prompted",
	"Select login method",
	"/cai/oauth/authorize",
	"claude.ai/oauth/authorize",
	// GitHub device-flow screen (Copilot CLI)
	"Enter one-time code",
	"github.com/login/device",
	"github.com/settings/copilot",
	// Codex browser sign-in / device-code hand-off
	"Finish signing in via your browser",
	"auth.openai.com/oauth/authorize",
	"On a remote or headless machine? Press esc and choose Sign in with Device Code.",
	// Antigravity OAuth hand-off
	"accounts.google.com/o/oauth2/auth",
	"If you aren't automatically redirected, paste the authorization code below:",
	// OMP OAuth hand-off. The auth-code prompt is matched on its prefix: the
	// setup wizard renders it with no suffix and /login appends a
	// preset-dependent ", then press <key>:".
	"Complete login in your browser. If the browser cannot reach this machine",
	"Paste the authorization code (or full redirect URL)",
	// OMP first-run setup wizard sign-in step
	"Sign in to your providers",
	"Set up your providers",
	"Select provider to login",
	"Browser login:",
}

// fatalNetworkErrorPatterns are substrings that indicate a transient TLS or
// network failure killed the agent at startup. These errors leave the Copilot
// chrome visible (❯, / commands) so paneShowsCLIReady returns true, but the
// agent is dead and will never recover without a restart.
// FatalNetworkErrorPatterns is exported so prompt builders can assert their
// text never contains one: a prompt echoed into the pane that quotes one of
// these restarts the agent every time it pauses to think.
// The list itself is defined in the crux root package.
var FatalNetworkErrorPatterns = crux.FatalNetworkErrorPatterns()

// paneShowsFatalNetworkError returns true if any line contains a fatal
// TLS/network error pattern that requires an agent restart.
func paneShowsFatalNetworkError(lines []string) bool {
	for _, line := range lines {
		for _, pat := range FatalNetworkErrorPatterns {
			if strings.Contains(line, pat) {
				return true
			}
		}
	}
	return false
}

// copilotModelFallbackRe matches the Copilot CLI's startup banner when the
// id passed to --model is one the pinned CLI rejects, e.g.:
//
//	Model "claude-sonnet-5-5" from --model flag is not available. Using "claude-sonnet-5" instead.
//
// The CLI then silently runs the substituted model for the whole session
// with no further indication (#9927). copilotPinnedCLIModels/
// copilotCLIAcceptedModels (pkg/dashboard/cli_models.go,
// crux/copilot_models.go) keep the picker from offering an id this CLI
// rejects, but this is the defense-in-depth catch for a model that reaches
// --model some other way — a stale stored config from before #9933/#9943, a
// hand-edited hive.yaml, or a future CLI pin that drops support for a
// currently-accepted id. Matched case-sensitively: the CLI always quotes the
// ids verbatim, and a loose match risks tripping on an agent quoting this
// same sentence while discussing the bug.
var copilotModelFallbackRe = regexp.MustCompile(`Model "([^"]+)" from --model flag is not available\. Using "([^"]+)" instead\.`)

// paneShowsCopilotModelFallback reports the requested and actually-running
// model ids when the pane shows the Copilot CLI silently substituted a
// different model than the one configured (#9927). ok is false when no such
// banner is present.
func paneShowsCopilotModelFallback(lines []string) (requested, running string, ok bool) {
	for _, line := range lines {
		if m := copilotModelFallbackRe.FindStringSubmatch(line); m != nil {
			return m[1], m[2], true
		}
	}
	return "", "", false
}

// agentIsProducing reports whether an agent is still rendering output, and so
// vetoes the fatal-network restart in the poll loop.
//
// paneShowsFatalNetworkError matches on SCROLLBACK, so a hit may be an error
// the agent already recovered from and worked past — the same lesson
// transientAPIErrorPatterns documents below, which the fatal detector never
// learned. That detector's premise is that the agent is "visually ready but
// actually dead"; an agent whose pane changed moments ago is demonstrably
// alive, which refutes the premise. Restarting it does not recover anything,
// it destroys the turn in flight.
//
// Observed in production on the projectbluefin spoke: the reviewer emitted a
// generic "fetch failed" from one failed proxied call mid-turn, kept working,
// and was killed while streaming 22KB of output. It restarted 52 times and
// published no review for hours, because every restart landed mid-turn and
// the next turn met the same line still sitting in scrollback.
//
// Startup death is deliberately still caught: an agent that dies before
// producing anything has a static pane, so lastPaneChange does not advance
// and this returns false.
//
// A zero lastPaneChange means the pane has never been observed to change, so
// there is nothing to protect and the restart proceeds.
func agentIsProducing(lastPaneChange, now time.Time) bool {
	if lastPaneChange.IsZero() {
		return false
	}
	return now.Sub(lastPaneChange) < fatalNetworkProducingGraceSec*time.Second
}

// transientAPIErrorPatterns are substrings of API failures that a plain retry
// fixes (#4697). They are the OPPOSITE of FatalNetworkErrorPatterns above: the
// CLI survives, drops back to its idle prompt with the response truncated, and
// stays there until the next scheduled kick — which can be hours away. The
// session is alive with full context, so the remedy is a nudge, not a restart.
//
// Membership is deliberately narrow. Every pattern here must be an error where
// REPEATING THE SAME REQUEST CAN SUCCEED:
//
//   - a dropped/timed-out connection — the request never completed;
//   - 5xx and "overloaded" — the upstream failed this attempt, not this caller.
//
// Errors a retry cannot fix must NOT be listed, because nudging them loops the
// agent against a wall: 403/model-refusal (#4400) and quota exhaustion (#4583)
// are both excluded here AND re-checked at the call site via
// lineShowsUpstreamAuthorizationError / paneShowsQuotaExhausted, since Claude
// Code renders every API failure under the same "API Error:" prefix and a
// substring match alone cannot tell them apart.
var transientAPIErrorPatterns = []string{
	// The shape reported in #4697, observed repeatedly on a claude-backend
	// agent: the response is cut off mid-stream and the CLI returns to ❯.
	"connection lost mid-response",
	// Claude Code 2.1.x says "closed" where older builds said "lost"
	// (hivecommons/hive#7855). Same failure, same remedy.
	"connection closed mid-response",
	// Newer Claude Code wording for the same cut-off-mid-stream failure:
	// "API Error: Response stalled mid-stream. The response above may be
	// incomplete." Same remedy — the request never completed, so repeating
	// it can succeed.
	"stalled mid-stream",
	// And the wording reported in hivecommons/hive#9940: "API Error: the
	// response stopped arriving. The response above may be incomplete."
	// Same cut-off-mid-stream failure, no HTTP status, same remedy.
	"response stopped arriving",
	"connection error",
	"request timed out",
	"overloaded_error",
}

// 500/502/503/529 are retryable upstream failures; match them as whole tokens
// only, so unrelated request IDs or token counts under the same API-error chrome
// do not trip the watchdog.
var transientAPIErrorStatusRe = regexp.MustCompile(`\b(?:500|502|503|529)\b`)

// paneShowsTransientAPIError reports whether any line carries a retryable API
// failure. Pure over its input so the decision is table-testable without tmux;
// the call site supplies the VISIBLE pane tail rather than scrollback, so an
// error the agent already recovered from does not read as current.
//
// Two CLI shapes are recognized, because the two backends render failures
// differently and matching only one silently excluded the other: Claude Code
// prefixes with "API Error:", while the Copilot CLI reports
// copilotModelFailureMarker with a transport cause appended.
func paneShowsTransientAPIError(lines []string) bool {
	for _, line := range lines {
		lower := strings.ToLower(line)

		if strings.Contains(lower, copilotModelFailureMarker) {
			for _, pat := range copilotTransportErrorPatterns {
				if strings.Contains(lower, pat) {
					return true
				}
			}
			// A copilot model failure with no transport cause is not
			// assumed retryable; fall through so the Claude-shaped
			// checks below still get a chance on the same line.
		}

		if !strings.Contains(lower, "api error:") {
			continue
		}
		for _, pat := range transientAPIErrorPatterns {
			if strings.Contains(lower, pat) {
				return true
			}
		}
		if transientAPIErrorStatusRe.MatchString(line) {
			return true
		}
	}
	return false
}

type providerErrorMatch struct {
	Class string
	Line  string
	// Model is the rejected model id, set only for ModelRejectedClass.
	Model string
}

var (
	providerAPIErrorStatusRe = regexp.MustCompile(`(?i)\bAPI Error:\s*(\d{3})\b`)
	providerRetryingRe       = regexp.MustCompile(`(?i)\bRetrying in \d+s\s+·\s+attempt \d+/\d+\b`)
	providerHTTPStatusRe     = regexp.MustCompile(`\b(401|403|429|500|502|503|529)\b`)
	providerMessageRe        = regexp.MustCompile(`(?i)"message"\s*:\s*"([^"]+)`)
)

func providerErrorBackoffBase() time.Duration {
	if v := os.Getenv(ProviderErrorBackoffBaseEnv); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return providerErrorBackoffBaseDefault
}

func providerErrorBackoffMax() time.Duration {
	if v := os.Getenv(ProviderErrorBackoffMaxEnv); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return providerErrorBackoffMaxDefault
}

func providerErrorBackoffDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := providerErrorBackoffBase()
	maxDelay := providerErrorBackoffMax()
	delay := base
	for i := 1; i < attempt && delay < maxDelay; i++ {
		delay *= 2
		if delay > maxDelay {
			return maxDelay
		}
	}
	return delay
}

func classifyProviderError(pane string) (providerErrorMatch, bool) {
	for _, line := range strings.Split(stripExplainLines(pane), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		// Checked first: the CLI refusing the configured model id is not
		// retryable, and a nudge only repeats the refusal (see
		// model_rejection.go).
		if model, ok := lineModelRejection(trimmed); ok {
			return modelRejectionMatch(model, modelRejectionCLIText(trimmed)), true
		}
		lower := strings.ToLower(trimmed)
		switch {
		case lineShowsCodexModelAccessDenied(trimmed):
			return providerErrorMatch{Class: "model_access", Line: summarizeCodexModelAccessDenied(trimmed)}, true
		case strings.Contains(lower, "insufficient_quota"):
			return providerErrorMatch{Class: "quota", Line: trimmed}, true
		case strings.Contains(lower, "not licensed to use copilot"):
			return providerErrorMatch{Class: "auth", Line: trimmed}, true
		case strings.Contains(lower, "rate_limit") ||
			((strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests")) && providerLineHasAPIContext(lower)):
			return providerErrorMatch{Class: "rate_limit", Line: trimmed}, true
		case strings.Contains(lower, "overloaded_error") ||
			(strings.Contains(lower, "overloaded") && providerLineHasAPIContext(lower)):
			return providerErrorMatch{Class: "overloaded", Line: trimmed}, true
		case lineShowsInferenceBackend401(lower):
			return providerErrorMatch{Class: "backend_auth_error", Line: summarizeInferenceBackend401(trimmed)}, true
		case strings.Contains(lower, `"type":"api_error"`) || strings.Contains(lower, `"type": "api_error"`) ||
			strings.Contains(lower, "inference backend unreachable"):
			return providerErrorMatch{Class: "api_error", Line: trimmed}, true
		case providerRetryingRe.MatchString(trimmed):
			return providerErrorMatch{Class: "retrying", Line: trimmed}, true
		}
		if m := providerAPIErrorStatusRe.FindStringSubmatch(trimmed); len(m) == 2 {
			return providerErrorMatch{Class: providerErrorStatusClass(m[1]), Line: trimmed}, true
		}
		if providerLineHasAPIContext(lower) {
			if m := providerHTTPStatusRe.FindStringSubmatch(trimmed); len(m) == 2 {
				return providerErrorMatch{Class: providerErrorStatusClass(m[1]), Line: trimmed}, true
			}
		}
	}
	return providerErrorMatch{}, false
}

// codexErrorGlyph starts every error line codex prints in its pane. The match
// is anchored to it because codex echoes the kick body verbatim, and kick text
// that merely mentions the phrase must not read as an entitlement failure.
const codexErrorGlyph = "■"

const codexModelAccessPhrase = "does not have access to model"

func lineShowsCodexModelAccessDenied(line string) bool {
	return strings.HasPrefix(line, codexErrorGlyph) &&
		strings.Contains(strings.ToLower(line), codexModelAccessPhrase)
}

// summarizeCodexModelAccessDenied builds the stored text from the model name
// alone. The raw line carries an OpenAI project id that RedactPaneTokens does
// not mask, and LastError reaches the status API, dashboard and hub heartbeat.
func summarizeCodexModelAccessDenied(line string) string {
	prefix := "Codex project does not have access to model"
	idx := strings.Index(strings.ToLower(line), codexModelAccessPhrase)
	rest := line[idx+len(codexModelAccessPhrase):]
	if open := strings.Index(rest, "`"); open >= 0 {
		if end := strings.Index(rest[open+1:], "`"); end > 0 {
			model := rest[open+1 : open+1+end]
			if len(model) > 80 {
				model = model[:80]
			}
			return prefix + " `" + model + "`"
		}
	}
	return prefix
}

func lineShowsInferenceBackend401(lower string) bool {
	return strings.Contains(lower, "api error: 401") &&
		(strings.Contains(lower, "inference backend returned 401") ||
			strings.Contains(lower, "error querying the database") ||
			strings.Contains(lower, "connection slots"))
}

func summarizeInferenceBackend401(line string) string {
	prefix := "Inference backend rejected credentials (401)"
	lower := strings.ToLower(line)
	if strings.Contains(lower, "error querying the database") || strings.Contains(lower, "connection slots") {
		prefix = "Inference backend outage (401)"
	}
	msg := inferenceBackendMessage(line)
	if msg == "" {
		msg = line
	}
	if len(msg) > backendAuthErrorLimit {
		msg = msg[:backendAuthErrorLimit]
	}
	return prefix + ": " + msg
}

func inferenceBackendMessage(line string) string {
	matches := providerMessageRe.FindAllStringSubmatch(line, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		msg := strings.TrimSpace(matches[i][1])
		if msg != "" && !strings.Contains(strings.ToLower(msg), "inference backend returned 401") {
			return msg
		}
	}
	if idx := strings.Index(strings.ToLower(line), "inference backend returned 401:"); idx >= 0 {
		return strings.TrimSpace(line[idx+len("inference backend returned 401:"):])
	}
	return ""
}

func providerLineHasAPIContext(lower string) bool {
	return strings.Contains(lower, "api error") ||
		strings.Contains(lower, "api_error") ||
		strings.Contains(lower, "inference") ||
		strings.Contains(lower, "backend") ||
		strings.Contains(lower, "quota") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "forbidden")
}

func providerErrorStatusClass(status string) string {
	switch status {
	case "401", "403":
		return "auth"
	case "429":
		return "rate_limit"
	case "529":
		return "overloaded"
	default:
		return "api_error"
	}
}

var loginURLPattern = regexp.MustCompile(`https://[^\s<>"']+`)

var loginURLMarkers = []string{
	"github.com/login/device",
	"claude.ai/oauth",
	"accounts.google.com",
	"microsoft.com/devicelogin",
}

func extractLoginURL(pane string) string {
	for _, raw := range loginURLPattern.FindAllString(pane, -1) {
		u := strings.TrimRight(raw, `.,;:!?)]}'"│`)
		lower := strings.ToLower(u)
		for _, marker := range loginURLMarkers {
			if strings.Contains(lower, marker) {
				return u
			}
		}
	}
	return ""
}

type AuthPaneState struct {
	NeedsLogin          bool
	LoginURL            string
	BackendAuthError    bool
	BackendAuthErrorMsg string
	// ModelAccessDenied is set when codex reports the project lacks access to
	// its configured model. ModelAccessDeniedMsg is a hive-built summary.
	ModelAccessDenied    bool
	ModelAccessDeniedMsg string
}

func ClassifyAuthPane(lines []string) AuthPaneState {
	joined := strings.Join(lines, "\n")
	if match, ok := classifyProviderError(joined); ok {
		switch match.Class {
		case "backend_auth_error":
			return AuthPaneState{BackendAuthError: true, BackendAuthErrorMsg: match.Line}
		case "model_access":
			return AuthPaneState{ModelAccessDenied: true, ModelAccessDeniedMsg: match.Line}
		}
	}
	needsLogin := paneShowsLoginPrompt(lines)
	return AuthPaneState{NeedsLogin: needsLogin, LoginURL: extractLoginURL(joined)}
}

// cliReadyIndicators prove copilot finished startup.
var cliReadyIndicators = []string{
	"❯",
	"/ commands",
	"? help",
	"/login",
	"sign in",
	"Sign in",
	"Copilot v",
	"Tip: /init",
	"Loading:",
	"● Loading",
}

// paneShowsCLIReady returns true if the pane shows any indicator that
// copilot finished initializing (prompt, help text, or login request).
func paneShowsCLIReady(lines []string) bool {
	for _, line := range lines {
		for _, ind := range cliReadyIndicators {
			if strings.Contains(line, ind) {
				return true
			}
		}
	}
	return false
}

// paneShowsLoginPrompt returns true if any line in the pane output matches a
// known login/authentication prompt pattern.
// loginDirectiveVerbs are the imperative words a CLI uses when it is TELLING
// the operator to authenticate ("Please /login to continue", "Run /login",
// "Type /login to sign in"). A line containing "/login" counts as a login
// prompt only when one of these also appears, which is what separates a real
// login screen from an agent discussing an auth route ("POST /login returns
// 302") or a CLI listing its slash commands ("/help  /login  /model").
var loginDirectiveVerbs = []string{
	"please", "run", "type", "use", "enter", "try", "must", "need",
}

// ompLoginScreenLineRe matches omp sign-in screen lines that are too generic
// as substrings ("Signing in to …", "Authentication required") and so must
// make up the WHOLE line: an agent's prose reply ("Authentication required:
// please sign in to continue.") never does.
var ompLoginScreenLineRe = regexp.MustCompile(`^\s*(?:Setup step \d+ of \d+|Signing in to \S+|Authentication required\.?|Sign in to continue\.?)\s*$`)

// Claude's renewal banner describes credentials that are still valid (#9356).
// Match the whole warning so an expired login or an attached authentication
// failure still reaches the normal login detector.
var loginExpiryWarningRe = regexp.MustCompile(`(?i)^\s*(?:⚠\x{FE0F}?\s*)?your login (?:expires|will expire) (?:in [^·\r\n]+|soon)\s*·\s*run /login to renew\s*$`)

// Copilot CLI's optional Connectors warning (#21144) says a saved GitHub
// authorization lacks one plugin permission; inference still works. Match the
// whole warning so other Connectors lines and real failures still count.
var connectorsPermissionWarningRe = regexp.MustCompile(`(?i)^\s*(?:[!⚠]\x{FE0F}?\s*)?run /login again to use connectors\.\s*your saved github authorization is missing the write:plugin_gateway_connections permission\.?\s*$`)

// lineHasLoginDirective reports whether a line both mentions "/login" AND
// carries an imperative requiring authentication, rather than optional renewal.
func lineHasLoginDirective(line string) bool {
	if !strings.Contains(line, "/login") {
		return false
	}
	if loginExpiryWarningRe.MatchString(line) || connectorsPermissionWarningRe.MatchString(line) {
		return false
	}
	lower := strings.ToLower(line)
	for _, verb := range loginDirectiveVerbs {
		if strings.Contains(lower, verb) {
			return true
		}
	}
	return false
}

// modelRefusalPatterns are upstream MODEL-ENTITLEMENT refusals: the caller is
// authenticated, and the model it asked for is not one this account may use.
// Observed verbatim from a LiteLLM gateway in #4400:
//
//	team not allowed to access model. This team can only access
//	models=['gemini-2.5-pro', ..., 'aws/claude-sonnet-4-6', ...]
//
// Kept as text as well as the status check below because not every gateway
// surfaces an HTTP status through the CLI's error line.
var modelRefusalPatterns = []string{
	"not allowed to access model",
	"team not allowed to access",
}

// lineShowsUpstreamAuthorizationError reports whether a line carries an
// upstream failure that LOGGING IN CANNOT FIX (#4400).
//
// The distinction is the HTTP status, and it is not a nicety:
//
//	401  authentication — the caller is not identified. /login is the fix.
//	403  authorization  — the caller IS identified and is not permitted.
//	                      /login changes nothing; the request itself is the
//	                      problem.
//
// Keying on the status rather than on one gateway's wording keeps this working
// for gateways that phrase the refusal differently, and keeps 401 — a genuine
// logged-out signal — detected exactly as before.
func lineShowsUpstreamAuthorizationError(line string) bool {
	if strings.Contains(line, "API Error: 403") {
		return true
	}
	lower := strings.ToLower(line)
	for _, pat := range modelRefusalPatterns {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

var quotaExhaustionPatterns = []string{
	"exceeded your monthly quota",
	"used all your copilot free chat requests",
	"individual quota reached",
	"budget_exceeded",
	"budget has been exceeded",
	"provider spending limit reached",
	"refused the request on a spending limit",
	"gone over your budget allowance",
	"bobcoins",
	"you've hit your weekly limit",
	"usage limit reached",
	"out of usage credits",
}

var quotaExhaustionStatusPattern = regexp.MustCompile(`\b\d+(?:\.\d+)?/\d+(?:\.\d+)?\s*\(0%\)\s*\|`)

func paneShowsQuotaExhausted(lines []string) bool {
	for _, line := range lines {
		lower := strings.ToLower(line)
		for _, pat := range quotaExhaustionPatterns {
			if strings.Contains(lower, pat) {
				return true
			}
		}
		if quotaExhaustionStatusPattern.MatchString(line) {
			return true
		}
	}
	return false
}

// approvalDeniedPrefix is the stable Copilot CLI text for a tool request the
// assisted-approval judge refused in a non-interactive run; the judge's
// explanation follows "Feedback:" and is fed back to the model.
const approvalDeniedPrefix = "permission denied because the assisted approval check did not approve this request"

// paneShowsApprovalDenied reports a Copilot assisted-approval denial and the
// judge's feedback (empty when the pane wraps it off the tail). The approved
// form ("Assisted Permissions approved") never matches.
func paneShowsApprovalDenied(lines []string) (feedback string, ok bool) {
	for i, line := range lines {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, approvalDeniedPrefix) && !strings.Contains(lower, "assisted permissions declined") {
			continue
		}
		ok = true
		for j := i; j < len(lines) && j <= i+4; j++ {
			if _, after, found := strings.Cut(lines[j], "Feedback:"); found {
				feedback = strings.TrimSpace(after)
				break
			}
		}
		return feedback, ok
	}
	return "", false
}

func paneShowsBobAPIKeyRejected(lines []string) bool {
	for _, line := range lines {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "api key") || !strings.Contains(lower, "401") {
			continue
		}
		if strings.Contains(lower, "verification failed") ||
			strings.Contains(lower, "invalid or expired api key") ||
			strings.Contains(lower, `"error":"unauthorized"`) ||
			strings.Contains(lower, `"error": "unauthorized"`) {
			return true
		}
	}
	return false
}

// startupRateLimitPatterns identify the Copilot CLI's start-up banner for a
// credential it could not VALIDATE because GitHub rate-limited the validation
// call itself:
//
//	Authentication token found but could not be validated.
//	GitHub returned: API rate limit exceeded for user ID 407614. ...
//	Check your network connection and credentials, then restart Copilot. Use /login to re-authenticate.
//
// The token is fine; the REST budget of the user it belongs to is spent. The
// only remedy is to wait for the window to reset and start again.
var startupRateLimitPatterns = []string{
	"api rate limit exceeded",
	"secondary rate limit",
}

// paneShowsStartupRateLimit reports whether the pane carries the CLI's
// rate-limited credential-validation banner (see startupRateLimitPatterns).
// Matched at pane level, not per line, because the "/login" advice the banner
// ends with sits on a DIFFERENT line from the rate-limit text.
func paneShowsStartupRateLimit(lines []string) bool {
	for _, line := range lines {
		lower := strings.ToLower(line)
		for _, pat := range startupRateLimitPatterns {
			if strings.Contains(lower, pat) {
				return true
			}
		}
	}
	return false
}

func paneShowsLoginPrompt(lines []string) bool {
	_, ok := loginPromptLine(lines)
	return ok
}

// inputSuggestionMarker is the placeholder the CLI's input box renders while a
// SIGNED-IN session sits idle: Claude Code draws a contextual suggestion in
// its empty input box,
//
//	❯ Try "fix typecheck errors"
//
// (the first-run default is the same `Try "…"` shape — see the relay's ready
// chrome in bin/lib/pane-classifier.js). A login screen never renders it: the
// signed-out pane carries only the login status above the persistent footer
// chrome, and the login MENU's cursor is `❯ 1. …`, an option row, never a
// quoted suggestion. It is therefore proof that the CLI painted its
// interactive input prompt AFTER everything above it in the pane.
//
// Claude-shaped on purpose (hivecommons/hive#26814 is a claude-backend
// report): every other backend's login screen would need its own
// verified-before/after pair before its ready chrome could be trusted here,
// and a marker guessed rather than observed would break that backend's heal.
const inputSuggestionMarker = `❯ Try "`

// lastInputSuggestionLine returns the index of the last line carrying the
// input box's suggestion marker, or -1 when the pane shows none. The LAST
// match is the one that matters: the pane is a timeline, so the most recent
// suggestion render is the newest proof of a signed-in prompt, and a login
// line below it was painted after the CLI was last known ready.
func lastInputSuggestionLine(lines []string) int {
	last := -1
	for i, line := range lines {
		if strings.Contains(line, inputSuggestionMarker) {
			last = i
		}
	}
	return last
}

// loginPromptLine returns the first pane line paneShowsLoginPrompt reads as a
// login prompt. The token-restart give-up logs it (#23412): a selfreport of an
// agent "still at a login prompt" with both credential files looking correct
// is undiagnosable remotely unless it says which line the detector matched.
func loginPromptLine(lines []string) (string, bool) {
	// A rate-limited validation banner ends with "Use /login to
	// re-authenticate", but /login is not the remedy: the token was never
	// rejected, GitHub just refused to CHECK it. Reading it as a login prompt
	// spent the whole token-restart budget inside the same rate-limit window
	// (three restarts, ~60s apart, each re-hitting the exhausted quota) and
	// latched the give-up flag, leaving healthy agents parked on the banner
	// for the rest of the day. The poller handles this state on its own lane.
	if paneShowsStartupRateLimit(lines) {
		return "", false
	}
	// #26814: a login line the CLI has already painted its input prompt UNDER
	// is boot flash, not a login prompt. Claude Code prints its login wording
	// while redeeming the refresh grant at startup, then draws the signed-in
	// REPL; an agent that goes idle right after (mode: idle in the report)
	// never produces the output that would push the flash line out of the
	// tail window, so the poller read it as a live prompt on every poll,
	// burned the whole restart budget on a healed agent and reported
	// "still at a login prompt" with a pane tail whose bottom was the ready
	// input box. The suggestion line below the hit is the CLI's own evidence
	// it got past login — the same ordering this loop already relies on when
	// it reads the pane top-to-bottom as a timeline.
	//
	// A line carrying an API error stays live regardless of what is below it:
	// Claude Code prefixes EVERY API error with its login hint
	// (login_model_403_test.go), so "Please run /login · API Error: 401" above
	// a still-rendered input box is a request that just failed, not flash —
	// the restart is the fix for exactly that shape (an access token that
	// aged out under a long-lived session).
	suggestion := lastInputSuggestionLine(lines)
	for i, line := range lines {
		// An upstream authorization failure is not a login prompt, whatever
		// the CLI decorated it with.
		if lineShowsUpstreamAuthorizationError(line) || paneShowsQuotaExhausted([]string{line}) {
			continue
		}
		if i <= suggestion && !strings.Contains(line, "API Error") {
			continue
		}
		if (lineHasLoginDirective(line) && !authHitIsSourceText(line, "/login")) || ompLoginScreenLineRe.MatchString(line) {
			return line, true
		}
		for _, pat := range loginPromptPatterns {
			if strings.Contains(line, pat) && !authHitIsSourceText(line, pat) {
				return line, true
			}
		}
	}
	return "", false
}
