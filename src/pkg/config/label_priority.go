package config

import (
	"fmt"
	"os"
	"strings"
)

// ValidatePriority checks governor.labels.priority (hivecommons/hive#22215):
// every entry needs a non-empty label, labels must be unique, the priority
// must be one of the normalised scale names (urgent/high/medium/low/none),
// and `hold` is never a priority label: a person's `hold` means hands-off
// (hivecommons/hive#18468), not a ranking.
func (c LabelsConfig) ValidatePriority() error {
	seen := map[string]struct{}{}
	for i, entry := range c.Priority {
		label := strings.TrimSpace(entry.Label)
		if label == "" {
			return fmt.Errorf("governor.labels.priority[%d].label must not be empty", i)
		}
		if strings.EqualFold(label, "hold") {
			return fmt.Errorf("governor.labels.priority[%d].label must not be %q: a hold is hands-off, never a priority (#18468)", i, label)
		}
		if _, dup := seen[strings.ToLower(label)]; dup {
			return fmt.Errorf("governor.labels.priority lists %q more than once", label)
		}
		seen[strings.ToLower(label)] = struct{}{}
		switch strings.ToLower(strings.TrimSpace(entry.Priority)) {
		case "urgent", "high", "medium", "low", "none":
		default:
			return fmt.Errorf("governor.labels.priority[%d].priority %q must be one of urgent, high, medium, low, none", i, entry.Priority)
		}
	}
	return nil
}

// NormalizedLabelPriorities returns governor.labels.priority with trimmed
// labels and lower-cased priority values, ready for the github package.
func (c LabelsConfig) NormalizedLabelPriorities() []LabelPriorityConfig {
	if c.Priority == nil {
		return nil
	}
	out := make([]LabelPriorityConfig, 0, len(c.Priority))
	for _, entry := range c.Priority {
		out = append(out, LabelPriorityConfig{
			Label:    strings.TrimSpace(entry.Label),
			Priority: strings.ToLower(strings.TrimSpace(entry.Priority)),
		})
	}
	return out
}

// PriorityWarnings reports conflicts between governor.labels.priority and
// the legacy surfaces it replaces (hivecommons/hive#22215): when the new
// mapping is set, governor.labels.priority_order is ignored, and a
// non-empty mapping also replaces the HIVE_ACTIONABLE_PRIORITY_LABELS
// membership. The operator should see that at boot instead of wondering
// which one won.
func (c LabelsConfig) PriorityWarnings() []string {
	if c.Priority == nil {
		return nil
	}
	var warnings []string
	if len(c.Priority) > 0 {
		if raw := strings.TrimSpace(os.Getenv("HIVE_ACTIONABLE_PRIORITY_LABELS")); raw != "" {
			warnings = append(warnings, "governor.labels.priority is set, so HIVE_ACTIONABLE_PRIORITY_LABELS is ignored (#22215)")
		}
	}
	if len(c.PriorityOrder) > 0 {
		warnings = append(warnings, "governor.labels.priority is set, so governor.labels.priority_order is ignored (#22215)")
	}
	return warnings
}
