package config

// hub.close_on_verified_report: a worker reports that nothing is left on an
// issue and names the pull requests that did the work. When the report comes
// from a worker the hive already trusts (a hive identity, an owner's account,
// a contributor at the trusted tier or above) whose login is a proven
// identity (resolved by the hive's own lanes, or GitHubVerifiedAt on the
// contributor profile), at least one pull request it names mentions the
// issue, every pull request it names is merged and in the issue's own
// organization, the issue has no unticked task-list box, no open sub-issue
// and no label that asks for a person, the hive closes the issue as
// completed and lists what it checked. Off, such an issue waits for its
// owner to press Close, as it did before hivecommons/hive#27312.
const DefaultCloseOnVerifiedReport = true

// CloseOnVerifiedReportEnabled resolves hub.close_on_verified_report: on
// unless it is set to false.
func (h HubConfig) CloseOnVerifiedReportEnabled() bool {
	if h.CloseOnVerifiedReport == nil {
		return DefaultCloseOnVerifiedReport
	}
	return *h.CloseOnVerifiedReport
}
