package config

import "strings"

// The contributor skip-label set itself (hub.contribute_skip_labels,
// HIVE_CONTRIBUTE_SKIP_LABELS): the default "not contributor work" patterns,
// the env var's comma-list parsing, and the normalization every reader hands
// its labels through. The HubConfig resolvers that apply the set
// (ContributeSkipLabelPatterns, MatchContributeSkipLabelFor) stay on HubConfig
// in hub_config.go; this file holds the set, split out of hub_config.go for
// the .go-file-size ratchet (hivecommons/hive#29460).

const ContributeSkipLabelsEnvVar = "HIVE_CONTRIBUTE_SKIP_LABELS"

var defaultContributeSkipLabels = []string{
	"blocked",
	contributeAlreadyDoneLabelDefault,
	"tracking",
	"epic",
	"discussion",
	"question",
	DefaultNeedsDecisionLabel,
	LegacyNeedsDecisionLabel,
	"needs-triage",
}

// DefaultContributeSkipLabels returns the default hive-wide "not contributor
// work" label patterns. Callers receive a copy so tests and UI code cannot
// mutate the process-wide defaults.
func DefaultContributeSkipLabels() []string {
	out := make([]string, len(defaultContributeSkipLabels))
	copy(out, defaultContributeSkipLabels)
	return out
}

func parseContributeSkipLabels(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if label := strings.TrimSpace(part); label != "" {
			out = append(out, label)
		}
	}
	return out
}

func normalizeContributeSkipLabels(labels []string, needsDecisionLabel string) []string {
	if len(labels) == 0 {
		labels = DefaultContributeSkipLabels()
	}
	out := make([]string, 0, len(labels)+1)
	seen := map[string]struct{}{}
	add := func(label string) {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	for _, label := range labels {
		add(label)
	}
	add(blockedWorkflowSkipLabel)
	add(needsDecisionLabel)
	return out
}

const (
	blockedWorkflowSkipLabel  = "blocked"
	defaultNeedsDecisionLabel = DefaultNeedsDecisionLabel
)
