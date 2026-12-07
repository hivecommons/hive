package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLabelsConfig_PriorityYAML(t *testing.T) {
	var absent LabelsConfig
	if err := yaml.Unmarshal([]byte("automerge: lgtm\n"), &absent); err != nil {
		t.Fatal(err)
	}
	if absent.Priority != nil {
		t.Fatalf("absent priority = %#v, want nil", absent.Priority)
	}
	var empty LabelsConfig
	if err := yaml.Unmarshal([]byte("priority: []\n"), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Priority == nil || len(empty.Priority) != 0 {
		t.Fatalf("explicit [] priority = %#v, want non-nil empty", empty.Priority)
	}
	var set LabelsConfig
	if err := yaml.Unmarshal([]byte("priority:\n  - label: P0\n    priority: urgent\n  - label: bug\n    priority: none\n"), &set); err != nil {
		t.Fatal(err)
	}
	if len(set.Priority) != 2 || set.Priority[0] != (LabelPriority{Label: "P0", Priority: "urgent"}) {
		t.Fatalf("priority = %#v", set.Priority)
	}
}

func TestLabelPriorityLevel(t *testing.T) {
	for name, want := range map[string]int{"urgent": 0, "high": 1, " Medium ": 2, "LOW": 3, "none": 4} {
		if got, ok := LabelPriorityLevel(name); !ok || got != want {
			t.Fatalf("LabelPriorityLevel(%q) = %d, %v; want %d", name, got, ok, want)
		}
	}
	if _, ok := LabelPriorityLevel("p0"); ok {
		t.Fatal("LabelPriorityLevel(p0) ok, want unknown")
	}
}

func TestLabelsConfig_ValidatePriority(t *testing.T) {
	cases := []struct {
		name    string
		entries []LabelPriority
		wantErr string
	}{
		{name: "absent"},
		{name: "empty", entries: []LabelPriority{}},
		{name: "valid", entries: []LabelPriority{{Label: "P0", Priority: "urgent"}, {Label: "bug", Priority: "None"}}},
		{name: "blank label", entries: []LabelPriority{{Label: "  ", Priority: "high"}}, wantErr: "label must not be empty"},
		{name: "duplicate", entries: []LabelPriority{{Label: "bug", Priority: "high"}, {Label: " BUG ", Priority: "low"}}, wantErr: "already listed"},
		{name: "hold", entries: []LabelPriority{{Label: "hold", Priority: "urgent"}}, wantErr: "hold label"},
		{name: "on-hold", entries: []LabelPriority{{Label: "On-Hold", Priority: "low"}}, wantErr: "hold label"},
		{name: "do-not-merge", entries: []LabelPriority{{Label: "do-not-merge/wip", Priority: "low"}}, wantErr: "hold label"},
		{name: "unknown priority", entries: []LabelPriority{{Label: "P0", Priority: "p0"}}, wantErr: "must be one of"},
		{name: "blank priority", entries: []LabelPriority{{Label: "P0"}}, wantErr: "must be one of"},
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

func TestLabelsConfig_PriorityPrecedenceWarning(t *testing.T) {
	mapping := []LabelPriority{{Label: "P0", Priority: "urgent"}}
	cases := []struct {
		name   string
		cfg    LabelsConfig
		envSet bool
		want   []string
	}{
		{name: "new key absent", cfg: LabelsConfig{PriorityOrder: []string{"p0"}}, envSet: true},
		{name: "new key only", cfg: LabelsConfig{Priority: mapping}},
		{name: "with priority_order", cfg: LabelsConfig{Priority: mapping, PriorityOrder: []string{"p0"}}, want: []string{"governor.labels.priority_order is ignored"}},
		{name: "with empty priority_order", cfg: LabelsConfig{Priority: mapping, PriorityOrder: []string{}}, want: []string{"governor.labels.priority_order"}},
		{name: "with env", cfg: LabelsConfig{Priority: mapping}, envSet: true, want: []string{ActionablePriorityLabelsEnv + " is ignored"}},
		{name: "with both", cfg: LabelsConfig{Priority: mapping, PriorityOrder: []string{"p0"}}, envSet: true, want: []string{"governor.labels.priority_order and " + ActionablePriorityLabelsEnv}},
		{name: "empty mapping keeps env", cfg: LabelsConfig{Priority: []LabelPriority{}}, envSet: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.PriorityPrecedenceWarning(tc.envSet)
			if len(tc.want) == 0 {
				if got != "" {
					t.Fatalf("warning = %q, want none", got)
				}
				return
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("warning = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}
