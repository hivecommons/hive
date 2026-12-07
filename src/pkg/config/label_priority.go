package config

import (
	"fmt"
	"strings"
)

// ActionablePriorityLabelsEnv is the legacy env var that sets the tier-0
// labels (github.ActionablePriorityLabels). governor.labels.priority wins
// over it when both are set (hivecommons/hive#22231).
const ActionablePriorityLabelsEnv = "HIVE_ACTIONABLE_PRIORITY_LABELS"

// Normalised label priorities, the same scale as Jira priority names and
// GitHub Projects priority fields. Bead priority is the level: urgent=0 to
// none=4.
const (
	LabelPriorityUrgent = "urgent"
	LabelPriorityHigh   = "high"
	LabelPriorityMedium = "medium"
	LabelPriorityLow    = "low"
	LabelPriorityNone   = "none"
)

var labelPriorityLevels = map[string]int{
	LabelPriorityUrgent: 0,
	LabelPriorityHigh:   1,
	LabelPriorityMedium: 2,
	LabelPriorityLow:    3,
	LabelPriorityNone:   4,
}

// LabelPriority is one governor.labels.priority entry: an issue label and
// the normalised priority it gives the issue (hivecommons/hive#22231).
type LabelPriority struct {
	Label    string `yaml:"label"`
	Priority string `yaml:"priority"`
}

// LabelPriorityLevel returns the bead priority (0 highest, 4 none) for a
// normalised priority name, case-insensitive. ok is false for an unknown name.
func LabelPriorityLevel(priority string) (level int, ok bool) {
	level, ok = labelPriorityLevels[strings.ToLower(strings.TrimSpace(priority))]
	return level, ok
}

// isHoldLikeLabel reports whether label is a hold signal. A hold means
// hands-off, so it can never also mean "work this first".
func isHoldLikeLabel(label string) bool {
	l := strings.ToLower(label)
	return strings.Contains(l, "hold") || strings.Contains(l, "do-not-merge")
}

// ValidatePriority rejects a governor.labels.priority entry with a blank
// label, a label listed twice (case-insensitive), a hold label (any label
// containing "hold" or "do-not-merge") or a priority outside urgent, high,
// medium, low and none. Absent and empty lists are valid.
func (c LabelsConfig) ValidatePriority() error {
	seen := make(map[string]int, len(c.Priority))
	for i, entry := range c.Priority {
		label := strings.TrimSpace(entry.Label)
		if label == "" {
			return fmt.Errorf("governor.labels.priority[%d]: label must not be empty", i)
		}
		key := strings.ToLower(label)
		if first, dup := seen[key]; dup {
			return fmt.Errorf("governor.labels.priority[%d]: label %q is already listed at [%d]", i, label, first)
		}
		seen[key] = i
		if isHoldLikeLabel(label) {
			return fmt.Errorf("governor.labels.priority[%d]: %q is a hold label and cannot rank work", i, label)
		}
		if _, ok := LabelPriorityLevel(entry.Priority); !ok {
			return fmt.Errorf("governor.labels.priority[%d]: priority %q for %q must be one of urgent, high, medium, low, none", i, entry.Priority, label)
		}
	}
	return nil
}

// PriorityPrecedenceWarning returns the boot warning for a hive.yaml that
// sets governor.labels.priority together with a legacy source it replaces
// (governor.labels.priority_order, or HIVE_ACTIONABLE_PRIORITY_LABELS when
// envSet and the mapping is non-empty), or "" when there is no conflict.
func (c LabelsConfig) PriorityPrecedenceWarning(envSet bool) string {
	if c.Priority == nil {
		return ""
	}
	var legacy []string
	if c.PriorityOrder != nil {
		legacy = append(legacy, "governor.labels.priority_order")
	}
	// An empty list only turns the ordering off; tier-0 membership still
	// comes from the env var then, so it is not ignored.
	if envSet && len(c.Priority) > 0 {
		legacy = append(legacy, ActionablePriorityLabelsEnv)
	}
	if len(legacy) == 0 {
		return ""
	}
	return fmt.Sprintf("governor.labels.priority is set, so %s is ignored; move those labels into governor.labels.priority (hivecommons/hive#22231)", strings.Join(legacy, " and "))
}
