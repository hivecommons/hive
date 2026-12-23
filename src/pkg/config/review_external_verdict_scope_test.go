package config

import (
	"strings"
	"testing"
)

// A grant's scopes still resolve case-insensitively, the way an exact
// owner/name always did.
func TestExternalVerdictRepoScopeExactMatchUnchanged(t *testing.T) {
	if pattern, ok := ExternalVerdictRepoScope([]string{"O/R"}, "o/r", nil); !ok || pattern != "O/R" {
		t.Fatalf("exact scope = %q,%t, want the exact pattern", pattern, ok)
	}
	if _, ok := ExternalVerdictRepoScope([]string{"o/r"}, "o/other", nil); ok {
		t.Fatal("an exact scope admitted a different repository")
	}
}

// owner/* admits every repository under that owner and nothing under another
// owner. A name that merely starts with the owner's text is a different owner.
func TestExternalVerdictRepoScopeOwnerWildcard(t *testing.T) {
	patterns := []string{"acme/*"}
	for _, repo := range []string{"acme/widgets", "acme/gadgets", "ACME/Anything"} {
		if _, ok := ExternalVerdictRepoScope(patterns, repo, nil); !ok {
			t.Fatalf("acme/* refused %q", repo)
		}
	}
	for _, repo := range []string{"other/widgets", "acme-extra/widgets", "acme"} {
		if _, ok := ExternalVerdictRepoScope(patterns, repo, nil); ok {
			t.Fatalf("acme/* admitted %q", repo)
		}
	}
}

// @managed resolves against the set the hive itself manages, so adding a repo
// to that set admits it with no config change and removing it refuses it
// again.
func TestExternalVerdictRepoScopeManagedFollowsTheSet(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{ExternalVerdictScopeManagedRepos}}},
	}
	managed := []string{"acme/widgets"}
	if ok, reason := cfg.Allowed("alice", "acme/widgets", managed); !ok {
		t.Fatalf("@managed refused a managed repository: %s", reason)
	}
	if ok, _ := cfg.Allowed("alice", "acme/newrepo", managed); ok {
		t.Fatal("@managed admitted a repository the hive does not manage")
	}

	// The hive starts covering another repository: no grant edit, delivery
	// follows.
	managed = append(managed, "acme/newrepo")
	if ok, reason := cfg.Allowed("alice", "acme/newrepo", managed); !ok {
		t.Fatalf("@managed refused a newly managed repository: %s", reason)
	}

	// The hive stops covering that repository: delivery is revoked.
	managed = []string{"acme/widgets"}
	if ok, reason := cfg.Allowed("alice", "acme/newrepo", managed); ok || !strings.Contains(reason, "does not name repository") {
		t.Fatalf("@managed admitted a removed repository: %t %q", ok, reason)
	}
}

// An @managed grant against an empty managed set admits nothing and says why,
// so the refusal points at project.repos rather than at the grant.
func TestExternalVerdictRepoScopeManagedEmptySetRefusalExplainsItself(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{ExternalVerdictScopeManagedRepos}}},
	}
	ok, reason := cfg.Allowed("alice", "acme/widgets", nil)
	if ok {
		t.Fatal("@managed admitted a repository with no managed set")
	}
	if !strings.Contains(reason, "empty managed set") || !strings.Contains(reason, "project.repos") {
		t.Fatalf("refusal does not explain the empty managed set: %q", reason)
	}
}

// * covers every repository, and it is the one scope that does not depend on
// the managed set.
func TestExternalVerdictRepoScopeAllRepos(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{ExternalVerdictScopeAllRepos}}},
	}
	for _, repo := range []string{"acme/widgets", "anyone/anything"} {
		if ok, reason := cfg.Allowed("alice", repo, nil); !ok {
			t.Fatalf("* refused %q: %s", repo, reason)
		}
	}
}

// Widening how a grant's repos match never widens who holds a grant: a login
// with no grant, or with a grant for another login, is still refused even when
// the other grant carries *.
func TestExternalVerdictRepoScopeDoesNotWidenLogins(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{ExternalVerdictScopeAllRepos}}},
	}
	if ok, reason := cfg.Allowed("bob", "acme/widgets", nil); ok || !strings.Contains(reason, "no external review verdict grant") {
		t.Fatalf("ungranted login = %t %q, want refused with the missing grant", ok, reason)
	}
	if ok, reason := cfg.Allowed("", "acme/widgets", nil); ok || reason == "" {
		t.Fatalf("anonymous caller = %t %q, want refused", ok, reason)
	}
}

// The refusal names the grant that was checked and the scopes it carried, so a
// refused delivery is self-diagnosing.
func TestExternalVerdictRepoScopeRefusalNamesTheGrant(t *testing.T) {
	cfg := ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: []string{"acme/*", "beta/gamma"}}},
	}
	ok, reason := cfg.Allowed("alice", "other/widgets", nil)
	if ok {
		t.Fatal("out-of-scope repo admitted")
	}
	for _, want := range []string{"does not name repository", `"alice"`, `"acme/*"`, `"beta/gamma"`} {
		if !strings.Contains(reason, want) {
			t.Fatalf("refusal %q does not carry %q", reason, want)
		}
	}
}

// Resolution is ordered most-specific first, so the pattern returned is the
// one a reader would expect to have admitted the repository.
func TestExternalVerdictRepoScopeResolutionOrder(t *testing.T) {
	managed := []string{"acme/widgets"}
	all := []string{ExternalVerdictScopeAllRepos, ExternalVerdictScopeManagedRepos, "acme/*", "acme/widgets"}
	if pattern, ok := ExternalVerdictRepoScope(all, "acme/widgets", managed); !ok || pattern != "acme/widgets" {
		t.Fatalf("exact match did not win: %q,%t", pattern, ok)
	}
	if pattern, ok := ExternalVerdictRepoScope(all, "acme/gadgets", managed); !ok || pattern != "acme/*" {
		t.Fatalf("owner wildcard did not win: %q,%t", pattern, ok)
	}
	managedFirst := []string{ExternalVerdictScopeAllRepos, ExternalVerdictScopeManagedRepos}
	if pattern, ok := ExternalVerdictRepoScope(managedFirst, "acme/widgets", managed); !ok || pattern != ExternalVerdictScopeManagedRepos {
		t.Fatalf("@managed did not win over *: %q,%t", pattern, ok)
	}
}

// Validation accepts the scope forms and still refuses anything malformed.
func TestExternalVerdictRepoPatternValid(t *testing.T) {
	cases := []struct {
		pattern string
		want    bool
	}{
		{pattern: "owner/name", want: true},
		{pattern: "Owner/Name", want: true},
		{pattern: "owner/*", want: true},
		{pattern: ExternalVerdictScopeManagedRepos, want: true},
		{pattern: "  @Managed  ", want: true},
		{pattern: ExternalVerdictScopeAllRepos, want: true},
		{pattern: "", want: false},
		{pattern: "name-only", want: false},
		{pattern: "/name", want: false},
		{pattern: "owner/", want: false},
		{pattern: "owner/name/extra", want: false},
		{pattern: "*/name", want: false},
		{pattern: "owner/na*me", want: false},
		{pattern: "@managed/repo", want: false},
		{pattern: "owner/@managed", want: false},
		{pattern: "owner name/repo", want: false},
		{pattern: "**", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			if got := ExternalVerdictRepoPatternValid(tc.pattern); got != tc.want {
				t.Fatalf("ExternalVerdictRepoPatternValid(%q) = %t, want %t", tc.pattern, got, tc.want)
			}
		})
	}
}

// Validate accepts a grant written with scopes instead of an enumeration, and
// refuses a scoped-looking typo at load rather than as a refused review.
func TestExternalVerdictsValidateAcceptsScopes(t *testing.T) {
	ok := ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{
		{Login: "alice", Role: "reviewer", Repos: []string{"acme/*", ExternalVerdictScopeManagedRepos}},
	}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("scoped grant refused: %v", err)
	}
	for _, bad := range []string{"acme/*/x", "*/widgets", "acme/na*me", "@nope"} {
		cfg := ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{
			{Login: "alice", Role: "reviewer", Repos: []string{bad}},
		}}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("Validate accepted malformed scope %q", bad)
		}
	}
}

// The managed set is project.repos qualified with project.org, and a bare
// entry with no org cannot be qualified, so a nil config and an empty project
// both manage nothing.
func TestConfigManagedRepos(t *testing.T) {
	cfg := &Config{Project: ProjectConfig{Org: "acme", Repos: []string{"widgets", "acme/gadgets", " ", "other/thing"}}}
	got := cfg.ManagedRepos()
	want := []string{"acme/widgets", "acme/gadgets", "other/thing"}
	if len(got) != len(want) {
		t.Fatalf("ManagedRepos() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ManagedRepos() = %v, want %v", got, want)
		}
	}
	noOrg := &Config{Project: ProjectConfig{Repos: []string{"widgets"}}}
	if got := noOrg.ManagedRepos(); len(got) != 0 {
		t.Fatalf("bare repo with no org was qualified: %v", got)
	}
	var nilCfg *Config
	if got := nilCfg.ManagedRepos(); got != nil {
		t.Fatalf("nil config managed %v", got)
	}
}
