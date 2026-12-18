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

// modelSourceLabel renders a model name with its identity provenance for the
// fleet, activity and run-history views (hivecommons/hive#23360). A router
// alias with no recorded upstream reads "alias · router alias (upstream
// unknown)"; one with a resolved_model reads "alias → resolved". A model the
// hub stored as unknown (the relay sent no recognized model_source,
// hivecommons/hive#23794) reads "model · model source unknown", so it is never
// shown as a concrete model. observed, configured and absent (a record older
// than the field) return the model unchanged. The upstream is only ever the
// stored resolved_model, never derived from the alias. The effort suffix is
// rendered separately and never merged into this label.
func modelSourceLabel(model, source, resolved string) string {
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
	return model + " · router alias (upstream unknown)"
}
