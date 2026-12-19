package config

import (
	"strings"
	"testing"
)

func clankerOn() *ReporterTrustConfig {
	on := true
	return &ReporterTrustConfig{ClankerRequested: &on}
}

// TestClankerRequestedPolicyForRepo pins the resolver's inherit rules: a
// repository's own action first, else the hive-wide action while the
// hive-wide switch is on, else off.
func TestClankerRequestedPolicyForRepo(t *testing.T) {
	closeAction, parkAction, offAction := "close", "park", "off"
	tests := []struct {
		name      string
		rt        ReporterTrustConfig
		repoPol   *RepoPolicy
		want      ClankerAction
		wantTiers []string
	}{
		{"switch off means off", ReporterTrustConfig{}, nil, ClankerActionOff, nil},
		{"switch on defaults to park", *clankerOn(), nil, ClankerActionPark, DefaultClankerApprovedTiers},
		{"hive-wide close inherits", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedAction: &closeAction}, nil, ClankerActionClose, DefaultClankerApprovedTiers},
		{"hive-wide report inherits", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedAction: clankerStrPtr("report")}, nil, ClankerActionReport, DefaultClankerApprovedTiers},
		{"repo override wins while switch off", ReporterTrustConfig{}, &RepoPolicy{Repo: "org/a", ClankerRequestedAction: &closeAction}, ClankerActionClose, DefaultClankerApprovedTiers},
		{"repo override wins while switch on", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedAction: &parkAction}, &RepoPolicy{Repo: "org/a", ClankerRequestedAction: &offAction}, ClankerActionOff, DefaultClankerApprovedTiers},
		{"repo park override under hive-wide close", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedAction: &closeAction}, &RepoPolicy{Repo: "org/a", ClankerRequestedAction: &parkAction}, ClankerActionPark, DefaultClankerApprovedTiers},
		{"hive-wide tier set inherits", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedApprovedTiers: &[]string{"contributor"}}, nil, ClankerActionPark, []string{"contributor"}},
		{"repo tier set replaces the hive set", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true), ClankerRequestedApprovedTiers: &[]string{"trusted"}}, &RepoPolicy{Repo: "org/a", ClankerRequestedApprovedTiers: &[]string{"contributor"}}, ClankerActionPark, []string{"contributor"}},
		{"empty repo tier set replaces with nothing", ReporterTrustConfig{ClankerRequested: clankerBoolPtr(true)}, &RepoPolicy{Repo: "org/a", ClankerRequestedApprovedTiers: &[]string{}}, ClankerActionPark, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{}
			c.Project.Org = "org"
			c.Project.IssueFilter.ReporterTrust = tt.rt
			if tt.repoPol != nil {
				c.Project.RepoPolicies = []RepoPolicy{*tt.repoPol}
			}
			got := c.ClankerRequestedPolicyForRepo("org/a")
			if got.Action != tt.want {
				t.Fatalf("action = %q, want %q", got.Action, tt.want)
			}
			if tt.wantTiers != nil && !equalStringSlices(got.ApprovedTiers, tt.wantTiers) {
				t.Errorf("tiers = %v, want %v", got.ApprovedTiers, tt.wantTiers)
			}
			if got.Label != DefaultClankerRequestedLabel {
				t.Errorf("label = %q, want default %q", got.Label, DefaultClankerRequestedLabel)
			}
		})
	}
}

// TestClankerRequestedPolicyForRepo_Accounts verifies that a repository's
// account entries add to the hive-wide list and never remove from it, and
// that matching is on the account ID.
func TestClankerRequestedPolicyForRepo_Accounts(t *testing.T) {
	c := &Config{}
	c.Project.Org = "org"
	c.Project.IssueFilter.ReporterTrust = ReporterTrustConfig{
		ClankerRequested:              clankerBoolPtr(true),
		ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 1, Login: "alice"}, {ID: 2, Login: "bob"}},
	}
	c.Project.RepoPolicies = []RepoPolicy{{Repo: "org/a", ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 3, Login: "carol"}}}}

	a := c.ClankerRequestedPolicyForRepo("org/a")
	if len(a.ApprovedIDs) != 3 || a.ApprovedIDs[1] != "alice" || a.ApprovedIDs[2] != "bob" || a.ApprovedIDs[3] != "carol" {
		t.Fatalf("repo accounts = %v, want the union of hive and repo entries", a.ApprovedIDs)
	}
	// A repository cannot remove a hive-wide account: an empty repo list
	// keeps the hive entries.
	c.Project.RepoPolicies[0].ClankerRequestedApprovedUsers = nil
	b := c.ClankerRequestedPolicyForRepo("org/a")
	if len(b.ApprovedIDs) != 2 {
		t.Fatalf("accounts after clearing repo entries = %v, want the two hive entries", b.ApprovedIDs)
	}
	// Another repository gets only the hive-wide list.
	other := c.ClankerRequestedPolicyForRepo("org/b")
	if len(other.ApprovedIDs) != 2 || other.ApprovedIDs[3] != "" {
		t.Fatalf("other repo accounts = %v, want only the hive entries", other.ApprovedIDs)
	}
}

// TestClankerRequestedActiveAnywhere_HoldLabels pins the single-repo opt-in:
// the policy label holds PRs even while the hive-wide switch is off.
func TestClankerRequestedActiveAnywhere_HoldLabels(t *testing.T) {
	c := &Config{}
	c.Project.Org = "org"
	if c.ClankerRequestedActiveAnywhere() {
		t.Fatal("nothing configured: policy must be inactive")
	}
	if got := c.ConfiguredHoldLabels(); containsLabelFold(got, DefaultClankerRequestedLabel) {
		t.Fatalf("hold labels = %v, want no clanker label", got)
	}
	// One repo opts in alone.
	c.Project.RepoPolicies = []RepoPolicy{{Repo: "org/a", ClankerRequestedAction: clankerStrPtr("close")}}
	if !c.ClankerRequestedActiveAnywhere() {
		t.Fatal("single-repo opt-in must make the policy active")
	}
	got := c.ConfiguredHoldLabels()
	if !containsLabelFold(got, DefaultClankerRequestedLabel) {
		t.Fatalf("hold labels = %v, want the clanker label for a single-repo opt-in", got)
	}
	// The hive-wide switch also adds it, exactly once.
	c.Project.RepoPolicies = nil
	c.Project.IssueFilter.ReporterTrust = *clankerOn()
	got = c.ConfiguredHoldLabels()
	n := 0
	for _, l := range got {
		if strings.EqualFold(l, DefaultClankerRequestedLabel) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("clanker label appears %d times in %v, want exactly once", n, got)
	}
}

// TestValidateReporterTrust_ClankerFields covers the new settings'
// validation: action enum (no hive-wide off), known tiers, the message cap
// and malformed account entries.
func TestValidateReporterTrust_ClankerFields(t *testing.T) {
	tests := []struct {
		name    string
		rt      ReporterTrustConfig
		wantErr string
	}{
		{"park is valid", ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("park")}, ""},
		{"close is valid", ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("close")}, ""},
		{"report is valid", ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("report")}, ""},
		{"no hive-wide off", ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("off")}, "clanker_requested_action"},
		{"unknown action", ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("delete")}, "clanker_requested_action"},
		{"unknown tier", ReporterTrustConfig{ClankerRequestedApprovedTiers: &[]string{"wizard"}}, "clanker_requested_approved_tiers"},
		{"revoked is not a selectable tier", ReporterTrustConfig{ClankerRequestedApprovedTiers: &[]string{"revoked"}}, "clanker_requested_approved_tiers"},
		{"valid tiers", ReporterTrustConfig{ClankerRequestedApprovedTiers: &[]string{"newcomer", "Contributor"}}, ""},
		{"message over the cap", ReporterTrustConfig{ClankerRequestedCloseMessage: strings.Repeat("x", MaxClankerRequestedMessageLen+1)}, "clanker_requested_close_message"},
		{"park message over the cap", ReporterTrustConfig{ClankerRequestedParkMessage: strings.Repeat("x", MaxClankerRequestedMessageLen+1)}, "clanker_requested_park_message"},
		{"account without id", ReporterTrustConfig{ClankerRequestedApprovedUsers: []ClankerApprovedUser{{Login: "alice"}}}, "clanker_requested_approved_users"},
		{"account without login", ReporterTrustConfig{ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 7}}}, "clanker_requested_approved_users"},
		{"duplicate account id", ReporterTrustConfig{ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 7, Login: "a"}, {ID: 7, Login: "b"}}}, "clanker_requested_approved_users"},
		{"valid accounts", ReporterTrustConfig{ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 7, Login: "a"}, {ID: 8, Login: "b"}}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateReporterTrust(tt.rt)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

// TestValidateRepoPolicyClanker covers the per-repository overrides'
// validation, where off is a valid action.
func TestValidateRepoPolicyClanker(t *testing.T) {
	if err := ValidateRepoPolicyClanker(RepoPolicy{Repo: "org/a", ClankerRequestedAction: clankerStrPtr("off")}); err != nil {
		t.Fatalf("repo off must be valid: %v", err)
	}
	if err := ValidateRepoPolicyClanker(RepoPolicy{Repo: "org/a", ClankerRequestedAction: clankerStrPtr("sideways")}); err == nil {
		t.Fatal("unknown repo action must be refused")
	}
	if err := ValidateRepoPolicyClanker(RepoPolicy{Repo: "org/a", ClankerRequestedApprovedTiers: &[]string{"wizard"}}); err == nil {
		t.Fatal("unknown repo tier must be refused")
	}
	if err := ValidateRepoPolicyClanker(RepoPolicy{Repo: "org/a", ClankerRequestedCloseMessage: clankerStrPtr(strings.Repeat("x", MaxClankerRequestedMessageLen+1))}); err == nil {
		t.Fatal("over-long repo notice must be refused")
	}
	if err := ValidateRepoPolicyClanker(RepoPolicy{Repo: "org/a", ClankerRequestedApprovedUsers: []ClankerApprovedUser{{Login: "noid"}}}); err == nil {
		t.Fatal("repo account without id must be refused")
	}
}

// TestReporterTrust_ClankerEqualAndIsZero covers the heartbeat reconcile's
// comparison and the absent-block check over the new fields.
func TestReporterTrust_ClankerEqualAndIsZero(t *testing.T) {
	base := ReporterTrustConfig{ClankerRequestedAction: clankerStrPtr("close"),
		ClankerRequestedApprovedTiers: &[]string{"trusted"},
		ClankerRequestedApprovedUsers: []ClankerApprovedUser{{ID: 1, Login: "alice"}},
		ClankerRequestedCloseMessage:  "bye",
		ClankerRequestedParkMessage:   "wait",
	}
	if base.IsZero() {
		t.Fatal("a block with clanker action set is not zero")
	}
	if !base.Equal(base) {
		t.Fatal("a block must equal itself")
	}
	mutations := []func(ReporterTrustConfig) ReporterTrustConfig{
		func(r ReporterTrustConfig) ReporterTrustConfig {
			r.ClankerRequestedAction = clankerStrPtr("park")
			return r
		},
		func(r ReporterTrustConfig) ReporterTrustConfig { r.ClankerRequestedAction = nil; return r },
		func(r ReporterTrustConfig) ReporterTrustConfig {
			r.ClankerRequestedApprovedTiers = &[]string{"merger"}
			return r
		},
		func(r ReporterTrustConfig) ReporterTrustConfig { r.ClankerRequestedApprovedTiers = nil; return r },
		func(r ReporterTrustConfig) ReporterTrustConfig { r.ClankerRequestedApprovedUsers = nil; return r },
		func(r ReporterTrustConfig) ReporterTrustConfig {
			r.ClankerRequestedApprovedUsers = []ClankerApprovedUser{{ID: 2, Login: "bob"}}
			return r
		},
		func(r ReporterTrustConfig) ReporterTrustConfig { r.ClankerRequestedCloseMessage = "other"; return r },
		func(r ReporterTrustConfig) ReporterTrustConfig { r.ClankerRequestedParkMessage = ""; return r },
	}
	for i, mutate := range mutations {
		if base.Equal(mutate(base)) {
			t.Errorf("mutation %d must break equality", i)
		}
	}
	// An explicitly empty tier set differs from an omitted one, so a hub
	// sync cannot silently widen a repo that approved no tier.
	empty := ReporterTrustConfig{ClankerRequestedApprovedTiers: &[]string{}}
	omitted := ReporterTrustConfig{}
	if empty.Equal(omitted) || omitted.Equal(empty) {
		t.Error("an empty tier set must differ from an omitted one")
	}
}

// TestReporterTrust_OldConfigRoundTrips pins the safety property: a
// configuration saved before this change is unchanged after being loaded
// and saved again, and closes and reports nothing.
func TestReporterTrust_OldConfigRoundTrips(t *testing.T) {
	old := ReporterTrustConfig{
		Enabled:                  clankerBoolPtr(true),
		TrustedAssociations:      []string{"OWNER"},
		TrustedLogins:            []string{"greg"},
		UntrustedRequireLabels:   []string{"triage/accepted"},
		ClankerRequested:         clankerBoolPtr(true),
		ClankerRequestedLabel:    clankerStrPtr("parked"),
		ClankerRequestedAddendum: "Read CONTRIBUTING.md.",
	}
	if !old.Equal(old) {
		t.Fatal("old-style block must round-trip through Equal")
	}
	if err := ValidateReporterTrust(old); err != nil {
		t.Fatalf("old-style block must validate: %v", err)
	}
	c := &Config{}
	c.Project.Org = "org"
	c.Project.IssueFilter.ReporterTrust = old
	p := c.ClankerRequestedPolicyForRepo("org/a")
	if p.Action != ClankerActionPark {
		t.Fatalf("old-style block resolves to %q, want park", p.Action)
	}
	if p.CloseMessage != "" || p.ParkMessage != "" {
		t.Fatalf("old-style block must carry no custom notices: %+v", p)
	}
	if len(p.ApprovedIDs) != 0 {
		t.Fatalf("old-style block must carry no approved accounts: %+v", p.ApprovedIDs)
	}
}

func clankerBoolPtr(v bool) *bool    { return &v }
func clankerStrPtr(v string) *string { return &v }

func TestClankerContributeURL(t *testing.T) {
	c := &Config{}
	if got := c.ClankerContributeURL(); got != "" {
		t.Fatalf("no public origin: got %q, want empty", got)
	}
	if got := c.ClankerRequestedPolicyForRepo("org/a").ContributeURL; got != "" {
		t.Fatalf("no public origin: policy ContributeURL = %q, want empty", got)
	}
	c.Hub.DashboardURL = "https://hub-assigned.example.test/"
	if got, want := c.ClankerContributeURL(), "https://hub-assigned.example.test/contribute"; got != want {
		t.Fatalf("hub.dashboard_url only: got %q, want %q", got, want)
	}
	c.Dashboard.PublicURL = " https://hive.example.test "
	if got, want := c.ClankerContributeURL(), "https://hive.example.test/contribute"; got != want {
		t.Fatalf("dashboard.public_url wins: got %q, want %q", got, want)
	}
	if got, want := c.ClankerRequestedPolicyForRepo("org/a").ContributeURL, "https://hive.example.test/contribute"; got != want {
		t.Fatalf("policy ContributeURL = %q, want %q", got, want)
	}
	var nilCfg *Config
	if got := nilCfg.ClankerContributeURL(); got != "" {
		t.Fatalf("nil config: got %q, want empty", got)
	}
}
