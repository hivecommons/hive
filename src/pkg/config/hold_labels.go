package config

import "strings"

// ConfiguredHoldLabels is the hold-label set this config adds on top of the
// built-in hold labels and the hive's own hive-pause/ label: the sentinel
// alert label and the reporter-trust parking labels. The GitHub client's hold
// gate (Client.SetHoldLabels) and anything that must refuse a hold label the
// hive would park work under read it from here.
func (c *Config) ConfiguredHoldLabels() []string {
	if c == nil {
		return nil
	}
	labels := append([]string{c.Sentinel.LabelOrDefault()}, c.Project.IssueFilter.ReporterTrust.ExtraHoldLabels()...)
	// A repository that opts into the clanker-requested policy on its own
	// (an action set in repo_policies while the hive-wide switch is off)
	// still needs its policy-labelled PRs held, so the label joins the hold
	// set whenever the policy can act anywhere (#23935).
	if c.ClankerRequestedActiveAnywhere() {
		if l := c.Project.IssueFilter.ReporterTrust.EffectiveClankerRequestedLabel(); l != "" && !containsLabelFold(labels, l) {
			labels = append(labels, l)
		}
	}
	return labels
}

func containsLabelFold(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}
