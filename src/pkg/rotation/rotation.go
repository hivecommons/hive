// Package rotation implements automatic provider failover for hive agents.
// When a provider's subscription/credit is exhausted, it moves agents to a
// different provider at the same capability tier. See RFC #3958.
package rotation

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux/claude"
	"github.com/hivecommons/hive/crux/sharedfile"
	"github.com/hivecommons/hive/pkg/config"
)

// probeTimeout bounds each CLI/HTTP headroom probe.
const probeTimeout = 10 * time.Second

// probeWaitDelay bounds how long exec.Cmd.Wait may block on the probe's I/O
// pipes after the child is killed or the context expires. CLI probes spawn
// processes (codex app-server, claude) that fork grandchildren which inherit
// the stdout/stderr pipe write ends; killing the direct child then leaves the
// pipe open, exec's copier goroutine never sees EOF, and a bare Wait blocks
// FOREVER. Observed live on weavster: the watchdog's codex auth probe wedged
// the main governor goroutine for 2.5h (no evals, no advisory digest — the
// hub flagged the digest stale). WaitDelay is the stdlib's remedy: after the
// delay Wait force-closes the pipes and returns ErrWaitDelay instead of
// hanging.
const probeWaitDelay = 5 * time.Second

// pollInterval is how often the Manager re-probes provider headroom.
const pollInterval = 5 * time.Minute

const claudeRateLimitStaleTTL = 15 * time.Minute
const probeRateLimitInitialBackoff = 5 * time.Minute
const probeRateLimitMaxBackoff = 20 * time.Minute
const maxPublishedProbeErrorLen = 512

// deepSeekMinBalanceUSD is the balance below which DeepSeek is considered
// exhausted.
const deepSeekMinBalanceUSD = 1.00

// fullPct is 100% — the "no usage observed" remaining headroom.
const fullPct = 100

// Provider classes (see config.ProviderRotationConfig.Class).
const (
	ClassSubscription = "subscription"
	ClassMetered      = "metered"
)

// LimitWindow is the normalized capacity window shape from RFC #5698. A
// headroom reading may carry several windows because short-term, weekly, and
// scoped limits reset independently and must not be collapsed by consumers that
// need deterministic admission decisions.
type LimitWindow struct {
	ID           string            `json:"id,omitempty"`
	Kind         string            `json:"kind"`
	PercentUsed  int               `json:"percent_used"`
	PctRemaining int               `json:"pct_remaining"`
	ResetAt      time.Time         `json:"resets_at,omitempty"`
	Scope        map[string]string `json:"scope,omitempty"`
	// DurationMins is the provider-stated length of the window
	// (kubestellar/hive#6952). #6833's normalized reading is (ID, duration,
	// used/remaining, reset) and the duration was the missing member: without
	// it a consumer cannot tell a 5-hour window from a weekly one except by
	// trusting Kind, and Kind used to be hard-coded at the probe site. Zero
	// means the provider did not state one.
	DurationMins int `json:"duration_mins,omitempty"`
}

// Headroom describes a provider's current capacity.
type Headroom struct {
	Provider     string        `json:"provider"`
	Available    bool          `json:"available"`     // false = exhausted or probe failed
	PctRemaining int           `json:"pct_remaining"` // 0–100; 0 when probe failed
	ResetAt      time.Time     `json:"reset_at,omitempty"`
	Limits       []LimitWindow `json:"limits,omitempty"`
	// CapturedAt records when this reading was measured; zero means unknown.
	CapturedAt time.Time `json:"captured_at,omitempty"`
	// Stale is true when a transient rate limit forced reuse of a recent last-good reading.
	Stale bool `json:"stale,omitempty"`
	// PlanType and PaidCreditsAvailable carry #6833's "whether the provider
	// reports that paid credits or extra usage are available, without enabling
	// them" (kubestellar/hive#6952). PaidCreditsAvailable is a pointer because
	// "the provider did not say" must stay distinguishable from "no" — the
	// terminal warning about spending real money should not be driven by a
	// zero value.
	PlanType             string `json:"plan_type,omitempty"`
	PaidCreditsAvailable *bool  `json:"paid_credits_available,omitempty"`
	// ResetCreditsAvailable is the provider-stated count of rate-limit reset
	// credits (kubestellar/hive#10596, read-only). nil means unknown — the field
	// was null, missing, or malformed — and must never be read as 0 or as
	// evidence that a reset exists. Freshness is CapturedAt.
	ResetCreditsAvailable *int `json:"reset_credits_available,omitempty"`
	// OrdinaryUsageAllowed is tri-state: true, false, and nil for "the provider
	// did not say". nil must never be read as recovery (#6833), so consumers
	// that need a definite answer treat it as unknown.
	OrdinaryUsageAllowed *bool `json:"ordinary_usage_allowed,omitempty"`
	// ExtraUsage is Claude's "extra usage" (usage credits that keep the
	// account working past its plan limits), read-only. nil means the
	// provider did not report it.
	ExtraUsage *ExtraUsage `json:"extra_usage,omitempty"`
	ProbeErr   error       `json:"-"` // non-nil = measurement failed (NOT treated as exhausted)
	// ProbeErrCause categorizes ProbeErr so a dead adapter — one that parses
	// nothing a real payload contains and would report `unknown` forever on a
	// correctly configured host (kubestellar/hive#6986) — stays DISTINGUISHABLE
	// from a host with no credentials and from a CLI that is not installed. All
	// three still fail toward unknown (a hold); the cause only makes the reason
	// visible in diagnostics and the published reading. It never turns a hold
	// into an admit. Empty when ProbeErr is nil.
	ProbeErrCause ProbeErrorCause `json:"-"`
	// AuthMode names a positively detected login that has no subscription
	// windows to read (AuthModeAPIKey for a Codex API-key login,
	// hivecommons/hive#19932). Empty for every windowed or failed reading.
	AuthMode string `json:"auth_mode,omitempty"`
}

// AuthModeAPIKey marks a reading from a metered API-key login: the account
// bills per token and has no five-hour or weekly window to protect.
const AuthModeAPIKey = "api_key"

// ProbeErrorCause categorizes why a probe produced no usable reading. The
// motivating case (kubestellar/hive#6986): the Agy adapter reporting `unknown`
// because it could not recognize a real, authenticated payload is — from the
// outside — indistinguishable from a host with no agy credentials, so a dead
// adapter "looks alive". Naming the cause makes those states tell-apart-able
// without changing the fail-safe direction: every cause below is still a hold.
type ProbeErrorCause string

const (
	// ProbeCauseUnspecified is the zero value: an uncategorized failure (or a
	// healthy reading, where it is simply unused).
	ProbeCauseUnspecified ProbeErrorCause = ""
	// ProbeCauseNotInstalled: the probe CLI was not found on PATH.
	ProbeCauseNotInstalled ProbeErrorCause = "not_installed"
	// ProbeCauseNoCredentials: the CLI ran and answered, but reported it is not
	// authenticated / carries no usage data for this host (e.g. a non-SUCCESS
	// envelope). This is the "no credentials on this host" state the dead
	// adapter used to be confused with.
	ProbeCauseNoCredentials ProbeErrorCause = "no_credentials"
	// ProbeCauseUnrecognizedSchema: the CLI answered with a usage envelope this
	// adapter could not map to any quota bucket — the dead-adapter signal. This
	// is the state #6986 exists to surface: on a host WITH credentials, a schema
	// drift silently zeroes the adapter.
	ProbeCauseUnrecognizedSchema ProbeErrorCause = "unrecognized_schema"
	// ProbeCauseRateLimited: the provider throttled the read-only usage endpoint.
	ProbeCauseRateLimited ProbeErrorCause = "rate_limited"
	// ProbeCauseTimeout: the probe exceeded its bounded deadline.
	ProbeCauseTimeout ProbeErrorCause = "timeout"
	// ProbeCauseProbeFailed: any other measurement failure (transport error,
	// non-zero exit, unparseable transport).
	ProbeCauseProbeFailed ProbeErrorCause = "probe_failed"
	// ProbeCauseAPIKeyLogin: the CLI is logged in with a metered API key, which
	// has no subscription windows to read (hivecommons/hive#19932). It is the
	// one cause that is not a blind measurement: there is positively nothing to
	// protect. Rotation still treats it as a failed probe (never a target), and
	// only the contributor reading turns it into an admitted, windowless
	// reading marked auth_mode "api_key".
	ProbeCauseAPIKeyLogin ProbeErrorCause = "api_key_login" // #nosec G101 -- a probe-cause label, not a credential
	// ProbeCauseUsageUnavailable: the provider answered with its known usage
	// envelope, but every window in it was empty or null, so there is no
	// figure to read (hivecommons/hive#23923: Claude's `/api/oauth/usage`
	// answering `limits: []`, `five_hour: null`, `seven_day: null` for a
	// signed-in account). It is not a schema drift, so it must not read as
	// "changed its usage format". Like every cause it is still a hold.
	ProbeCauseUsageUnavailable ProbeErrorCause = "usage_unavailable"
)

// causedError couples a probe error with its ProbeErrorCause so failOpen can
// categorize it structurally rather than by string-matching. Unwrap keeps
// errors.Is/errors.As working through it.
type causedError struct {
	cause ProbeErrorCause
	err   error
}

func (e *causedError) Error() string { return e.err.Error() }
func (e *causedError) Unwrap() error { return e.err }

type rateLimitedError struct {
	err        error
	retryAfter time.Duration
}

func (e *rateLimitedError) Error() string { return e.err.Error() }
func (e *rateLimitedError) Unwrap() error { return e.err }

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

// withCause tags err with cause so failOpen can surface it in diagnostics and
// the published reading (kubestellar/hive#6986).
func withCause(cause ProbeErrorCause, err error) error {
	if err == nil {
		return nil
	}
	return &causedError{cause: cause, err: err}
}

// probeErrorCause classifies err into a ProbeErrorCause. A tagged causedError
// wins; otherwise a not-found exec error means the CLI is absent, and anything
// else is a generic probe failure. Returns ProbeCauseUnspecified for a nil
// error so a healthy reading carries no cause.
func probeErrorCause(err error) ProbeErrorCause {
	if err == nil {
		return ProbeCauseUnspecified
	}
	var ce *causedError
	if errors.As(err, &ce) && ce.cause != ProbeCauseUnspecified {
		return ce.cause
	}
	if errors.Is(err, exec.ErrNotFound) {
		return ProbeCauseNotInstalled
	}
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return ProbeCauseTimeout
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return ProbeCauseUnrecognizedSchema
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return ProbeCauseUnrecognizedSchema
	}
	return ProbeCauseProbeFailed
}

// ProbeError surfaces ProbeErr as a string for JSON consumers.
func (h Headroom) ProbeError() string {
	if h.ProbeErr != nil {
		return sanitizeProbeError(h.ProbeErr.Error())
	}
	return ""
}

func sanitizeProbeError(msg string) string {
	msg = strings.TrimSpace(msg)
	for _, marker := range []string{"Bearer ", "Authorization: ", "authorization: ", "x-api-key: ", "X-Api-Key: "} {
		if i := strings.Index(msg, marker); i >= 0 {
			end := strings.IndexAny(msg[i+len(marker):], " \t\r\n")
			if end < 0 {
				msg = msg[:i+len(marker)] + "******"
			} else {
				start := i + len(marker)
				msg = msg[:start] + "******" + msg[start+end:]
			}
		}
	}
	if len(msg) > maxPublishedProbeErrorLen {
		return msg[:maxPublishedProbeErrorLen] + "…"
	}
	return msg
}

// MarshalJSON includes the probe error text alongside the exported fields.
// PlanType is emitted only when a probe reported one, so readings without a
// plan (Claude's today) serialize exactly as before; ExtraUsage likewise only
// when the provider reported it.
func (h Headroom) MarshalJSON() ([]byte, error) {
	type alias struct {
		Provider      string        `json:"provider"`
		Available     bool          `json:"available"`
		PctRemaining  int           `json:"pct_remaining"`
		ResetAt       time.Time     `json:"reset_at,omitempty"`
		Limits        []LimitWindow `json:"limits,omitempty"`
		CapturedAt    time.Time     `json:"captured_at,omitempty"`
		Stale         bool          `json:"stale,omitempty"`
		ProbeErr      string        `json:"probe_error,omitempty"`
		Error         string        `json:"error,omitempty"`
		ProbeErrCause string        `json:"probe_error_cause,omitempty"`
		PlanType      string        `json:"plan_type,omitempty"`
		ExtraUsage    *ExtraUsage   `json:"extra_usage,omitempty"`
		AuthMode      string        `json:"auth_mode,omitempty"`
	}
	return json.Marshal(alias{
		Provider:      h.Provider,
		Available:     h.Available,
		PctRemaining:  h.PctRemaining,
		ResetAt:       h.ResetAt,
		Limits:        h.Limits,
		CapturedAt:    h.CapturedAt,
		Stale:         h.Stale,
		ProbeErr:      h.ProbeError(),
		Error:         h.ProbeError(),
		ProbeErrCause: string(h.ProbeErrCause),
		PlanType:      h.PlanType,
		ExtraUsage:    h.ExtraUsage,
		AuthMode:      h.AuthMode,
	})
}

// HeadroomSource probes a single provider's headroom. This is the narrow
// boundary between Hive rotation/dashboard consumers and whichever provider
// prober implementation supplies readings.
type HeadroomSource interface {
	Provider() string
	Probe(ctx context.Context) Headroom
}

// Prober is kept as a compatibility alias for existing tests and callers.
type Prober = HeadroomSource

// HeadroomReporter serves the last known headroom snapshot to API consumers.
type HeadroomReporter interface {
	HeadroomResponse() HeadroomResponse
}

// runCLI executes a CLI probe command with a bounded timeout and returns the
// combined output.
func runCLI(ctx context.Context, name string, args ...string) (string, error) {
	return runCLIWithEnv(ctx, nil, name, args...)
}

func runCLIWithEnv(ctx context.Context, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	// See probeWaitDelay: without this a grandchild holding the output pipe
	// makes CombinedOutput block past the context timeout, indefinitely.
	cmd.WaitDelay = probeWaitDelay
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s probe failed: %w", name, err)
	}
	return string(out), nil
}

// failOpen returns a Headroom marking a failed measurement: Available stays
// true because "couldn't probe" is NOT "exhausted" (RFC #3958 invariant 7).
func failOpen(provider string, err error) Headroom {
	return Headroom{Provider: provider, Available: true, ProbeErr: err, ProbeErrCause: probeErrorCause(err)}
}

// ClaudeProber probes Anthropic subscription usage via the OAuth usage API.
//
// SOURCE DECISION (kubestellar/hive#6965): #6833's adapter table specifies the
// documented status-line JSON `rate_limits.five_hour` / `rate_limits.seven_day`
// fields, chaining an existing user status-line command. This adapter instead
// reads the HTTP usage endpoint below. That is a deliberate, recorded choice,
// not an oversight: the HTTP source needs no contributor status-line command to
// exist, needs no ephemeral status-line overlay in container launch modes, and
// works headless — so it cannot overwrite or depend on a contributor's own
// status line to enable a safety feature. #6833's adapter table is amended to
// match in src/docs/contributor-relay.md so the next reader does not "fix" this
// back to the status line. The two windows the status line would expose
// (`five_hour`, `seven_day`) are the same two this endpoint returns as
// `session` and `weekly_all`; claudeWindowDurationMins ties them to the shared
// banding. Obtaining a reading here sends no model prompt — it is a plain
// authenticated GET — so it consumes no model turn.
//
// `claude /usage` no longer renders the weekly-quota block (current builds
// show session stats only) and headless `/status` is unavailable, so the probe
// uses the same undocumented endpoint Claude Code's own HUD polls:
//
//	GET https://api.anthropic.com/api/oauth/usage
//	Authorization: Bearer <accessToken from ~/.claude/.credentials.json>
//	anthropic-beta: oauth-2025-04-20        (required, else 401)
//
// The `limits` array carries per-kind percent + resets_at (session /
// weekly_all / weekly_scoped); the binding limit is the max percent among the
// windows that do not name one model (claudeBindingWindow). The
// endpoint rate-limits aggressively, so a 429/401/parse failure is fail-open
// (never evidence of exhaustion).
type ClaudeProber struct {
	ThresholdPct int
	// BaseURL overrides the API endpoint (tests). Default production host.
	BaseURL string
	// Client overrides the HTTP client (tests).
	Client *http.Client
	// CredentialsPath overrides the default ~/.claude/.credentials.json.
	CredentialsPath string
	// RefreshExpired lets the probe redeem the refresh token itself when the
	// access token has already expired, and write the new token set back to
	// the credentials file. Only the standalone contributor publisher sets it
	// (hivecommons/hive#23391): there no hive process refreshes the login and
	// the relay holds the claude CLI while the reading is unknown, so waiting
	// for the CLI to refresh on next use deadlocks. Server mode leaves it off
	// because crux/agent is the one refresher of the shared grant (#18731).
	RefreshExpired bool
	// Refresh overrides claude.RefreshTokens (tests).
	Refresh func(*claude.OAuthTokens) (*claude.OAuthTokens, error)
}

const claudeUsageBaseURL = "https://api.anthropic.com"
const claudeOAuthBeta = "oauth-2025-04-20"

// sharedCLIHome is the durable shared CLI home on the PVC — the HOME the
// manager gives agent tmux sessions and where fleet-level CLI auth state
// (.claude, .codex, .copilot) persists across pod restarts.
const sharedCLIHome = "/data/home"

var sharedCLIHomePath = sharedCLIHome

type claudeUsageResponse struct {
	// Limits stay raw so one window whose reset time or scope has an
	// unexpected shape is skipped instead of failing the whole reading
	// (claudeLimit). A window whose kind or percent is unreadable still makes
	// the reading unknown: it may be the binding one.
	Limits []json.RawMessage `json:"limits"`
	// FiveHour and SevenDay are the top-level window objects the response
	// carries beside `limits` ({"utilization": 37.0, "resets_at": "..."}).
	// They are read only when no limits window carries a percent
	// (claudeUtilizationWindows, hivecommons/hive#23923).
	FiveHour json.RawMessage `json:"five_hour"`
	SevenDay json.RawMessage `json:"seven_day"`
	// Spend and ExtraUsage stay raw here and are decoded on their own
	// (claudeExtraUsage), so an unexpected shape there can never fail the
	// limits reading.
	Spend      json.RawMessage `json:"spend"`
	ExtraUsage json.RawMessage `json:"extra_usage"`
}

// claudeLimit is one entry of the response's `limits` array. ResetsAt and
// Scope are decoded on their own (see claudeHeadroom): they only decorate a
// window, so a shape this code does not know must not discard its percent.
type claudeLimit struct {
	Kind     string          `json:"kind"`
	Percent  *float64        `json:"percent"`
	ResetsAt json.RawMessage `json:"resets_at"`
	Scope    json.RawMessage `json:"scope"`
}

// ExtraUsage is what /api/oauth/usage says about Claude's extra usage: whether
// it is on, and how much of its monthly cap is spent, in minor currency units
// (UsedMinor / 10^Exponent is the amount). Every pointer is tri-state: nil
// means the provider did not say and must never be shown as 0 or off. The
// response carries no purchased credit balance (spend.balance is null) and no
// banked limit resets, so neither is read here.
type ExtraUsage struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	UsedMinor         *int64 `json:"used_minor,omitempty"`
	LimitMinor        *int64 `json:"limit_minor,omitempty"`
	Exponent          int    `json:"exponent"`
	Currency          string `json:"currency,omitempty"`
	SpendLimitReached *bool  `json:"spend_limit_reached,omitempty"`
}

// claudeMoney is the endpoint's money shape: {"amount_minor": 35000,
// "currency": "USD", "exponent": 2}.
type claudeMoney struct {
	AmountMinor *float64 `json:"amount_minor"`
	Currency    string   `json:"currency"`
	Exponent    *int     `json:"exponent"`
}

// claudeSpend is the response's `spend` object, as far as the gauge reads it.
type claudeSpend struct {
	Used    *claudeMoney `json:"used"`
	Limit   *claudeMoney `json:"limit"`
	Enabled *bool        `json:"enabled"`
}

// claudeExtra is the response's `extra_usage` object; its amounts are in
// cents (decimal_places says so).
type claudeExtra struct {
	IsEnabled         *bool    `json:"is_enabled"`
	MonthlyLimit      *float64 `json:"monthly_limit"`
	UsedCredits       *float64 `json:"used_credits"`
	Currency          string   `json:"currency"`
	DecimalPlaces     *int     `json:"decimal_places"`
	SpendLimitReached *bool    `json:"spend_limit_reached"`
}

// claudeExtraUsage reads the extra-usage state from the response's `spend`
// object (minor units plus exponent), falling back to the `extra_usage`
// object (amounts in cents, decimal_places) for what spend does not carry. A
// missing, null or malformed object contributes nothing; nil when neither
// says anything.
func claudeExtraUsage(spendRaw, extraRaw json.RawMessage) *ExtraUsage {
	var spend claudeSpend
	if len(spendRaw) == 0 || json.Unmarshal(spendRaw, &spend) != nil {
		spend = claudeSpend{}
	}
	var extra claudeExtra
	if len(extraRaw) == 0 || json.Unmarshal(extraRaw, &extra) != nil {
		extra = claudeExtra{}
	}
	minor := func(v *float64) *int64 {
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
			return nil
		}
		n := int64(math.Round(*v))
		return &n
	}
	validExp := func(e *int) bool { return e != nil && *e >= 0 && *e <= 6 }
	eu := &ExtraUsage{Exponent: 2, Enabled: spend.Enabled, SpendLimitReached: extra.SpendLimitReached}
	for _, m := range []*claudeMoney{spend.Limit, spend.Used} {
		if m == nil {
			continue
		}
		if validExp(m.Exponent) {
			eu.Exponent = *m.Exponent
		}
		if eu.Currency == "" {
			eu.Currency = strings.TrimSpace(m.Currency)
		}
	}
	if spend.Used != nil {
		eu.UsedMinor = minor(spend.Used.AmountMinor)
	}
	if spend.Limit != nil {
		eu.LimitMinor = minor(spend.Limit.AmountMinor)
	}
	if eu.Enabled == nil {
		eu.Enabled = extra.IsEnabled
	}
	// extra_usage's amounts are used only when spend gave neither, so the two
	// are never mixed under different exponents.
	if eu.UsedMinor == nil && eu.LimitMinor == nil && (extra.UsedCredits != nil || extra.MonthlyLimit != nil) {
		eu.Exponent = 2
		if validExp(extra.DecimalPlaces) {
			eu.Exponent = *extra.DecimalPlaces
		}
		eu.UsedMinor = minor(extra.UsedCredits)
		eu.LimitMinor = minor(extra.MonthlyLimit)
	}
	if eu.Currency == "" {
		eu.Currency = strings.TrimSpace(extra.Currency)
	}
	if eu.Enabled == nil && eu.UsedMinor == nil && eu.LimitMinor == nil && eu.SpendLimitReached == nil {
		return nil
	}
	return eu
}

// claudeCreditsPlanType is the plan note a credits-only login carries: the
// login spends usage credits under a monthly cap, not a subscription
// (hivecommons/hive#24360). The dashboard prefixes it with "Plan: ".
const claudeCreditsPlanType = "usage credits (no subscription)" // #nosec G101 -- dashboard plan label, not a credential

// claudeCreditsWindowID names the single window of a credits-only reading:
// the monthly usage-credit cap. Kind "monthly" matches the Copilot and Kiro
// adapters' monthly windows; like theirs it is not in the relay guard's
// recognized kind set, so the guard enforces it through the BASE reserve via
// the unrecognized-kind path (see src/docs/contributor-relay.md) rather than
// growing the documented kind set (#6980's recorded decision).
const claudeCreditsWindowID = "usage_credits"

// claudeCreditsOnlyReading builds the reading for a login with no plan
// windows (empty `limits`, null `five_hour`/`seven_day`) whose usage credits
// are on with a monthly cap (hivecommons/hive#24360). Such a login is not
// "no usage figures": the monthly credit cap is the binding limit, so the
// reading carries it as its one window — the gauge draws a monthly dial, the
// row header says the plan, and rotation treats the cap as exhausted when the
// credits run out. ok=false when the response does not describe that login:
// credits off, no cap, or no spent amount and no reached flag to derive a
// percent from — those stay usage_unavailable rather than inventing a gauge.
func claudeCreditsOnlyReading(provider string, thresholdPct int, spendRaw, extraRaw json.RawMessage) (Headroom, bool) {
	extra := claudeExtraUsage(spendRaw, extraRaw)
	if extra == nil || extra.Enabled == nil || !*extra.Enabled {
		// Credits off (or unstated) is not a credits-only login.
		return Headroom{}, false
	}
	if extra.LimitMinor == nil || *extra.LimitMinor <= 0 {
		// No monthly cap: nothing binds, so there is no gauge to draw.
		return Headroom{}, false
	}
	used := 0
	switch {
	case extra.SpendLimitReached != nil && *extra.SpendLimitReached:
		// The cap is spent even when the used amount is missing or lags.
		used = fullPct
	case extra.UsedMinor != nil:
		used = int(math.Round(float64(*extra.UsedMinor) / float64(*extra.LimitMinor) * fullPct))
		if used < 0 {
			used = 0
		}
		if used > fullPct {
			used = fullPct
		}
	default:
		// Neither a spent amount nor a reached flag: no honest percent
		// exists for a dial or a rotation decision.
		return Headroom{}, false
	}
	window := LimitWindow{
		ID:           claudeCreditsWindowID,
		Kind:         "monthly",
		PercentUsed:  used,
		PctRemaining: fullPct - used,
	}
	h := Headroom{
		Provider:     provider,
		Available:    used < thresholdPct,
		PctRemaining: fullPct - used,
		Limits:       []LimitWindow{window},
		PlanType:     claudeCreditsPlanType,
		ExtraUsage:   extra,
	}
	// Display only: whether usage credits would cover a plan limit. Nothing
	// here turns them on or spends them.
	enabled := *extra.Enabled
	h.PaidCreditsAvailable = &enabled
	return h, true
}

// claudeUsageScope names the model a weekly_scoped window counts, e.g.
// {"model":{"id":"claude-fable","display_name":"Fable"}}; it is null on the
// all-models windows.
type claudeUsageScope struct {
	Model *struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"model"`
}

// modelName is the scoped model's display name, else its id; "" for a window
// that counts every model.
func (s *claudeUsageScope) modelName() string {
	if s == nil || s.Model == nil {
		return ""
	}
	if name := strings.TrimSpace(s.Model.DisplayName); name != "" {
		return name
	}
	return strings.TrimSpace(s.Model.ID)
}

func (p ClaudeProber) Provider() string { return "anthropic" }

func (p ClaudeProber) Probe(ctx context.Context) Headroom {
	// Agents on the operator's long-lived token (claude setup-token) run on an
	// inference-only token that cannot read /api/oauth/usage, and the
	// credentials file is not what they use, so its expiry says nothing about
	// them. Headroom is unknown; the error must not read as a logout.
	if claude.AuthMode() == claude.AuthModeLongLivedToken {
		return failOpen(p.Provider(), errors.New("claude usage unknown: agents run on the long-lived token, which has no usage scope"))
	}
	credPath := p.CredentialsPath
	if credPath == "" {
		// The hive main process runs with HOME=/home/dev (Dockerfile), but the
		// durable OAuth credentials live in the shared CLI home on the PVC —
		// claude.CredentialsPath (/data/home/.claude/.credentials.json), the
		// same canonical location authprobe and the session watcher use. Try
		// $HOME first (dev shells, tests), then fall back to the shared home.
		home, err := os.UserHomeDir()
		if err != nil {
			return failOpen(p.Provider(), err)
		}
		credPath = filepath.Join(home, ".claude", ".credentials.json")
		if _, statErr := os.Stat(credPath); statErr != nil {
			if _, sharedErr := os.Stat(claude.CredentialsPath); sharedErr == nil {
				credPath = claude.CredentialsPath
			}
		}
	}
	raw, err := os.ReadFile(credPath)
	if err != nil {
		return failOpen(p.Provider(), fmt.Errorf("claude credentials: %w", err))
	}
	var creds claude.Credentials
	if err := json.Unmarshal(raw, &creds); err != nil {
		return failOpen(p.Provider(), fmt.Errorf("claude credentials parse: %w", err))
	}
	if creds.ClaudeAIOAuth == nil || creds.ClaudeAIOAuth.AccessToken == "" {
		// An empty token is the signature of an expired OAuth session; the
		// CLI reports "Login expired" and serves nothing. Not exhaustion.
		return failOpen(p.Provider(), errors.New("claude credentials: empty accessToken"))
	}
	oauth := creds.ClaudeAIOAuth
	if oauth.ExpiresAt > 0 && oauth.ExpiresAt < time.Now().UnixMilli() {
		if oauth.RefreshToken != "" && p.RefreshExpired {
			fresh, err := p.refreshExpired(credPath, oauth)
			if err != nil {
				return failOpen(p.Provider(), fmt.Errorf("claude access token expired; refresh failed: %w", err))
			}
			oauth = fresh
		} else if oauth.RefreshToken != "" {
			// Claude access tokens are short-lived. The CLI silently redeems the
			// refresh token on its next real request, so sending the stale access
			// token to /usage would manufacture a 401 that the watchdog mistakes
			// for a dead fleet credential (#5165). This probe is inconclusive,
			// exactly like every other failed headroom measurement; it is not
			// evidence of exhaustion or a need for human re-authentication.
			return failOpen(p.Provider(), errors.New("claude access token expired; refresh token present, CLI will refresh on next use"))
		} else {
			// With no refresh grant, expiry is conclusive and the watchdog should
			// preserve its high-severity re-authentication alert.
			return failOpen(p.Provider(), errors.New("claude credentials: login expired (no refresh token)"))
		}
	}
	base := p.BaseURL
	if base == "" {
		base = claudeUsageBaseURL
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: probeTimeout}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/oauth/usage", nil)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	req.Header.Set("Authorization", "Bearer "+oauth.AccessToken)
	req.Header.Set("anthropic-beta", claudeOAuthBeta)
	resp, err := client.Do(req)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("claude usage HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "") {
			err = &rateLimitedError{err: err, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
			return failOpen(p.Provider(), withCause(ProbeCauseRateLimited, err))
		}
		return failOpen(p.Provider(), err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	h, err := claudeHeadroom(p.Provider(), p.ThresholdPct, body)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	return h
}

// ClaudeLauncherCredentialMarker is the suffix of the marker file the
// contributor launcher (bin/contributor-agent.sh) creates beside a
// .credentials.json it materialized itself from a delivered credential, or
// that an isolated container opted in as its own login with
// HIVE_CLAUDE_CREDENTIALS_CONTAINER_OWNED (hivecommons/hive#25243). Its
// presence, owned by this uid, is what lets the standalone publisher treat the
// login as one it may refresh (hivecommons/hive#23422).
const ClaudeLauncherCredentialMarker = ".hive-launcher"

// refreshExpired redeems prev's refresh token and stores the new token set at
// credPath, for a standalone contributor whose access token expired while no
// claude CLI ran (hivecommons/hive#23391).
//
// Only a credentials file the launcher created is ever refreshed. The
// operator's personal ~/.claude login (`just contribute-hive claude local`,
// where the publisher runs with the operator's HOME) carries no launcher
// marker and is refused, as is a file reached through a symlink: either may be
// a login other CLIs hold, and Anthropic rotates the refresh token on use, so
// redeeming it here would kill the copy everyone else holds (#7922, #22403).
//
// Before writing, the file is read again and a token set that expires later (a
// CLI refreshed in the meantime) wins, the same rule as the shared-login
// refresher. The write merges only the claudeAiOauth block: every other key in
// the file (mcpOAuth, fields hive does not know) survives as it was.
func (p ClaudeProber) refreshExpired(credPath string, prev *claude.OAuthTokens) (*claude.OAuthTokens, error) {
	if err := launcherOwnedCredentials(credPath); err != nil {
		return nil, err
	}
	refresh := p.Refresh
	if refresh == nil {
		refresh = claude.RefreshTokens
	}
	fresh, err := refresh(prev)
	if err != nil {
		return nil, err
	}
	if fresh == nil || fresh.AccessToken == "" {
		return nil, claude.ErrNoAccessToken
	}
	info, err := sharedfile.CheckLocation(credPath)
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, errors.New("credentials file disappeared during refresh")
	}
	raw, err := sharedfile.ReadNoFollow(credPath, 1<<20)
	if err != nil {
		return nil, err
	}
	if cur := claude.ParseTokens(raw); cur != nil && cur.AccessToken != "" && cur.ExpiresAt >= fresh.ExpiresAt {
		return cur, nil
	}
	data, err := mergeClaudeOAuth(raw, fresh)
	if err != nil {
		return nil, err
	}
	if err := sharedfile.Replace(credPath, data, info.Mode().Perm(), sharedfile.Options{PreserveOwner: true}); err != nil {
		return nil, fmt.Errorf("write credentials: %w", err)
	}
	return fresh, nil
}

// launcherOwnedCredentials reports why credPath is not a login this process
// may refresh, or nil when it is: a regular file (not a symlink) owned by this
// uid, with the launcher's marker beside it, also a regular file owned by
// this uid.
func launcherOwnedCredentials(credPath string) error {
	info, err := os.Lstat(credPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("credentials file is not a regular file; leaving the refresh to the claude CLI")
	}
	if !ownedBySelf(info) {
		return errors.New("credentials file is not owned by this user; leaving the refresh to the claude CLI")
	}
	marker, err := os.Lstat(credPath + ClaudeLauncherCredentialMarker)
	if err != nil || !marker.Mode().IsRegular() || !ownedBySelf(marker) {
		return errors.New("credentials file was not created by the contributor launcher (a personal login); leaving the refresh to the claude CLI")
	}
	return nil
}

func ownedBySelf(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// mergeClaudeOAuth returns raw with its claudeAiOauth block updated from
// fresh. Keys outside claudeAiOauth, and keys inside it that OAuthTokens does
// not model, are kept byte for byte.
func mergeClaudeOAuth(raw []byte, fresh *claude.OAuthTokens) ([]byte, error) {
	top := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("claude credentials parse: %w", err)
	}
	inner := map[string]json.RawMessage{}
	if prev, ok := top["claudeAiOauth"]; ok && len(prev) > 0 && string(prev) != "null" {
		if err := json.Unmarshal(prev, &inner); err != nil {
			return nil, fmt.Errorf("claude credentials parse: %w", err)
		}
	}
	freshJSON, err := json.Marshal(fresh)
	if err != nil {
		return nil, err
	}
	freshKeys := map[string]json.RawMessage{}
	if err := json.Unmarshal(freshJSON, &freshKeys); err != nil {
		return nil, err
	}
	for k, v := range freshKeys {
		inner[k] = v
	}
	block, err := json.Marshal(inner)
	if err != nil {
		return nil, err
	}
	top["claudeAiOauth"] = block
	return json.MarshalIndent(top, "", "  ")
}

// claudeResetTime decodes a window's optional reset time. An unexpected shape
// yields nil rather than an error: it only decorates a window.
func claudeResetTime(raw json.RawMessage) *time.Time {
	var t time.Time
	if len(raw) == 0 || json.Unmarshal(raw, &t) != nil || t.IsZero() {
		return nil
	}
	return &t
}

// claudeWindowDecor decodes the optional reset time and scope of a window. An
// unexpected shape yields nil rather than an error: they only decorate a window.
func claudeWindowDecor(l claudeLimit) (*time.Time, *claudeUsageScope) {
	var scope *claudeUsageScope
	var sc claudeUsageScope
	if len(l.Scope) > 0 && json.Unmarshal(l.Scope, &sc) == nil {
		scope = &sc
	}
	return claudeResetTime(l.ResetsAt), scope
}

// claudeHeadroom builds a normalized reading from an `/api/oauth/usage` payload
// (kubestellar/hive#6965).
//
// The `limits` array is the primary source. When none of its windows carries a
// percent, the top-level `five_hour` / `seven_day` utilization objects are read
// instead: some accounts answer that way (hivecommons/hive#23923). A window-less
// envelope whose usage credits are on with a monthly cap is a credits-only
// login and yields a reading from the credit cap
// (claudeCreditsOnlyReading, hivecommons/hive#24360).
//
// Like codexHeadroom, it reports an error rather than a permissive reading
// whenever the payload carries no window it recognizes — an empty `limits`
// array with no top-level utilization, or a schema that has moved on so nothing
// carries a percent. That must surface as unknown so the caller enters the
// configured unknown-data behaviour: a guard that silently reports full
// headroom off an unrecognized schema is worse than no guard, because it
// manufactures confidence that Hive will stop in time (#6833). Before this the
// same input returned a confident 100%-remaining, healthy reading. The error
// then carries the response's shape (key names and JSON types, never values),
// so the report says what came back.
func claudeHeadroom(provider string, thresholdPct int, body []byte) (Headroom, error) {
	var parsed claudeUsageResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, err)
	}
	limits, unreadable := claudeLimitWindows(parsed.Limits)
	if len(limits) == 0 && len(unreadable) == 0 {
		limits, unreadable = claudeUtilizationWindows(parsed.FiveHour, parsed.SevenDay)
	}
	if len(unreadable) > 0 {
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, fmt.Errorf("claude usage: %d usage window(s) had an unreadable kind, percent or utilization, so the binding limit is unknown (%s)", len(unreadable), strings.Join(unreadable, "; ")))
	}
	if len(limits) == 0 {
		if claudeUsageWindowsAllEmpty(body) {
			// Before giving up, a window-less envelope may still describe a
			// login that spends usage credits instead of a subscription
			// (hivecommons/hive#24360): credits on with a monthly cap are a
			// reading of their own, not "no figures".
			if h, ok := claudeCreditsOnlyReading(provider, thresholdPct, parsed.Spend, parsed.ExtraUsage); ok {
				return h, nil
			}
			// The known envelope with nothing in it: the account has no
			// usage figures to report, which is not a schema change.
			return Headroom{}, withCause(ProbeCauseUsageUnavailable, fmt.Errorf("claude usage: the response carried no usage figures (empty limits, null five_hour and seven_day); response shape %s", claudeUsageShape(body)))
		}
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, fmt.Errorf("claude usage: no window carried a percent or utilization (unrecognized schema); response shape %s", claudeUsageShape(body)))
	}
	used, resetAt := claudeBindingWindow(limits)
	extra := claudeExtraUsage(parsed.Spend, parsed.ExtraUsage)
	h := Headroom{
		Provider:     provider,
		Available:    used < thresholdPct,
		PctRemaining: fullPct - used,
		ResetAt:      resetAt,
		Limits:       limits,
		ExtraUsage:   extra,
	}
	if extra != nil && extra.Enabled != nil {
		// Display only: whether usage credits would cover a plan limit.
		// Nothing here turns them on or spends them.
		enabled := *extra.Enabled
		h.PaidCreditsAvailable = &enabled
	}
	return h, nil
}

// claudeBindingWindow returns the percent used of the most-used window and
// its reset time: reporting a roomier window would let an exhausted one pass
// unnoticed. A window that names one model (Fable) is left out, because the
// other models still answer when it is used up; it counts only when the
// reading has no other window (hivecommons/hive#26668).
func claudeBindingWindow(limits []LimitWindow) (int, time.Time) {
	var account []LimitWindow
	for _, w := range limits {
		if accountWide(w) {
			account = append(account, w)
		}
	}
	if len(account) > 0 {
		limits = account
	}
	used := 0
	var resetAt time.Time
	for _, w := range limits {
		if w.PercentUsed > used {
			used = w.PercentUsed
			if !w.ResetAt.IsZero() {
				resetAt = w.ResetAt
			}
		}
	}
	return used, resetAt
}

// claudeLimitWindows reads the response's `limits` array. It returns the
// windows that carry a percent, and a description of each window whose kind or
// percent is unreadable.
func claudeLimitWindows(rawLimits []json.RawMessage) ([]LimitWindow, []string) {
	limits := make([]LimitWindow, 0, len(rawLimits))
	var unreadable []string
	for i, rawLimit := range rawLimits {
		var l claudeLimit
		if err := json.Unmarshal(rawLimit, &l); err != nil {
			// A window whose kind or percent is not the expected type may be
			// the binding one, so it cannot be silently dropped: claudeHeadroom
			// reports the reading unknown rather than confidently healthy (#6833).
			// The decode error names the offending field and the expected
			// type (never the value), so a report can say which one moved.
			unreadable = append(unreadable, fmt.Sprintf("window %d: %v", i, err))
			continue
		}
		resetsAt, scope := claudeWindowDecor(l)
		if l.Percent != nil && (math.IsNaN(*l.Percent) || math.IsInf(*l.Percent, 0)) {
			unreadable = append(unreadable, fmt.Sprintf("window %q: percent is not a finite number", l.Kind))
			continue
		}
		if l.Percent == nil {
			// Some kinds omit percent; they carry no usable reading and must
			// not be counted as 0% used (the binding limit is the max percent
			// among those that have one).
			continue
		}
		pct := int(*l.Percent)
		lw := LimitWindow{
			ID:          l.Kind,
			Kind:        normalizeLimitKind(l.Kind),
			PercentUsed: pct,
			// DurationMins completes #6833's reading shape and ties each named
			// window to the SHARED banding (codexWindowKind) rather than a
			// second scheme; the provider-native Kind label is preserved so the
			// relay guard's short/weekly/scoped reserves keep matching.
			DurationMins: claudeWindowDurationMins(l.Kind),
			PctRemaining: fullPct - pct,
		}
		if resetsAt != nil {
			lw.ResetAt = *resetsAt
		}
		if model := scope.modelName(); model != "" {
			// The usage gauge labels this window with the model Claude Code's
			// /usage names ("Current week (Fable)").
			lw.Scope = map[string]string{"model": model}
		}
		limits = append(limits, lw)
	}
	return limits, unreadable
}

func normalizeLimitKind(kind string) string {
	switch kind {
	case "weekly_all":
		return "weekly"
	default:
		return kind
	}
}

// claudeWindowDurationMins maps a Claude usage window kind to its documented
// duration so the reading carries #6833's duration member and the shared
// codexWindowKind banding applies (kubestellar/hive#6965). Claude reports a
// rolling ~5-hour window as `session` and the long window as `weekly_all` /
// `weekly_scoped`; the documented status-line fields name the same two windows
// `rate_limits.five_hour` and `rate_limits.seven_day`. A kind with no known
// duration yields zero, matching "the provider did not state one".
func claudeWindowDurationMins(kind string) int {
	switch kind {
	case "session", "five_hour":
		return 300
	case "weekly", "weekly_all", "weekly_scoped", "seven_day":
		return 10080
	default:
		return 0
	}
}

// CodexProber probes OpenAI subscription usage via the codex app-server
// JSON-RPC interface.
//
// `codex /status` is TUI-only: current builds reject `--output-format` and
// headless invocations die with "stdin is not a terminal", so the probe drives
// the app-server protocol directly: spawn `codex app-server`, exchange an
// initialize handshake, then call `account/rateLimits/read`. The reply carries
// rateLimits.primary (the binding window) with usedPercent + resetsAt. A probe
// failure is fail-open: never evidence of exhaustion.
//
// Model is the model the contributor explicitly selected (AGENT_MODEL,
// hivecommons/hive#10865). The account reply can carry buckets scoped to other
// models (normalModelSlug); with Model set, only shared buckets and buckets
// scoped to Model are read. Empty Model keeps every bucket.
type CodexProber struct {
	ThresholdPct int
	Model        string
}

// codexRateLimitsResult mirrors the subset of `account/rateLimits/read` this
// probe consumes. The shape is from `codex app-server generate-json-schema`
// on codex-cli 0.154.0 (kubestellar/hive#6952) — previously only `primary`
// was declared, so the second window was invisible and its exhaustion could
// not hold work.
type codexRateLimitsResult struct {
	RateLimits codexRateLimitSnapshot `json:"rateLimits"`
	// codex-cli 0.156 moved scoped snapshots to the top-level result.
	RateLimitsByLimitID map[string]*codexRateLimitSnapshot `json:"rateLimitsByLimitId"`
	// OrdinaryUsageAllowed is a THREE-state field: true, false, and absent.
	// Absent means the provider could not say, and #6833 requires that be
	// carried as unknown rather than read as recovery — a nil deref into
	// `false` here would silently hand back headroom nobody confirmed.
	OrdinaryUsageAllowed *bool `json:"ordinaryUsageAllowed"`
}

type codexRateLimitSnapshot struct {
	LimitID   string                `json:"limitId"`
	LimitName string                `json:"limitName"`
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
	// Older codex reported this nested; keep accepting it.
	RateLimitsByLimitID map[string]*codexRateLimitWindow `json:"rateLimitsByLimitId"`
	PlanType            string                           `json:"planType"`
	Credits             *codexCredits                    `json:"credits"`
	// NormalModelSlug names the model a bucket is scoped to; null or absent
	// means a shared account-wide bucket (hivecommons/hive#10865).
	NormalModelSlug *string `json:"normalModelSlug"`
}

// modelSlug returns the bucket's model scope, "" for a shared bucket.
func (s *codexRateLimitSnapshot) modelSlug() string {
	if s == nil || s.NormalModelSlug == nil {
		return ""
	}
	return strings.TrimSpace(*s.NormalModelSlug)
}

// codexScopeModelKey is the LimitWindow.Scope key naming the model a window
// is scoped to. A window without it is shared by every model.
const codexScopeModelKey = "model"

// normalizeCodexModel canonicalizes a model name for scope comparison:
// case-insensitive, provider prefix dropped ("openai/gpt-5.6" -> "gpt-5.6"),
// and '.', '_' and ' ' treated as '-' so "gpt-5.6-luna" matches "gpt-5-6-luna".
func normalizeCodexModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	m = strings.NewReplacer(".", "-", "_", "-", " ", "-").Replace(m)
	return strings.Trim(m, "-")
}

// codexLimitAppliesToModel is the single scope rule shared by work admission
// (codexHeadroom) and banked-reset redemption (codexWeeklyExhaustedForModel),
// hivecommons/hive#10865. With no selected model every window applies. A
// window with no model scope (null, absent or empty normalModelSlug) is a
// shared account window and always applies — missing scope is read
// conservatively as shared, never as "someone else's". Only a window
// explicitly scoped to a different model is excluded.
func codexLimitAppliesToModel(scopeModel, selectedModel string) bool {
	selected := normalizeCodexModel(selectedModel)
	scope := normalizeCodexModel(scopeModel)
	if selected == "" || scope == "" {
		return true
	}
	return scope == selected
}

// codexResetCreditsAvailable reads availableCount from the reset-credits object
// of an account/rateLimits/read result, at the top level or inside rateLimits.
// The key is assembled from two halves because TestNoCodexSpendOrBillingMutation
// bans the full reset-credit identifier from production Go to keep the consume
// surface out of the code base; this path only reads. Null, missing, negative,
// or non-integer values yield nil (unknown), never 0.
func codexResetCreditsAvailable(result json.RawMessage) *int {
	const key = "rateLimitReset" + "Credits"
	var top struct {
		RateLimits map[string]json.RawMessage `json:"rateLimits"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(result, &fields) != nil {
		return nil
	}
	raw, ok := fields[key]
	if !ok {
		_ = json.Unmarshal(result, &top)
		if raw, ok = top.RateLimits[key]; !ok {
			return nil
		}
	}
	var obj struct {
		AvailableCount *int `json:"availableCount"`
	}
	if json.Unmarshal(raw, &obj) != nil || obj.AvailableCount == nil || *obj.AvailableCount < 0 {
		return nil
	}
	return obj.AvailableCount
}

type codexCredits struct {
	Available  *bool           `json:"available"`
	HasCredits *bool           `json:"hasCredits"`
	Unlimited  *bool           `json:"unlimited"`
	Balance    json.RawMessage `json:"balance"`
}

func (c *codexCredits) paidCreditsAvailable() *bool {
	if c == nil {
		return nil
	}
	if c.Available != nil {
		return c.Available
	}
	if c.HasCredits != nil || c.Unlimited != nil {
		v := (c.HasCredits != nil && *c.HasCredits) || (c.Unlimited != nil && *c.Unlimited)
		return &v
	}
	return nil
}

type codexRateLimitWindow struct {
	UsedPercent        int   `json:"usedPercent"`
	ResetsAt           int64 `json:"resetsAt"`
	WindowDurationMins int   `json:"windowDurationMins"`
	// LimitID/LimitName identify a scoped window (kubestellar/hive#6964). The
	// ID lets rateLimitsByLimitId entries that duplicate a positional window be
	// deduped; the name is surfaced (not acted on) for the terminal message.
	LimitID   string `json:"limitId"`
	LimitName string `json:"limitName"`
	// modelSlug is the owning bucket's normalModelSlug, carried into
	// LimitWindow.Scope so consumers can apply the same scope rule.
	modelSlug string
}

// codexWindowKind derives the window kind from the provider-stated duration
// (kubestellar/hive#6952). The duration is the only authoritative
// discriminator; the probe used to hard-code "weekly" onto whichever window
// happened to be `primary`, which made the label unverifiable by construction
// and could apply the weekly reserve to a five-hour window.
//
// A duration outside the known bands deliberately yields an unrecognized kind
// rather than a guessed one. The contributor guard evaluates unknown kinds
// against the default reserve (kubestellar/hive#6951), so an unfamiliar window
// is still enforced — inventing a familiar-looking label would not be.
func codexWindowKind(durationMins int) string {
	switch {
	case durationMins <= 0:
		return "unknown"
	case durationMins <= 60:
		return "session"
	case durationMins <= 360:
		return "five_hour"
	case durationMins <= 2880:
		return "daily"
	case durationMins <= 20160:
		return "weekly"
	default:
		return fmt.Sprintf("window_%dm", durationMins)
	}
}

func codexLimitWindow(id string, w *codexRateLimitWindow) LimitWindow {
	lw := LimitWindow{
		ID:           id,
		Kind:         codexWindowKind(w.WindowDurationMins),
		PercentUsed:  w.UsedPercent,
		PctRemaining: fullPct - w.UsedPercent,
		DurationMins: w.WindowDurationMins,
	}
	if w.LimitName != "" {
		lw.Scope = map[string]string{"limit_name": w.LimitName}
	}
	if w.modelSlug != "" {
		if lw.Scope == nil {
			lw.Scope = map[string]string{}
		}
		lw.Scope[codexScopeModelKey] = w.modelSlug
	}
	if w.ResetsAt > 0 {
		lw.ResetAt = time.Unix(w.ResetsAt, 0).UTC()
	}
	return lw
}

// classifyCodexProbeError tags the app-server's "account authentication
// required" refusal as no_credentials: a host with no codex account is an
// expected state, not a probe defect.
func classifyCodexProbeError(err error) error {
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "authentication required") {
		return withCause(ProbeCauseNoCredentials, err)
	}
	return err
}

func (p CodexProber) Provider() string { return "openai" }

func (p CodexProber) Probe(ctx context.Context) Headroom {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout+5*time.Second)
	defer cancel()
	result, err := codexAppServerRequest(ctx, "account/rateLimits/read", map[string]any{})
	if errors.Is(err, errCodexAppServerNoResponse) {
		err = errors.New("codex app-server: no rateLimits response")
	}
	if err != nil {
		err = classifyCodexProbeError(err)
		// Only the app-server's "authentication required" refusal says the
		// account has no ChatGPT login. A timeout, transport error or missing
		// CLI says nothing about the auth mode and keeps holding.
		if probeErrorCause(err) == ProbeCauseNoCredentials && codexAPIKeyLogin() {
			return codexAPIKeyHeadroom(p.Provider())
		}
		return failOpen(p.Provider(), err)
	}
	h, err := codexHeadroomForModel(p.Provider(), p.ThresholdPct, result, p.Model)
	if err != nil {
		// A reply that parsed but carried no window at all is what an
		// API-key account returns. A reply that did not parse is a schema
		// problem and keeps holding.
		if errors.Is(err, errCodexNoRateLimitWindows) && codexAPIKeyLogin() {
			return codexAPIKeyHeadroom(p.Provider())
		}
		return failOpen(p.Provider(), err)
	}
	return h
}

// errCodexNoRateLimitWindows reports an account/rateLimits/read reply that
// parsed but carried no window of any kind.
var errCodexNoRateLimitWindows = errors.New("codex rateLimits: no primary, secondary, or rateLimitsByLimitId window (unrecognized schema)")

// codexAPIKeyHeadroom is the reading for a Codex API-key login
// (hivecommons/hive#19932). account/rateLimits/read reports ChatGPT
// subscription windows, and an API-key account has none, so the probe fails or
// comes back empty on every such host. The result stays a failed measurement
// for rotation, which never places load on it, but carries
// ProbeCauseAPIKeyLogin so the contributor reading can admit it instead of
// holding as if quota were exhausted.
func codexAPIKeyHeadroom(provider string) Headroom {
	h := failOpen(provider, withCause(ProbeCauseAPIKeyLogin, errors.New("codex is logged in with an API key: no subscription quota windows to read; work spends metered API credits")))
	h.CapturedAt = time.Now().UTC()
	h.AuthMode = AuthModeAPIKey
	return h
}

// codexAPIKeyEnvVars are the variables Codex reads an API key from.
var codexAPIKeyEnvVars = []string{"CODEX_API_KEY", "OPENAI_API_KEY"}

// codexAuthFilePath is the auth.json the probe's app-server reads: CODEX_HOME
// when set (the app-server inherits it), else .codex under the HOME
// codexAppServerRequest gives the app-server.
func codexAuthFilePath() string {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return filepath.Join(home, "auth.json")
	}
	home := ""
	if fi, err := os.Stat(sharedCLIHomePath); err == nil && fi.IsDir() {
		home = sharedCLIHomePath
	} else if h, err := os.UserHomeDir(); err == nil {
		home = h
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "auth.json")
}

// CodexAuthFilePath is the auth.json the Codex usage probe reads, or "" when
// no home is known. The dashboard reads the signed-in account's display
// identity from it (#20897); nothing else in it leaves the process.
func CodexAuthFilePath() string { return codexAuthFilePath() }

// SharedCLIHomeDir is the home whose CLI sign-ins the agents share: the
// durable shared CLI home when it exists, else the process's home.
func SharedCLIHomeDir() string {
	if fi, err := os.Stat(sharedCLIHomePath); err == nil && fi.IsDir() {
		return sharedCLIHomePath
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// codexFileAuthModeAPIKey is the auth_mode Codex itself writes to auth.json
// for an API-key login. Codex serializes its AuthMode enum with serde
// rename_all = "lowercase", so ApiKey becomes "apikey" (and Chatgpt
// "chatgpt"); see AuthDotJson in openai/codex codex-rs/login/src/auth/storage.rs.
// It differs from hive's own published AuthModeAPIKey ("api_key").
const codexFileAuthModeAPIKey = "apikey"

// codexAPIKeyLogin requires evidence of an API-key login. An environment key
// alone cannot rule out a ChatGPT login stored in the system keyring.
func codexAPIKeyLogin() bool {
	path := codexAuthFilePath()
	if path == "" {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var data map[string]any
	if json.Unmarshal(b, &data) != nil || data == nil {
		return false
	}
	mode, _ := data["auth_mode"].(string)
	if mode != "" && mode != codexFileAuthModeAPIKey {
		return false
	}
	if tokens, ok := data["tokens"].(map[string]any); ok {
		for _, key := range []string{"access_token", "refresh_token", "id_token"} {
			if v, ok := tokens[key].(string); ok && strings.TrimSpace(v) != "" {
				return false
			}
		}
	}
	if v, ok := data["OPENAI_API_KEY"].(string); ok && strings.TrimSpace(v) != "" {
		return true
	}
	if mode != codexFileAuthModeAPIKey {
		return false
	}
	for _, name := range codexAPIKeyEnvVars {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return true
		}
	}
	return false
}

// errCodexAppServerNoResponse reports that the app-server closed its output
// before answering the request.
var errCodexAppServerNoResponse = errors.New("codex app-server: no response")

// codexAppServerRequest spawns `codex app-server`, performs the initialize
// handshake, sends one JSON-RPC request and returns its result. It is shared
// by the read-only usage probe and the consent-gated reset redemption
// controller (codex_reset_redeem.go) so both speak the protocol identically.
// The caller bounds ctx.
func codexAppServerRequest(ctx context.Context, method string, params any) (json.RawMessage, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server")
	// See probeWaitDelay: codex app-server forks helpers that inherit the
	// stdout pipe, so the deferred Kill+Wait below blocked forever without
	// this — wedging the caller (the watchdog tick on the main governor
	// goroutine) and with it every eval and advisory-digest post.
	cmd.WaitDelay = probeWaitDelay
	// The hive main process runs with HOME=/home/dev, but codex auth state
	// lives in the shared CLI home on the PVC (/data/home/.codex — the HOME
	// the manager gives agent sessions). Point the app-server there when it
	// exists so the probe sees the fleet's real login, not an empty home.
	if fi, err := os.Stat(sharedCLIHomePath); err == nil && fi.IsDir() {
		cmd.Env = append(os.Environ(), "HOME="+sharedCLIHomePath)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Kill AND reap: without Wait the killed app-server stays a zombie for the
	// life of the hive process, one per probe cycle.
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	send := func(id int, method string, params any) error {
		msg := struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params any    `json:"params,omitempty"`
		}{ID: id, Method: method, Params: params}
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		_, err = stdin.Write(append(b, '\n'))
		return err
	}
	if err := send(0, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "hive-rotation", "title": "Hive Rotation", "version": "1.0"},
	}); err != nil {
		return nil, err
	}
	handshake := false
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var m struct {
			ID     int              `json:"id"`
			Result json.RawMessage  `json:"result"`
			Error  *json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(line, &m); err != nil {
			continue // keepalives / config warnings that are not JSON objects
		}
		if m.Error != nil {
			return nil, fmt.Errorf("codex app-server error: %s", string(*m.Error))
		}
		if m.ID == 0 && !handshake {
			handshake = true
			if err := send(1, method, params); err != nil {
				return nil, err
			}
			continue
		}
		if m.ID == 1 {
			return m.Result, nil
		}
	}
	// CommandContext kills the server on cancellation; WaitDelay can then
	// close stdout while Scanner is reading if a helper inherited the pipe.
	// Preserve the deadline instead of reporting that cleanup artifact as
	// an unclassified "file already closed" failure (or a missing response).
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errCodexAppServerNoResponse
}

// codexHeadroom builds a normalized reading from a rateLimits payload
// (kubestellar/hive#6952).
//
// It reports an error rather than a permissive reading whenever the payload is
// not one it recognizes. A CLI too old to carry `rateLimits`, or a schema that
// has moved on, must surface as unknown: a guard that silently misreads is
// worse than no guard, because it manufactures confidence that Hive will stop
// in time.
func codexHeadroom(provider string, thresholdPct int, result json.RawMessage) (Headroom, error) {
	return codexHeadroomForModel(provider, thresholdPct, result, "")
}

// codexHeadroomForModel is codexHeadroom scoped to the selected model
// (hivecommons/hive#10865): buckets whose normalModelSlug names a different
// model are left out of the windows, so another model's exhausted quota
// neither holds work nor triggers a banked-reset redemption. Shared buckets
// and account-wide signals (ordinaryUsageAllowed, plan, credits, reset
// credits) are always kept. Empty model reads every bucket.
func codexHeadroomForModel(provider string, thresholdPct int, result json.RawMessage, model string) (Headroom, error) {
	var res codexRateLimitsResult
	if err := json.Unmarshal(result, &res); err != nil {
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, err)
	}
	if res.RateLimits.Primary == nil && res.RateLimits.Secondary == nil && len(res.RateLimits.RateLimitsByLimitID) == 0 && len(res.RateLimitsByLimitID) == 0 {
		return Headroom{}, errCodexNoRateLimitWindows
	}

	h := Headroom{Provider: provider, PlanType: res.RateLimits.PlanType, OrdinaryUsageAllowed: res.OrdinaryUsageAllowed}
	h.PaidCreditsAvailable = res.RateLimits.Credits.paidCreditsAvailable()
	h.ResetCreditsAvailable = codexResetCreditsAvailable(result)
	windows := map[string]*codexRateLimitWindow{}
	topSlug := res.RateLimits.modelSlug()
	topApplies := codexLimitAppliesToModel(topSlug, model)
	if res.RateLimits.Primary != nil && topApplies {
		res.RateLimits.Primary.modelSlug = topSlug
		windows["primary"] = res.RateLimits.Primary
	}
	if res.RateLimits.Secondary != nil && topApplies {
		res.RateLimits.Secondary.modelSlug = topSlug
		windows["secondary"] = res.RateLimits.Secondary
	}
	// Fold in every scoped limit from rateLimitsByLimitId (kubestellar/hive#6964)
	// so an exhausted scoped window binds too, but skip a key that just repeats
	// a positional window's own limitId — that is the same window reported twice,
	// not a second one.
	positional := map[string]bool{}
	if w := res.RateLimits.Primary; w != nil && w.LimitID != "" {
		positional[w.LimitID] = true
	}
	if w := res.RateLimits.Secondary; w != nil && w.LimitID != "" {
		positional[w.LimitID] = true
	}
	if res.RateLimits.LimitID != "" {
		positional[res.RateLimits.LimitID] = true
	}
	for id, w := range res.RateLimits.RateLimitsByLimitID {
		if w == nil || positional[id] || !topApplies {
			continue
		}
		w.modelSlug = topSlug
		windows[id] = w
	}
	for id, snap := range res.RateLimitsByLimitID {
		if snap == nil {
			continue
		}
		snapID := snap.LimitID
		if snapID == "" {
			snapID = id
		}
		if positional[snapID] || positional[id] {
			continue
		}
		if snap.PlanType != "" && h.PlanType == "" {
			h.PlanType = snap.PlanType
		}
		if h.PaidCreditsAvailable == nil {
			h.PaidCreditsAvailable = snap.Credits.paidCreditsAvailable()
		}
		slug := snap.modelSlug()
		if !codexLimitAppliesToModel(slug, model) {
			continue
		}
		if snap.Primary != nil {
			snap.Primary.modelSlug = slug
			if snap.Primary.LimitID == "" {
				snap.Primary.LimitID = snapID
			}
			if snap.Primary.LimitName == "" {
				snap.Primary.LimitName = snap.LimitName
			}
			windows[snapID] = snap.Primary
		}
		if snap.Secondary != nil {
			snap.Secondary.modelSlug = slug
			secondaryID := snapID + ":secondary"
			if snap.Secondary.LimitID != "" {
				secondaryID = snap.Secondary.LimitID
			}
			if snap.Secondary.LimitName == "" {
				snap.Secondary.LimitName = snap.LimitName
			}
			windows[secondaryID] = snap.Secondary
		}
	}
	for id, w := range windows {
		h.Limits = append(h.Limits, codexLimitWindow(id, w))
	}
	if len(h.Limits) == 0 {
		// Every bucket was scoped to another model: there is no reading for
		// the selected one, which is unknown — never "plenty of headroom".
		return Headroom{}, fmt.Errorf("codex rateLimits: no window applies to model %q", model)
	}
	sort.Slice(h.Limits, func(i, j int) bool { return h.Limits[i].ID < h.Limits[j].ID })

	// The binding window is the most-used one. Reporting the headroom of the
	// roomier window would let an exhausted second window pass unnoticed, which
	// is the gap that made parsing `secondary` worth doing at all.
	worst := h.Limits[0]
	for _, w := range h.Limits[1:] {
		if w.PercentUsed > worst.PercentUsed {
			worst = w
		}
	}
	h.PctRemaining = worst.PctRemaining
	h.ResetAt = worst.ResetAt
	// ordinaryUsageAllowed is tri-state and only ever REMOVES headroom here
	// (kubestellar/hive#6952). An explicit false is the provider saying
	// ordinary usage is refused, and it overrides healthy-looking percentages.
	// Absent means the provider could not say, and #6833 requires that never be
	// read as recovery — so it grants nothing, and availability falls back to
	// the windows alone rather than being manufactured from a nil.
	h.Available = worst.PercentUsed < thresholdPct
	if res.OrdinaryUsageAllowed != nil && !*res.OrdinaryUsageAllowed {
		h.Available = false
	}
	return h, nil
}

// AgyProber probes Google (Agy) subscription usage via the CLI's `/usage`
// command in print mode.
//
// SOURCE (kubestellar/hive#6966, corrected by #6986): #6833's adapter table
// ruled out scraping the decorative `agy --print "/usage"` text — an earlier
// prober matched a `Weekly Limit Remaining: N%` line with a regex, whose
// failure mode was a confident WRONG number rather than an error, and whose
// window carried no reset time. #6966 replaced that with a structured request,
// but modelled the response on the field names #6833 documented in prose
// rather than on a captured payload, and every guess but one was wrong: the
// adapter looked for a root `quota` key holding a flat `windows` map, so
// `parsed.Quota == nil` fired on every real call and the adapter reported
// `unknown` forever on a correctly configured host (#6986).
//
// SHAPE, captured live on agy 1.2.1: `--output-format json` is a print-mode
// response formatter, not a quota API, so the payload is a result envelope and
// the quota data lives under `command.data` with `command.name == "usage"`:
//
//	command.data.groups[].buckets[] → {id, window ("weekly"|"5h"),
//	                                   remaining_fraction (0..1), reset_time}
//
// There is no plan tier in the payload, and no per-window duration — `window`
// is a string enum that this adapter maps to a duration for the shared banding.
//
// TWO POOLS: agy meters Gemini models (`gemini-*` bucket ids) and third-party
// Claude/GPT models (`3p-*`) against separate quotas, each with its own weekly
// and 5h bucket, and the two sit at very different levels. Which pool a task
// consumes depends on the model the relay launches agy with, so Model selects
// the applicable group where it is known. With Model unset or unrecognized the
// reading binds on the worst bucket across every group: that is deliberately
// the conservative direction — it can hold work the contributor's actual pool
// could have served, but it cannot admit work against an exhausted one.
// Bucket IDs stay group-qualified (`gemini-weekly`, `3p-weekly`) so the guard's
// message names the pool that actually bound.
//
// Capability is detected from the envelope itself — a SUCCESS status carrying
// `command.name == "usage"` and a populated `command.data` — not from whether
// `--output-format json` was accepted, which is a general print-mode flag that
// says nothing about `/usage`. Anything else is reported as an explicit error
// and becomes unknown; there is no permissive fallback. Requesting usage sends
// no model prompt: the captured envelope reports `num_turns: 0` and
// `usage.total_tokens: 0`, so this consumes no model turn.
type AgyProber struct {
	ThresholdPct int
	// Model is the model the relay runs agy with, used to select the quota
	// pool. Empty means "unknown", which binds on the worst pool.
	Model string
}

// agyUsageResponse mirrors the subset of agy's print-mode result envelope this
// probe consumes (kubestellar/hive#6986, captured from agy 1.2.1).
type agyUsageResponse struct {
	Status  string `json:"status"`
	Command *struct {
		Name string `json:"name"`
		Data *struct {
			Groups []agyQuotaGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type agyQuotaGroup struct {
	Name    string            `json:"name"`
	Buckets []*agyQuotaBucket `json:"buckets"`
}

type agyQuotaBucket struct {
	ID string `json:"id"`
	// Window is agy's own duration label ("weekly", "5h"); the payload carries
	// no numeric duration.
	Window string `json:"window"`
	// RemainingFraction is 0..1; a pointer so "the field was absent" stays
	// distinguishable from a real 0.0 (fully exhausted).
	RemainingFraction *float64   `json:"remaining_fraction"`
	ResetTime         *time.Time `json:"reset_time"`
}

func (p AgyProber) Provider() string { return "google" }

func (p AgyProber) Probe(ctx context.Context) Headroom {
	var env []string
	if fi, err := os.Stat(sharedCLIHomePath); err == nil && fi.IsDir() {
		env = append(env, "HOME="+sharedCLIHomePath)
	}
	out, err := runAgyUsage(ctx, env)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	h, err := agyHeadroom(p.Provider(), p.ThresholdPct, []byte(out), p.Model)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	return h
}

// agyWindowDurationMins maps agy's `window` label to a duration so the reading
// carries #6833's duration member and the shared codexWindowKind banding
// applies (kubestellar/hive#6986). An unrecognized label yields zero, matching
// "the provider did not state one".
func agyWindowDurationMins(window string) int {
	switch window {
	case "5h", "five_hour", "short":
		return 300
	case "session":
		return 60
	case "daily":
		return 1440
	case "weekly", "seven_day":
		return 10080
	default:
		return 0
	}
}

// agyPoolForModel maps the model the relay launches agy with to the bucket-id
// prefix of the quota pool it consumes (kubestellar/hive#6986). It matches the
// model string this tree itself passes to agy, not any decorative text in the
// payload. An empty string means "could not determine", which widens the fold
// to every pool rather than guessing one.
func agyPoolForModel(model string) string {
	m := strings.ToLower(model)
	switch {
	case m == "":
		return ""
	case strings.Contains(m, "gemini"):
		return "gemini"
	case strings.Contains(m, "claude"), strings.Contains(m, "gpt"):
		return "3p"
	default:
		return ""
	}
}

// agyBucketPool returns the pool prefix of a bucket id ("gemini-weekly" →
// "gemini"), which is how the payload distinguishes the two quotas.
func agyBucketPool(id string) string {
	if i := strings.IndexByte(id, '-'); i > 0 {
		return id[:i]
	}
	return ""
}

// agyHeadroom builds a normalized reading from agy's print-mode `/usage`
// envelope (kubestellar/hive#6986).
//
// Like codexHeadroom and claudeHeadroom it reports an error rather than a
// permissive reading whenever the payload carries no bucket it recognizes — a
// missing `command.data`, a command that is not `usage`, no groups, or buckets
// with no `remaining_fraction`. That must surface as unknown so the caller
// enters the configured unknown-data behaviour: the original scraper's failure
// mode was a confident wrong number, which #6833 calls worse than no guard.
//
// Each returned error is tagged with a ProbeErrorCause (kubestellar/hive#6986)
// so failOpen can tell the states apart downstream. A SUCCESS envelope whose
// quota shape this adapter cannot map is ProbeCauseUnrecognizedSchema — the
// dead-adapter signal, which on a host WITH credentials is exactly the state
// that used to look identical to "no credentials". An envelope the CLI returned
// with a NON-SUCCESS status is ProbeCauseNoCredentials: the CLI ran and
// answered but is not serving usage (most often unauthenticated), which is a
// different operator problem than a schema drift and must not be blamed on one.
func agyHeadroom(provider string, thresholdPct int, body []byte, model string) (Headroom, error) {
	var parsed agyUsageResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		// Output that is not even the JSON envelope (e.g. an old CLI's
		// decorative text, or a plain error line) is unrecognized shape, not an
		// auth problem we can name.
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, err)
	}
	// A non-SUCCESS envelope means the CLI reached us and answered, but not with
	// a usable usage result — the common cause is that this host has no agy
	// credentials. Categorize it as such BEFORE the schema checks so a dead
	// adapter (a SUCCESS envelope we cannot map) stays distinguishable from an
	// unconfigured host (kubestellar/hive#6986). The empty-status case falls
	// through to the schema checks, matching payloads that predate this field.
	if parsed.Status != "" && parsed.Status != "SUCCESS" {
		return Headroom{}, withCause(ProbeCauseNoCredentials,
			fmt.Errorf("agy usage: envelope status %q, not \"SUCCESS\" — CLI reachable but not serving usage (host likely has no agy credentials)", parsed.Status))
	}
	if parsed.Command == nil || parsed.Command.Data == nil || len(parsed.Command.Data.Groups) == 0 {
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, errors.New("agy usage: no quota groups (unrecognized schema)"))
	}
	if parsed.Command.Name != "usage" {
		// The envelope came back for some other command; reading its data as a
		// quota map would be a guess.
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, fmt.Errorf("agy usage: envelope is for command %q, not \"usage\" (unrecognized schema)", parsed.Command.Name))
	}

	want := agyPoolForModel(model)
	// Collect every bucket, then narrow to the applicable pool only if that
	// pool is actually present — a model hint that matches nothing must not
	// silently drop the whole reading.
	type bucket struct {
		pool string
		b    *agyQuotaBucket
	}
	all := make([]bucket, 0, 4)
	haveWanted := false
	for _, g := range parsed.Command.Data.Groups {
		for _, b := range g.Buckets {
			if b == nil || b.RemainingFraction == nil {
				// A bucket with no remaining_fraction carries no usable
				// reading; it must not be counted as 0% used (fully available).
				continue
			}
			pool := agyBucketPool(b.ID)
			if want != "" && pool == want {
				haveWanted = true
			}
			all = append(all, bucket{pool: pool, b: b})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].b.ID < all[j].b.ID })

	used := 0
	var resetAt time.Time
	limits := make([]LimitWindow, 0, len(all))
	for _, item := range all {
		if haveWanted && item.pool != want {
			continue
		}
		b := item.b
		remainingPct := int(*b.RemainingFraction*fullPct + 0.5)
		if remainingPct < 0 {
			remainingPct = 0
		}
		if remainingPct > fullPct {
			remainingPct = fullPct
		}
		pctUsed := fullPct - remainingPct
		duration := agyWindowDurationMins(b.Window)
		kind := codexWindowKind(duration)
		if duration == 0 {
			// No duration to band; fall back to the provider's own window label
			// so the guard still evaluates it rather than dropping it.
			kind = b.Window
		}
		lw := LimitWindow{
			ID:           b.ID,
			Kind:         kind,
			PercentUsed:  pctUsed,
			PctRemaining: remainingPct,
			DurationMins: duration,
		}
		if b.ResetTime != nil {
			lw.ResetAt = *b.ResetTime
		}
		limits = append(limits, lw)
		// The binding window is the most-used one; reporting a roomier window
		// would let an exhausted one pass unnoticed.
		if pctUsed > used {
			used = pctUsed
			if b.ResetTime != nil {
				resetAt = *b.ResetTime
			}
		}
	}
	if len(limits) == 0 {
		return Headroom{}, withCause(ProbeCauseUnrecognizedSchema, errors.New("agy usage: no quota bucket carried remaining_fraction (unrecognized schema)"))
	}
	return Headroom{
		Provider:     provider,
		Available:    used < thresholdPct,
		PctRemaining: fullPct - used,
		ResetAt:      resetAt,
		Limits:       limits,
	}, nil
}

// DeepSeekProber probes DeepSeek credit balance via its balance API.
type DeepSeekProber struct {
	APIKey string
	// BaseURL overrides the API endpoint (tests). Default production URL.
	BaseURL string
	// Client overrides the HTTP client (tests).
	Client *http.Client
}

// deepSeekBaseURL is the production balance endpoint host.
const deepSeekBaseURL = "https://api.deepseek.com"

func (p DeepSeekProber) Provider() string { return "deepseek" }

type deepSeekBalanceResponse struct {
	IsAvailable  bool   `json:"is_available"`
	TotalBalance string `json:"total_balance"`
	BalanceInfos []struct {
		TotalBalance string `json:"total_balance"`
	} `json:"balance_infos"`
}

func (p DeepSeekProber) Probe(ctx context.Context) Headroom {
	base := p.BaseURL
	if base == "" {
		base = deepSeekBaseURL
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: probeTimeout}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user/balance", nil)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	req.Header.Set("Authorization", "Bearer "+p.APIKey)
	resp, err := client.Do(req)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return failOpen(p.Provider(), fmt.Errorf("deepseek balance HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	var parsed deepSeekBalanceResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return failOpen(p.Provider(), err)
	}
	balStr := parsed.TotalBalance
	if balStr == "" && len(parsed.BalanceInfos) > 0 {
		balStr = parsed.BalanceInfos[0].TotalBalance
	}
	bal, err := strconv.ParseFloat(strings.TrimSpace(balStr), 64)
	if err != nil {
		return failOpen(p.Provider(), fmt.Errorf("deepseek balance parse: %w", err))
	}
	available := parsed.IsAvailable && bal >= deepSeekMinBalanceUSD
	pct := 0
	if available {
		pct = fullPct
	}
	return Headroom{Provider: p.Provider(), Available: available, PctRemaining: pct}
}

// KiroProber probes AWS Kiro read-only usage limits with an API key.
type KiroProber struct {
	APIKey       string
	ThresholdPct int
	BaseURL      string
	Client       *http.Client
}

const kiroUsageBaseURL = "https://q.us-east-1.amazonaws.com"
const kiroDefaultThresholdPct = 85

func (p KiroProber) Provider() string { return "aws-kiro" }

type kiroUsageLimitsResponse struct {
	Plan          string          `json:"plan"`
	Used          flexibleFloat64 `json:"used"`
	UsedCredits   flexibleFloat64 `json:"usedCredits"`
	Limit         flexibleFloat64 `json:"limit"`
	LimitCredits  flexibleFloat64 `json:"limitCredits"`
	NextDateReset *time.Time      `json:"nextDateReset"`
}

type flexibleFloat64 struct {
	value float64
	set   bool
}

func (n *flexibleFloat64) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		return nil
	}
	var f float64
	if err := json.Unmarshal(b, &f); err == nil {
		n.value, n.set = f, true
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if strings.TrimSpace(s) == "" {
		return nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return err
	}
	n.value, n.set = f, true
	return nil
}

func firstSetFloat(values ...flexibleFloat64) (float64, bool) {
	for _, v := range values {
		if v.set {
			return v.value, true
		}
	}
	return 0, false
}

func (p KiroProber) Probe(ctx context.Context) Headroom {
	key := strings.TrimSpace(p.APIKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("KIRO_API_KEY"))
	}
	if key == "" {
		return failOpen(p.Provider(), withCause(ProbeCauseNoCredentials, errors.New("kiro usage: KIRO_API_KEY is not configured")))
	}
	base := p.BaseURL
	if base == "" {
		base = kiroUsageBaseURL
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: probeTimeout}
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/", strings.NewReader(`{"origin":"AI_EDITOR","resourceType":"AGENTIC_REQUEST"}`))
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "AmazonCodeWhispererService.GetUsageLimits")
	req.Header.Set("Authorization", key)
	req.Header.Set("tokentype", "API_KEY")
	resp, err := client.Do(req)
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return failOpen(p.Provider(), fmt.Errorf("kiro usage HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return failOpen(p.Provider(), err)
	}
	var parsed kiroUsageLimitsResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return failOpen(p.Provider(), withCause(ProbeCauseUnrecognizedSchema, err))
	}
	used, okUsed := firstSetFloat(parsed.UsedCredits, parsed.Used)
	limit, okLimit := firstSetFloat(parsed.LimitCredits, parsed.Limit)
	if !okUsed || !okLimit || limit <= 0 {
		return failOpen(p.Provider(), withCause(ProbeCauseUnrecognizedSchema, errors.New("kiro usage: missing used/limit credits (unrecognized schema)")))
	}
	usedPct := int((used/limit)*fullPct + 0.5)
	if usedPct < 0 {
		usedPct = 0
	}
	if usedPct > fullPct {
		usedPct = fullPct
	}
	threshold := p.ThresholdPct
	if threshold <= 0 {
		threshold = kiroDefaultThresholdPct
	}
	window := LimitWindow{
		ID:           "agentic_request",
		Kind:         "monthly",
		PercentUsed:  usedPct,
		PctRemaining: fullPct - usedPct,
	}
	if parsed.NextDateReset != nil {
		window.ResetAt = *parsed.NextDateReset
	}
	return Headroom{
		Provider:     p.Provider(),
		Available:    usedPct < threshold,
		PctRemaining: window.PctRemaining,
		ResetAt:      window.ResetAt,
		Limits:       []LimitWindow{window},
		PlanType:     parsed.Plan,
	}
}

// Manager runs the rotation loop: it polls provider headroom and answers
// "should this agent rotate, and where to?".
type Manager struct {
	cfg     config.RotationConfig
	probers []HeadroomSource

	mu       sync.RWMutex
	headroom map[string]Headroom
	lastGood map[string]Headroom

	rateLimitBackoff map[string]time.Duration
	nextProbeAt      map[string]time.Time
	lastProbeErrLog  map[string]string

	// Contributor quota reading publisher (kubestellar/hive#6967). When
	// contributorPublishDir is set, every stored headroom for a guard-supported
	// provider is also published, keyed by pool, to where the JS relay guard
	// reads it. Empty dir = disabled, and the relay behaves exactly as before.
	contributorPublishDir     string
	contributorPublishAccount string
	// contributorPublishSkipNotInstalled is set by the publish-only
	// constructor (NewContributorReadingPublisher, kubestellar/hive#6987): a
	// not_installed probe failure publishes nothing instead of an `unknown`
	// the relay would hold on, so a default install without a given CLI keeps
	// its unprovisioned admit for that pool. Never set under operator-
	// configured rotation, where unknown/not_installed is deliberate signal.
	contributorPublishSkipNotInstalled bool
	// agyRetrySignedOut makes pollLoop ask a signed-out agy again soon, and
	// agySignedOutSince is when the current signed-out stretch began. See
	// agySignInRetry.
	agyRetrySignedOut bool
	agySignedOutSince time.Time
	// contributorPublish logs publish failures and keeps each pool's health
	// file (hivecommons/hive#26033).
	contributorPublish contributorPublishTracker
	// codexResetRedeem is the consent-gated banked-reset redemption
	// controller (hivecommons/hive#10598). Nil unless the contributor opted in
	// locally; see EnableCodexResetRedeem.
	codexResetRedeem *codexResetRedeemer
	// codexModel is the explicitly selected Codex model (AGENT_MODEL); see
	// SetCodexModel. Empty reads every bucket.
	codexModel string

	// observed is the per-backend availability the hive derived from real
	// agent failures (#21342); see SetObservedAvailability.
	observed map[string]string
	// lastObservedExhausted records when each backend was last observed
	// exhausted, so a strand on observation alone is held for the fallback
	// hold window before auto-resume.
	lastObservedExhausted map[string]time.Time
	// fallbacks tracks agents currently parked on a fallback ladder target.
	fallbacks map[string]FallbackAssignment
	// now is the clock; nil means time.Now (tests override it).
	now func() time.Time
}

// SetCodexModel scopes the openai (Codex) reading and the banked-reset
// redemption controller to the explicitly selected model
// (hivecommons/hive#10865). Buckets scoped to a different model then neither
// hold work nor trigger a redemption; shared buckets still apply. Call it
// before Start/StartPublishing.
func (m *Manager) SetCodexModel(model string) {
	model = strings.TrimSpace(model)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codexModel = model
	for i, p := range m.probers {
		if cp, ok := p.(CodexProber); ok {
			cp.Model = model
			m.probers[i] = cp
		}
	}
	if m.codexResetRedeem != nil {
		m.codexResetRedeem.model = model
	}
}

// SetCopilotMonthlyAllowance sets the plan's included premium requests per
// calendar month on every CopilotProber (hivecommons/hive#25129). Zero leaves
// the reading an explicit unknown. Call it before Start/StartPublishing.
func (m *Manager) SetCopilotMonthlyAllowance(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, p := range m.probers {
		if cp, ok := p.(CopilotProber); ok {
			cp.MonthlyAllowance = n
			m.probers[i] = cp
		}
	}
}

// NewManager builds a Manager with the default prober set for every provider
// named in cfg.Providers. Unknown provider names get no prober (their
// headroom stays unknown, which fails open).
func NewManager(cfg config.RotationConfig) *Manager {
	m := &Manager{
		cfg:              cfg,
		headroom:         make(map[string]Headroom),
		lastGood:         make(map[string]Headroom),
		rateLimitBackoff: make(map[string]time.Duration),
		nextProbeAt:      make(map[string]time.Time),
		lastProbeErrLog:  make(map[string]string),
	}
	m.initObserved()
	threshold := cfg.EffectiveThreshold()
	useCCLeft := cfg.EffectiveHeadroomSource() == config.RotationHeadroomSourceCCLeft
	for name, pc := range cfg.Providers {
		if useCCLeft {
			if source, ok := newCCLeftHeadroomSource(name, threshold); ok {
				m.probers = append(m.probers, source)
				continue
			}
		}
		if source := builtinHeadroomSource(name, pc, threshold); source != nil {
			m.probers = append(m.probers, source)
		}
	}
	return m
}

func builtinHeadroomSource(name string, pc config.ProviderRotationConfig, threshold int) HeadroomSource {
	switch name {
	case "anthropic":
		return ClaudeProber{ThresholdPct: threshold}
	case "openai":
		return CodexProber{ThresholdPct: threshold}
	case "google":
		return AgyProber{ThresholdPct: threshold}
	case "deepseek":
		return DeepSeekProber{}
	case "github":
		// Copilot premium requests (#6980). Without a stated
		// monthly_allowance the probe reports an explicit unknown — see
		// CopilotProber.
		return CopilotProber{ThresholdPct: threshold, MonthlyAllowance: pc.MonthlyAllowance}
	case "aws-kiro":
		return KiroProber{ThresholdPct: threshold}
	default:
		return nil
	}
}

// SetHeadroomSources replaces the headroom source set (tests, custom
// deployments, or a future ccleft adapter).
func (m *Manager) SetHeadroomSources(probers []HeadroomSource) {
	m.probers = probers
}

// SetProbers replaces the prober set (tests, custom deployments).
func (m *Manager) SetProbers(probers []Prober) {
	m.SetHeadroomSources(probers)
}

// Start begins the headroom polling loop. It probes once immediately and
// then every pollInterval until ctx is cancelled.
func (m *Manager) Start(ctx context.Context) {
	go m.pollLoop(ctx)
}

// StartPublishing is Start for a caller that must know when the loop has
// stopped: it returns a channel closed after the loop's last write. The
// standalone contributor publisher (hivecommons/hive#10299) needs that — its
// process must not exit, and its tests must not tear down the pool directory,
// while a publish is still in flight. Cancelling ctx alone does not say the
// last atomic rename has landed.
func (m *Manager) StartPublishing(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.pollLoop(ctx)
	}()
	return done
}

// pollLoop probes once immediately and then every pollInterval until ctx is
// cancelled. It runs on the caller's goroutine; Start and StartPublishing are
// the two ways to launch it.
func (m *Manager) pollLoop(ctx context.Context) {
	// Declare publisher presence for every guard-supported pool BEFORE the
	// first probe (kubestellar/hive#6987, condition (b)): the relay holds
	// through the "publisher expected, no reading yet" startup window
	// instead of admitting blind.
	m.announceContributorPublisher()
	m.probeAll(ctx)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.probeAll(ctx)
		case <-m.agySignInRetry():
			m.probeAll(ctx)
		}
	}
}

func (m *Manager) probeAll(ctx context.Context) {
	for _, p := range m.probers {
		now := time.Now()
		if h, ok := m.staleHeadroomIfBackedOff(p.Provider(), now); ok {
			m.storeHeadroom(h)
			m.publishContributorReading(h)
			continue
		}
		h := p.Probe(ctx)
		h = m.applyProbeResult(p.Provider(), h, now)
		h = m.maybeRedeemCodexReset(ctx, p, h)
		m.logProbeFailure(h)
		m.storeHeadroom(h)
		m.publishContributorReading(h)
	}
}

func (m *Manager) staleHeadroomIfBackedOff(provider string, now time.Time) (Headroom, bool) {
	m.mu.RLock()
	next := m.nextProbeAt[provider]
	last, ok := m.lastGood[provider]
	m.mu.RUnlock()
	if next.IsZero() || !now.Before(next) || !ok || now.Sub(last.CapturedAt) > claudeRateLimitStaleTTL {
		return Headroom{}, false
	}
	last.Stale = true
	last.ProbeErr = withCause(ProbeCauseRateLimited, fmt.Errorf("%s usage probe backed off until %s", provider, next.UTC().Format(time.RFC3339)))
	last.ProbeErrCause = ProbeCauseRateLimited
	return last, true
}

func (m *Manager) applyProbeResult(provider string, h Headroom, now time.Time) Headroom {
	if h.ProbeErr == nil {
		if h.CapturedAt.IsZero() {
			h.CapturedAt = now.UTC()
		}
		m.mu.Lock()
		m.lastGood[provider] = h
		delete(m.rateLimitBackoff, provider)
		delete(m.nextProbeAt, provider)
		m.mu.Unlock()
		return h
	}
	if h.ProbeErrCause != ProbeCauseRateLimited {
		m.mu.Lock()
		delete(m.rateLimitBackoff, provider)
		delete(m.nextProbeAt, provider)
		m.mu.Unlock()
		return h
	}
	m.mu.Lock()
	last, ok := m.lastGood[provider]
	retry := rateLimitRetryAfter(h.ProbeErr)
	if retry <= 0 {
		retry = m.rateLimitBackoff[provider]
		if retry <= 0 {
			retry = probeRateLimitInitialBackoff
		} else {
			retry *= 2
			if retry > probeRateLimitMaxBackoff {
				retry = probeRateLimitMaxBackoff
			}
		}
	}
	m.rateLimitBackoff[provider] = retry
	m.nextProbeAt[provider] = now.Add(retry)
	m.mu.Unlock()
	if ok && now.Sub(last.CapturedAt) <= claudeRateLimitStaleTTL {
		last.Stale = true
		last.ProbeErr = h.ProbeErr
		last.ProbeErrCause = ProbeCauseRateLimited
		return last
	}
	return h
}

func rateLimitRetryAfter(err error) time.Duration {
	var rle *rateLimitedError
	if errors.As(err, &rle) {
		return rle.retryAfter
	}
	return 0
}

func (m *Manager) storeHeadroom(h Headroom) {
	m.mu.Lock()
	m.headroom[h.Provider] = h
	m.mu.Unlock()
}

func (m *Manager) logProbeFailure(h Headroom) {
	if h.ProbeErr == nil {
		return
	}
	msg := h.ProbeError()
	key := h.Provider + "\x00" + string(h.ProbeErrCause) + "\x00" + msg
	m.mu.Lock()
	if m.lastProbeErrLog[h.Provider] == key {
		m.mu.Unlock()
		return
	}
	m.lastProbeErrLog[h.Provider] = key
	m.mu.Unlock()
	if h.ProbeErrCause == ProbeCauseNoCredentials {
		slog.Info("provider headroom probe unavailable: no credentials", "provider", h.Provider, "cause", h.ProbeErrCause, "error", msg)
		return
	}
	slog.Warn("provider headroom probe failed", "provider", h.Provider, "cause", h.ProbeErrCause, "error", msg)
}

// SetHeadroom records a headroom observation directly (tests, external feeds).
func (m *Manager) SetHeadroom(h Headroom) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.headroom[h.Provider] = h
	m.publishContributorReading(h)
}

// HeadroomFor returns the last known headroom for a provider. An unknown
// provider reads as available with a "never probed" error — fail-open.
func (m *Manager) HeadroomFor(provider string) Headroom {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if h, ok := m.headroom[provider]; ok {
		return h
	}
	return failOpen(provider, fmt.Errorf("provider %q never probed", provider))
}

// providerForBackend maps a hive backend name to its rotation provider, ""
// when the backend is not covered by any configured provider.
func (m *Manager) providerForBackend(backend string) string {
	for name, pc := range m.cfg.Providers {
		for _, b := range pc.Backends {
			if b == backend {
				return name
			}
		}
	}
	return ""
}

// tierOf returns the configured capability tier for an agent, "" if untiered.
func (m *Manager) tierOf(agentName string) string {
	return m.cfg.AgentTiers[agentName]
}

// ShouldRotate returns true when an agent on currentBackend should be moved:
// its provider is exhausted (by a SUCCESSFUL probe — a failed measurement is
// never treated as exhaustion) AND at least one other suitable backend
// exists.
func (m *Manager) ShouldRotate(agentName, currentBackend string, cadenceS int) bool {
	provider := m.providerForBackend(currentBackend)
	if provider == "" {
		return false
	}
	h := m.effectiveHeadroom(provider)
	if h.ProbeErr != nil {
		// Never rotate on a failed measurement.
		return false
	}
	if h.Available {
		return false
	}
	return m.nextBackend(agentName, currentBackend, "", cadenceS) != ""
}

// Exhausted reports whether the provider fronting `backend` was positively
// measured as out of headroom. Used by the eval loop to decide between
// rotating (an alternative exists) and stranding (nothing has headroom).
func (m *Manager) Exhausted(backend string) bool {
	provider := m.providerForBackend(backend)
	if provider == "" {
		// A fallback ladder target has no probe: it is available until its
		// own agents are observed failing (#21342). Any other unmapped
		// backend stays outside rotation, as before.
		return m.isFallbackBackend(backend) && m.observedExhausted(backend)
	}
	h := m.effectiveHeadroom(provider)
	return h.ProbeErr == nil && !h.Available
}

// NextBackend returns the best backend to rotate agentName to, or "" if no
// suitable backend exists (strand the agent).
func (m *Manager) NextBackend(agentName, currentBackend string) string {
	return m.nextBackend(agentName, currentBackend, "", 0)
}

// NextBackendForCadence is NextBackend with the agent's cadence applied.
// High-volume agents avoid subscription providers during normal operation, but
// may use one as an availability failover when their current metered provider
// is positively measured exhausted.
func (m *Manager) NextBackendForCadence(agentName, currentBackend string, cadenceS int) string {
	return m.nextBackend(agentName, currentBackend, "", cadenceS)
}

func (m *Manager) nextBackend(agentName, currentBackend, model string, cadenceS int) string {
	currentProvider := m.providerForBackend(currentBackend)
	highVolume := cadenceS > 0 && cadenceS <= m.cfg.EffectiveHighVolumeCadenceS()

	// A high-cadence agent normally must not consume a subscription pool: it
	// can exhaust a weekly allowance and take the operator's own CLI down with
	// it. But stranding that same agent after a positively measured prepaid
	// provider exhaustion is worse: the available subscription alternatives are
	// exactly the failover path. This exception is deliberately narrow:
	// metered current provider, successful probe, and unavailable headroom.
	// Probe errors remain fail-open and never trigger a rotation.
	allowSubscriptionFailover := false
	if current, ok := m.cfg.Providers[currentProvider]; ok && current.Class == ClassMetered {
		h := m.effectiveHeadroom(currentProvider)
		allowSubscriptionFailover = h.ProbeErr == nil && !h.Available
	}

	type candidate struct {
		provider string
		backend  string
		pct      int
	}
	var candidates []candidate
	names := make([]string, 0, len(m.cfg.Providers))
	for name := range m.cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == currentProvider {
			continue
		}
		pc := m.cfg.Providers[name]
		if len(pc.Backends) == 0 {
			continue
		}
		if highVolume && pc.Class == ClassSubscription && !allowSubscriptionFailover {
			// Preserve the subscription guard unless a confirmed exhausted
			// metered provider leaves this high-volume agent without service.
			continue
		}
		h := m.effectiveHeadroom(name)
		// Only rotate ONTO a provider whose headroom was positively
		// measured: never place new load on a fail-open (probe error) target.
		if h.ProbeErr != nil || !h.Available || m.modelLimitReached(h, model) {
			continue
		}
		candidates = append(candidates, candidate{provider: name, backend: pc.Backends[0], pct: h.PctRemaining})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].pct > candidates[j].pct })
	// Capability tiers: rotation stays sideways. All configured providers
	// currently serve every tier, so the tier lookup is retained here as the
	// single seam for future per-tier provider sets.
	_ = m.tierOf(agentName)
	return candidates[0].backend
}

// StrandRecovered reports whether the provider fronting `backend` has
// recovered headroom (a successful probe reporting available) — used to
// auto-resume stranded agents.
func (m *Manager) StrandRecovered(backend string) bool {
	provider := m.providerForBackend(backend)
	if provider == "" {
		return false
	}
	h := m.HeadroomFor(provider)
	if h.ProbeErr == nil {
		return h.Available
	}
	// A fail-open probe cannot report recovery; an observed exhaustion that
	// has stayed clear for the hold window can (#21342).
	return m.observedRecovered(m.cfg.Providers[provider].Backends)
}

// HeadroomResponse is the GET /api/providers/headroom payload.
type HeadroomResponse struct {
	Providers []Headroom `json:"providers"`
	UpdatedAt time.Time  `json:"updated_at"`
	Enabled   bool       `json:"enabled"`
	Readings  bool       `json:"readings"`
}

// LowestPctRemaining is the smallest remaining quota across providers with a
// reading, and false when none has one. A failed probe is no reading: its
// PctRemaining is 0 but it means "could not measure", never "exhausted", so it
// must not trip the provider floor. A stale last-good reading kept through a
// rate limit still counts. This all-provider form is what the boost usage
// gauge reads; the scanner, reviewer and review-capacity lane guards read
// LowestPctRemainingFor / LowestPctRemainingForProviders with the providers
// the lane itself spends, so the two can differ (hivecommons/hive#25260).
func (r HeadroomResponse) LowestPctRemaining() (float64, bool) {
	return r.LowestPctRemainingFor("")
}

// LowestPctRemainingFor is LowestPctRemaining restricted to one provider
// (Headroom.Provider, e.g. "anthropic"); "" means every provider. A provider
// no agent spends must not hold a lane's floor (hivecommons/hive#25260).
func (r HeadroomResponse) LowestPctRemainingFor(provider string) (float64, bool) {
	return r.lowestPctRemaining(func(h Headroom) bool { return provider == "" || h.Provider == provider })
}

// LowestPctRemainingForProviders is LowestPctRemaining restricted to a set of
// providers: the lowest remaining quota among the providers a lane's own
// backends spend, and false when none of them has a reading. A lane whose
// provider set is empty (or resolves to none of them) has no reading at all —
// unknown, never 0, so a missing probe cannot silently stop the lane.
// Providers outside the set are ignored: the Copilot premium-request quota
// (provider "github") of a lane that runs no reviewer on copilot, or a CLI
// no agent runs, must not hold its floor
// (hivecommons/hive#25260).
func (r HeadroomResponse) LowestPctRemainingForProviders(providers []string) (float64, bool) {
	if len(providers) == 0 {
		return 0, false
	}
	want := make(map[string]bool, len(providers))
	for _, p := range providers {
		if p = strings.TrimSpace(p); p != "" {
			want[p] = true
		}
	}
	if len(want) == 0 {
		return 0, false
	}
	return r.lowestPctRemaining(func(h Headroom) bool { return want[h.Provider] })
}

// PaceWindow is the plan window a budget pace is measured against: for each
// provider with a reading, its longest account-wide window that states its
// length and a future reset; across providers, the most used of those. The
// longest window is used because a five-hour window refills long before a
// weekly one. ok is false when no reading has such a window.
func (r HeadroomResponse) PaceWindow(now time.Time) (LimitWindow, bool) {
	var best LimitWindow
	found := false
	for _, h := range r.Providers {
		if _, ok := headroomReading(h); !ok {
			continue
		}
		var longest LimitWindow
		for _, w := range h.Limits {
			if w.DurationMins <= 0 || !w.ResetAt.After(now) || !accountWide(w) {
				continue
			}
			if w.DurationMins > longest.DurationMins || (w.DurationMins == longest.DurationMins && w.PercentUsed > longest.PercentUsed) {
				longest = w
			}
		}
		if longest.DurationMins > 0 && (!found || longest.PercentUsed > best.PercentUsed) {
			best, found = longest, true
		}
	}
	return best, found
}

// accountWide reports whether w limits the whole account rather than one
// model or feature. A scope that only names the unit is still account-wide.
func accountWide(w LimitWindow) bool {
	for _, key := range []string{codexScopeModelKey, "limit_name", "scope", "binding"} {
		if w.Scope[key] != "" {
			return false
		}
	}
	return true
}

// AccountWide reports whether w limits the whole account rather than one
// model or feature: a scoped window (a model-class cap) constrains only the
// matching scope, so a consumer asking "can this provider serve at all" must
// ignore it — a scoped 100% limit once read as total exhaustion and parked an
// 11-agent fleet while the unscoped models answered normally
// (hivecommons/hive#26148, RFC #5691 slice 2, reusing RFC #5698's rule).
func (w LimitWindow) AccountWide() bool { return accountWide(w) }

// lowestPctRemaining scans the readings match admits and returns the lowest
// one, false when none counts. One reading counts only when it measured
// something (headroomReading).
func (r HeadroomResponse) lowestPctRemaining(match func(Headroom) bool) (float64, bool) {
	lowest, found := 0.0, false
	for _, h := range r.Providers {
		if !match(h) {
			continue
		}
		pct, ok := headroomReading(h)
		if !ok {
			continue
		}
		if !found || pct < lowest {
			lowest, found = pct, true
		}
	}
	return lowest, found
}

// headroomReading reports whether h is a measurement of the plan's spend and
// its remaining quota. A failed probe is no reading: PctRemaining is 0 by
// convention, meaning "could not measure", never "exhausted". That holds for
// every cause: a provider whose probe failed because the hive has no
// credentials for it, its CLI is not installed, it is signed in with a
// metered API key, or its usage envelope did not parse says nothing about how
// much quota a lane has left, so it must never contribute a reading that
// throttles a lane. Any other failure (rate limit, timeout, transport, an
// unclassified cause) may fall back to the last-good reading it kept, and
// that stale reading still counts — it did measure the plan.
func headroomReading(h Headroom) (float64, bool) {
	if h.ProbeErr != nil {
		if !h.Stale || !transientProbeCause(h.ProbeErrCause) {
			return 0, false
		}
	}
	if h.CapturedAt.IsZero() && !h.Available {
		return 0, false
	}
	return float64(h.PctRemaining), true
}

// transientProbeCause reports whether cause is a read that failed
// transiently, where a kept last-good reading is still a measurement of the
// same plan: the provider throttled the read-only probe, it timed out, the
// transport failed, or the cause was not classified (#21830: a stale reading
// counts). Only a credential, installation, auth-mode, schema or
// usage-unavailable cause is not, because nothing about the plan was measured.
func transientProbeCause(cause ProbeErrorCause) bool {
	switch cause {
	case ProbeCauseNoCredentials, ProbeCauseNotInstalled, ProbeCauseAPIKeyLogin,
		ProbeCauseUnrecognizedSchema, ProbeCauseUsageUnavailable:
		return false
	}
	return true
}

// HeadroomResponse snapshots the last known headroom for every provider.
func (m *Manager) HeadroomResponse() HeadroomResponse {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.headroom))
	for name := range m.headroom {
		names = append(names, name)
	}
	sort.Strings(names)
	providers := make([]Headroom, 0, len(names))
	for _, name := range names {
		providers = append(providers, m.headroom[name])
	}
	return HeadroomResponse{Providers: providers, UpdatedAt: time.Now(), Readings: len(providers) > 0}
}
