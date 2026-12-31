package config

import "testing"

// The workflow section's tri-state switches share one contract: a nil *bool
// means the documented default (true) and only an explicit false switches the
// behaviour off. Their callers all live outside this package (stage engine,
// dashboard, cmd/hive), so the per-package coverage profile never sees them
// exercised; when hivecommons/hive#29232 grew the family with
// workflow.unbound_path and read that helper only from cmd/hive, pkg/config
// fell under its 90% coverage floor. Pin the nil-default contract of the two
// older members here, which keeps both the contract and the floor held.
func TestWorkflowTriStateDefaults(t *testing.T) {
	helpers := []struct {
		name string
		call func(WorkflowConfig) bool
		set  func(*WorkflowConfig, *bool)
	}{
		{
			name: "LabelGCEnabled",
			call: WorkflowConfig.LabelGCEnabled,
			set:  func(c *WorkflowConfig, b *bool) { c.LabelGC = b },
		},
		{
			name: "StickyLabelRemovalEnabled",
			call: WorkflowConfig.StickyLabelRemovalEnabled,
			set:  func(c *WorkflowConfig, b *bool) { c.StickyLabelRemoval = b },
		},
	}
	off, on := false, true
	for _, h := range helpers {
		for _, tc := range []struct {
			name string
			val  *bool
			want bool
		}{
			{"unset means the default", nil, true},
			{"explicit false opts out", &off, false},
			{"explicit true stays on", &on, true},
		} {
			t.Run(h.name+"/"+tc.name, func(t *testing.T) {
				var cfg WorkflowConfig
				h.set(&cfg, tc.val)
				if got := h.call(cfg); got != tc.want {
					t.Fatalf("%s: got %t, want %t", h.name, got, tc.want)
				}
			})
		}
	}
}
