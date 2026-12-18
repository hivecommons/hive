package config

import (
	"fmt"
	"net/url"
	"strings"
)

// ContributeModelNotice is what a contributor is told about the models and the
// reasoning-effort floor this hive accepts, before they set up a relay and
// again when a relay is refused (hivecommons/hive#24110). It is derived from
// the live admission settings on every read, so changing the Model Filter
// changes the notice without a separate edit.
type ContributeModelNotice struct {
	// ModelsEnforced is true only when the model allowlist is actually
	// enforced: contribute_reject_unknown_models is on AND the allowlist is
	// non-empty. With either missing every model is admitted, and the notice
	// must not suggest otherwise.
	ModelsEnforced bool `json:"models_enforced"`
	// Models is what to show for the accepted models: the owner's display
	// names (contribute_accepted_model_names) when set, else the allowlist with
	// each regex replaced by the names it spells out. Empty unless ModelsEnforced.
	Models []string `json:"models,omitempty"`
	// ModelsArePatterns distinguishes simple patterns from display names.
	ModelsArePatterns bool `json:"models_are_patterns,omitempty"`
	// ModelGuidance says where to ask when Models may not be the whole list.
	ModelGuidance string `json:"model_guidance,omitempty"`
	// MinReasoningEffort is the effort floor, enforced on its own and shown
	// whenever it is set.
	MinReasoningEffort string `json:"min_reasoning_effort,omitempty"`
	// RequestURL is where a contributor asks for another model:
	// contribute_model_request_url when set, else a new issue on the hive's
	// primary GitHub repository. Empty when neither is available; the request
	// line is then shown without a link.
	RequestURL string `json:"request_url,omitempty"`
}

// Empty reports whether there is nothing to tell a contributor: every model
// is accepted and there is no effort floor.
func (n ContributeModelNotice) Empty() bool {
	return !n.ModelsEnforced && n.MinReasoningEffort == ""
}

// ContributeModelRequestLine is the plain-text request sentence shared by the
// contributor page and the relay's rejection message.
const ContributeModelRequestLine = "Want to use a different model? Put in a request with a maintainer."

const (
	// contributeModelsHidden is the guidance when an allowlist entry cannot be
	// listed at all.
	contributeModelsHidden = "This hive accepts only certain models. Ask a maintainer which ones."
	// contributeModelsPartlyListed is the guidance when every entry is listed
	// but some also accept other versions.
	contributeModelsPartlyListed = "This hive accepts only certain models. Ask a maintainer if yours is not listed."
)

// NormalizeContributeAcceptedModelNames trims each display name, drops empty
// entries and case-insensitive duplicates, and keeps the owner's order.
func NormalizeContributeAcceptedModelNames(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, name := range in {
		name = strings.Join(strings.Fields(name), " ")
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizeContributeModelRequestURL validates contribute_model_request_url.
// Empty is allowed and means "use the default"; anything else must be an
// absolute http or https URL.
func NormalizeContributeModelRequestURL(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil || u == nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("contribute_model_request_url must be an absolute http or https URL")
	}
	return u.String(), nil
}

// DefaultContributeModelRequestURL is a new issue on primaryRepo, given as
// GitHub owner/name. It returns "" for anything that is not owner/name.
func DefaultContributeModelRequestURL(primaryRepo string) string {
	primaryRepo = strings.TrimSpace(primaryRepo)
	parts := strings.Split(primaryRepo, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsAny(primaryRepo, " ?#:") {
		return ""
	}
	q := url.Values{}
	q.Set("title", "Contributor model request: ")
	return "https://github.com/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/issues/new?" + q.Encode()
}

// ContributeModelsEnforced reports whether the model allowlist is enforced at
// connect time: rejection is on and the allowlist is non-empty.
func (h HubConfig) ContributeModelsEnforced() bool {
	return h.ContributeRejectUnknownModels && len(h.ContributeAllowModels) > 0
}

// ContributeModelNotice builds the accepted-models notice from the live hub
// settings. primaryRepo (owner/name) supplies the default request link.
func (h HubConfig) ContributeModelNotice(primaryRepo string) ContributeModelNotice {
	n := ContributeModelNotice{MinReasoningEffort: h.ContributeMinReasoningEffort}
	if h.ContributeModelsEnforced() {
		n.ModelsEnforced = true
		if names := NormalizeContributeAcceptedModelNames(h.ContributeAcceptedModelNames); len(names) > 0 {
			n.Models = names
		} else {
			models, complete, hidden := h.contributeListedModels()
			n.Models = models
			n.ModelsArePatterns = len(models) > 0
			if hidden {
				n.ModelGuidance = contributeModelsHidden
			} else if !complete {
				n.ModelGuidance = contributeModelsPartlyListed
			}
		}
	}
	if u, err := NormalizeContributeModelRequestURL(h.ContributeModelRequestURL); err == nil && u != "" {
		n.RequestURL = u
	} else {
		n.RequestURL = DefaultContributeModelRequestURL(primaryRepo)
	}
	return n
}

// ContributeAllowlistNames is the readable form of the stored allowlist,
// enforced or not: the owner's display names when set, else the names the
// entries spell out (each /regex/ replaced by the names it lists). The
// Operations row shows it to an owner while Reject Unknown Models is off
// (hivecommons/hive#24637), so a loaded but unenforced allowlist reads as names.
func (h HubConfig) ContributeAllowlistNames() []string {
	if names := NormalizeContributeAcceptedModelNames(h.ContributeAcceptedModelNames); len(names) > 0 {
		return names
	}
	models, _, _ := h.contributeListedModels()
	return models
}

// ContributeDisplayModelPatterns returns the allowlist entries that can be
// shown to contributors as written. Provider-prefixed model IDs are not regexes.
func (h HubConfig) ContributeDisplayModelPatterns() []string {
	var patterns []string
	for _, pattern := range h.ContributeAllowModels {
		if !isContributeModelRegex(pattern) {
			patterns = append(patterns, pattern)
		}
	}
	return patterns
}

// ContributeModelNamesWarning is shown to owners when contributors can't see
// every model an enforced regex accepts because no display names are set.
func (h HubConfig) ContributeModelNamesWarning() string {
	if h.ContributeModelsEnforced() && len(NormalizeContributeAcceptedModelNames(h.ContributeAcceptedModelNames)) == 0 {
		if _, complete, _ := h.contributeListedModels(); !complete {
			return "Contributors can’t see every model your regular expressions accept. Fill in Accepted models shown to contributors to tell them."
		}
	}
	return ""
}

// Match WildcardMatch's /regex/ syntax, including surrounding whitespace.
func isContributeModelRegex(pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	return strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/")
}

// ContributeAcceptedModelNamesDrift compares the owner's display names with
// the allowlist patterns, so the Model Filter settings can warn when they have
// drifted apart: names that no pattern admits, and patterns that admit none
// of the names. Both are nil when no display names are set.
func (h HubConfig) ContributeAcceptedModelNamesDrift() (unmatchedNames, uncoveredPatterns []string) {
	names := NormalizeContributeAcceptedModelNames(h.ContributeAcceptedModelNames)
	if len(names) == 0 {
		return nil, nil
	}
	for _, name := range names {
		if !MatchesAny(contributeModelNameKey(name), h.ContributeAllowModels) && !MatchesAny(name, h.ContributeAllowModels) {
			unmatchedNames = append(unmatchedNames, name)
		}
	}
	for _, p := range h.ContributeAllowModels {
		covered := false
		for _, name := range names {
			if MatchesAny(contributeModelNameKey(name), []string{p}) || MatchesAny(name, []string{p}) {
				covered = true
				break
			}
		}
		if !covered {
			uncoveredPatterns = append(uncoveredPatterns, p)
		}
	}
	return unmatchedNames, uncoveredPatterns
}

// contributeModelNameKey turns a display name such as "Claude Opus 5" into the
// model-id shape "claude-opus-5", so a readable name can be checked against
// the allowlist patterns.
func contributeModelNameKey(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), "-"))
}
