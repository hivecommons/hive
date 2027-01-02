package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// workflow.enabled is the hive-wide emergency stop (hivecommons/hive#28680):
// a missing value means on, an explicit false stops every bound workflow.
func TestWorkflowEnabledIsAnEmergencyStop(t *testing.T) {
	var c WorkflowConfig
	if !c.IsEnabled() || c.Stopped() {
		t.Fatal("a missing value must read as on, and not as the stop")
	}
	c.SetEnabled(false)
	if c.IsEnabled() || !c.Stopped() {
		t.Fatal("explicit false must be the stop")
	}
	c.SetEnabled(true)
	if !c.IsEnabled() || c.Stopped() {
		t.Fatal("explicit true must be on")
	}
	var decoded struct {
		Workflow WorkflowConfig `yaml:"workflow"`
	}
	if err := yaml.Unmarshal([]byte("workflow:\n  label_gc: false\n"), &decoded); err != nil || decoded.Workflow.Enabled != nil {
		t.Fatalf("a missing key must decode as nil: %v %v", decoded.Workflow.Enabled, err)
	}
	out, err := yaml.Marshal(WorkflowConfig{})
	if err != nil || strings.Contains("\n"+string(out), "\nenabled:") {
		t.Fatalf("a nil switch must not be written: %q %v", out, err)
	}
}

// A hive that has bindings while the switch is missing ran with it off
// before #28680: the loader pins the stop so the upgrade turns nothing on.
func TestPinWorkflowEnabled(t *testing.T) {
	bound := func() *Config {
		return &Config{Project: ProjectConfig{Org: "acme", WorkflowBindings: []WorkflowBinding{{Repo: "docs", Name: "techdocs", Version: "1"}}}}
	}
	c := bound()
	if !c.PinWorkflowEnabled() || !c.Workflow.Stopped() {
		t.Fatalf("bindings with no value must pin the stop: %v", c.Workflow.Enabled)
	}
	if c.PinWorkflowEnabled() {
		t.Fatal("pinning twice reported a change")
	}
	c = bound()
	c.Workflow.SetEnabled(true)
	if c.PinWorkflowEnabled() || !c.Workflow.IsEnabled() {
		t.Fatal("an explicit true must stay")
	}
	c = &Config{}
	if c.PinWorkflowEnabled() || c.Workflow.Enabled != nil {
		t.Fatal("a hive with no bindings keeps no value (on)")
	}
	off := false
	c.Workflow.UnboundPath = &off
	if !c.PinWorkflowEnabled() || !c.Workflow.Stopped() {
		t.Fatal("unbound_path false with no value only ran with the switch on: pin the stop")
	}
	var nilCfg *Config
	if nilCfg.PinWorkflowEnabled() {
		t.Fatal("nil config pinned")
	}
}

// Binding a repository on a hive with no value writes true, so the next load
// does not mistake the binding for one made while the switch was off. An
// explicit false is left: it is the stop.
func TestSetWorkflowBindingTurnsTheWorkflowOn(t *testing.T) {
	c := &Config{Project: ProjectConfig{Org: "acme"}}
	if changed, err := c.SetWorkflowBinding("docs", "techdocs", "1"); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if c.Workflow.Enabled == nil || !*c.Workflow.Enabled {
		t.Fatalf("binding must write true: %v", c.Workflow.Enabled)
	}
	if c.PinWorkflowEnabled() {
		t.Fatal("a binding made here must not be pinned off")
	}

	c = &Config{Project: ProjectConfig{Org: "acme"}}
	c.Workflow.SetEnabled(false)
	if _, err := c.SetWorkflowBinding("docs", "techdocs", "1"); err != nil {
		t.Fatal(err)
	}
	if !c.Workflow.Stopped() {
		t.Fatal("binding must not lift the emergency stop")
	}

	c = &Config{Project: ProjectConfig{Org: "acme"}}
	if _, err := c.SetWorkflowBinding("docs", "", ""); err != nil {
		t.Fatal(err)
	}
	if c.Workflow.Enabled != nil {
		t.Fatal("an unbind must write nothing")
	}
}

// The loader pins the stop for a hand-written hive.yaml with bindings and no
// workflow.enabled, and leaves an explicit value alone.
func TestLoadPinsWorkflowEnabledForExistingBindings(t *testing.T) {
	for name, tc := range map[string]struct {
		workflow string
		want     bool
	}{
		"missing":       {"", false},
		"explicit on":   {"workflow:\n  enabled: true\n", true},
		"explicit stop": {"workflow:\n  enabled: false\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hive.yaml")
			body := "project:\n  org: acme\n  repos: [docs]\n  workflow_bindings:\n    - repo: docs\n      name: techdocs\n      version: \"1\"\ngithub:\n  token: ghp_tok\n" + tc.workflow
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadForHub(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Workflow.Enabled == nil || cfg.Workflow.IsEnabled() != tc.want {
				t.Fatalf("enabled = %v, want explicit %v", cfg.Workflow.Enabled, tc.want)
			}
		})
	}
}

// label_gc, sticky_label_removal and handoff_retry can be set per workflow
// and otherwise take the hive's value (hivecommons/hive#28680).
func TestWorkflowPerWorkflowSettings(t *testing.T) {
	off, on := false, true
	c := &Config{}
	c.Workflow.StickyLabelRemoval = &off
	c.Workflow.FollowUpActions = &off
	c.Workflow.Dispatch.HandoffRetry = &WorkflowHandoffRetryConfig{MaxAttempts: 4, CooldownS: 600}
	c.Workflow.PerWorkflow = map[string]WorkflowOverrides{
		"techdocs": {LabelGC: &off, StickyLabelRemoval: &on, FollowUpActions: &on, HandoffRetry: &WorkflowHandoffRetryConfig{MaxAttempts: 2}},
	}
	for _, wf := range []string{"techdocs", "techdocs@3"} {
		if c.Workflow.LabelGCEnabledFor(wf) || !c.Workflow.StickyLabelRemovalEnabledFor(wf) || !c.Workflow.FollowUpActionsEnabledFor(wf) {
			t.Fatalf("%s: per-workflow values not applied", wf)
		}
		if r := c.WorkflowHandoffRetryFor(wf); r.MaxAttempts != 2 || r.CooldownS != 600 || r.MaxCooldownS != 0 {
			t.Fatalf("%s: handoff_retry %+v, want its max_attempts and the hive's cooldown", wf, r)
		}
	}
	for _, wf := range []string{"other", ""} {
		if !c.Workflow.LabelGCEnabledFor(wf) || c.Workflow.StickyLabelRemovalEnabledFor(wf) || c.Workflow.FollowUpActionsEnabledFor(wf) {
			t.Fatalf("%q: must take the hive's values", wf)
		}
		if r := c.WorkflowHandoffRetryFor(wf); r.MaxAttempts != 4 || r.CooldownS != 600 {
			t.Fatalf("%q: handoff_retry %+v, want the hive's", wf, r)
		}
	}
	var nilCfg *Config
	if r := nilCfg.WorkflowHandoffRetryFor("techdocs"); r != (WorkflowHandoffRetryConfig{}) {
		t.Fatalf("nil config: %+v", r)
	}
	var decoded struct {
		Workflow WorkflowConfig `yaml:"workflow"`
	}
	src := "workflow:\n  per_workflow:\n    techdocs:\n      label_gc: false\n      follow_up_actions: false\n      handoff_retry:\n        max_attempts: 5\n"
	if err := yaml.Unmarshal([]byte(src), &decoded); err != nil {
		t.Fatal(err)
	}
	o := decoded.Workflow.PerWorkflow["techdocs"]
	if o.LabelGC == nil || *o.LabelGC || o.StickyLabelRemoval != nil || o.FollowUpActions == nil || *o.FollowUpActions || o.HandoffRetry == nil || o.HandoffRetry.MaxAttempts != 5 {
		t.Fatalf("decoded %+v", o)
	}
}
