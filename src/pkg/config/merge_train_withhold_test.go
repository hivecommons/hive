package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// hivecommons/hive#26263: auto_merge.merge_train.withhold_rework keeps
// base-only rework of a waiting merge-train member out of the hand-outs.
// The default is on; an explicit false restores the pre-train hand-outs and
// survives persistence.
func TestMergeTrainWithholdReworkConfig(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       bool
	}{
		{"absent", "auto_merge: {}", true},
		{"null", "auto_merge: {merge_train: {withhold_rework: null}}", true},
		{"off", "auto_merge: {merge_train: {withhold_rework: false}}", false},
		{"on", "auto_merge: {merge_train: {withhold_rework: true}}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatal(err)
			}
			if got := cfg.AutoMerge.MergeTrain.WithholdsRework(); got != tc.want {
				t.Fatalf("WithholdsRework() = %v, want %v", got, tc.want)
			}
			data, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var restored Config
			if err := yaml.Unmarshal(data, &restored); err != nil {
				t.Fatal(err)
			}
			if got := restored.AutoMerge.MergeTrain.WithholdsRework(); got != tc.want {
				t.Fatalf("restored WithholdsRework() = %v, want %v", got, tc.want)
			}
		})
	}
}
