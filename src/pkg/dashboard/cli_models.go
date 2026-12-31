package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/claude"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
)

const (
	// cliModelCacheTTL bounds how long a discovered (or fallback) CLI model
	// list is reused before re-probing. Mirrors the inference-model dropdown
	// cache TTL on the frontend (INFERENCE_MODEL_CACHE_TTL_MS = 30s) so the
	// server- and client-side caches age at the same rate.
	cliModelCacheTTL = 30 * time.Second

	// cliModelFailureBackoffMax caps how long a FAILED discovery result is
	// reused before re-probing. After a failure the cache TTL doubles per
	// consecutive failure (30 s, 1 m, 2 m, …) up to this cap, so a backend
	// whose probe keeps dying is re-spawned at most once an hour instead of
	// burning a 2–3 s node+CLI spawn every 30 s for nothing (#11865). A
	// success resets the backoff to cliModelCacheTTL.
	cliModelFailureBackoffMax = time.Hour

	// cliModelLastGoodTTL bounds how old a retained last-good authoritative
	// catalog may be and still be served through a transient probe failure.
	// Older than this it is dropped and discovery falls through to its
	// ordinary degraded/fallback paths (#11865).
	cliModelLastGoodTTL = 24 * time.Hour

	// cliModelQueryTimeout limits each outbound discovery HTTP call so a slow
	// or hanging upstream cannot stall the /api/config/backends response.
	cliModelQueryTimeout = 3 * time.Second

	// cliModelDropAfterMisses is how many consecutive successful live
	// discovery probes a previously-seen model must be missing from before
	// it is dropped from the served list. The Copilot /models response is
	// nondeterministic mid-rollout — verified live: the same token returned
	// 31 vs 35 chat-capable models across calls seconds apart, with
	// rollout-gated ids (claude-opus-4.6, claude-fable-5, gemini-3.x,
	// kimi-k2.7-code) absent from individual samples. Serving one bad
	// sample as authoritative made the dashboard auto-heal switch every
	// agent off a model the account is in fact entitled to. Retention only
	// smooths LIVE results; static fallback lists bypass it entirely, and a
	// genuinely revoked model still drops after this many consecutive
	// misses (roughly cliModelDropAfterMisses × cliModelCacheTTL of stable
	// absence).
	cliModelDropAfterMisses = 3

	// --- Copilot ---

	// copilotDefaultAPIHost is the public Copilot API host, used only if the
	// per-account endpoint lookup fails to return one.
	copilotDefaultAPIHost = "https://api.githubcopilot.com"

	// copilotModelsPath is the models listing path on the Copilot API host.
	copilotModelsPath = "/models"

	// copilotIntegrationID identifies the calling client to the Copilot API.
	// "vscode-chat" is the widely-accepted chat integration id (verified live
	// against both public and enterprise hosts). Overridable via
	// HIVE_COPILOT_INTEGRATION_ID in case the accepted value changes.
	copilotIntegrationID = "vscode-chat"

	// copilotEditorVersion is sent as Editor-Version; the Copilot endpoints
	// require a plausible editor identifier.
	copilotEditorVersion = "vscode/1.99.0"

	// copilotSDKNodeBinary runs the helper. The helper is plain-Node ESM; it
	// is invoked explicitly (not via shebang) so no exec bit is needed.
	copilotSDKNodeBinary = "node"

	// copilotSDKProbeTimeout bounds the helper exec. The helper spawns the
	// pinned Copilot CLI through the SDK and needs 2.4–3.2 s wall time on the
	// fleet's linux/arm64 spokes even when idle (measured on three hive-oke
	// spokes, CLI 1.0.88); the previous 3 s budget had no headroom and a
	// loaded node SIGKILLed the probe every few minutes, flipping the copilot
	// dropdown to "degraded" (#11865). The helper's own watchdog
	// (INTERNAL_TIMEOUT_MS in bin/copilot-models.mjs) is 30 s (#26854: a
	// CPU-starved surge spoke's CLI cold start outran the earlier 15 s) and
	// this budget sits ABOVE it, as the helper's header documents, so the
	// helper gets to report its own error instead of being killed mid-flight;
	// TestCopilotSDKProbeTimeoutExceedsHelperWatchdog pins that ordering. The
	// request path never waits on this (queryCLIModelsForBoot serves the stale
	// entry and refreshes in the background), so a longer budget parks no page.
	copilotSDKProbeTimeout = 35 * time.Second

	// copilotSDKAgentHome is the shared agent HOME the copilot CLI's stored
	// device-flow auth lives under ($HOME/.copilot). Agents launch with
	// HOME=/data/home (see agent.Manager; on hosted spokes /home/dev symlinks
	// to it), so the helper is run with the same HOME when the directory
	// exists — otherwise the server process's own HOME is left in place.
	copilotSDKAgentHome = "/data/home"

	// copilotSDKStderrLogLimit caps how much helper stderr is folded into the
	// returned error (and thus a single log line) — enough to diagnose, never
	// a dump. Helper stderr carries only error text, never tokens.
	copilotSDKStderrLogLimit = 300

	// copilotPolicyStateEnabled is the SDK policy.state value marking a model
	// as usable by this account; models carrying any OTHER explicit state are
	// excluded. Models with no policy at all are kept (the catalog omits
	// policy for unrestricted models).
	copilotPolicyStateEnabled = "enabled"

	// copilotAutoModel is the Copilot auto-selection sentinel: `copilot --model
	// auto` lets the Copilot CLI pick/adjust the optimal model per task instead
	// of pinning a concrete id. It is a valid --model VALUE (confirmed against
	// copilot CLI v1.0.59), not a discoverable catalog id, so it is always
	// offered (copilotAlwaysIncludeModels) and exempt from model auto-heal.
	copilotAutoModel = "auto"

	// --- bob (IBM bobshell) ---

	// bobBackendID is the backend id for the IBM bobshell ("bob") CLI. Mirrors
	// the agent package's unexported bobBackend constant; keep the two in sync.
	bobBackendID = "bob"

	// bobAutoModel is the ONLY model option offered for bob, and it is a UI
	// placeholder rather than a flag value: bob selects its own model and has
	// no working --model flag. Passing one is actively harmful — a concrete id
	// (e.g. claude-sonnet-4.6) makes every prompt die with "Cannot read
	// properties of undefined (reading 'maxTokens')", verified live on a spoke,
	// while the same bob with no --model runs inference fine.
	//
	// Unlike copilotAutoModel, this value must NEVER reach a command line:
	// `bob --model auto` is UNTESTED and presumed unsafe. The launch path
	// (agent.bobLaunchCmd) omits --model entirely, so "auto" only ever exists
	// as the stored/displayed selection.
	bobAutoModel = "auto"

	// --- Gemini ---

	// geminiModelsPageSize caps the models page (the API allows up to 1000).
	geminiModelsPageSize = 200

	// geminiGenerateMethod is the supportedGenerationMethods entry that marks
	// a model as usable for chat/content generation (vs embeddings, etc.).
	geminiGenerateMethod = "generateContent"

	// --- Goose (ACP) ---

	// gooseACPBinary and gooseACPSubcommand spawn goose's ACP agent server
	// (`goose acp`, goose >= 1.37): JSON-RPC 2.0, newline-delimited, on stdio.
	gooseACPBinary     = "goose"
	gooseACPSubcommand = "acp"

	// gooseACPProbeTimeout bounds the whole probe (spawn + initialize +
	// session/new + session/close). Measured 0.39s locally against a live
	// Ollama including process spawn; the headroom is for slow remote
	// providers, whose models endpoint goose fetches inline.
	gooseACPProbeTimeout = 10 * time.Second

	// gooseACPProtocolVersion is the ACP protocol version sent in initialize.
	// Verified against goose 1.37.0, which answers protocolVersion 1.
	gooseACPProtocolVersion = 1

	// gooseACPShutdownGrace is how long the probe waits for goose to exit on
	// its own after stdin closes (letting it process the best-effort
	// session/close) before killing it. The process is ALWAYS reaped either
	// way; this only bounds how long a lingering goose can hold the probe.
	gooseACPShutdownGrace = 2 * time.Second

	// gooseACPClientName / gooseACPClientVersion identify this probe in the
	// ACP initialize handshake's clientInfo.
	gooseACPClientName    = "hive-model-probe"
	gooseACPClientVersion = "1.0"

	// gooseACPAgentHome is the shared agent HOME (see copilotSDKAgentHome —
	// same directory, same rationale): goose reads its provider config from
	// ~/.config/goose/config.yaml, so the probe must run under the HOME the
	// agents use to see which provider is configured. Unlike codex, goose
	// needs no isolated HOME. Side-effect: each probe writes a session (plus
	// inventory rows) into goose's sessions.db under this HOME, which is why
	// the probe sends session/close when done (see gooseACPExchange).
	gooseACPAgentHome = "/data/home"

	// gooseACPMaxLineBytes caps a single ACP stdout line. session/new results
	// carry the full model inventory, which can exceed bufio.Scanner's 64 KiB
	// default.
	gooseACPMaxLineBytes = 1 << 20

	// JSON-RPC request ids for the fixed probe sequence.
	gooseACPInitializeID   = 1
	gooseACPSessionNewID   = 2
	gooseACPSessionCloseID = 3

	// --- Claude (Anthropic) ---

	// anthropicModelsURL lists the models available to the presented credential
	// (API key or Claude Code subscription OAuth token — both accepted,
	// verified live).
	anthropicModelsURL = "https://api.anthropic.com/v1/models"

	// anthropicModelsPageLimit is the ?limit= page size for /v1/models. Set to
	// the API maximum so a single call covers the whole catalog (currently
	// ~a dozen ids) without pagination.
	anthropicModelsPageLimit = 1000

	// anthropicAPIVersion is the required anthropic-version header value.
	anthropicAPIVersion = "2023-06-01"

	// anthropicOAuthBeta is the anthropic-beta value sent alongside a Claude
	// Code subscription OAuth bearer token. Currently optional for /v1/models
	// (verified live: 200 without it) but sent anyway for forward
	// compatibility, mirroring what the Claude CLI sends.
	anthropicOAuthBeta = "oauth-2025-04-20"

	// claudeTokenExpirySkew is the safety margin subtracted from the stored
	// token's expiresAt before use: a token within this window of expiring is
	// treated as already expired so we never fire an HTTP call that a few
	// seconds of clock skew or transit time would turn into a 401.
	claudeTokenExpirySkew = 2 * time.Minute
)

// copilotUserEndpointURL returns per-account Copilot metadata, including
// endpoints.api (which differs for enterprise vs public plans) — so the
// models host is discovered, never hardcoded. It is a var so tests can repoint
// it at hermetic servers and exercise fallback branches without network.
var copilotUserEndpointURL = "https://api.github.com/copilot_internal/user"

// copilotSDKHelperPath is where the image installs the Node helper that
// lists Copilot models through an official SDK (@microsoft/copilot-sdk, or the
// legacy @github/copilot-sdk — whichever can negotiate the pinned CLI's
// JSON-RPC protocol version; source: bin/copilot-models.mjs, COPYed by
// src/Dockerfile). The SDK spawns the pinned copilot CLI as a JSON-RPC server,
// so the probe rides the CLI's
// own stored auth and TLS handling — auth configurations the raw-HTTP
// probe below cannot reach (verified live against copilot CLI 1.0.59 in a
// hive pod: 25 models via stored device-flow auth behind the egress
// proxy). Absent outside the image, in which case the SDK probe is
// skipped instantly. A var (not const) only so tests can point it at a
// hermetic path regardless of what the host has installed; production
// never reassigns it.
var copilotSDKHelperPath = "/usr/local/bin/copilot-models.mjs"

// setCopilotSDKHelperPathForTest repoints the SDK helper script path for the
// lifetime of t, mirroring the knowledge.SetBaseDirForTest convention.
func setCopilotSDKHelperPathForTest(t interface {
	Helper()
	Cleanup(func())
}, path string) {
	t.Helper()
	old := copilotSDKHelperPath
	copilotSDKHelperPath = path
	t.Cleanup(func() { copilotSDKHelperPath = old })
}

// --- Static fallback lists (kept CURRENT — July 2026) ---

// claudeStaticModels is the fallback offered when the Claude models probe
// cannot run (no API key and no fresh OAuth token in the CLI credentials
// file) or fails. Live discovery via api.anthropic.com/v1/models is strongly
// preferred; this is only a floor so the dropdown is never empty. Refreshed
// 2026-08-03 from a live /v1/models response (11 ids, in API order);
// claude-sonnet-5-5 added per the Claude Code 2.1.284 changelog (#9804).
// Refreshed 2026-11-17 (#18753) from Anthropic's models overview and the
// Claude Code changelog: claude-fable-5-2 (2.1.321), claude-fable-5-1
// (2.1.257), claude-haiku-5-5 (2.1.293) and the bare `fable` alias.
// claude-opus-5-6 and claude-sonnet-5-6 added 2026-12-24 (#26767), first
// accepted by Claude Code 2.1.357. Keep it in sync with CLAUDE_CLI_MODELS in
// static/index.html. Both the canonical ids AND the bare aliases the CLI
// accepts are included.
var claudeStaticModels = []string{
	"claude-opus-5-6",
	"claude-opus-5-5",
	"claude-opus-5",
	"claude-sonnet-5-6",
	"claude-sonnet-5-5",
	"claude-sonnet-5",
	"claude-fable-5-2",
	"claude-fable-5-1",
	"claude-fable-5",
	"claude-haiku-5-5",
	"claude-opus-4-8",
	"claude-opus-4-7",
	"claude-sonnet-4-6",
	"claude-opus-4-6",
	"claude-opus-4-5-20251101",
	"claude-haiku-4-5-20251001",
	"claude-sonnet-4-5-20250929",
	"claude-opus-4-1-20250805",
	// Bare aliases the Claude CLI also accepts (see claudeAlwaysIncludeModels).
	"opus",
	"sonnet",
	"haiku",
	"fable",
}

// copilotStaticModels is the fallback offered when the Copilot models probe
// cannot run (no token) or fails. Copilot's real list is entitlement-filtered
// per plan and changes often, so live discovery is strongly preferred; this
// is only a floor so the dropdown is never empty. Refreshed 2026-11-30
// (#20535): the GPT-6 family, claude-fable-5.2, claude-fable-5.1 and
// claude-haiku-5.5 are spelled exactly as the `model` setting of
// `copilot help config` lists them in @github/copilot 1.0.117;
// gemini-flash-3.5 was dropped because neither 1.0.117 nor the pinned 1.0.88
// lists it (their Gemini Flash ids are gemini-3.8-flash / gemini-3.5-flash).
// Refreshed 2026-12-07 (#21959): gemini-2.5-pro and o4-mini were dropped
// because GitHub retired them in Copilot (Gemini 2.5 Pro on 2026-07-31,
// o4-mini on 2025-10-23, per the model deprecation history of the Copilot
// docs) and neither @github/copilot 1.0.121 nor the pinned 1.0.88 lists them.
// gemini-3.8-flash, the latest Gemini Flash both versions list, replaces
// gemini-2.5-pro; the GPT Luna ids above already cover o4-mini.
// Refreshed 2026-12-14 (#23822): o3 was dropped because GitHub deprecated
// GPT o3 in Copilot on 2025-10-23 (same retirement batch as o4-mini above;
// GitHub Changelog 2025-10-23). @github/copilot 1.0.125's `help config` no
// longer enumerates ids, so the changelog is the evidence. o3 stays in
// copilotPinnedCLIModels, which bounds this list as a superset (as o4-mini
// already does).
// Every id here must also be in copilotPinnedCLIModels, which bounds it.
var copilotStaticModels = []string{
	"gpt-6.2-sol",
	"gpt-6.1-sol",
	"gpt-6.1-terra",
	"gpt-6-sol",
	"gpt-6-luna",
	"gpt-5.6-sol",
	"gpt-5.6-terra",
	"gpt-5.6-luna",
	"gpt-5.5",
	"gpt-5.4",
	"gpt-5.2",
	"gpt-4.1",
	"gpt-4o",
	// The -5 family is DASHED in copilot CLI nomenclature; the 4.x family is
	// DOTTED, including 5.5 (the dashed -5-5 spelling is rejected by the CLI,
	// #9927). Keep in sync with the crux root's copilotCLIAcceptedModels (#4262).
	"claude-opus-5",
	"claude-sonnet-5",
	"claude-fable-5",
	"claude-opus-5.5",
	"claude-sonnet-5.5",
	"claude-fable-5.2",
	"claude-fable-5.1",
	"claude-haiku-5.5",
	"claude-opus-4.6",
	"claude-sonnet-4.6",
	"claude-sonnet-4.5",
	"claude-haiku-4.5",
	"gemini-3.8-flash",
}

// copilotPinnedCLIModels bounds the Copilot fallback and live lists (copilot
// 1.0.88). It carries Claude and Gemini ids as well as GPT so an
// unauthenticated SDK discovery keeps the same multi-provider fallback policy
// instead of collapsing to GPT-only. claude-opus-5-5 and claude-sonnet-5-5
// (DASHED) are deliberately NOT listed: #9927 found the pinned 1.0.88 CLI
// rejects that dashed spelling with `Model "..." from --model flag is not
// available. Using "claude-sonnet-5" instead.` and silently launches
// Sonnet 5. The DOTTED claude-opus-5.5 / claude-sonnet-5.5 below are the
// CLI's actual accepted ids for that model (every other X.Y id in this list
// — the 4.x family, GPT's 5.x, Gemini's — is dotted too); keep this list and
// the crux root's copilotCLIAcceptedModels in sync (enforced by
// TestCopilotPinnedCLIModelsMatchCrux). The GPT-6 family,
// claude-fable-5.2, claude-fable-5.1 and claude-haiku-5.5 were added from the
// `copilot help config` model list of @github/copilot 1.0.117 (#20535), and
// gemini-3.8-flash from the same list in 1.0.121 and 1.0.88 (#21959).
var copilotPinnedCLIModels = []string{
	"gpt-6.2-sol",
	"gpt-6.1-sol",
	"gpt-6.1-terra",
	"gpt-6-sol",
	"gpt-6-luna",
	"gpt-5.6-sol",
	"gpt-5.6-terra",
	"gpt-5.6-luna",
	"gpt-5.5",
	"gpt-5.4",
	"gpt-5.4-mini",
	"gpt-5.3-codex",
	"gpt-5.2",
	"gpt-5-mini",
	"gpt-4.1",
	"gpt-4o",
	"o3",
	"o4-mini",
	"claude-opus-5",
	"claude-sonnet-5",
	"claude-fable-5",
	"claude-opus-5.5",
	"claude-sonnet-5.5",
	"claude-fable-5.2",
	"claude-fable-5.1",
	"claude-haiku-5.5",
	"claude-opus-4.8",
	"claude-opus-4.7",
	"claude-opus-4.6",
	"claude-opus-4.5",
	"claude-sonnet-4.6",
	"claude-sonnet-4.5",
	"claude-haiku-4.5",
	"gemini-3.8-flash",
	"gemini-3.6-flash",
	"gemini-3.5-flash",
	"gemini-3.1-pro-preview",
	"gemini-2.5-pro",
	"gemini-flash-3.5",
	"grok-4.5",
	"kimi-k3",
	"kimi-k2.7-code",
	"mai-code-1-flash-picker",
	copilotAutoModel,
}

// copilotAlwaysIncludeModels are ids that must ALWAYS be offered in the
// copilot dropdown, whether the served list came from live discovery or the
// static fallback. The Copilot /models endpoint omits rollout-gated ids
// nondeterministically (see cliModelDropAfterMisses), and an id that never
// appears in a live sample can neither be selected nor survive the
// dashboard's model auto-heal. Ids listed here are appended to every served
// copilot list so agents can be pinned to them safely.
var copilotAlwaysIncludeModels = []string{
	"mai-code-1-flash-picker",
	// Auto-select sentinel — never returned by the /models catalog, but a valid
	// launch value, so it must always be offered and must survive auto-heal.
	copilotAutoModel,
}

// claudeAlwaysIncludeModels are ids that must ALWAYS be offered in the claude
// dropdown, whether the served list came from live discovery or the static
// fallback (mirrors copilotAlwaysIncludeModels). The Anthropic /v1/models
// endpoint never returns the bare aliases, but they are valid `claude --model`
// values, so they are appended to every served claude list — surviving both
// paths and the dashboard's model auto-heal.
var claudeAlwaysIncludeModels = []string{
	"opus",
	"sonnet",
	"haiku",
	"fable",
}

// geminiAlwaysIncludeModels are the Gemini CLI's own model aliases, always
// offered in the gemini dropdown (mirrors claudeAlwaysIncludeModels). The
// Google models API never returns them, but they are valid `gemini --model`
// values that follow whatever concrete model the installed CLI maps them to
// (see src/docs/cli-pins.md), so they are appended to every served gemini
// list: live discovery with an API key and the static fallback alike. That
// keeps the dashboard's model auto-heal from moving an agent off an alias.
// They are never priced: the hive must cost the concrete model the CLI used.
var geminiAlwaysIncludeModels = []string{
	"auto",
	"pro",
	"flash",
	"flash-lite",
}

// bobStaticModels is bob's complete model list: exactly one entry, the auto
// sentinel. bob has no model catalog to discover and no usable --model flag
// (see bobAutoModel), so offering anything else would invite a selection that
// either does nothing or breaks inference.
var bobStaticModels = []string{bobAutoModel}

// codexStaticModels is the fallback for the OpenAI Codex CLI, served when the
// `codex app-server` model/list probe cannot run (binary absent — the case on
// hosted spokes) or fails (see cli_models_codex.go). Codex only accepts OpenAI
// models — Claude ids are rejected with a ChatGPT account ("model is not
// supported when using Codex with a ChatGPT account"), so codex must never
// fall through to the copilot list. The catalog is baked into the CLI binary
// (per-CLI-version, not per-account); this snapshot matches codex 0.177.4
// (captured 2026-12-14 via `codex debug models`, bundled catalog (#23822);
// the 0.170.0 capture was 2026-11-18 from a live `codex app-server`
// model/list exchange with no login; the 0.159.0 capture was #9804):
// visible ids in
// picker order (GPT-6.3 Astra is priority 1 in 0.177.4; GPT-6.2 Sol was the
// default in 0.170.0; GPT-6.2 Astra arrived after
// 0.167.0; GPT-6.1 Terra arrived in 0.165.0; GPT-6 Sol and Luna arrived in
// 0.156.1, #8417), then the hidden ids — hidden entries are still valid
// --model values (see orderCodexServedModels). gpt-5.2 and gpt-5.4-mini were
// retired from the catalog in 0.155.0; gpt-5.4 was retired between 0.156.1
// and 0.159.0.
// Keep in sync with CODEX_CLI_MODELS in static/index.html.
var codexStaticModels = []string{
	"gpt-6.3-astra",
	"gpt-6.2-sol",
	"gpt-6.2-astra",
	"gpt-6.1-terra",
	"gpt-6.1-sol",
	"gpt-6-astra",
	"gpt-6-sol",
	"gpt-6-luna",
	"gpt-5.6-sol",
	"gpt-5.6-terra",
	"gpt-5.6-luna",
	"gpt-5.5",
	// Hidden in the 0.177.4 picker but still valid --model values.
	"gpt-daybreak-blue-latest",
	"gpt-daybreak-red-latest",
	"codex-auto-review",
}

// geminiStaticModels is the fallback when no Gemini API key is configured (or
// discovery fails). Keep CURRENT. Every concrete id is in VALID_GEMINI_MODELS
// of @google/gemini-cli 0.70.0 (packages/core/src/config/models.ts, checked
// 2026-11-23, #19520): gemini-3.1-pro-preview is its Gemini 3.1 preview,
// gemini-3.5-flash its default Flash and gemini-3.8-flash its latest Flash.
// gemini-3.6-flash and gemini-3.7-flash are on OpenRouter but not in that
// set, so they are not offered. Refreshed 2026-12-07 (#21959):
// gemini-2.5-pro and gemini-2.5-flash were dropped because Google shut them
// down on 2026-12-01 (Gemini API deprecations page); gemini-3.8-flash above
// is the named successor of gemini-2.5-pro, and gemini-3.5-flash-lite (in
// VALID_GEMINI_MODELS of @google/gemini-cli 0.72.0) replaces gemini-2.5-flash.
// geminiPinnedCLIModels still carries the 2.5 ids because gemini-cli 0.72.0
// still accepts them. Keep it in sync with GEMINI_CLI_MODELS in
// static-src/js/backends-tokens.js. Both the concrete ids AND the bare
// aliases the Gemini CLI accepts are included.
var geminiStaticModels = []string{
	"gemini-3.1-pro-preview",
	"gemini-3-pro-preview",
	"gemini-3.8-flash",
	"gemini-3.5-flash",
	"gemini-3-flash-preview",
	"gemini-3.5-flash-lite",
	// Bare aliases the Gemini CLI also accepts (see geminiAlwaysIncludeModels).
	"auto",
	"pro",
	"flash",
	"flash-lite",
}

// claudePinnedCLIModels is the closed model set accepted by the Claude Code
// version pinned in src/Dockerfile (2.1.358 as of #26916). The Anthropic
// account catalog can list models that the installed CLI refuses with
// "version X or newer is required"; intersecting live and fallback lists with
// this set keeps the dashboard from offering a value this image cannot launch
// (#8418). Each id's first accepting CLI version is recorded in
// src/scripts/cli-model-requirements.txt.
var claudePinnedCLIModels = []string{
	"claude-opus-5-6",
	"claude-opus-5-5",
	"claude-opus-5",
	"claude-sonnet-5-6",
	"claude-sonnet-5-5",
	"claude-sonnet-5",
	"claude-fable-5-2",
	"claude-fable-5-1",
	"claude-fable-5",
	"claude-haiku-5-5",
	"claude-opus-4-8",
	"claude-opus-4-7",
	"claude-sonnet-4-6",
	"claude-opus-4-6",
	"claude-opus-4-5-20251101",
	"claude-haiku-4-5-20251001",
	"claude-sonnet-4-5-20250929",
	"claude-opus-4-1-20250805",
	"opus",
	"sonnet",
	"haiku",
	"fable",
}

// geminiPinnedCLIModels is the conservative Gemini CLI allowlist used to bound
// the Google models API inventory. The API is account/provider-facing; the
// installed CLI accepts the stable Gemini Code Assist ids below, not every
// generateContent model the API may return. No Gemini CLI is pinned in the
// images, so the ids are checked by hand against VALID_GEMINI_MODELS of the
// latest @google/gemini-cli (0.70.0, #19520; see geminiStaticModels). The
// bare aliases are CLI-defined and are listed so the static fallback passes
// filterPinnedCLIModels.
var geminiPinnedCLIModels = []string{
	"gemini-3.1-pro-preview",
	"gemini-3-pro-preview",
	"gemini-3.8-flash",
	"gemini-3.5-flash",
	"gemini-3-flash-preview",
	"gemini-2.5-pro",
	"gemini-2.5-flash",
	"gemini-3.5-flash-lite",
	// Bare aliases the Gemini CLI also accepts (see geminiAlwaysIncludeModels).
	"auto",
	"pro",
	"flash",
	"flash-lite",
}

// gooseProviderStaticModels maps a configured goose provider to a sensible
// static model list, used when goose can't be probed for its provider's live
// model set. "default" (last resort) means goose is unconfigured.
var piKiroStaticModels = []string{
	"kiro-api-key/claude-opus-5:high",
	"kiro-api-key/claude-sonnet-5-5:high",
	"kiro-api-key/claude-sonnet-5:high",
	"kiro-api-key/gpt-5.6-sol:high",
	"kiro-api-key/claude-opus-5-5:high",
	"kiro-api-key/claude-haiku-5-5:high",
	"kiro-api-key/amazon-ergo:high",
	"kiro-api-key/auto:high",
}

var gooseProviderStaticModels = map[string][]string{
	"ollama":     {"llama3.3", "qwen2.5", "deepseek-r1", "default"},
	"openai":     {"gpt-5.4", "gpt-4.1", "gpt-4o", "o3", "o4-mini"},
	"anthropic":  {"claude-opus-4-8", "claude-sonnet-5-5", "claude-sonnet-4-6", "claude-haiku-4-5"},
	"google":     {"gemini-3-pro-preview", "gemini-2.5-pro", "gemini-2.5-flash"},
	"databricks": {"databricks-claude-opus", "databricks-meta-llama"},
}

// cliModelResult is a cached, best-effort model list for one CLI backend.
type cliModelResult struct {
	models           []string
	reasoningEfforts map[string][]string
	// defaultReasoningEfforts is the effort each model advertises as its own
	// default, keyed like reasoningEfforts (Copilot's SDK reports it,
	// hivecommons/hive#23087). It is what an agent with no effort configured
	// runs at by the backend's account — never a value the hive applied.
	defaultReasoningEfforts map[string]string
	fallback                bool // true when the list is the static fallback, not live discovery
	// degraded is true when the list came from a LIVE probe that is NOT the
	// catalog the CLI actually uses (#7384): the installed Copilot SDK helper
	// failed and discovery fell through to the raw-HTTP chat-completions
	// probe. That list is real — every id in it exists — but it is a
	// different inventory from the CLI's, so a model's absence from it proves
	// nothing about what the agent can run. It is served and labelled, and
	// treated exactly like a fallback everywhere authority matters: excluded
	// from retention, from model validation, and from auto-heal. On the
	// projectbluefin spoke this list was served as live for two days and the
	// browser-side auto-heal moved every agent onto gpt-4o-mini off it.
	degraded bool
	// stale is true when the list is the last AUTHORITATIVE catalog this
	// process (or, via the on-disk copy, a previous one) discovered, served
	// because the current probe failed transiently (#11865). It IS the
	// CLI's catalog — just not freshly confirmed — so it stays out of the
	// degraded/fallback treatment; discoveryErr names the refresh failure so
	// the dropdown says why the list is cached rather than live. At boot the
	// same replay is served before any probe has answered; then refreshing
	// is set instead and discoveryErr is empty.
	stale bool
	// staleAt is when the stale catalog was discovered (zero unless stale).
	staleAt time.Time
	// refreshing is true when the list is a boot-time stand-in (the
	// persisted last-good catalog, or the static list when there is none)
	// served while this process's FIRST background discovery runs. Nothing
	// has failed yet, so discoveryErr stays empty: failed() is false, the
	// handler emits no discovery failure block, and nothing audits or
	// self-reports it. The dashboard labels it "refreshing" and re-fetches
	// shortly. Only queryCLIModelsForBoot sets it; it is never cached.
	refreshing bool
	// discoveryErr is the token-free reason discovery failed or degraded —
	// the underlying error text, capped — for the audit log and the model
	// dropdown. Empty on a clean live result AND on the ordinary
	// not-configured fallbacks (no key, no credential, no helper installed),
	// which are not failures and must not raise alarms.
	discoveryErr string
	// notice explains WHY the fallback is being served, when the reason is
	// one the operator can act on. Nil for the ordinary cases — no probe
	// installed, backend not configured, upstream briefly unreachable —
	// because those are not the operator's problem to fix and labelling them
	// would be noise. See cliModelNotice.
	notice *cliModelNotice
}

// authoritative reports whether the list may be treated as the backend's
// real inventory: a clean live probe, or the retained last-good catalog of
// one (stale). Fallback and degraded lists are not.
func (r cliModelResult) authoritative() bool {
	return !r.fallback && !r.degraded
}

// failed reports whether discovery FAILED (as opposed to succeeded, or was
// simply not configured): an error is recorded.
func (r cliModelResult) failed() bool {
	return r.discoveryErr != ""
}

// freshAuthoritative reports whether the list is a clean live probe result
// worth retaining as the backend's last-good catalog: authoritative and not
// itself a replay of an earlier one.
func (r cliModelResult) freshAuthoritative() bool {
	return r.authoritative() && !r.stale && len(r.models) > 0
}

// cliModelErrLimit caps the error text carried into the audit log and the
// dropdown. Long enough for the diagnostic phrase ("Could not find a
// @github/copilot platform package (tried @github/copilot-linux-arm64…)",
// "Not authenticated"), short enough not to paste a stack trace into a UI.
const cliModelErrLimit = 240

// cliModelErrText renders an error for discoveryErr: trimmed, single-line,
// capped. Never called with anything that carries a token — the probes
// already keep tokens out of their errors.
func cliModelErrText(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if len(msg) > cliModelErrLimit {
		msg = msg[:cliModelErrLimit] + "…"
	}
	return msg
}

// cliModelNotice is an operator-actionable reason a live model list could not
// be discovered (#6500).
//
// Discovery is best-effort by design: every failure degrades to a static list
// so a dropdown is never empty. That is right for a transient blip, and wrong
// for an ENTITLEMENT failure — when GitHub answers the Copilot catalog probe
// with 403 "unauthorized: not licensed to use Copilot", hive has been told
// definitively that this account cannot run inference, and silently serving
// twenty static Copilot models makes the picker look healthy while every agent
// turn fails. On the kubestellar hive an owner debugging dead agents saw a
// full, normal-looking model list; the definitive answer existed only in a
// server log line nobody was reading.
//
// So a probe failure that is a STATEMENT ABOUT THE ACCOUNT is carried forward
// to the dashboard rather than dropped. The list is still served — blanking
// the dropdown would leave the owner unable to configure anything, and a seat
// can come back — but it is labelled with what upstream actually said.
type cliModelNotice struct {
	// Class is the machine-readable kind. "auth" today: the backend rejected
	// this account's credentials or entitlement.
	Class string `json:"class"`
	// Label is a short suffix the model dropdown appends to each option, in
	// the same idiom as the existing "(common alias, unverified)".
	Label string `json:"label"`
	// Detail is the operator-facing sentence: what upstream said and what to
	// do about it. Never carries a token — see copilotProbeNotice.
	Detail string `json:"detail"`
	// Credential names WHICH credential upstream rejected — its source (a
	// dashboard login, the COPILOT_GITHUB_TOKEN env var, a promoted in-agent
	// /login, ...) and, when resolvable, the GitHub account it belongs to
	// (#7302). Without this the notice can only say "check the account's
	// seat", which an owner who has just logged in with a licensed account
	// reads as a false claim: GitHub's verdict is about whatever hive
	// actually presented, and that is not necessarily the login they did.
	// Also spliced into Detail; kept separately so the hub and tests can
	// read it without parsing prose. Empty when the source is unknown.
	Credential string `json:"credential,omitempty"`
	// Expected marks a notice whose condition is a property of the backend
	// itself rather than a failure of this hive (Cline has no CLI
	// model-catalog command, so its list is necessarily manual). The
	// dashboard logs an expected notice once at info instead of warning on
	// every load; the dropdown label is unchanged.
	Expected bool `json:"expected,omitempty"`
}

type cliModelCacheEntry struct {
	result         cliModelResult
	at             time.Time
	effortDefaults []verifiedEffortDefault
}

// cliModelCache is a short-TTL per-backend cache guarding the discovery probes.
// It also carries the live-list retention state (see stabilize).
type cliModelCache struct {
	mu         sync.Mutex
	entries    map[string]cliModelCacheEntry
	refreshing map[string]bool
	// retained tracks, per backend, every model id seen in a successful live
	// probe together with its consecutive-miss count (0 = present in the
	// latest probe). Used by stabilize() to smooth nondeterministic upstream
	// responses. Insertion order is kept in retainedOrder so the served list
	// stays stable for the frontend's list-change detection.
	retained      map[string]map[string]int
	retainedOrder map[string][]string
	// audited is the last discovery failure audited per backend ("" = the
	// last audited state was healthy). Discovery re-runs every
	// cliModelCacheTTL, so the audit log records TRANSITIONS — into a
	// failed/degraded state, a change of error text, and recovery — not one
	// entry per probe (#7384).
	audited map[string]string
	// lastGood is, per backend, the most recent FRESH authoritative result
	// and when it was discovered. Served through transient probe failures
	// (see lastGoodFor) so one slow helper run cannot swap the CLI's catalog
	// for the HTTP inventory and flip the dropdown to "degraded" (#11865).
	// Persisted under lastGoodDir so a restarted spoke boots with the real
	// catalog instead of the static list while the first probe runs.
	lastGood map[string]cliModelCacheEntry
	// failures counts consecutive failed results per backend; it drives the
	// re-probe backoff in get (see cliModelFailureBackoffMax).
	failures map[string]int
	// lastGoodDir is where last-good catalogs are persisted ("" = memory
	// only). Set from cliModelLastGoodDir; tests point it at a temp dir.
	lastGoodDir string
	// now is the clock seam for TTL/backoff decisions (tests pin it).
	now func() time.Time
}

// cliModelLastGoodDir is where last-good CLI catalogs are persisted on a
// spoke. /data is the hive's persistent volume; .hive already holds other
// dashboard state. A variable so tests can redirect it.
var cliModelLastGoodDir = "/data/.hive"

// cliModelLastGoodFile is the per-backend persisted last-good catalog.
type cliModelLastGoodFile struct {
	Backend string    `json:"backend"`
	Models  []string  `json:"models"`
	At      time.Time `json:"at"`
	// ReasoningEfforts / DefaultReasoningEfforts keep per-model effort
	// capability across a restart, so a replayed catalog still offers the
	// effort picker (hivecommons/hive#23087). Older files lack them; the
	// picker then waits for the first live probe.
	ReasoningEfforts        map[string][]string     `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEfforts map[string]string       `json:"default_reasoning_efforts,omitempty"`
	VerifiedEffortDefaults  []verifiedEffortDefault `json:"verified_effort_defaults,omitempty"`
}

func newCLIModelCache() *cliModelCache {
	return newCLIModelCacheAt(time.Now)
}

// newCLIModelCacheAt is newCLIModelCache with an injectable clock. The clock
// is installed BEFORE the persisted last-good catalogs are loaded, because
// loadLastGood applies cliModelLastGoodTTL against it: a cache built with the
// wall clock and re-clocked afterwards has already discarded every fixture
// older than the TTL (hivecommons/hive#12036).
func newCLIModelCacheAt(now func() time.Time) *cliModelCache {
	if now == nil {
		now = time.Now
	}
	c := &cliModelCache{
		entries:       make(map[string]cliModelCacheEntry),
		refreshing:    make(map[string]bool),
		retained:      make(map[string]map[string]int),
		retainedOrder: make(map[string][]string),
		audited:       make(map[string]string),
		lastGood:      make(map[string]cliModelCacheEntry),
		failures:      make(map[string]int),
		lastGoodDir:   cliModelLastGoodDir,
		now:           now,
	}
	c.loadLastGood()
	return c
}

func (c *cliModelCache) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

// lastGoodPath is the persisted last-good catalog file for a backend.
func (c *cliModelCache) lastGoodPath(backend string) string {
	return filepath.Join(c.lastGoodDir, "cli-models-last-good-"+backend+".json")
}

// loadLastGood reads every persisted last-good catalog under lastGoodDir.
// A missing or unreadable directory (dev machines, unit tests) is simply no
// catalogs; a malformed file is ignored. Age is NOT checked here: it runs
// from newCLIModelCache before a caller can install its clock, so filtering
// against the wall clock at load would silently drop a catalog the caller's
// clock still considers fresh (#11994). lastGoodFor applies
// cliModelLastGoodTTL with c.clock() on every read, which is the only place
// the cutoff matters.
func (c *cliModelCache) loadLastGood() {
	if c.lastGoodDir == "" {
		return
	}
	matches, err := filepath.Glob(filepath.Join(c.lastGoodDir, "cli-models-last-good-*.json"))
	if err != nil {
		return
	}
	for _, p := range matches {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var f cliModelLastGoodFile
		if json.Unmarshal(raw, &f) != nil || f.Backend == "" || len(f.Models) == 0 || f.At.IsZero() {
			continue
		}
		e := cliModelCacheEntry{
			result: cliModelResult{
				models:                  append([]string(nil), f.Models...),
				reasoningEfforts:        f.ReasoningEfforts,
				defaultReasoningEfforts: f.DefaultReasoningEfforts,
			},
			at:             f.At,
			effortDefaults: f.VerifiedEffortDefaults,
		}
		if f.Backend == "copilot" && len(e.effortDefaults) == 0 {
			e.effortDefaults = recordVerifiedEffortDefaults(cliModelCacheEntry{}, e.result, e.at)
		}
		c.lastGood[f.Backend] = e
	}
}

// persistLastGood writes a backend's last-good catalog to disk. Best effort:
// a spoke without the data volume (dev, tests) just keeps the memory copy.
func (c *cliModelCache) persistLastGood(backend string, e cliModelCacheEntry) {
	if c.lastGoodDir == "" {
		return
	}
	if st, err := os.Stat(c.lastGoodDir); err != nil || !st.IsDir() {
		return
	}
	raw, err := json.Marshal(cliModelLastGoodFile{
		Backend: backend, Models: e.result.models, At: e.at,
		ReasoningEfforts: e.result.reasoningEfforts, DefaultReasoningEfforts: e.result.defaultReasoningEfforts,
		VerifiedEffortDefaults: e.effortDefaults,
	})
	if err != nil {
		return
	}
	_ = os.WriteFile(c.lastGoodPath(backend), raw, 0o600)
}

// lastGoodFor returns the retained last-good authoritative catalog for a
// backend, if one exists and is younger than cliModelLastGoodTTL, as a stale
// result with no discoveryErr. The caller says why it is served: a failed
// probe sets discoveryErr, the boot replay sets refreshing instead.
func (c *cliModelCache) lastGoodFor(backend string) (cliModelResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.lastGood[backend]
	if !ok || len(e.result.models) == 0 || c.clock().Sub(e.at) > cliModelLastGoodTTL {
		return cliModelResult{}, false
	}
	return cliModelResult{
		models:                  append([]string(nil), e.result.models...),
		reasoningEfforts:        e.result.reasoningEfforts,
		defaultReasoningEfforts: e.result.defaultReasoningEfforts,
		stale:                   true,
		staleAt:                 e.at,
	}, true
}

// ttlFor is the reuse window for a backend's cached result: cliModelCacheTTL
// after a success, doubling per consecutive failure up to
// cliModelFailureBackoffMax. Callers hold c.mu.
func (c *cliModelCache) ttlFor(backend string) time.Duration {
	n := c.failures[backend]
	if n <= 0 {
		return cliModelCacheTTL
	}
	ttl := cliModelCacheTTL
	for i := 1; i < n; i++ {
		ttl *= 2
		if ttl >= cliModelFailureBackoffMax {
			return cliModelFailureBackoffMax
		}
	}
	return ttl
}

// noteDiscoveryState records the discovery outcome for a backend and reports
// whether it is a transition worth an audit entry: (changed, previous key).
// key is "" for healthy, otherwise a string describing the failure.
func (c *cliModelCache) noteDiscoveryState(backend, key string) (changed bool, prev string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.audited == nil {
		c.audited = make(map[string]string)
	}
	prev, seen := c.audited[backend]
	if seen && prev == key {
		return false, prev
	}
	if !seen && key == "" {
		// First observation is healthy: nothing to record.
		c.audited[backend] = key
		return false, ""
	}
	c.audited[backend] = key
	return true, prev
}

// stabilize merges a fresh successful LIVE discovery result with recently-seen
// models for the backend: a model that was present in earlier live probes but
// is missing from this one is retained (appended after the fresh ids, in
// first-seen order) until it has been missing from cliModelDropAfterMisses
// consecutive probes. This shields consumers — most importantly the
// dashboard's model auto-heal — from upstream sampling noise while still
// converging on genuine entitlement changes. Never called for fallback lists.
func (c *cliModelCache) stabilize(backend string, fresh []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	misses := c.retained[backend]
	if misses == nil {
		misses = make(map[string]int)
		c.retained[backend] = misses
	}
	inFresh := make(map[string]bool, len(fresh))
	for _, m := range fresh {
		inFresh[m] = true
		if _, known := misses[m]; !known {
			c.retainedOrder[backend] = append(c.retainedOrder[backend], m)
		}
		misses[m] = 0
	}

	out := append([]string(nil), fresh...)
	keptOrder := c.retainedOrder[backend][:0]
	for _, m := range c.retainedOrder[backend] {
		if inFresh[m] {
			keptOrder = append(keptOrder, m)
			continue
		}
		misses[m]++
		if misses[m] >= cliModelDropAfterMisses {
			delete(misses, m) // genuinely gone — stop retaining
			continue
		}
		keptOrder = append(keptOrder, m)
		out = append(out, m) // retained: missing, but not yet confirmed gone
	}
	c.retainedOrder[backend] = keptOrder
	return out
}

// get returns a cached result if it is still within the TTL (which is
// lengthened by the failure backoff, see ttlFor).
func (c *cliModelCache) get(backend string) (cliModelResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[backend]
	if !ok || c.clock().Sub(e.at) > c.ttlFor(backend) {
		return cliModelResult{}, false
	}
	return e.result, true
}

func (c *cliModelCache) getStale(backend string) (cliModelResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[backend]
	if !ok {
		return cliModelResult{}, false
	}
	return e.result, true
}

func (c *cliModelCache) startRefresh(backend string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refreshing == nil {
		c.refreshing = make(map[string]bool)
	}
	if c.refreshing[backend] {
		return false
	}
	c.refreshing[backend] = true
	return true
}

func (c *cliModelCache) finishRefresh(backend string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.refreshing, backend)
}

func (c *cliModelCache) set(backend string, r cliModelResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	c.entries[backend] = cliModelCacheEntry{result: r, at: now}
	if c.failures == nil {
		c.failures = make(map[string]int)
	}
	if r.failed() {
		c.failures[backend]++
	} else {
		delete(c.failures, backend)
	}
	if r.freshAuthoritative() {
		if c.lastGood == nil {
			c.lastGood = make(map[string]cliModelCacheEntry)
		}
		e := cliModelCacheEntry{
			result: cliModelResult{
				models:                  append([]string(nil), r.models...),
				reasoningEfforts:        r.reasoningEfforts,
				defaultReasoningEfforts: r.defaultReasoningEfforts,
			},
			at: now,
		}
		if backend == "copilot" {
			e.effortDefaults = recordVerifiedEffortDefaults(c.lastGood[backend], r, now)
		}
		c.lastGood[backend] = e
		c.persistLastGood(backend, e)
	}
}

// queryCLIModels returns the model list for a CLI backend (copilot, claude,
// gemini, goose), running the backend's best-effort discovery probe (cached)
// and falling back to a current static list on any failure. It never errors
// and never returns an empty list.
// modelIDsForBackend returns the known model ids for a backend WITHOUT issuing
// a discovery probe: it uses only the already-populated cache. Validation runs
// on the request path, so a cold cache must not block the operator behind a
// network round-trip — an empty result means "cannot verify", and callers let
// the value through rather than rejecting something that may be valid.
//
// A fallback (static) list is also treated as unverifiable: it is a maintained
// guess, not the backend's authoritative inventory, and rejecting against it
// would block legitimately available models.
func (s *Server) modelIDsForBackend(backend string) []string {
	if s.cliModels == nil || backend == "" {
		return nil
	}
	r, ok := s.cliModels.get(backend)
	if !ok || !r.authoritative() {
		return nil
	}
	return append([]string(nil), (r.models)...)
}

func (s *Server) queryCLIModels(backend string) cliModelResult {
	if s.cliModels != nil {
		if r, ok := s.cliModels.get(backend); ok {
			return r
		}
	}

	var r cliModelResult
	switch backend {
	case "copilot":
		r = s.discoverCopilotModels()
	case "gemini":
		r = s.discoverGeminiModels()
	case "goose":
		r = s.discoverGooseModels()
	case "claude":
		r = s.discoverClaudeModels()
	case "codex":
		r = s.discoverCodexModels()
	case agyBackendID:
		r = s.discoverAgyModels()
	case ompBackendID:
		r = s.discoverOmpModels()
	case opencodeBackendID:
		r = s.discoverOpencodeModels(execOpencodeModelsProbe)
	case bobBackendID:
		// bob picks its own model and exposes no catalog, so there is nothing
		// to discover. The single auto sentinel is authoritative (not a
		// fallback) — marking it fallback=true would label it "(common alias,
		// unverified)" in the dropdown and make it eligible for auto-heal.
		r = cliModelResult{models: dedupeModels(bobStaticModels), fallback: false}
	default:
		r = cliModelResult{models: nil, fallback: true}
	}

	if len(r.models) > 0 && !(backend == "copilot" && r.authoritative()) {
		r.models = filterPinnedCLIModels(backend, r.models)
	}
	if len(r.models) == 0 {
		if !r.fallback && r.discoveryErr == "" && len(pinnedCLIModelAllowlist(backend)) > 0 {
			r.discoveryErr = "probe returned no models supported by the pinned CLI"
		}
		r.models = filterPinnedCLIModels(backend, dedupeModels(cliStaticFallback(backend)))
		r.fallback = true
	} else if r.authoritative() && s.cliModels != nil {
		// Smooth nondeterministic live results (see cliModelDropAfterMisses):
		// a model seen recently is kept through transient upstream omissions
		// so a single bad sample cannot trigger downstream auto-heal churn.
		// A DEGRADED list stays out: it is a different inventory, and
		// folding it into retention would teach the CLI's catalog the HTTP
		// probe's ids (#7384).
		r.models = s.cliModels.stabilize(backend, r.models)
	}
	s.auditDiscoveryTransition(backend, r)
	// Applied after stabilization/fallback so the pinned ids survive BOTH
	// paths: a live sample that omits a rollout-gated id and the static
	// fallback list (see copilotAlwaysIncludeModels / claudeAlwaysIncludeModels
	// / geminiAlwaysIncludeModels).
	if backend == "copilot" {
		r.models = canonicalModelList(backend, append(r.models, copilotAlwaysIncludeModels...))
	}
	if backend == "claude" {
		r.models = canonicalModelList(backend, append(r.models, claudeAlwaysIncludeModels...))
	}
	if backend == "gemini" {
		r.models = dedupeModels(append(r.models, geminiAlwaysIncludeModels...))
	}
	if s.cliModels != nil {
		s.cliModels.set(backend, r)
	}
	return r
}

func (s *Server) queryCLIModelsForBoot(backend string) cliModelResult {
	if backend == bobBackendID {
		// bob has no catalog to discover: its single auto sentinel is
		// authoritative and identical on every boot, so it is never a
		// stand-in and never reads as refreshing, even when a persisted
		// last-good copy of it exists. The cache is still filled as before
		// so model validation sees it.
		if s.cliModels != nil {
			if r, ok := s.cliModels.get(backend); ok {
				return r
			}
			s.refreshCLIModelsAsync(backend)
		}
		return s.staticCLIModelResult(backend)
	}
	if s.cliModels != nil {
		if r, ok := s.cliModels.get(backend); ok {
			return r
		}
		if r, ok := s.cliModels.getStale(backend); ok {
			s.refreshCLIModelsAsync(backend)
			return r
		}
		s.refreshCLIModelsAsync(backend)
		// A spoke that has discovered this backend before boots with that
		// catalog (persisted under /data) rather than the static list, so
		// the dropdown never regresses to "fallback" across a restart
		// (#11865). The first probe replaces it within one cache window.
		// It is marked refreshing, not failed: the refresh has not answered
		// yet, so a hive that restarted 12 minutes after its last probe
		// must not read "refresh failing" until the page is reloaded.
		if r, ok := s.cliModels.lastGoodFor(backend); ok {
			r.refreshing = true
			return r
		}
	}
	r := s.staticCLIModelResult(backend)
	if s.cliModels != nil && r.fallback {
		// The static stand-in for the same first refresh (no catalog was
		// persisted yet).
		r.refreshing = true
	}
	return r
}

func (s *Server) refreshCLIModelsAsync(backend string) {
	if s == nil || s.cliModels == nil || !s.cliModels.startRefresh(backend) {
		return
	}
	go func() {
		defer s.cliModels.finishRefresh(backend)
		_ = s.queryCLIModels(backend)
	}()
}

func (s *Server) staticCLIModelResult(backend string) cliModelResult {
	switch backend {
	case bobBackendID:
		return cliModelResult{models: dedupeModels(bobStaticModels), fallback: false}
	default:
		models := filterPinnedCLIModels(backend, dedupeModels(cliStaticFallback(backend)))
		if backend == "copilot" {
			models = canonicalModelList(backend, append(models, copilotAlwaysIncludeModels...))
		}
		if backend == "claude" {
			models = canonicalModelList(backend, append(models, claudeAlwaysIncludeModels...))
		}
		if backend == "gemini" {
			models = dedupeModels(append(models, geminiAlwaysIncludeModels...))
		}
		return cliModelResult{models: models, fallback: true}
	}
}

// Audit actions for model discovery (#7384). Recorded under the "system"
// pseudo-user, agent-less, with the backend in the detail.
const (
	// auditActionModelDiscoveryFailed: a backend's discovery probe failed or
	// degraded and a non-authoritative list is being served. One entry per
	// transition into that state or per change of error text — not per probe.
	auditActionModelDiscoveryFailed = "model_discovery_failed"
	// auditActionModelDiscoveryRecovered: a backend previously audited as
	// failed answered a clean live probe again.
	auditActionModelDiscoveryRecovered = "model_discovery_recovered"
)

// auditDiscoveryTransition writes the audit entry the #7384 incident had
// none of. For two days a spoke served a wrong catalog and downgraded every
// agent off it, and the only record was a WARN log line nobody read; the
// audit log — the surface operators and the hub actually look at — said
// nothing. Failures and recoveries are audited as transitions so the log
// gains one line when discovery breaks and one when it heals, not one every
// 30 s. Ordinary not-configured fallbacks (no credential, no helper) carry
// no error and are not failures, so they are not audited.
func (s *Server) auditDiscoveryTransition(backend string, r cliModelResult) {
	if s == nil || s.cliModels == nil {
		return
	}
	key := ""
	if r.failed() {
		key = fmt.Sprintf("fallback=%t degraded=%t err=%s", r.fallback, r.degraded, r.discoveryErr)
	}
	changed, prev := s.cliModels.noteDiscoveryState(backend, key)
	if !changed {
		return
	}
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if key == "" {
		if s.logger != nil {
			s.logger.Info("model discovery recovered", "backend", backend, "platform", platform)
		}
		if s.audit != nil {
			s.audit.Log("system", auditActionModelDiscoveryRecovered,
				auditDetail("backend", backend, "platform", platform, "previous", prev), "")
		}
		fleetreport.Clear(fleetreport.ClassModelDiscoveryDegraded, backend)
		return
	}
	served := "live-but-not-the-cli-catalog"
	if r.fallback {
		served = "static-fallback"
	}
	credentialMissing := isCopilotCredentialMissing(backend, r.discoveryErr)
	if s.logger != nil {
		args := []any{"backend", backend, "platform", platform, "served", served,
			"fallback", r.fallback, "degraded", r.degraded, "err", r.discoveryErr}
		if credentialMissing {
			args = append(args, "state", copilotCredentialMissingState, "recovery", copilotCredentialMissingRecovery)
		}
		s.logger.Warn("audit: model discovery failed; serving a non-authoritative list", args...)
	}
	// Self-report (#11868): the tracker only surfaces this once it has
	// persisted for an hour, so a transient discovery blip never files.
	// credential_missing (#12947) is operator-side: the recovery is the
	// dashboard Copilot Login, so the local warn/audit entry names it and
	// no fleet self-report is filed (an upstream issue would not be actionable).
	// A not-licensed 403 (#13206) is likewise a seat/entitlement condition on
	// the reporting hive and is excluded the same way.
	// Excluded states Clear instead, so a real failure observed earlier
	// cannot linger in the tracker and file under the excluded state.
	if r.discoveryErr != copilotHTTPCatalogOnlyErr && !credentialMissing && !isCopilotNotLicensed(backend, r.discoveryErr) {
		fleetreport.Observe(fleetreport.ClassModelDiscoveryDegraded, backend,
			discoveryDegradedMessage(backend, served), r.discoveryErr)
	} else {
		fleetreport.Clear(fleetreport.ClassModelDiscoveryDegraded, backend)
	}
	if s.audit != nil {
		kv := []string{
			"backend", backend,
			"platform", platform,
			"fallback", strconv.FormatBool(r.fallback),
			"degraded", strconv.FormatBool(r.degraded),
			"served", served,
			"error", r.discoveryErr,
		}
		if credentialMissing {
			kv = append(kv, "state", copilotCredentialMissingState, "recovery", copilotCredentialMissingRecovery)
		}
		s.audit.Log("system", auditActionModelDiscoveryFailed, auditDetail(kv...), "")
	}
}

// copilotCredentialMissingState classifies a copilot "Not authenticated"
// discovery failure (#12947); copilotCredentialMissingRecovery is the operator
// action that clears it. They are logged as separate state=/recovery= fields.
const (
	copilotCredentialMissingState    = "credential_missing"
	copilotCredentialMissingRecovery = "operator dashboard device-flow login (Copilot Login)"
)

// isCopilotCredentialMissing reports whether a discovery failure is the copilot
// helper refusing because the operator has not completed the Copilot Login.
func isCopilotCredentialMissing(backend, discoveryErr string) bool {
	return backend == "copilot" && strings.Contains(strings.ToLower(discoveryErr), "not authenticated")
}

// isCopilotNotLicensed reports whether a discovery failure is GitHub's
// "not licensed to use Copilot" 403: a seat problem on the reporting hive.
func isCopilotNotLicensed(backend, discoveryErr string) bool {
	return backend == "copilot" && strings.Contains(strings.ToLower(discoveryErr), copilotNotLicensedMarker)
}

// discoveryDegradedMessage is the self-report headline for a discovery failure
// that is not one of the excluded operator-side states.
func discoveryDegradedMessage(backend, served string) string {
	return fmt.Sprintf("model discovery degraded for %s (served %s)", backend, served)
}

// cliStaticFallback returns the current static model list for a CLI backend.
func cliStaticFallback(backend string) []string {
	switch backend {
	case "copilot":
		return copilotStaticModels
	case "gemini":
		return geminiStaticModels
	case "claude":
		return claudeStaticModels
	case "codex":
		return codexStaticModels
	case agyBackendID:
		return agyStaticModels
	case ompBackendID:
		return ompStaticModels
	case opencodeBackendID:
		return opencodeStaticModels
	case bobBackendID:
		return bobStaticModels
	case "pi":
		return piKiroStaticModels
	case "goose":
		return []string{"default"}
	default:
		return nil
	}
}

func pinnedCLIModelAllowlist(backend string) []string {
	switch backend {
	case "claude":
		return claudePinnedCLIModels
	case "copilot":
		return copilotPinnedCLIModels
	case "gemini":
		return geminiPinnedCLIModels
	default:
		return nil
	}
}

func filterPinnedCLIModels(backend string, models []string) []string {
	allow := pinnedCLIModelAllowlist(backend)
	if len(allow) == 0 || len(models) == 0 {
		return models
	}
	allowed := make(map[string]struct{}, len(allow))
	for _, id := range allow {
		allowed[id] = struct{}{}
	}
	out := make([]string, 0, len(models))
	for _, id := range models {
		candidate := id
		if backend == "copilot" {
			candidate = crux.CanonicalizeCopilotModel(id)
		}
		if _, ok := allowed[candidate]; ok {
			out = append(out, candidate)
		}
	}
	return dedupeModels(out)
}

// discoverCopilotModels lists the models available to this hive's Copilot
// auth. Hardened probe order:
//
//  1. the official-SDK helper (copilotSDKHelperPath) — the SDK drives the
//     installed copilot CLI, so it rides the CLI's own auth resolution and
//     TLS handling and works in configurations the raw-HTTP probe cannot
//     reach (e.g. stored device-flow auth with no token surfaced here);
//  2. the raw HTTP GET <copilot-api>/models probe with the stored token,
//     where the api host is itself discovered per-account (public vs
//     enterprise);
//  3. any failure returns fallback=true with an empty list so the caller
//     substitutes the static list.
//
// Successful results from either live probe feed the same cache/retention
// machinery (see stabilize) via queryCLIModels.
func (s *Server) discoverCopilotModels() cliModelResult {
	token, source := s.copilotToken()

	// notice is set by whichever probe returns an ENTITLEMENT verdict. Both
	// probes are tried, so a definitive answer from the first is kept even
	// though the second still runs (it will normally say the same thing, but
	// the SDK path rides the CLI's stored auth and the HTTP path the token,
	// so they can legitimately disagree about WHICH credential is dead).
	var notice *cliModelNotice

	// credential is resolved lazily, on the rejection path only: naming the
	// rejected credential costs one GET /user, and a healthy hive must not
	// pay it on every 30 s probe.
	credential := func() string {
		if token == "" {
			// The SDK helper rode the Copilot CLI's own stored auth in the
			// agent HOME — hive holds no token of its own to name.
			return copilotCredentialStoredCLI
		}
		return describeCopilotCredential(source, s.copilotTokenLogin(token))
	}

	// sdkErr is set when the INSTALLED helper ran and could not answer. Any
	// list the HTTP probe serves after that is a different catalog from the
	// CLI's and must be marked degraded, not live (#7384).
	var sdkErr string
	if catalog, err := s.probeCopilotModelsSDK(token); err != nil {
		notice = copilotProbeNoticeFor(err, credential)
		if !errors.Is(err, errCopilotSDKHelperAbsent) {
			sdkErr = cliModelErrText(err)
		}
		if notice != nil {
			// An entitlement rejection is not a "fall back and move on"
			// event: it means every agent on this backend is failing right
			// now. Warn, not Info — this line is the one an operator greps
			// for when the whole fleet goes quiet (#6500). "credential" is
			// the discriminator #7302 was missing: WHICH token GitHub was
			// answering about.
			s.logger.Warn("copilot model discovery rejected by upstream",
				"class", notice.Class, "credential", notice.Credential, "err", err.Error())
		} else if errors.Is(err, errCopilotSDKHelperAbsent) {
			s.logger.Info("copilot SDK model discovery unavailable, falling back to HTTP probe", "err", err.Error())
		} else {
			// The helper is installed and failed. The HTTP fallback serves a
			// DIFFERENT catalog than the CLI offers, so this is a real defect
			// an operator needs to see (#7365).
			s.logger.Warn("copilot SDK model discovery failed; the model list will not match the CLI",
				"err", err.Error())
		}
	} else if len(catalog.models) == 0 {
		s.logger.Info("copilot SDK model discovery returned no models, falling back to HTTP probe")
	} else {
		return cliModelResult{
			models:                  dedupeModels(canonicalizeCopilotModelIDs(catalog.models)),
			reasoningEfforts:        catalog.efforts,
			defaultReasoningEfforts: catalog.defaultEfforts,
			fallback:                false,
		}
	}

	if sdkErr != "" && notice == nil && s.cliModels != nil {
		// The installed helper failed for a reason that is NOT an entitlement
		// verdict — on the fleet overwhelmingly a timeout on a loaded node.
		// The catalog it reported a probe or two ago is still the CLI's
		// catalog; keep serving it, labelled stale with the failure as the
		// reason, instead of swapping in the HTTP chat-completions inventory
		// and flipping the dropdown to "degraded" for one cache window
		// (#11865). An entitlement rejection (notice != nil) is different:
		// the CLI's list is genuinely gone, so it falls through as before.
		if last, ok := s.cliModels.lastGoodFor("copilot"); ok {
			// Stable text (no relative age) so the audit transition key does
			// not churn on every probe while the condition persists.
			last.discoveryErr = fmt.Sprintf("serving the CLI catalog discovered at %s; the refresh failed: %s",
				last.staleAt.UTC().Format(cliModelStaleTimeLayout), sdkErr)
			return last
		}
	}

	if token == "" {
		// No credential at all is "not configured", NOT "not licensed" —
		// carrying a licence notice here would tell an owner who simply has
		// not logged in yet to go argue with GitHub about their seat. An
		// installed helper that FAILED is still a failure, though, and is
		// recorded as one.
		return cliModelResult{fallback: true, notice: notice, discoveryErr: sdkErr}
	}
	host := s.copilotAPIHost(token)
	integrationID := copilotIntegrationID
	if v := os.Getenv("HIVE_COPILOT_INTEGRATION_ID"); v != "" {
		integrationID = v
	}

	models, err := fetchCopilotModels(host+copilotModelsPath, token, integrationID)
	if err != nil || len(models) == 0 {
		discoveryErr := sdkErr
		if err != nil {
			if n := copilotProbeNoticeFor(err, credential); n != nil {
				notice = n
				s.logger.Warn("copilot model discovery rejected by upstream",
					"class", n.Class, "credential", n.Credential, "err", err.Error())
			} else {
				// Do NOT log the token or full URL query; just the failure.
				s.logger.Warn("copilot HTTP model discovery failed, serving static fallback", "err", err.Error())
			}
			discoveryErr = joinDiscoveryErrs(sdkErr, "http probe: "+cliModelErrText(err))
		} else if discoveryErr == "" {
			discoveryErr = "http probe returned no models"
		}
		return cliModelResult{fallback: true, notice: notice, discoveryErr: discoveryErr}
	}
	out := cliModelResult{models: filterPinnedCLIModels("copilot", canonicalizeCopilotModelIDs(models)), fallback: false}
	if len(out.models) == 0 {
		return cliModelResult{fallback: true, notice: notice, discoveryErr: joinDiscoveryErrs(sdkErr, "http probe returned no models supported by the pinned Copilot CLI")}
	}
	// Any raw-HTTP success is deliberately not authoritative for the dropdown:
	// it lists the account's chat-completions inventory, not the installed
	// Copilot CLI's model catalog. The SDK helper path above is the only clean
	// Copilot discovery source because it drives the pinned CLI itself (#8418).
	out.degraded = true
	out.discoveryErr = copilotHTTPCatalogOnlyErr
	if sdkErr != "" {
		// The HTTP probe answered, but it is the chat-completions catalog,
		// not the CLI's: real ids, wrong inventory. Serve it, say so, and
		// keep it out of every path that treats a live list as authority.
		out.discoveryErr = "copilot SDK helper failed: " + sdkErr + "; serving the HTTP chat-completions catalog, which is not the CLI's"
	}
	return out
}

// copilotHTTPCatalogOnlyErr is the discovery error when no SDK helper is
// installed and the HTTP catalog is the only source: an expected steady state
// on such hives, shown in the dropdown but not worth a fleet self-report.
const copilotHTTPCatalogOnlyErr = "serving the HTTP chat-completions catalog, which is not the CLI's"

// cliModelStaleTimeLayout renders when a stale catalog was discovered, in
// UTC, for the dropdown reason and the audit log.
const cliModelStaleTimeLayout = "2006-01-02 15:04Z"

// joinDiscoveryErrs concatenates the non-empty parts of a multi-stage
// discovery failure ("sdk helper: … | http probe: …").
func joinDiscoveryErrs(parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " | ")
}

// copilotNotLicensedMarker is the phrase GitHub's Copilot API uses when an
// account's seat is inactive. It arrives as the body of a 403 on the catalog
// probe ("unauthorized: not licensed to use Copilot") and, separately, as the
// bare pane line the Copilot CLI renders to an agent — which is why the agent
// pane classifier matches the same phrase (pkg/agent/pane_classify.go). Keep
// the two in step: they are reading the same upstream statement on two
// different surfaces.
const copilotNotLicensedMarker = "not licensed to use copilot"

// copilotProbeNotice turns a Copilot discovery failure into an operator-facing
// notice, or nil when the failure says nothing about the account.
//
// Only ENTITLEMENT/credential verdicts qualify. A missing helper, a timeout, a
// TLS failure or an unreachable host are hive-side or transient: they are
// already logged, and surfacing them in the model picker would train owners to
// ignore the label. A 401/403 from the catalog endpoint is different — GitHub
// has answered the question, and the answer is that this account cannot run
// inference.
func copilotProbeNotice(err error) *cliModelNotice {
	return copilotProbeNoticeFor(err, nil)
}

// copilotCredentialStoredCLI describes the credential the SDK probe used when
// hive itself holds no token: the Copilot CLI resolved its own stored login.
const copilotCredentialStoredCLI = "the Copilot CLI's own stored login (hive holds no token)"

// describeCopilotCredential renders a credential source plus, when known, the
// GitHub account it resolves to, as the phrase the notice names it by:
// "the dashboard Copilot login (GitHub account @alice)". A source with no
// resolvable login is named on its own; no source at all yields "".
func describeCopilotCredential(source, login string) string {
	source = strings.TrimSpace(source)
	login = strings.TrimSpace(login)
	switch {
	case source == "" && login == "":
		return ""
	case source == "":
		return "the Copilot credential of GitHub account @" + login
	case login == "":
		return source
	}
	return source + " (GitHub account @" + login + ")"
}

// copilotProbeNoticeFor is copilotProbeNotice with the rejected credential
// named. credential is a thunk because resolving it is a network round trip
// that only a rejection should pay for; nil (or a thunk returning "") falls
// back to the generic "this hive's Copilot credential".
//
// The phrasing matters (#7302): a 403 "not licensed" is GitHub's verdict on
// whichever credential hive PRESENTED, and on a hive where that is a
// provisioned machine token or a stale identity promoted out of the shared CLI
// config, telling the owner who has just logged in with a licensed account to
// "check the account's seat" reads as a false claim about THEIR seat. Naming
// the credential — "the dashboard Copilot login (GitHub account @alice)" versus
// "the COPILOT_GITHUB_TOKEN environment variable" — is what lets the next
// occurrence be triaged from the screenshot instead of the server log.
func copilotProbeNoticeFor(err error, credential func() string) *cliModelNotice {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	var kind string
	switch {
	case strings.Contains(lower, copilotNotLicensedMarker):
		kind = "unlicensed"
	case copilotProbeUnauthorized(lower):
		kind = "unauthorized"
	default:
		return nil
	}

	var named string
	if credential != nil {
		named = strings.TrimSpace(credential())
	}
	subject := "this hive's Copilot credential"
	if named != "" {
		subject = "the Copilot credential hive is using — " + named + " —"
	}

	switch kind {
	case "unlicensed":
		return &cliModelNotice{
			Class: "auth",
			Label: "Copilot seat not licensed",
			Detail: "GitHub rejected " + subject + " with " +
				"\"not licensed to use Copilot\", so the model list below is a static guess and " +
				"agents on this backend cannot run inference. Check that account's seat at " +
				"github.com/settings/copilot, or log in on the dashboard with an account that " +
				"has one; no other hive-side change is needed once the seat is active.",
			Credential: named,
		}
	default:
		return &cliModelNotice{
			Class: "auth",
			Label: "Copilot credential rejected",
			Detail: "GitHub rejected " + subject + " (HTTP 401/403), so the model " +
				"list below is a static guess and agents on this backend cannot run inference. " +
				"Re-run Copilot login, or check that account's seat at github.com/settings/copilot.",
			Credential: named,
		}
	}
}

// copilotProbeUnauthorized reports whether a probe error is an upstream
// 401/403 rather than any other numeric coincidence. The HTTP probe formats
// its own status ("upstream returned 403 ..."), and the SDK helper forwards
// the CLI's JSON error object, which carries "status":403 — so both are
// matched explicitly instead of grepping the string for a bare "403", which
// would also fire on a request id or a model name.
func copilotProbeUnauthorized(lower string) bool {
	for _, marker := range []string{
		"upstream returned 401", "upstream returned 403",
		`"status":401`, `"status":403`,
		`"status": 401`, `"status": 403`,
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// canonicalizeCopilotModelIDs maps every discovered Copilot catalog id to the
// nomenclature the copilot CLI's --model flag accepts (#4262): the catalog
// periodically returns ids whose version separator drifts between "." and "-"
// relative to the CLI (e.g. claude-fable.5 vs the CLI-accepted claude-fable-5).
// Normalizing at discovery time keeps the dropdown, the stored selections it
// produces, AND the stabilize/auto-heal retention keys in one canonical
// spelling, so a sample that flips separators can never look like a new model
// appearing plus the old one vanishing (false "model revoked" churn). Unknown
// ids pass through verbatim (see crux.CanonicalizeCopilotModel).
func canonicalizeCopilotModelIDs(in []string) []string {
	out := make([]string, len(in))
	for i, id := range in {
		out[i] = crux.CanonicalizeCopilotModel(id)
	}
	return out
}

// runCopilotSDKHelper executes the SDK helper and returns its stdout. A
// package-level seam (mirroring healthAgentStatuses) so unit tests can
// substitute helper output without running node or the real CLI.
var runCopilotSDKHelper = execCopilotSDKHelper

// runCopilotSDKHelperMu guards the seam: a boot-time refresh goroutine can
// still be probing when a test swaps the runner (#11834).
var runCopilotSDKHelperMu sync.RWMutex

// probeCopilotModelsSDK runs the SDK helper under its own timeout and parses
// the resulting model ids. token may be empty — the CLI then resolves stored
// device-flow auth on its own, which is exactly the hardening this path adds.
func (s *Server) probeCopilotModelsSDK(token string) (copilotSDKCatalog, error) {
	ctx, cancel := context.WithTimeout(context.Background(), copilotSDKProbeTimeout)
	defer cancel()
	runCopilotSDKHelperMu.RLock()
	run := runCopilotSDKHelper
	runCopilotSDKHelperMu.RUnlock()
	out, err := run(ctx, token)
	if err != nil {
		return copilotSDKCatalog{}, err
	}
	return parseCopilotSDKModels(out)
}

// errCopilotSDKHelperAbsent marks the one SDK-probe failure that is NOT worth
// an operator's attention: the helper is not installed at all. That is the
// normal state on a dev machine and in unit tests, where falling through to the
// HTTP probe is correct and unremarkable.
//
// Every OTHER failure means the helper IS installed and could not answer, which
// is an actionable misconfiguration — the dashboard will go on serving a model
// list the CLI will not use, and an operator picking from it sees the selection
// save and then do nothing (#7365). Same reasoning as the entitlement Warn
// added for #6500: a fallback that silently changes WHICH catalog is served is
// not a "fall back and move on" event.
var errCopilotSDKHelperAbsent = errors.New("sdk helper not installed")

// execCopilotSDKHelper is the real helper runner: `node copilot-models.mjs`
// with the inherited environment plus the agent HOME (stored CLI auth) and,
// when known, the device-flow token. Skips instantly when the helper is not
// installed (dev machines, unit tests).
func execCopilotSDKHelper(ctx context.Context, token string) ([]byte, error) {
	if _, err := os.Stat(copilotSDKHelperPath); err != nil {
		return nil, fmt.Errorf("%w: %v", errCopilotSDKHelperAbsent, err)
	}
	cmd := exec.CommandContext(ctx, copilotSDKNodeBinary, copilotSDKHelperPath)
	// os/exec documents that for duplicate keys the LAST value wins, so
	// appending overrides the inherited values.
	env := os.Environ()
	if st, err := os.Stat(copilotSDKAgentHome); err == nil && st.IsDir() {
		env = append(env, "HOME="+copilotSDKAgentHome)
	}
	if token != "" {
		// The copilot CLI honors COPILOT_GITHUB_TOKEN; the device-flow token
		// may exist only in the agent manager's memory. Secret — never logged.
		env = append(env, "COPILOT_GITHUB_TOKEN="+token)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, copilotSDKHelperExecErr(ctx, err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// errCopilotSDKHelperTimeout marks a helper run that hit copilotSDKProbeTimeout
// and was SIGKILLed by exec.CommandContext. Go reports that kill as the bare
// "signal: killed" with no stderr, which is indistinguishable from a crash in
// the dropdown tooltip and the audit log — on the oke-11 spoke an operator
// read "signal: killed (stderr: )" for hours without learning the probe had
// merely run 0.2 s over budget (#11865).
var errCopilotSDKHelperTimeout = errors.New("sdk helper timed out")

// copilotSDKHelperExecErr turns a helper exec failure into the token-free
// error the dropdown carries. A deadline kill is named as a timeout with the
// budget it exceeded; anything else keeps the exit status and a capped slice
// of stderr.
func copilotSDKHelperExecErr(ctx context.Context, err error, stderr string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w after %s and was killed (node %s normally needs 2–3 s on an arm64 spoke; the node is probably CPU-starved)",
			errCopilotSDKHelperTimeout, copilotSDKProbeTimeout, filepath.Base(copilotSDKHelperPath))
	}
	msg := strings.TrimSpace(stderr)
	if isBinaryStderr(msg) {
		return fmt.Errorf("sdk helper: %w (stderr was binary: the kernel refused to exec the Copilot CLI ELF and sh tried to run it as a script — ENOEXEC, see the copilot exec shim; not a model-catalog fault)", err)
	}
	msg = summarizeCopilotSDKStderr(msg)
	if len(msg) > copilotSDKStderrLogLimit {
		msg = msg[:copilotSDKStderrLogLimit]
	}
	return fmt.Errorf("sdk helper: %w (stderr: %s)", err, msg)
}

// copilotSDKHelperErrPrefix starts the one line bin/copilot-models.mjs writes
// on failure (its fail()); everything else on stderr is forwarded CLI output.
const copilotSDKHelperErrPrefix = "copilot-models: "

// summarizeCopilotSDKStderr drops known-benign CLI stderr lines and moves the
// helper's own failure line to the front, so the capped error names the cause.
//
// #22223: Copilot CLI 1.0.118+ (a Node SEA) extracts its package cache by
// spawning process.execPath --binary-version. Under the ld.so exec shim
// (#17729) process.execPath is the loader, which rejects the flag with two
// lines of stderr; the CLI then extracts in-process and runs fine. Those two
// lines alone took ~200 of the 300-byte budget, and the real failure was cut
// off at "co…".
func summarizeCopilotSDKStderr(msg string) string {
	var own, rest []string
	for _, line := range strings.Split(msg, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || isBenignCopilotLoaderLine(line) {
			continue
		}
		if strings.HasPrefix(line, copilotSDKHelperErrPrefix) {
			own = append(own, line)
			continue
		}
		rest = append(rest, line)
	}
	return strings.Join(append(own, rest...), "\n")
}

// isBenignCopilotLoaderLine matches the dynamic loader's rejection of the
// CLI's --binary-version extraction self-spawn (see summarizeCopilotSDKStderr).
func isBenignCopilotLoaderLine(line string) bool {
	if !strings.Contains(line, "ld-linux") {
		return false
	}
	return strings.Contains(line, "unrecognized option '--binary-version'") ||
		strings.Contains(line, "--help' for more information")
}

// isBinaryStderr reports stderr that is not text: invalid UTF-8 or control
// bytes other than whitespace and ESC (ANSI colour), as when sh dumps an ELF
// it could not exec.
func isBinaryStderr(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' && r != 0x1b {
			return true
		}
	}
	return false
}

// copilotSDKModel mirrors one entry of the helper's stdout JSON. efforts and
// defaultEffort are the SDK's supportedReasoningEfforts and
// defaultReasoningEffort for that model; both are absent for a model with no
// reasoning-effort control, and on CLIs whose SDK does not report them.
type copilotSDKModel struct {
	ID            string   `json:"id"`
	PolicyState   string   `json:"policyState"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
}

// copilotSDKCatalog is the parsed helper output: usable model ids plus, keyed
// by the same canonical ids, the reasoning-effort levels each model
// advertises and its advertised default (hivecommons/hive#23087).
type copilotSDKCatalog struct {
	models         []string
	efforts        map[string][]string
	defaultEfforts map[string]string
}

// parseCopilotSDKModels decodes the helper output ({"models":[...]}) and
// returns usable model ids: models carrying an explicit policy state other
// than "enabled" are excluded, as is the "auto" pseudo-entry — the dropdown
// pipeline expects real catalog ids and re-appends the auto sentinel itself
// via copilotAlwaysIncludeModels (matching the raw-HTTP probe, whose catalog
// never returns "auto"). Each kept model's advertised effort levels are
// preserved under its canonical id; levels the pinned CLI cannot parse are
// dropped so the picker never offers a value the launch flag would reject.
func parseCopilotSDKModels(data []byte) (copilotSDKCatalog, error) {
	var body struct {
		Models []copilotSDKModel `json:"models"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return copilotSDKCatalog{}, fmt.Errorf("parse sdk helper output: %w", err)
	}
	var out copilotSDKCatalog
	for _, m := range body.Models {
		if m.ID == "" || m.ID == copilotAutoModel {
			continue
		}
		if m.PolicyState != "" && m.PolicyState != copilotPolicyStateEnabled {
			continue
		}
		out.models = append(out.models, m.ID)
		id := crux.CanonicalizeCopilotModel(m.ID)
		var levels []string
		for _, e := range m.Efforts {
			if slices.Contains(config.CopilotReasoningEffortLevels, e) && !slices.Contains(levels, e) {
				levels = append(levels, e)
			}
		}
		if len(levels) == 0 {
			continue
		}
		if out.efforts == nil {
			out.efforts = make(map[string][]string)
			out.defaultEfforts = make(map[string]string)
		}
		out.efforts[id] = levels
		if slices.Contains(levels, m.DefaultEffort) {
			out.defaultEfforts[id] = m.DefaultEffort
		}
	}
	return out, nil
}

// copilotToken resolves the Copilot GitHub OAuth token from the agent manager
// (device-flow login, promoted CLI login, or the token it was started with)
// or the COPILOT_GITHUB_TOKEN env var, together with a display-safe name for
// where it came from (one of the crux.CopilotTokenSource* phrases; "" when
// there is no token). The token is a secret — never log it; the source is
// exactly the thing to log.
func (s *Server) copilotToken() (token, source string) {
	if s.deps != nil && s.deps.AgentMgr != nil {
		if t := s.deps.AgentMgr.CopilotToken(); t != "" {
			return t, s.deps.AgentMgr.CopilotTokenSource()
		}
	}
	if t := os.Getenv("COPILOT_GITHUB_TOKEN"); t != "" {
		return t, crux.CopilotTokenSourceEnv
	}
	return "", ""
}

// copilotLoginCache memoises the GitHub login behind the most recent Copilot
// token the rejection path had to name. One entry is enough: the hive holds
// one Copilot token at a time, and a token change is exactly when the login
// has to be looked up again.
type copilotLoginCache struct {
	mu    sync.Mutex
	token string
	login string
}

// lookupCopilotTokenLogin resolves a token to its GitHub login via GET /user.
// A package-level seam so tests never reach api.github.com.
var lookupCopilotTokenLogin = crux.GitHubTokenLogin

// copilotTokenLogin returns the GitHub login that owns token, or "" when it
// cannot be resolved (GitHub unreachable, token revoked). Only the rejection
// path calls this. A resolved login is remembered per token; a miss is not,
// so a transient /user failure is retried on the next probe (30 s later) and
// the notice gains the account name as soon as GitHub answers.
func (s *Server) copilotTokenLogin(token string) string {
	if token == "" {
		return ""
	}
	c := &s.copilotLogin
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token && c.login != "" {
		return c.login
	}
	login := lookupCopilotTokenLogin(token)
	c.token, c.login = token, login
	return login
}

// copilotAPIHost resolves the per-account Copilot API host from
// copilot_internal/user (enterprise plans use api.enterprise.githubcopilot.com,
// not the public host). Falls back to the public host on any failure.
func (s *Server) copilotAPIHost(token string) string {
	client := &http.Client{Timeout: cliModelQueryTimeout}
	req, err := http.NewRequest(http.MethodGet, copilotUserEndpointURL, nil)
	if err != nil {
		return copilotDefaultAPIHost
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Editor-Version", copilotEditorVersion)
	resp, err := client.Do(req)
	if err != nil {
		return copilotDefaultAPIHost
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return copilotDefaultAPIHost
	}
	host, ok := parseCopilotAPIHost(resp.Body)
	if !ok || host == "" {
		return copilotDefaultAPIHost
	}
	return strings.TrimRight(host, "/")
}

// parseCopilotAPIHost extracts endpoints.api from a copilot_internal/user body.
func parseCopilotAPIHost(r io.Reader) (string, bool) {
	var body struct {
		Endpoints struct {
			API string `json:"api"`
		} `json:"endpoints"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return "", false
	}
	if body.Endpoints.API == "" {
		return "", false
	}
	return body.Endpoints.API, true
}

// fetchCopilotModels performs the GET <host>/models call and returns the
// chat-capable model ids.
func fetchCopilotModels(modelsURL, token, integrationID string) ([]string, error) {
	client := &http.Client{Timeout: cliModelQueryTimeout}
	req, err := http.NewRequest(http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Copilot-Integration-Id", integrationID)
	req.Header.Set("Editor-Version", copilotEditorVersion)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		// Include a bounded snippet of the body. The status alone cannot tell
		// "this account has no Copilot seat" from "this token is wrong", but
		// the body says so outright — GitHub answers an inactive seat with
		// "unauthorized: not licensed to use Copilot" (#6500). Discarding it
		// threw away the one definitive statement hive ever receives about
		// why the fleet stopped working. The body of an error response is a
		// diagnostic string, never a credential.
		return nil, fmt.Errorf("upstream returned %d %s", resp.StatusCode, errorBodySnippet(resp.Body))
	}
	return parseCopilotModelsResponse(resp.Body)
}

// copilotErrorBodyLimit caps how much of a failed Copilot response is folded
// into the error (and thus into one log line). Enough for the upstream's
// one-line explanation, never a dump.
const copilotErrorBodyLimit = 200

// errorBodySnippet reads a bounded, single-line snippet of an error response
// body for inclusion in an error message. Returns "" when the body is empty or
// unreadable, so the caller's message degrades to the status alone rather than
// gaining a dangling separator.
func errorBodySnippet(r io.Reader) string {
	raw, err := io.ReadAll(io.LimitReader(r, copilotErrorBodyLimit))
	if err != nil {
		return ""
	}
	snippet := strings.TrimSpace(strings.ReplaceAll(string(raw), "\n", " "))
	if snippet == "" {
		return ""
	}
	return "(" + snippet + ")"
}

// parseCopilotModelsResponse decodes the Copilot /models body and returns the
// ids of chat-capable models. The response shape is:
//
//	{"data":[{"id":"gpt-4o","capabilities":{"type":"chat"},"model_picker_enabled":bool}, ...]}
//
// It filters to capabilities.type == "chat" (skipping embeddings, etc.). When
// no item carries a capabilities.type at all (older/edge responses), it falls
// back to returning every non-empty id rather than an empty list.
func parseCopilotModelsResponse(r io.Reader) ([]string, error) {
	var body struct {
		Data []struct {
			ID           string `json:"id"`
			Capabilities struct {
				Type string `json:"type"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, err
	}
	var chat, any []string
	sawType := false
	for _, m := range body.Data {
		if m.ID == "" {
			continue
		}
		any = append(any, m.ID)
		if m.Capabilities.Type != "" {
			sawType = true
			if m.Capabilities.Type == "chat" {
				chat = append(chat, m.ID)
			}
		}
	}
	if sawType {
		return chat, nil
	}
	return any, nil
}

// geminiModelsURL lists models available to a Gemini API key. It is a var (not
// a const) solely so tests can point it at an httptest.Server (matching
// claudePodCredentialsPath).
var geminiModelsURL = "https://generativelanguage.googleapis.com/v1beta/models"

// modelDiscoverySeamsMu guards the string test seams on the model-discovery
// path — geminiModelsURL, claudePodCredentialsPath and anthropicModelsEndpoint
// below — the same way runCopilotSDKHelperMu guards its seam: a background
// refresh goroutine started by an earlier test (via /api/config/backends →
// refreshCLIModelsAsync) can still be reading a seam when the next test swaps
// it, which the race detector then reports against whichever test swapped it
// last (the shuffle suite hit this as a race between
// claudeCredentialCandidatePaths and writeClaudeCredentials).
var modelDiscoverySeamsMu sync.RWMutex

// discoverGeminiModels lists content-generation models for the configured
// Gemini API key. Best-effort: no key or a failed call → fallback=true.
func (s *Server) discoverGeminiModels() cliModelResult {
	key := geminiAPIKey()
	if key == "" {
		return cliModelResult{fallback: true}
	}
	models, err := fetchGeminiModels(key)
	if err != nil || len(models) == 0 {
		if err != nil {
			s.logger.Warn("gemini model discovery failed", "err", err.Error())
			return cliModelResult{fallback: true, discoveryErr: cliModelErrText(err)}
		}
		return cliModelResult{fallback: true, discoveryErr: "probe returned no models"}
	}
	models = filterPinnedCLIModels("gemini", models)
	if len(models) == 0 {
		return cliModelResult{fallback: true, discoveryErr: "probe returned no models supported by the pinned Gemini CLI"}
	}
	return cliModelResult{models: dedupeModels(models), fallback: false}
}

// geminiAPIKey resolves the Gemini API key from the standard env vars. Secret.
func geminiAPIKey() string {
	for _, v := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENAI_API_KEY"} {
		if k := os.Getenv(v); k != "" {
			return k
		}
	}
	return ""
}

// fetchGeminiModels calls the v1beta/models list endpoint and returns the ids
// (with the "models/" prefix stripped) of models that support generateContent.
func fetchGeminiModels(apiKey string) ([]string, error) {
	client := &http.Client{Timeout: cliModelQueryTimeout}
	modelDiscoverySeamsMu.RLock()
	base := geminiModelsURL
	modelDiscoverySeamsMu.RUnlock()
	url := fmt.Sprintf("%s?pageSize=%d", base, geminiModelsPageSize)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	// Pass the key via header (not the query string) so it never lands in a
	// URL that might be logged upstream.
	req.Header.Set("x-goog-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d", resp.StatusCode)
	}
	return parseGeminiModelsResponse(resp.Body)
}

// parseGeminiModelsResponse decodes the Gemini models list, keeping only
// models that support generateContent and stripping the "models/" name prefix.
func parseGeminiModelsResponse(r io.Reader) ([]string, error) {
	var body struct {
		Models []struct {
			Name                       string   `json:"name"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range body.Models {
		if m.Name == "" {
			continue
		}
		if !contains(m.SupportedGenerationMethods, geminiGenerateMethod) {
			continue
		}
		out = append(out, strings.TrimPrefix(m.Name, "models/"))
	}
	return out, nil
}

// claudePodCredentialsPath is a var (not a const) solely so tests can point it
// at a temp file (mirroring sharedClaudeCredentialPath in pkg/agent). The
// production value — the hosted-pod home — is never mutated at runtime.
var claudePodCredentialsPath = claude.CredentialsPath

// anthropicModelsEndpoint redirects the models call away from the real
// Anthropic endpoint. TEST SEAM ONLY: it is never changed in production, where
// every probe goes to anthropicModelsURL. It exists so discoverClaudeModels'
// response handling (success, 401, malformed JSON) can be exercised against an
// httptest server without a live API round trip.
var anthropicModelsEndpoint = anthropicModelsURL

// discoverClaudeModels lists the models available to the local Claude
// credential by calling the Anthropic /v1/models endpoint. Credential
// precedence: ANTHROPIC_API_KEY (x-api-key header), else the Claude Code
// subscription OAuth access token from the CLI's credentials file
// (Authorization: Bearer — accepted by the endpoint, verified live).
// Best-effort: no credential, an expired token, or any HTTP/parse failure
// returns fallback=true with an empty list so the caller substitutes the
// static list. The stored token is NEVER refreshed here (see file header).
func (s *Server) discoverClaudeModels() cliModelResult {
	candidates := s.agentClaudeCredentialPaths()
	header, value, ok := claudeAPICredential(candidates)
	if !ok {
		// No API key and no fresh OAuth token. Skip the HTTP call entirely —
		// on copilot-only spokes the credentials file can sit expired for
		// weeks, and refreshing it is forbidden (it would rotate the token
		// out from under the claude CLI's own login).
		//
		// #4699: this return used to be SILENT while the credential-found-
		// but-call-failed path below logged, so from outside the process the
		// two causes of an all-"unverified" dropdown were indistinguishable —
		// and the silent one is the likelier. Naming the paths that were
		// actually stat'ed is the whole diagnostic: it distinguishes "no
		// credential anywhere" from "looked in the wrong home". Paths only —
		// never the token.
		// Guarded: unlike the failure path below, this branch is the COMMON
		// one, so a manager-less embedding with no logger must not start
		// panicking on it.
		if s.logger != nil {
			s.logger.Info("claude model discovery: no usable credential, using the static alias list",
				"paths_tried", strings.Join(claudeCredentialCandidatePaths(candidates), ", "),
				"anthropic_api_key_set", os.Getenv("ANTHROPIC_API_KEY") != "")
		}
		return cliModelResult{fallback: true}
	}
	modelDiscoverySeamsMu.RLock()
	endpoint := anthropicModelsEndpoint
	modelDiscoverySeamsMu.RUnlock()
	models, err := fetchClaudeModels(endpoint, header, value)
	if err != nil || len(models) == 0 {
		if err != nil {
			// Do NOT log the credential or response body; just the failure.
			s.logger.Warn("claude model discovery failed", "err", err.Error())
			return cliModelResult{fallback: true, discoveryErr: cliModelErrText(err)}
		}
		return cliModelResult{fallback: true, discoveryErr: "probe returned no models"}
	}
	models = filterPinnedCLIModels("claude", models)
	if len(models) == 0 {
		return cliModelResult{fallback: true, discoveryErr: "probe returned no models supported by the pinned Claude Code CLI"}
	}
	return cliModelResult{models: dedupeModels(models), fallback: false}
}

// claudeAPICredential resolves the credential for the Anthropic models call as
// an (header name, header value) pair. ANTHROPIC_API_KEY wins when set; else
// the freshest non-expired OAuth access token from the Claude CLI credentials
// file is used as a bearer. ok=false means no usable credential. Secret —
// never log the value.
// agentPaths are per-UID agent credential locations resolved by the agent
// manager; nil is valid and reduces this to the pre-#4699 shared-path probe.
func claudeAPICredential(agentPaths []string) (header, value string, ok bool) {
	if k := os.Getenv("ANTHROPIC_API_KEY"); k != "" {
		return "x-api-key", k, true
	}
	for _, path := range claudeCredentialCandidatePaths(agentPaths) {
		if tok := readFreshClaudeToken(path); tok != "" {
			return "Authorization", "Bearer " + tok, true
		}
	}
	return "", "", false
}

// agentClaudeCredentialPaths asks the agent manager where the fleet's claude
// credentials actually live, so model discovery resolves them exactly the way
// the auth probe does (#4699). Returns nil when there is no manager — tests and
// any manager-less embedding then keep the previous shared-path-only behavior.
func (s *Server) agentClaudeCredentialPaths() []string {
	if s == nil || s.deps == nil || s.deps.AgentMgr == nil {
		return nil
	}
	return s.deps.AgentMgr.ClaudeCredentialCandidatePaths()
}

// claudeCredentialCandidatePaths returns the credentials-file locations to try.
//
// agentPaths come first (#4699). They are the PER-UID homes the agents' own
// CLIs write to, and on a per-UID fleet they are the only place a token exists:
// this probe previously stat'ed just the two shared locations below, so it
// reported "no credential" — an all-"unverified" model dropdown — on hives
// where pkg/agent's probe simultaneously reported the agent logged in, because
// only that one had been taught about per-UID homes.
//
// Then the hosted-pod shared home (the same /data/home the agent manager uses),
// then $HOME/.claude/.credentials.json for non-hosted spokes. Note that $HOME
// here is the DASHBOARD process's home, which is why it cannot stand in for an
// agent's.
//
// Computed per call — never cached — because the claude CLI rewrites the file
// whenever it runs and the probe must see the freshest token.
func claudeCredentialCandidatePaths(agentPaths []string) []string {
	paths := make([]string, 0, len(agentPaths)+2)
	for _, p := range agentPaths {
		if p != "" && !containsString(paths, p) {
			paths = append(paths, p)
		}
	}
	modelDiscoverySeamsMu.RLock()
	pod := claudePodCredentialsPath
	modelDiscoverySeamsMu.RUnlock()
	if !containsString(paths, pod) {
		paths = append(paths, pod)
	}
	if home := os.Getenv("HOME"); home != "" {
		if p := filepath.Join(home, ".claude", ".credentials.json"); !containsString(paths, p) {
			paths = append(paths, p)
		}
	}
	return paths
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// readFreshClaudeToken reads and parses one credentials file and returns its
// OAuth access token ONLY if it is not expired (with claudeTokenExpirySkew of
// margin). Absent file, malformed JSON, missing token, or an expired/expiring
// token all return "" — the caller then falls back rather than firing a
// doomed HTTP call. This deliberately does not reuse claude.ReadAccessToken,
// which applies no skew margin.
func readFreshClaudeToken(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var creds claude.Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return ""
	}
	o := creds.ClaudeAIOAuth
	if o == nil || o.AccessToken == "" {
		return ""
	}
	// expiresAt is a millisecond epoch; treat anything inside the skew window
	// as already expired.
	if o.ExpiresAt > 0 && time.UnixMilli(o.ExpiresAt).Before(time.Now().Add(claudeTokenExpirySkew)) {
		return ""
	}
	return o.AccessToken
}

// fetchClaudeModels performs the GET <endpoint>?limit=N call and returns the
// model ids. authHeader/authValue carry either the API key (x-api-key) or the
// OAuth bearer (Authorization) — see claudeAPICredential.
func fetchClaudeModels(modelsURL, authHeader, authValue string) ([]string, error) {
	client := &http.Client{Timeout: cliModelQueryTimeout}
	url := fmt.Sprintf("%s?limit=%d", modelsURL, anthropicModelsPageLimit)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set(authHeader, authValue)
	req.Header.Set("anthropic-version", anthropicAPIVersion)
	if authHeader == "Authorization" {
		// OAuth (subscription-token) calls also send the oauth beta flag —
		// currently optional for /v1/models, sent for forward compatibility.
		req.Header.Set("anthropic-beta", anthropicOAuthBeta)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d", resp.StatusCode)
	}
	return parseClaudeModelsResponse(resp.Body)
}

// parseClaudeModelsResponse decodes the Anthropic /v1/models body and returns
// the model ids. The response shape is:
//
//	{"data":[{"id":"claude-opus-5","type":"model",...}, ...]}
func parseClaudeModelsResponse(r io.Reader) ([]string, error) {
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range body.Data {
		if m.ID == "" {
			continue
		}
		out = append(out, m.ID)
	}
	return out, nil
}

// errGooseBinaryMissing means goose is not on PATH — today's NORMAL on hosted
// spokes (verified: goose is not installed in the hive pods), so it is an
// expected fallback signal, not a logged failure.
var errGooseBinaryMissing = errors.New("goose binary not on PATH")

// errGooseModelsAbsent means session/new answered WITHOUT a models key: goose
// is unconfigured (no provider) or predates 1.37. This is goose's clean
// "nothing to discover" signal, so it too falls back silently.
var errGooseModelsAbsent = errors.New("goose session/new returned no models (unconfigured or pre-1.37 goose)")

// gooseACPModels is the parsed result.models of an ACP session/new response.
type gooseACPModels struct {
	// CurrentModelID is goose's active model (goose also lists it first in
	// AvailableModels).
	CurrentModelID string
	// AvailableModels are the modelId values of result.models.availableModels.
	AvailableModels []string
}

// runGooseACPProbe is the probe seam (mirroring runCopilotSDKHelper) so unit
// tests can substitute canned inventories without a goose binary.
var runGooseACPProbe = execGooseACPProbe

// runGooseACPProbeMu guards the seam the same way runCopilotSDKHelperMu does:
// a background refresh goroutine started by an earlier test (via
// /api/config/backends → refreshCLIModelsAsync) can still be probing when
// the next test swaps the runner, which the race detector reports (#13047).
var runGooseACPProbeMu sync.RWMutex

// discoverGooseModels lists the models goose's CONFIGURED provider serves, by
// driving `goose acp` (goose >= 1.37): initialize + session/new returns
// result.models {currentModelId, availableModels}, backed by goose's
// provider-inventory subsystem, which live-fetches the provider's own models
// endpoint (verified end-to-end against a live Ollama: the exact /api/tags
// inventory, ~0.4s round trip including process spawn).
//
// Design invariants:
//
//   - hive NEVER reads goose's provider credentials — goose resolves them
//     itself (keyring / secrets.yaml / env). That is the whole advantage of
//     this probe over probing providers directly, and it must stay that way.
//   - GOOSE_PROVIDER / GOOSE_MODEL env (inherited by the spawned goose)
//     override the config's active provider/model; a GOOSE_MODEL pin is also
//     surfaced first in the served list.
//   - For providers goose cannot (or is not configured to) refresh — e.g.
//     ollama without OLLAMA_HOST — availableModels is goose's curated catalog
//     rather than live inventory, with no distinguishing flag. Acceptable:
//     still fresher than hive's static map. On a slow remote provider the
//     FIRST call may serve catalog data with the refreshed inventory arriving
//     on the next call; the stabilize() retention absorbs that churn.
//   - Missing binary, absent models key, error, or timeout → empty result →
//     the caller serves the curated per-provider static fallback below.
func (s *Server) discoverGooseModels() cliModelResult {
	ctx, cancel := context.WithTimeout(context.Background(), gooseACPProbeTimeout)
	defer cancel()
	runGooseACPProbeMu.RLock()
	probe := runGooseACPProbe
	runGooseACPProbeMu.RUnlock()
	inv, err := probe(ctx)
	if err == nil && inv != nil && len(inv.AvailableModels) > 0 {
		// Pinned model first: an explicit GOOSE_MODEL env pin wins, else
		// goose's own current model (which goose already orders first).
		pinned := strings.TrimSpace(os.Getenv("GOOSE_MODEL"))
		if pinned == "" {
			pinned = inv.CurrentModelID
		}
		models := inv.AvailableModels
		if pinned != "" {
			models = append([]string{pinned}, models...)
		}
		return cliModelResult{models: dedupeModels(models), fallback: false}
	}
	if err != nil && !errors.Is(err, errGooseBinaryMissing) && !errors.Is(err, errGooseModelsAbsent) {
		// Only our own error text — never session payloads, never secrets.
		s.logger.Info("goose ACP model discovery unavailable, serving static fallback", "err", err.Error())
	}
	return gooseStaticProviderResult()
}

// gooseStaticProviderResult maps the configured provider (GOOSE_PROVIDER env)
// to the curated static list, honoring a GOOSE_MODEL pin first, or ["default"]
// when unconfigured. Always fallback=true: this is a curated list, not a live
// enumeration of the provider's catalog.
func gooseStaticProviderResult() cliModelResult {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("GOOSE_PROVIDER")))
	var models []string
	if list, ok := gooseProviderStaticModels[provider]; ok {
		models = append(models, list...)
	}
	// If a specific model is pinned via GOOSE_MODEL, surface it first.
	if m := strings.TrimSpace(os.Getenv("GOOSE_MODEL")); m != "" {
		models = append([]string{m}, models...)
	}
	if len(models) == 0 {
		models = []string{"default"}
	}
	return cliModelResult{models: dedupeModels(models), fallback: true}
}

// execGooseACPProbe spawns `goose acp` and runs the fixed ACP exchange. The
// probe runs under the shared agent HOME (gooseACPAgentHome) when it exists so
// goose sees the agents' provider config; otherwise the server's own HOME is
// left in place (dev machines). The spawned process is always reaped.
func execGooseACPProbe(ctx context.Context) (*gooseACPModels, error) {
	bin, err := exec.LookPath(gooseACPBinary)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", errGooseBinaryMissing, err.Error())
	}
	cmd := exec.CommandContext(ctx, bin, gooseACPSubcommand)
	// os/exec documents that for duplicate keys the LAST value wins, so
	// appending overrides the inherited HOME. GOOSE_PROVIDER / GOOSE_MODEL
	// pass through via the inherited environment.
	env := os.Environ()
	cwd := os.TempDir()
	if st, statErr := os.Stat(gooseACPAgentHome); statErr == nil && st.IsDir() {
		env = append(env, "HOME="+gooseACPAgentHome)
		cwd = gooseACPAgentHome
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("goose acp stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("goose acp stdout: %w", err)
	}
	// goose logs startup chatter on stderr; it is discarded, never parsed and
	// never logged (it could echo config details).
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("goose acp start: %w", err)
	}
	inv, exchErr := gooseACPExchange(ctx, stdin, stdout, cwd)
	// Closing stdin is the ACP server's shutdown signal (after it drains the
	// best-effort session/close). Give it a short grace to exit on its own,
	// then kill; either way Wait reaps the process. A nonzero exit after a
	// successful exchange is irrelevant.
	_ = stdin.Close()
	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(gooseACPShutdownGrace):
		_ = cmd.Process.Kill()
		<-waitDone
	}
	return inv, exchErr
}

// gooseACPRequest writes one newline-delimited JSON-RPC 2.0 request.
func gooseACPRequest(w io.Writer, id int, method string, params any) error {
	msg, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return fmt.Errorf("marshal %s: %w", method, err)
	}
	if _, err := w.Write(append(msg, '\n')); err != nil {
		return fmt.Errorf("write %s: %w", method, err)
	}
	return nil
}

// gooseACPAwait reads newline-delimited JSON-RPC messages until the response
// carrying the given id arrives, skipping notifications and agent-initiated
// requests (anything carrying a method). Honors ctx.
func gooseACPAwait(ctx context.Context, lines <-chan []byte, id int) (json.RawMessage, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("awaiting goose acp response %d: %w", id, ctx.Err())
		case line, ok := <-lines:
			if !ok {
				return nil, fmt.Errorf("goose acp stream ended awaiting response %d", id)
			}
			var msg struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(line, &msg); err != nil {
				continue // non-JSON chatter — skip, like notifications
			}
			if msg.Method != "" || msg.ID == nil || *msg.ID != id {
				continue
			}
			if msg.Error != nil {
				return nil, fmt.Errorf("goose acp error %d on request %d: %s", msg.Error.Code, id, msg.Error.Message)
			}
			return msg.Result, nil
		}
	}
}

// gooseACPExchange speaks the fixed probe sequence over an already-connected
// stdio pair (factored off the process plumbing so tests can feed canned
// responses through pipes):
//
//	initialize (protocolVersion 1) → session/new (cwd, no MCP servers) →
//	parse result.models → best-effort session/close.
//
// session/close matters: every session/new persists a session (plus inventory
// rows) into goose's sessions.db under the probe HOME, and closing the session
// (the capability is advertised by goose 1.37) keeps repeated probes from
// accumulating rows. Close failures are ignored — the inventory is already in
// hand.
func gooseACPExchange(ctx context.Context, w io.Writer, r io.Reader, cwd string) (*gooseACPModels, error) {
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), gooseACPMaxLineBytes)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			select {
			case lines <- []byte(line):
			case <-ctx.Done():
				return
			}
		}
	}()

	initParams := map[string]any{
		"protocolVersion": gooseACPProtocolVersion,
		"clientCapabilities": map[string]any{
			// The probe serves no filesystem to the agent.
			"fs": map[string]bool{"readTextFile": false, "writeTextFile": false},
		},
		"clientInfo": map[string]string{"name": gooseACPClientName, "version": gooseACPClientVersion},
	}
	if err := gooseACPRequest(w, gooseACPInitializeID, "initialize", initParams); err != nil {
		return nil, err
	}
	if _, err := gooseACPAwait(ctx, lines, gooseACPInitializeID); err != nil {
		return nil, err
	}

	newParams := map[string]any{"cwd": cwd, "mcpServers": []any{}}
	if err := gooseACPRequest(w, gooseACPSessionNewID, "session/new", newParams); err != nil {
		return nil, err
	}
	result, err := gooseACPAwait(ctx, lines, gooseACPSessionNewID)
	if err != nil {
		return nil, err
	}

	var res struct {
		SessionID string `json:"sessionId"`
		Models    *struct {
			CurrentModelID  string `json:"currentModelId"`
			AvailableModels []struct {
				ModelID string `json:"modelId"`
			} `json:"availableModels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(result, &res); err != nil {
		return nil, fmt.Errorf("parse session/new result: %w", err)
	}

	// Best-effort session/close BEFORE returning, whether or not models were
	// present — session/new persisted a session either way. Fire and forget:
	// no await, and a write failure is ignored.
	if res.SessionID != "" {
		_ = gooseACPRequest(w, gooseACPSessionCloseID, "session/close", map[string]any{"sessionId": res.SessionID})
	}

	if res.Models == nil {
		return nil, errGooseModelsAbsent
	}
	inv := &gooseACPModels{CurrentModelID: res.Models.CurrentModelID}
	for _, m := range res.Models.AvailableModels {
		if m.ModelID == "" {
			continue
		}
		inv.AvailableModels = append(inv.AvailableModels, m.ModelID)
	}
	if len(inv.AvailableModels) == 0 {
		return nil, errGooseModelsAbsent
	}
	return inv, nil
}

// dedupeModels removes duplicate ids while preserving first-seen order.
func dedupeModels(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, m := range in {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
