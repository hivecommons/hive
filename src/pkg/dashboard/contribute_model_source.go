package dashboard

import "strings"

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
