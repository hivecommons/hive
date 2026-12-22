package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hivecommons/hive/crux/keystore"
)

// ValidateTrajectoryReviewer rejects reviewer request settings that cannot be
// honoured: an unknown governor.trajectory.reasoning_effort or a negative
// max_tokens.
func ValidateTrajectoryReviewer(t TrajectoryConfig) error {
	if effort := t.NormalizedReasoningEffort(); effort != "" && ReasoningEffortRank(effort) < 0 {
		return fmt.Errorf("governor.trajectory.reasoning_effort: %q is invalid (accepted: %s, or empty for endpoint default)",
			t.ReasoningEffort, strings.Join(ReasoningEffortLadder, ", "))
	}
	if t.MaxTokens < 0 {
		return fmt.Errorf("governor.trajectory.max_tokens: %d is negative (0 uses the default)", t.MaxTokens)
	}
	return nil
}

// ReplanConfig governs the Phase 3 stall-replan lane: a periodic check that
// finds approved plans whose sub-tasks have stopped progressing and re-kicks the
// architect to revise them, bounded by a per-plan replan cap. It runs off the
// governor tick on its own cadence (like the trajectory lane). On by default; it
// is a no-op when there are no approved plans, so "on" is always safe.
type ReplanConfig struct {
	// Enabled turns the stall-replan lane on. Pointer so an omitted key defaults
	// to enabled, while an explicit "false" disables it.
	Enabled *bool `yaml:"enabled"`
	// IntervalS is how often (seconds) the lane scans for stalled plans. It runs
	// off the governor tick, so the effective floor is the governor eval
	// interval. 0 → default (30m).
	IntervalS int `yaml:"interval_s"`
	// StallThresholdS is how long (seconds) a plan may go without any child
	// progressing before it is considered stalled. 0 → default (6h).
	StallThresholdS int `yaml:"stall_threshold_s"`
	// MaxReplans caps replans per plan before the lane stops and escalates to a
	// human. 0 → default (5).
	MaxReplans int `yaml:"max_replans"`
}

// IsEnabled reports whether the stall-replan lane is on. Default is ON: a nil
// Enabled (key omitted) counts as enabled, only an explicit false disables it.
func (r ReplanConfig) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ResolveReviewer returns the reviewer endpoint, API key, and model, falling
// back to the governor LiteLLM block for any field the trajectory block leaves
// empty. This is what lets the reviewer target a LiteLLM gateway, a vLLM
// server, or an llm-d front interchangeably: it only needs an
// OpenAI-compatible /v1/chat/completions URL. The key value is resolved from
// a file or env var and is never stored in hive.yaml.
//
// The key's fallback order after the trajectory block's own api_key_file /
// api_key_env is: a configured model gateway that serves the resolved
// endpoint, then the legacy LiteLLM key. A gateway that owns the endpoint
// owns its credential — the Model Gateways tab rotates the key there — while
// the legacy LiteLLM key belongs to the legacy endpoint, which may be a
// different route (hivecommons/hive#25071: a classifier whose endpoint came
// from governor.trajectory or governor.litellm kept presenting a key those
// blocks resolved even when the gateway serving that endpoint held the
// current one, so the endpoint answered 401/403 on every call and, under
// fail-open, untrusted text passed on unclassified with no way for a key
// saved in Settings → Model Gateways to reach it).
func (g *GovernorConfig) ResolveReviewer() (endpoint, apiKey, model string) {
	t := g.Trajectory
	endpoint = strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if endpoint == "" {
		endpoint = g.LiteLLM.ResolveEndpoint()
	}
	apiKey = resolveKeyFromFileThenEnv(t.APIKeyFile, t.APIKeyEnv)
	if apiKey == "" {
		apiKey = g.gatewayKeyForEndpoint(endpoint)
	}
	if apiKey == "" {
		apiKey = g.LiteLLM.ResolveAPIKey()
	}
	model = strings.TrimSpace(t.Model)
	if model == "" {
		model = g.LiteLLM.DefaultModel
	}
	return endpoint, apiKey, model
}

// gatewayKeyForEndpoint is the key of the explicitly configured model gateway
// that serves endpoint, when one does and it resolves a key. Only the
// operator-listed gateways are consulted: the implicit gateway
// ResolvedGateways synthesizes from the legacy LiteLLM block describes the
// legacy route, whose key the legacy resolver below already reads in its own
// file-then-env order. Matching is on the normalized endpoint (trailing
// slash and surrounding space ignored); a watsonx gateway is skipped because
// its IAM-minted bearer is minted at request time, not read as this raw key
// (the same exclusion IoscanClassifierGateway applies when picking a
// classifier route). Empty when endpoint is empty, no explicit gateway
// serves it, or none of the matching ones resolves a key.
func (g *GovernorConfig) gatewayKeyForEndpoint(endpoint string) string {
	endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if endpoint == "" {
		return ""
	}
	for _, gw := range g.Gateways {
		if strings.EqualFold(strings.TrimSpace(gw.Kind), GatewayKindWatsonx) {
			continue
		}
		if strings.TrimRight(strings.TrimSpace(gw.Endpoint), "/") != endpoint {
			continue
		}
		if key := gw.ResolveAPIKey(); key != "" {
			return key
		}
	}
	return ""
}

// ReviewerReady reports whether the reviewer has both an endpoint and a model
// resolved — i.e. whether enabling the lane will actually run reviews. The UI
// uses this to distinguish "on and running" from "on but not configured", so
// a safety control never silently no-ops while showing as enabled.
func (g *GovernorConfig) ReviewerReady() bool {
	endpoint, _, model := g.ResolveReviewer()
	return endpoint != "" && model != ""
}

// resolveKeyFromFileThenEnv reads a secret from a file path, then an env var
// NAME, returning "" if neither yields a value. Mirrors the LiteLLM/inference
// resolution order without pulling in defaults.
func resolveKeyFromFileThenEnv(file, env string) string {
	if k, _ := readKeyFile(file); k != "" {
		return k
	}
	if env != "" {
		if k := os.Getenv(env); k != "" {
			return k
		}
	}
	return ""
}

// readKeyFile reads a single-value key file through the keystore, so a file
// sealed at rest (hivecommons/hive#18214, for example the durable Copilot
// token at /data/copilot-user-token) yields its plaintext, never the
// envelope. A raw os.ReadFile here sent the sealed envelope as the bearer
// token, which the knowledge advisor's endpoint refused on every call.
// problem is a log-safe description when the file is configured and present
// but unusable; it never carries file content. A missing file or an empty
// path is no problem: resolution falls through to the env var.
func readKeyFile(file string) (key, problem string) {
	if file == "" {
		return "", ""
	}
	k, err := keystore.ReadString(context.Background(), file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", ""
	case err != nil:
		return "", fmt.Sprintf("key file %s cannot be read: %v", file, err)
	case keystore.IsEnvelopeString(k):
		// ReadString opens envelopes; one that survived is not usable.
		return "", fmt.Sprintf("key file %s still holds a sealed keystore envelope", file)
	}
	return k, ""
}
