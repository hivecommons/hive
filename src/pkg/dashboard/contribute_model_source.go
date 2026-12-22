package dashboard

import "strings"

const resolvedModelSourceProxyConfig = "proxy_config"

// Model identity provenance (hivecommons/hive#23356, hub child #23359): where
// a relay's reported model came from, and for a router alias the upstream
// model the CLI recorded as having answered. The relay sends the optional
// model_source and resolved_model fields beside model on auth_response and
// task_progress; the hub stores them on the live contributor record, the
// profile, the activity feed and each per-run record, and never infers them:
// an absent or unrecognized source is unknown, and a stored upstream is never
// derived from the alias string. The views may show the name spelled in an
// unresolved alias, marked as such (aliasDerivedModel, hivecommons/hive#25990);
// that name is display only and is never stored.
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

// resolvedModelStatusPhrase renders a lookup status in plain words for the
// fleet, activity and run-history views (hivecommons/hive#25034,
// hivecommons/hive#25789): the reason an alias has no recorded upstream.
// The statuses are the relay's vocabulary; one this hub does not know is
// named as sent, already bounded by sanitizeResolvedModelStatus. ok and
// not_litellm give no reason: there is no failure to explain.
func resolvedModelStatusPhrase(status string) string {
	s := strings.TrimSpace(status)
	switch s {
	case "", "ok", "not_litellm":
		return ""
	case "no_endpoint":
		return "the relay wasn't told where their LiteLLM proxy is"
	case "bad_endpoint":
		return "the LiteLLM proxy address is malformed"
	case "no_key":
		return "no LiteLLM key was set for the lookup"
	case "http_403":
		return "their LiteLLM proxy refused the lookup"
	case "timeout":
		return "their LiteLLM proxy didn't answer in time"
	case "bad_json", "error":
		return "the lookup to their LiteLLM proxy failed"
	case "alias_missing":
		return "their proxy doesn't list this alias"
	case resolvedModelStatusAliasAmbiguous:
		return "this alias spreads requests over several models"
	case "alias_invalid_upstream":
		return "their proxy lists no usable model for this alias"
	}
	if code := strings.TrimPrefix(s, "http_"); code != s {
		return "their LiteLLM proxy returned error " + code
	}
	return "unrecognized lookup result " + s
}

// modelDisplaySourceAlias is the provenance shown beside a model name the
// views read from a router alias's own spelling because no upstream was
// recorded (hivecommons/hive#25990). It is a display word only: it is never
// stored, never sent as model_source or resolved_model_source, and never
// satisfies anything that needs a recorded upstream.
const modelDisplaySourceAlias = "from alias"

// resolvedModelStatusAliasAmbiguous is the relay's lookup status for an alias
// its proxy spreads over several different models. No single name is honest
// for such an alias, so a display name is never read from it.
const resolvedModelStatusAliasAmbiguous = "alias_ambiguous"

// aliasRouteSeparator divides a provider or route prefix from the model name
// in a declared alias ("rits/zai-org/glm-5-3"), the same separator
// config.MatchesModel splits on for admission.
const aliasRouteSeparator = "/"

// aliasDerivedModel reads a display model name out of a declared router
// alias (hivecommons/hive#25990): the final path segment is the name and
// everything before it is the route, so "rits/zai-org/glm-5-3" gives
// ("glm-5-3", "rits/zai-org") and a bare "claude-opus-5-5" gives itself with
// no route. The segment is kept exactly as written (a ":tag" or version
// suffix included): this is what the contributor declared, not a canonical
// id. An alias with no usable final segment (empty, whitespace only, or
// ending in the separator) gives ("", ""): nothing is invented.
//
// The result is for display only. It is NOT evidence of the model that
// served a request: callers must never store it as resolved_model or count
// a run under it (see routerAliasStatsModel).
func aliasDerivedModel(alias string) (model, route string) {
	alias = strings.TrimSpace(alias)
	i := strings.LastIndex(alias, aliasRouteSeparator)
	if i < 0 {
		return alias, ""
	}
	model = strings.TrimSpace(alias[i+len(aliasRouteSeparator):])
	if model == "" {
		return "", ""
	}
	return model, strings.TrimSpace(alias[:i])
}

// aliasDerivedLabel renders an unresolved router alias as the name read from
// it plus the modelDisplaySourceAlias provenance: "glm-5-3 · from alias
// rits/zai-org/glm-5-3", or "glm-5-3 · from alias" when the alias is the
// bare name. It returns "" when no name can honestly be read: the alias has
// no usable final segment, or the proxy reported it as spread over several
// models.
func aliasDerivedLabel(alias, status string) string {
	if strings.TrimSpace(status) == resolvedModelStatusAliasAmbiguous {
		return ""
	}
	name, route := aliasDerivedModel(alias)
	if name == "" {
		return ""
	}
	if route == "" && name == strings.TrimSpace(alias) {
		return name + " · " + modelDisplaySourceAlias
	}
	return name + " · " + modelDisplaySourceAlias + " " + strings.TrimSpace(alias)
}

// modelSourceLabel renders a model name with its identity provenance for the
// fleet, activity and run-history views (hivecommons/hive#23360). A router
// alias with a resolved_model reads "alias → resolved". One with no recorded
// upstream reads as the name in the alias with where it came from, "glm-5-3
// · from alias rits/zai-org/glm-5-3" (hivecommons/hive#25990); why the
// relay's LiteLLM lookup did not resolve it (resolved_model_status,
// hivecommons/hive#25034) is a tooltip on the page, not part of this label.
// Only when no name can be read (see aliasDerivedLabel) does it read "alias
// · real model unknown", or "alias · real model unknown (<why>)".
// A model the hub stored as unknown (the relay sent no recognized
// model_source, hivecommons/hive#23794) reads "model · model source unknown",
// so it is never shown as a concrete model. observed, configured and absent (a
// record older than the field) return the model unchanged. The stored
// resolved_model is never filled from the alias: the name read here is
// display only. The effort suffix is rendered separately and never merged
// into this label.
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
	if derived := aliasDerivedLabel(model, status); derived != "" {
		return derived
	}
	if phrase := resolvedModelStatusPhrase(status); phrase != "" {
		return model + " · real model unknown (" + phrase + ")"
	}
	return model + " · real model unknown"
}
