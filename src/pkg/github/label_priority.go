package github

import (
	"sort"
	"strings"
	"sync"

	"github.com/hivecommons/hive/pkg/config"
)

// The normalised priority scale every work source resolves to
// (hivecommons/hive#22215): Jira priority names, GitHub Projects priority
// fields and now GitHub labels all map onto these five values, which in
// turn map onto bead priorities 0-4 (0 highest). The string values match
// the worksource.Issue.Priority convention so one scale serves every
// tracker.
const (
	PriorityUrgent = "urgent"
	PriorityHigh   = "high"
	PriorityMedium = "medium"
	PriorityLow    = "low"
	PriorityNone   = "none"
)

// DefaultLabelPriority is the default governor.labels.priority mapping
// (hivecommons/hive#22215). It reproduces the legacy behaviour exactly:
// tier-0 membership is the default HIVE_ACTIONABLE_PRIORITY_LABELS list,
// the ranking inside tier 0 is the default priority_order
// (priority/critical-urgent, then priority/important-soon) and every other
// tier-0 label stays unranked (none), ordered oldest first.
var DefaultLabelPriority = defaultLabelPriority()

func defaultLabelPriority() []config.LabelPriorityConfig {
	scale := legacyOrderScaleSet(DefaultActionablePriorityOrder)
	entries := make([]config.LabelPriorityConfig, 0, len(defaultActionablePriorityLabels))
	for _, label := range defaultActionablePriorityLabels {
		priority, ranked := scale[strings.ToLower(label)]
		if !ranked {
			priority = PriorityNone
		}
		entries = append(entries, config.LabelPriorityConfig{Label: label, Priority: priority})
	}
	return entries
}

// legacyOrderScaleSet maps a priority_order list onto the normalised
// scale, keyed by lower-cased label: the first entry is urgent, then high,
// medium, low; a longer list clamps further entries to low so relative
// order is preserved without inventing new scale values.
func legacyOrderScaleSet(order []string) map[string]string {
	scale := make(map[string]string, len(order))
	for i, label := range order {
		scale[strings.ToLower(strings.TrimSpace(label))] = legacyOrderScale(i)
	}
	return scale
}

func legacyOrderScale(i int) string {
	switch {
	case i <= 0:
		return PriorityUrgent
	case i == 1:
		return PriorityHigh
	case i == 2:
		return PriorityMedium
	default:
		return PriorityLow
	}
}

var labelPriority = struct {
	sync.RWMutex
	entries []config.LabelPriorityConfig
	set     bool
}{}

// SetLabelPriorityMapping installs governor.labels.priority
// (hivecommons/hive#22215). nil restores the legacy behaviour: the mapping
// is seeded from HIVE_ACTIONABLE_PRIORITY_LABELS (tier-0 membership) and
// governor.labels.priority_order (ranking inside tier 0), so nothing
// changes for deployments that have not configured the new key. An
// explicit empty list turns the ranking off while tier-0 membership keeps
// its legacy source, exactly as priority_order: [] does today. Blank
// labels are dropped and priority values are normalised.
func SetLabelPriorityMapping(entries []config.LabelPriorityConfig) {
	labelPriority.Lock()
	defer labelPriority.Unlock()
	if entries == nil {
		labelPriority.entries = nil
		labelPriority.set = false
		return
	}
	cleaned := make([]config.LabelPriorityConfig, 0, len(entries))
	for _, entry := range entries {
		label := strings.TrimSpace(entry.Label)
		if label == "" {
			continue
		}
		cleaned = append(cleaned, config.LabelPriorityConfig{Label: label, Priority: NormalizePriority(entry.Priority)})
	}
	labelPriority.entries = cleaned
	labelPriority.set = true
}

// LabelPriorityMapping returns the effective label-to-priority mapping:
// the installed governor.labels.priority when set, otherwise the mapping
// seeded from the legacy surfaces (HIVE_ACTIONABLE_PRIORITY_LABELS for
// membership, governor.labels.priority_order for ranking).
func LabelPriorityMapping() []config.LabelPriorityConfig {
	labelPriority.RLock()
	set, entries := labelPriority.set, labelPriority.entries
	labelPriority.RUnlock()
	if set {
		return append([]config.LabelPriorityConfig(nil), entries...)
	}
	return seededLabelPriority()
}

// seededLabelPriority derives the mapping from the legacy surfaces when
// governor.labels.priority is absent: membership from
// HIVE_ACTIONABLE_PRIORITY_LABELS, ranking from priority_order. Labels in
// the order list get their positional scale; the remaining membership
// labels are unranked (none).
func seededLabelPriority() []config.LabelPriorityConfig {
	scale := legacyOrderScaleSet(ActionablePriorityOrder())
	members := ActionablePriorityLabels()
	entries := make([]config.LabelPriorityConfig, 0, len(members))
	for _, label := range members {
		priority, ranked := scale[strings.ToLower(strings.TrimSpace(label))]
		if !ranked {
			priority = PriorityNone
		}
		entries = append(entries, config.LabelPriorityConfig{Label: label, Priority: priority})
	}
	return entries
}

// NormalizePriority maps a free-form priority value onto the normalised
// scale, accepting the same aliases as the Jira and Projects adapters.
// Anything unrecognised is "none".
func NormalizePriority(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "urgent", "critical", "p0":
		return PriorityUrgent
	case "high", "p1":
		return PriorityHigh
	case "medium", "p2":
		return PriorityMedium
	case "low", "p3":
		return PriorityLow
	default:
		return PriorityNone
	}
}

// labelPriorityRank maps the normalised scale onto a sortable rank,
// 0 highest; anything unrecognised ranks as none.
func labelPriorityRank(priority string) int {
	switch priority {
	case PriorityUrgent:
		return 0
	case PriorityHigh:
		return 1
	case PriorityMedium:
		return 2
	case PriorityLow:
		return 3
	default:
		return 4
	}
}

// BeadPriority maps the normalised priority scale onto the bead priority
// numbers (bd create --priority, 0 highest): urgent=0, high=1, medium=2,
// low=3, none=4.
func BeadPriority(priority string) int {
	return labelPriorityRank(priority)
}

// EffectivePriorityLabels returns the tier-0 membership labels as a slice:
// the mapped labels when governor.labels.priority is set and non-empty,
// otherwise the legacy HIVE_ACTIONABLE_PRIORITY_LABELS source. An explicitly
// empty mapping ranks nothing, so membership falls back to the legacy source
// exactly as priority_order: [] does today.
//
// It is the exported form of the set ActionableIssueRankOf reads, so a caller
// that must answer "does this item carry a priority label?" (the role-work
// lane's ordering key) cannot answer it against a different label set —
// ActionablePriorityLabels alone reads only the env override and silently
// disagrees with the rank on a hive with governor.labels.priority set.
func EffectivePriorityLabels() []string {
	labelPriority.RLock()
	set, entries := labelPriority.set, labelPriority.entries
	labelPriority.RUnlock()
	if set && len(entries) > 0 {
		labels := make([]string, 0, len(entries))
		for _, entry := range entries {
			labels = append(labels, entry.Label)
		}
		return labels
	}
	return append([]string(nil), ActionablePriorityLabels()...)
}

// IssueHasPriorityLabel reports whether labels name one of the effective
// tier-0 priority labels. It is the membership test ActionableIssueRankOf's
// tier reads (the same set, the same case-insensitive normalising match),
// exported so an offer surface that must answer "does this row carry a
// priority label?" — the role-work lane's ordering key — reuses the one rule
// instead of rebuilding it against EffectivePriorityLabels and silently
// drifting from the tier.
func IssueHasPriorityLabel(labels []string) bool {
	return issueHasAnyLabel(labels, effectivePriorityLabels())
}

// effectivePriorityLabels returns the tier-0 membership labels as a set.
func effectivePriorityLabels() map[string]struct{} {
	return makeLabelSet(EffectivePriorityLabels())
}

// effectivePriorityOrder returns the labels that rank issues inside tier
// 0, highest first: when governor.labels.priority is set, its entries with
// a priority above none, ordered by scale and then config order; otherwise
// the legacy governor.labels.priority_order.
func effectivePriorityOrder() []string {
	labelPriority.RLock()
	set, entries := labelPriority.set, labelPriority.entries
	labelPriority.RUnlock()
	if !set {
		return ActionablePriorityOrder()
	}
	ranked := make([]config.LabelPriorityConfig, 0, len(entries))
	for _, entry := range entries {
		if labelPriorityRank(entry.Priority) < labelPriorityRank(PriorityNone) {
			ranked = append(ranked, entry)
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		return labelPriorityRank(ranked[i].Priority) < labelPriorityRank(ranked[j].Priority)
	})
	order := make([]string, 0, len(ranked))
	for _, entry := range ranked {
		order = append(order, entry.Label)
	}
	return order
}

// IssueLabelPriority returns the normalised priority an issue resolves to
// from its labels via governor.labels.priority, regardless of who filed
// it: the highest priority among the mapped labels it carries, "none"
// when it only carries labels mapped to none, and "" when no label maps.
// Labels are matched case-insensitively, as everywhere else.
func IssueLabelPriority(issue Issue) string {
	entries := LabelPriorityMapping()
	have := makeLabelSet(issue.Labels)
	best := ""
	bestRank := labelPriorityRank(PriorityNone) + 1
	for _, entry := range entries {
		if _, ok := have[strings.ToLower(strings.TrimSpace(entry.Label))]; !ok {
			continue
		}
		if rank := labelPriorityRank(entry.Priority); rank < bestRank {
			best, bestRank = entry.Priority, rank
		}
	}
	if bestRank > labelPriorityRank(PriorityNone) {
		return ""
	}
	return best
}

// ActionableIssuePriority returns the normalised priority that ranks the
// issue inside tier 0, or "" when the issue is not in tier 0 or carries no
// ranked label. The kick line and the dashboard issue band show it next to
// the label that produced it, and the scanner derives the bead priority
// from it (hivecommons/hive#22215).
func ActionableIssuePriority(issue Issue) string {
	if actionableIssueRankTier(issue, effectivePriorityLabels()) != 0 {
		return ""
	}
	entries := LabelPriorityMapping()
	have := makeLabelSet(issue.Labels)
	best := ""
	bestRank := labelPriorityRank(PriorityNone)
	for _, entry := range entries {
		if _, ok := have[strings.ToLower(strings.TrimSpace(entry.Label))]; !ok {
			continue
		}
		if rank := labelPriorityRank(entry.Priority); rank < bestRank {
			best, bestRank = entry.Priority, rank
		}
	}
	return best
}
