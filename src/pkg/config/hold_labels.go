package config

// ConfiguredHoldLabels is the hold-label set this config adds on top of the
// built-in hold labels and the hive's own hive-pause/ label: the sentinel
// alert label and the reporter-trust parking labels. The GitHub client's hold
// gate (Client.SetHoldLabels) and anything that must refuse a hold label the
// hive would park work under read it from here.
func (c *Config) ConfiguredHoldLabels() []string {
	if c == nil {
		return nil
	}
	return append([]string{c.Sentinel.LabelOrDefault()}, c.Project.IssueFilter.ReporterTrust.ExtraHoldLabels()...)
}
