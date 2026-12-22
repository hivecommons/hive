package config

import (
	"reflect"
	"strings"
	"testing"
)

// hivecommons/hive#26099, measured on a live hive: the reviewer's verdict
// grant enumerated 8 repositories while the hive managed 16, so up to 32 PRs
// in the other 8 were withheld from the reviewer lane as review_not_granted
// until the list was edited by hand, and nothing reported the gap.
//
// A grant with no repos now means "every repository this hive manages",
// resolved when the grant is used. An explicit list still means exactly that
// list, and the gap between it and the managed set is reported.

func defaultScopeGrantConfig(repos []string) ExternalVerdictsConfig {
	return ExternalVerdictsConfig{
		Enabled: true,
		Grants:  []ExternalVerdictGrant{{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: repos}},
	}
}

func TestExternalVerdictGrantWithNoReposCoversEveryManagedRepo(t *testing.T) {
	for name, repos := range map[string][]string{"omitted": nil, "empty list": {}} {
		t.Run(name, func(t *testing.T) {
			cfg := defaultScopeGrantConfig(repos)
			if err := cfg.Validate(); err != nil {
				t.Fatalf("a grant with no repos must load: %v", err)
			}
			managed := []string{"acme/widgets", "acme/gadgets"}
			for _, repo := range managed {
				if ok, reason := cfg.Allowed("alice", repo, managed); !ok {
					t.Errorf("managed repository %q refused: %s", repo, reason)
				}
			}

			// A repository the hive starts managing after the grant was
			// written is covered with no grant edit.
			if ok, _ := cfg.Allowed("alice", "acme/later", managed); ok {
				t.Fatal("a repository the hive does not manage yet was admitted")
			}
			managed = append(managed, "acme/later")
			if ok, reason := cfg.Allowed("alice", "acme/later", managed); !ok {
				t.Fatalf("a repository added to the hive later was refused: %s", reason)
			}
		})
	}
}

// The default is bounded to the hive's own managed set: it is @managed, never
// *, so it never reaches a repository the hive does not manage, and it admits
// nothing when the managed set is empty.
func TestExternalVerdictGrantWithNoReposNeverLeavesTheManagedSet(t *testing.T) {
	cfg := defaultScopeGrantConfig(nil)
	managed := []string{"acme/widgets"}
	ok, reason := cfg.Allowed("alice", "elsewhere/secrets", managed)
	if ok {
		t.Fatal("a defaulted grant admitted a repository the hive does not manage")
	}
	if !strings.Contains(reason, "covers only the repositories this hive manages") || !strings.Contains(reason, `"elsewhere/secrets"`) {
		t.Errorf("refusal does not explain the bound: %q", reason)
	}
	if ok, reason := cfg.Allowed("alice", "acme/widgets", nil); ok || !strings.Contains(reason, "empty managed set") {
		t.Errorf("a defaulted grant against an empty managed set = %t %q, want a refusal naming the empty set", ok, reason)
	}
	// The default widens the repositories only: another login is still
	// ungranted, and a grant for another role is still refused.
	if ok, _ := cfg.Allowed("mallory", "acme/widgets", managed); ok {
		t.Error("a defaulted grant admitted a login it does not name")
	}
	wrongRole := ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Login: "alice", Role: "scanner"}}}
	if ok, _ := wrongRole.Allowed("alice", "acme/widgets", managed); ok {
		t.Error("a defaulted grant for another role admitted a verdict")
	}
	if err := wrongRole.Validate(); err == nil {
		t.Error("a grant with no repos and a wrong role must still be refused at load")
	}
	if err := (ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{{Role: ExternalVerdictRoleReviewer}}}).Validate(); err == nil {
		t.Error("a grant with no repos and no login must still be refused at load")
	}
	if got := (ExternalVerdictGrant{}).EffectiveRepos(); !reflect.DeepEqual(got, []string{ExternalVerdictScopeManagedRepos}) {
		t.Errorf("EffectiveRepos of a grant with no repos = %v, want [%s]", got, ExternalVerdictScopeManagedRepos)
	}
}

// An explicit list is never widened: it means exactly what it lists, and the
// refusal for a managed repository it leaves out says how to fix the grant.
func TestExternalVerdictGrantExplicitListIsUnchanged(t *testing.T) {
	cfg := defaultScopeGrantConfig([]string{"acme/widgets"})
	managed := []string{"acme/widgets", "acme/gadgets"}
	if ok, reason := cfg.Allowed("alice", "acme/widgets", managed); !ok {
		t.Fatalf("the listed repository was refused: %s", reason)
	}
	ok, reason := cfg.Allowed("alice", "acme/gadgets", managed)
	if ok {
		t.Fatal("an explicit list admitted a managed repository it does not name")
	}
	for _, want := range []string{"does not name repository", `this hive manages "acme/gadgets"`, `["@managed"]`, "omit repos"} {
		if !strings.Contains(reason, want) {
			t.Errorf("drift refusal %q does not contain %q", reason, want)
		}
	}
	// A repository that is neither listed nor managed gets no fix-it hint:
	// there is nothing to add that the hive serves.
	if _, reason := cfg.Allowed("alice", "elsewhere/x", managed); strings.Contains(reason, "this hive manages") {
		t.Errorf("an unmanaged repository was described as managed: %q", reason)
	}
	if got := cfg.Grants[0].EffectiveRepos(); !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Errorf("EffectiveRepos of an explicit list = %v, want the list itself", got)
	}
}

// A list that carries entries is used as written, so blank entries are a
// malformed list (refused at load, matching nothing at run time), not an
// omitted one that would take the managed default.
func TestExternalVerdictGrantBlankEntriesDoNotTakeTheDefault(t *testing.T) {
	cfg := defaultScopeGrantConfig([]string{" "})
	if err := cfg.Validate(); err == nil {
		t.Fatal("a repos list holding only a blank entry must be refused at load")
	}
	if ok, _ := cfg.Allowed("alice", "acme/widgets", []string{"acme/widgets"}); ok {
		t.Fatal("a blank repos entry widened the grant to the managed set")
	}
}

func TestExternalVerdictsValidateRefusesTwoDefaultedGrantsForOneLogin(t *testing.T) {
	cfg := ExternalVerdictsConfig{Enabled: true, Grants: []ExternalVerdictGrant{
		{Login: "alice", Role: ExternalVerdictRoleReviewer},
		{Login: "ALICE", Role: ExternalVerdictRoleReviewer},
	}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate grant") {
		t.Fatalf("two grants with no repos for one login = %v, want a duplicate refusal", err)
	}
	// A defaulted grant and a written @managed one are the same grant.
	cfg.Grants[1].Repos = []string{ExternalVerdictScopeManagedRepos}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate grant") {
		t.Fatalf("a defaulted and a written @managed grant for one login = %v, want a duplicate refusal", err)
	}
	// Two logins may each hold one.
	cfg.Grants[1] = ExternalVerdictGrant{Login: "bob", Role: ExternalVerdictRoleReviewer}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("one defaulted grant per login must load: %v", err)
	}
}

func TestExternalVerdictGrantUncoveredManagedRepos(t *testing.T) {
	managed := []string{"acme/widgets", "acme/gadgets", "other/tool", "Acme/Widgets", " "}
	cases := []struct {
		name      string
		repos     []string
		want      []string
		coversAll bool
	}{
		{name: "no repos follows the managed set", repos: nil, want: []string{}, coversAll: true},
		{name: "@managed follows the managed set", repos: []string{ExternalVerdictScopeManagedRepos}, want: []string{}, coversAll: true},
		{name: "* reaches everything", repos: []string{ExternalVerdictScopeAllRepos}, want: []string{}, coversAll: true},
		{name: "an explicit list leaves the rest uncovered", repos: []string{"ACME/widgets"}, want: []string{"acme/gadgets", "other/tool"}},
		{name: "owner/* covers that owner only", repos: []string{"acme/*"}, want: []string{"other/tool"}},
		{name: "a list naming every managed repo has no gap but can still drift", repos: []string{"acme/widgets", "acme/gadgets", "other/tool"}, want: []string{}},
		{name: "a repo outside the managed set covers nothing managed", repos: []string{"elsewhere/x"}, want: []string{"acme/widgets", "acme/gadgets", "other/tool"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			grant := ExternalVerdictGrant{Login: "alice", Role: ExternalVerdictRoleReviewer, Repos: tc.repos}
			if got := grant.UncoveredManagedRepos(managed); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("UncoveredManagedRepos = %v, want %v", got, tc.want)
			}
			if got := grant.CoversAllManagedRepos(); got != tc.coversAll {
				t.Errorf("CoversAllManagedRepos = %t, want %t", got, tc.coversAll)
			}
		})
	}
	if got := (ExternalVerdictGrant{Repos: []string{"acme/widgets"}}).UncoveredManagedRepos(nil); got == nil || len(got) != 0 {
		t.Errorf("UncoveredManagedRepos with no managed set = %#v, want an empty non-nil list", got)
	}
}
