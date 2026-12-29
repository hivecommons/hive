package config

import "testing"

func TestOneRuleDefaults(t *testing.T) {
	var unset DecisionsConfig
	if unset.OneRuleMode() != OneRuleModeReport {
		t.Fatalf("mode defaults to report, got %q", unset.OneRuleMode())
	}
	if unset.OneRuleUpgradeSweep() != OneRuleSweepDryRun {
		t.Fatalf("the upgrade sweep defaults to a dry run, got %q", unset.OneRuleUpgradeSweep())
	}
	if unset.OneRuleSendBackNonSecurityVerdict() {
		t.Fatal("report mode changes nothing, so it sends nothing back")
	}
	if on := (DecisionsConfig{OneRule: &OneRuleConfig{Mode: "enforce"}}); !on.OneRuleSendBackNonSecurityVerdict() || on.OneRuleMode() != OneRuleModeEnforce {
		t.Fatal("under enforce the send-back defaults on")
	}
	s := unset.OneRuleSettings()
	if !s.SecurityReviewAsks || s.DismissStaleChangeRequest {
		t.Fatalf("default settings = %+v", s)
	}
	for _, tc := range []struct {
		mode, sweep, want string
	}{
		{"enforce", "", OneRuleSweepDryRun},
		{"enforce", "on", OneRuleSweepOn},
		{"enforce", "ON ", OneRuleSweepOn},
		{"enforce", "off", OneRuleSweepOff},
		{"enforce", "nonsense", OneRuleSweepDryRun},
		{"", "on", OneRuleSweepDryRun},
		{"report", "on", OneRuleSweepDryRun},
		{"off", "on", OneRuleSweepOff},
	} {
		c := DecisionsConfig{OneRule: &OneRuleConfig{Mode: tc.mode, UpgradeSweep: tc.sweep}}
		if got := c.OneRuleUpgradeSweep(); got != tc.want {
			t.Errorf("mode %q sweep %q = %q, want %q", tc.mode, tc.sweep, got, tc.want)
		}
	}
	no, yes := false, true
	c := DecisionsConfig{OneRule: &OneRuleConfig{
		Mode: "report", SecurityReviewAsks: &no, DismissStaleChangeRequest: &yes, SendBackNonSecurityVerdict: &yes,
		Limits: &OneRuleLimitsConfig{RerunCI: 5, Rebase: 4, FixRounds: 6, Redispatch: 7, SharedCIFailureMinPRs: 2, BlockerWait: "48h", OutsideEventWait: "96h"},
	}}
	if c.OneRuleMode() != OneRuleModeReport || c.OneRuleSendBackNonSecurityVerdict() {
		t.Fatal("report mode changes nothing, so it sends nothing back")
	}
	s = c.OneRuleSettings()
	if s.SecurityReviewAsks || !s.DismissStaleChangeRequest || s.Limits.RerunCI != 5 || s.Limits.Rebase != 4 || s.Limits.FixRounds != 6 ||
		s.Limits.Redispatch != 7 || s.Limits.SharedCIFailureMinPRs != 2 || s.Limits.BlockerWait.Hours() != 48 || s.Limits.OutsideEventWait.Hours() != 96 {
		t.Fatalf("settings = %+v", s)
	}
	if !unset.OneRulePassedNeedsGreenCI() || !c.OneRulePassedNeedsGreenCI() {
		t.Fatal("passed needs green CI by default, in report mode too")
	}
	if (DecisionsConfig{OneRule: &OneRuleConfig{PassedNeedsGreenCI: &no}}).OneRulePassedNeedsGreenCI() ||
		(DecisionsConfig{OneRule: &OneRuleConfig{Mode: "off", PassedNeedsGreenCI: &yes}}).OneRulePassedNeedsGreenCI() {
		t.Fatal("passed_needs_green_ci is off when set to false or when the rule is off")
	}
	off := DecisionsConfig{OneRule: &OneRuleConfig{Mode: "OFF", SendBackNonSecurityVerdict: &no}}
	if off.OneRuleMode() != OneRuleModeOff || off.OneRuleSendBackNonSecurityVerdict() {
		t.Fatal("off")
	}
	enforce := DecisionsConfig{OneRule: &OneRuleConfig{Mode: "enforce", SendBackNonSecurityVerdict: &no}}
	if enforce.OneRuleSendBackNonSecurityVerdict() {
		t.Fatal("the send-back can be switched off by itself")
	}
}
