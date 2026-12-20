package dashboard

import "strings"

const resolvedModelSourceProxyConfig = "proxy_config"

// Model identity provenance (hivecommons/hive#23356, hub child #23359): where
// a relay's reported model came from, and for a router alias the upstream
// model the CLI recorded as having answered. The relay sends the optional
// model_source and resolved_model fields beside model on auth_response and
// task_progress; the hub stores them on the live contributor record, the
// profile, the activity feed and each per-run record, and never infers them:
// an absent or unrecognized source is unknown, and an upstream is never
// derived from the alias string.
const (
	// modelSourceObserved: the CLI's own records of the model it runs.
	modelSourceObserved = "observed"
	// modelSourceConfigured: AGENT_MODEL or a config file only.
	modelSourceConfigured = "configured"
	// modelSourceRouterAlias: the selection resolves through a user-defined
	// provider or an inference route, so the model names an alias.
	modelSourceRouterAlias = "router_alias"
	// modelSourceUnknown: the relay could not determine it, or predates the
	// field. Also the stored value for anything unrecognized.
	modelSourceUnknown = "unknown"
)

// normalizeModelSource maps a relay-reported provenance onto the closed
// vocabulary above. Anything absent or unrecognized is unknown.
func normalizeModelSource(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case modelSourceObserved:
		return modelSourceObserved
	case modelSourceConfigured:
		return modelSourceConfigured
	case modelSourceRouterAlias:
		return modelSourceRouterAlias
	}
	return modelSourceUnknown
}

// sanitizeModelSource normalizes AND bounds a relay-reported provenance the
// way every other capability field is bounded.
func sanitizeModelSource(v string) string {
	return sanitizeCapabilityField(normalizeModelSource(v))
}

// sanitizeResolvedModel bounds a relay-reported upstream model and keeps it
// only when the (already sanitized) source is router_alias; for any other
// source it is dropped, so a direct-provider model never carries one.
func sanitizeResolvedModel(source, resolved string) string {
	if source != modelSourceRouterAlias {
		return ""
	}
	return sanitizeCapabilityField(resolved)
}

// A resolution source has meaning only alongside a resolved upstream model.
func sanitizeResolvedModelSource(resolved, source string) string {
	if resolved != "" && source == resolvedModelSourceProxyConfig {
		return resolvedModelSourceProxyConfig
	}
	return ""
}

// sanitizeResolvedModelStatus bounds a relay-reported lookup status and keeps
// it only for a router_alias (hivecommons/hive#25034): why the relay's
// LiteLLM /model/info lookup did or did not resolve the alias (no_key,
// http_401, timeout, alias_ambiguous, ok, …). The hub stores it as sent —
// a newer relay may report a status this hub has never heard of — bounded
// the way every other capability field is. Display only.
func sanitizeResolvedModelStatus(source, status string) string {
	if source != modelSourceRouterAlias {
		return ""
	}
	return sanitizeCapabilityField(status)
}

// resolvedModelStatusPhrase renders a lookup status for the fleet, activity
// and run-history views (hivecommons/hive#25034), inside the "router alias
// (upstream unknown: …)" marker. The statuses are the relay's vocabulary;
// one this hub does not know renders as sent, already bounded by
// sanitizeResolvedModelStatus.
func resolvedModelStatusPhrase(status string) string {
	s := strings.TrimSpace(status)
	switch s {
	case "":
		return ""
	case "not_litellm":
		return "the backend is not litellm"
	case "no_endpoint":
		return "HIVE_LITELLM_ENDPOINT is not set"
	case "bad_endpoint":
		return "HIVE_LITELLM_ENDPOINT is not a plain http(s) URL"
	case "no_key":
		return "no HIVE_LITELLM_API_KEY is set and the proxy answered 401"
	case "timeout":
		return "the model info lookup timed out"
	case "bad_json":
		return "the model info answer was not usable JSON"
	case "error":
		return "the model info request failed"
	case "alias_missing":
		return "the alias has no deployment in /model/info"
	case "alias_ambiguous":
		return "the alias maps to more than one upstream"
	case "alias_invalid_upstream":
		return "the alias's upstream is missing or invalid"
	case "ok":
		return "resolved"
	}
	if code := strings.TrimPrefix(s, "http_"); code != s {
		return "proxy answered " + code + " to /model/info"
	}
	return "lookup status " + s
}

// modelSourceLabel renders a model name with its identity provenance for the
// fleet, activity and run-history views (hivecommons/hive#23360). A router
// alias with no recorded upstream reads "alias · router alias (upstream
// unknown)", or "alias · router alias (upstream unknown: <why>)" when the
// relay reported why its LiteLLM lookup did not resolve (resolved_model_status,
// hivecommons/hive#25034); one with a resolved_model reads "alias → resolved".
// A model the hub stored as unknown (the relay sent no recognized
// model_source, hivecommons/hive#23794) reads "model · model source unknown",
// so it is never shown as a concrete model. observed, configured and absent (a
// record older than the field) return the model unchanged. The upstream is
// only ever the stored resolved_model, never derived from the alias. The
// effort suffix is rendered separately and never merged into this label.
func modelSourceLabel(model, source, resolved, status string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return model
	}
	if strings.TrimSpace(source) != "" && normalizeModelSource(source) == modelSourceUnknown {
		return model + " · model source unknown"
	}
	if normalizeModelSource(source) != modelSourceRouterAlias {
		return model
	}
	if resolved = strings.TrimSpace(resolved); resolved != "" {
		return model + " → " + resolved
	}
	if phrase := resolvedModelStatusPhrase(status); phrase != "" {
		return model + " · router alias (upstream unknown: " + phrase + ")"
	}
	return model + " · router alias (upstream unknown)"
}
