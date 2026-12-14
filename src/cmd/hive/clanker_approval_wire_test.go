package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// fakeTierLookup is a stand-in for the contributor registry.
type fakeTierLookup map[string]struct {
	tier     string
	verified bool
}

func (f fakeTierLookup) lookup(login string) (string, bool, bool) {
	p, ok := f[login]
	return p.tier, p.verified, ok
}

func clankerApprovalTestConfig() *config.Config {
	c := &config.Config{}
	c.Project.Org = "org"
	on := true
	c.Project.IssueFilter.ReporterTrust = config.ReporterTrustConfig{
		ClankerRequested:              &on,
		ClankerRequestedApprovedUsers: []config.ClankerApprovedUser{{ID: 99, Login: "listed"}},
	}
	return c
}

// TestClankerApproval_Sources covers the three approval sources, alone and
// together: the unchanged trusted-reporter check, the account list matched
// on the account ID, and verified tiers.
func TestClankerApproval_Sources(t *testing.T) {
	c := clankerApprovalTestConfig()
	tiers := fakeTierLookup{
		"trusted-guy":  {tier: "trusted", verified: true},
		"merger-gal":   {tier: "merger", verified: true},
		"advisor-one":  {tier: "advisor", verified: true},
		"contrib-guy":  {tier: "contributor", verified: true},
		"newcomer-guy": {tier: "newcomer", verified: true},
		"unverified":   {tier: "trusted", verified: false},
		"gone-guy":     {tier: "revoked", verified: true},
	}
	tests := []struct {
		name    string
		login   string
		id      int64
		assoc   string
		want    bool
		wantWhy string
	}{
		{"collaborator by association", "member", 1, "COLLABORATOR", true, ""},
		{"owner by association", "owner", 2, "OWNER", true, ""},
		{"member by association", "member", 3, "MEMBER", true, ""},
		{"trusted reporter by login", "greg", 4, "NONE", true, ""},
		{"default tier trusted", "trusted-guy", 5, "NONE", true, ""},
		{"default tier merger", "merger-gal", 6, "NONE", true, ""},
		{"default tier advisor", "advisor-one", 7, "NONE", true, ""},
		{"contributor tier is not approved by default", "contrib-guy", 8, "NONE", false, "tier_not_approved"},
		{"newcomer tier is not approved by default", "newcomer-guy", 9, "NONE", false, "tier_not_approved"},
		{"unverified login is not approved by tier", "unverified", 10, "NONE", false, "login_unverified"},
		{"revoked is never approved", "gone-guy", 11, "NONE", false, "contributor_revoked"},
		{"account list approves alone", "listed", 99, "NONE", true, ""},
		{"account list survives a rename", "renamed", 99, "NONE", true, ""},
		{"no profile, no list, no association", "rando", 12, "NONE", false, "no_profile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c.Project.IssueFilter.ReporterTrust.TrustedLogins = []string{"greg"}
			got, err := clankerApprovalWith(c, tiers.lookup, "org/a", tt.login, tt.id, tt.assoc)
			if err != nil {
				t.Fatalf("clankerApprovalWith: %v", err)
			}
			if got.Approved != tt.want {
				t.Fatalf("approved = %v (reasons %v), want %v", got.Approved, got.Reasons, tt.want)
			}
			if tt.wantWhy != "" && !reasonListHas(got.Reasons, tt.wantWhy) {
				t.Fatalf("reasons = %v, want %q among them", got.Reasons, tt.wantWhy)
			}
		})
	}
}

// TestClankerApproval_ReasonSet pins the audit's reason set: one code per
// failed source, in the fixed order.
func TestClankerApproval_ReasonSet(t *testing.T) {
	c := clankerApprovalTestConfig()
	tiers := fakeTierLookup{"unverified": {tier: "trusted", verified: false}}
	got, err := clankerApprovalWith(c, tiers.lookup, "org/a", "unverified", 12, "NONE")
	if err != nil {
		t.Fatalf("clankerApprovalWith: %v", err)
	}
	if got.Approved {
		t.Fatal("an unverified trusted contributor with no other source is not approved")
	}
	if strings.Join(reasonStrings(got.Reasons), ",") != "no_association,not_on_account_list,login_unverified" {
		t.Fatalf("reasons = %v, want the association, account-list and verification failures", got.Reasons)
	}
}

// TestClankerApproval_ReporterTrustUnchanged: the approval predicate reads
// the trusted-reporter check but must not widen it. Issue admission and the
// reporter-trust merge hold keep their own answers.
func TestClankerApproval_ReporterTrustUnchanged(t *testing.T) {
	c := clankerApprovalTestConfig()
	c.Project.IssueFilter.ReporterTrust.TrustedLogins = []string{"greg"}
	tiers := fakeTierLookup{}
	// A contributor-tier approval does not make the reporter trusted.
	got, _ := clankerApprovalWith(c, tiers.lookup, "org/a", "tierfriend", 50, "NONE")
	_ = got
	if c.Project.IssueFilter.ReporterTrust.Trusted("tierfriend", "NONE") {
		t.Fatal("the approval predicate must not widen the trusted-reporter check")
	}
	if !c.Project.IssueFilter.ReporterTrust.Trusted("greg", "NONE") {
		t.Fatal("the trusted-reporter check itself is unchanged")
	}
}

// TestClankerApproval_PerRepoAccountsAndTiers: a repository's accounts add
// and its tier set replaces.
func TestClankerApproval_PerRepoAccountsAndTiers(t *testing.T) {
	c := clankerApprovalTestConfig()
	c.Project.RepoPolicies = []config.RepoPolicy{{
		Repo:                          "org/a",
		ClankerRequestedAction:        strPtrClanker("close"),
		ClankerRequestedApprovedTiers: &[]string{"contributor"},
		ClankerRequestedApprovedUsers: []config.ClankerApprovedUser{{ID: 77, Login: "repo-friend"}},
	}}
	tiers := fakeTierLookup{
		"contrib-guy": {tier: "contributor", verified: true},
		"trusted-guy": {tier: "trusted", verified: true},
		"repo-friend": {tier: "newcomer", verified: false},
	}
	// The repo's tier set replaced the hive default: contributor approves
	// here, trusted does not.
	if got, _ := clankerApprovalWith(c, tiers.lookup, "org/a", "contrib-guy", 60, "NONE"); !got.Approved {
		t.Fatal("the repo tier set must replace the hive-wide set")
	}
	if got, _ := clankerApprovalWith(c, tiers.lookup, "org/a", "trusted-guy", 61, "NONE"); got.Approved {
		t.Fatal("the hive-wide tiers must not approve in a repo with its own set")
	}
	// The repo's account entry approves there but not in another repo.
	if got, _ := clankerApprovalWith(c, tiers.lookup, "org/a", "repo-friend", 77, "NONE"); !got.Approved {
		t.Fatal("the repo account entry must approve in that repo")
	}
	if got, _ := clankerApprovalWith(c, tiers.lookup, "org/b", "repo-friend", 77, "NONE"); got.Approved {
		t.Fatal("the repo account entry must not approve in another repo")
	}
	// A hive-wide account stays approved everywhere.
	if got, _ := clankerApprovalWith(c, tiers.lookup, "org/b", "listed", 99, "NONE"); !got.Approved {
		t.Fatal("a hive-wide account must approve in every repo")
	}
}

func reasonListHas(reasons []github.ClankerReason, why string) bool {
	for _, r := range reasons {
		if string(r) == why {
			return true
		}
	}
	return false
}

func reasonStrings(reasons []github.ClankerReason) []string {
	out := make([]string, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, string(r))
	}
	return out
}

func strPtrClanker(v string) *string { return &v }
