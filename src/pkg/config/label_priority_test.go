package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// governor.labels.priority validates: non-empty labels, no duplicates,
// only the normalised scale names, and `hold` is never a priority label
// (hivecommons/hive#22215).
func TestLabelsConfig_ValidatePriority(t *testing.T) {
	cases := []struct {
		name    string
		entries []LabelPriorityConfig
		wantErr string
	}{
		{"absent", nil, ""},
		{"empty", []LabelPriorityConfig{}, ""},
		{"valid", []LabelPriorityConfig{{Label: "sev1", Priority: "urgent"}, {Label: "cleanup", Priority: "none"}}, ""},
		{"blank label", []LabelPriorityConfig{{Label: "  ", Priority: "urgent"}}, "must not be empty"},
		{"duplicate label", []LabelPriorityConfig{{Label: "sev1", Priority: "urgent"}, {Label: "SEV1", Priority: "low"}}, "more than once"},
		{"hold label", []LabelPriorityConfig{{Label: "hold", Priority: "urgent"}}, "hands-off"},
		{"bad priority", []LabelPriorityConfig{{Label: "sev1", Priority: "extreme"}}, "urgent, high, medium, low, none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := LabelsConfig{Priority: tc.entries}.ValidatePriority()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidatePriority() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidatePriority() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

// NormalizedLabelPriorities keeps nil distinct from an explicit empty
// list (absent seeds the legacy behaviour, empty turns the ranking off)
// and trims/lower-cases the entries.
func TestLabelsConfig_NormalizedLabelPriorities(t *testing.T) {
	if got := (LabelsConfig{}).NormalizedLabelPriorities(); got != nil {
		t.Fatalf("absent mapping normalised to %v, want nil", got)
	}
	if got := (LabelsConfig{Priority: []LabelPriorityConfig{}}).NormalizedLabelPriorities(); got == nil || len(got) != 0 {
		t.Fatalf("empty mapping normalised to %v, want empty non-nil", got)
	}
	got := LabelsConfig{Priority: []LabelPriorityConfig{{Label: " sev1 ", Priority: " Urgent "}}}.NormalizedLabelPriorities()
	if len(got) != 1 || got[0].Label != "sev1" || got[0].Priority != "urgent" {
		t.Fatalf("normalised = %v, want [{sev1 urgent}]", got)
	}
}

// PriorityWarnings fires only when the new mapping is set and a legacy
// surface it replaces is also configured (hivecommons/hive#22215).
func TestLabelsConfig_PriorityWarnings(t *testing.T) {
	t.Setenv("HIVE_ACTIONABLE_PRIORITY_LABELS", "customer/escalated")

	if got := (LabelsConfig{}).PriorityWarnings(); len(got) != 0 {
		t.Fatalf("absent mapping warned %v, want none", got)
	}
	if got := (LabelsConfig{PriorityOrder: []string{"p0"}}).PriorityWarnings(); len(got) != 0 {
		t.Fatalf("mapping absent with priority_order set warned %v, want none (legacy is the source)", got)
	}

	empty := LabelsConfig{Priority: []LabelPriorityConfig{}, PriorityOrder: []string{"p0"}}.PriorityWarnings()
	if len(empty) != 1 || !strings.Contains(empty[0], "priority_order is ignored") {
		t.Fatalf("empty mapping warned %v, want the priority_order shadow warning", empty)
	}

	both := LabelsConfig{Priority: []LabelPriorityConfig{{Label: "sev1", Priority: "urgent"}}, PriorityOrder: []string{"p0"}}.PriorityWarnings()
	if len(both) != 2 {
		t.Fatalf("mapping with both legacy surfaces warned %v, want 2 warnings", both)
	}
	if !strings.Contains(both[0], "HIVE_ACTIONABLE_PRIORITY_LABELS is ignored") || !strings.Contains(both[1], "priority_order is ignored") {
		t.Fatalf("warnings = %v, want env and priority_order shadow warnings", both)
	}
}

// The governor.labels.priority yaml key parses into the config struct.
func TestLabelsConfig_PriorityYAMLParsing(t *testing.T) {
	raw := `
governor:
  labels:
    priority:
      - label: priority/critical-urgent
        priority: urgent
      - label: kind/bug
        priority: none
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	entries := cfg.Governor.Labels.Priority
	if len(entries) != 2 {
		t.Fatalf("parsed %d entries, want 2: %v", len(entries), entries)
	}
	if entries[0].Label != "priority/critical-urgent" || entries[0].Priority != "urgent" {
		t.Fatalf("entry 0 = %+v", entries[0])
	}
	if entries[1].Label != "kind/bug" || entries[1].Priority != "none" {
		t.Fatalf("entry 1 = %+v", entries[1])
	}
	if err := cfg.Governor.Labels.ValidatePriority(); err != nil {
		t.Fatalf("ValidatePriority: %v", err)
	}
}
