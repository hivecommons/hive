package main

import (
	"strings"
	"testing"
)

// TestRedTeamBindMergeAuthzBindsRepoOwner covers #29553: the merge relay's
// F4 target binding keys on the full owner/repo, so an eligible
// hivecommons/hive#42 never authorizes another owner's same-named repo,
// while the bare request form still resolves to the hive's own org.
func TestRedTeamBindMergeAuthzBindsRepoOwner(t *testing.T) {
	const goodSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	writeEligibleFixture(t, `{
		"merge_eligible": [
			{"number": 42, "repo": "hivecommons/hive", "head_sha": "`+goodSHA+`"}
		]
	}`)
	allow := func(string, int, string) error { return nil }
	org := func() string { return "hivecommons" }
	authz := bindMergeAuthzForOrg(allow, org)

	for _, repo := range []string{"hivecommons/hive", "hive", "HiveCommons/hive"} {
		if err := authz("guide", 1001, repo, 42, goodSHA); err != nil {
			t.Errorf("in-org request %q refused: %v", repo, err)
		}
	}
	for _, repo := range []string{"other-owner/hive", "other-owner/hivecommons/hive", "hivecommons/other/hive", "/hive", "hivecommons/"} {
		err := authz("guide", 1001, repo, 42, goodSHA)
		if err == nil {
			t.Errorf("request %q authorized by hivecommons/hive#42", repo)
			continue
		}
		if !strings.Contains(err.Error(), "merge-eligible list") {
			t.Errorf("request %q: denial should name the eligible list, got %v", repo, err)
		}
	}

	// The legacy org-less wrapper keeps the owner binding for qualified requests.
	if err := bindMergeAuthz(allow)("guide", 1001, "other-owner/hive", 42, goodSHA); err == nil {
		t.Error("org-less authorizer let another owner's same-named repo through")
	}
	// A bare request against a hive of another org resolves to that org.
	if err := bindMergeAuthzForOrg(allow, func() string { return "other-owner" })("guide", 1001, "hive", 42, goodSHA); err == nil {
		t.Error("bare request resolved against org other-owner matched hivecommons/hive")
	}
}

// TestMergeTargetEligibleIn_OwnerResolution covers the owner key's edge
// cases: a nested forge path matches only itself, and a bare request with no
// org to resolve against is authorized only when one owner is listed for it.
func TestMergeTargetEligibleIn_OwnerResolution(t *testing.T) {
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	writeEligibleFixture(t, `{
		"merge_eligible": [
			{"number": 42, "repo": "hivecommons/hive", "head_sha": "`+sha+`"},
			{"number": 7, "repo": "group/sub/app", "head_sha": "`+sha+`"},
			{"number": 9, "repo": "owner-a/tool", "head_sha": "`+sha+`"},
			{"number": 9, "repo": "owner-b/tool", "head_sha": "`+sha+`"},
			{"number": 11, "repo": "local", "head_sha": "`+sha+`"}
		]
	}`)
	tests := []struct {
		name, org, repo string
		number          int
		want            bool
		reason          string
	}{
		{"nested path matches itself", "hivecommons", "group/sub/app", 7, true, ""},
		{"nested path of another namespace refused", "hivecommons", "other/sub/app", 7, false, "owner"},
		{"bare unique owner without org", "", "hive", 42, true, ""},
		{"bare ambiguous owner without org", "", "tool", 9, false, "more than one owner"},
		{"qualified picks its own owner among colliding names", "", "owner-b/tool", 9, true, ""},
		{"bare entry qualified by org", "hivecommons", "hivecommons/local", 11, true, ""},
		{"bare entry not matched by another owner", "hivecommons", "other/local", 11, false, "owner"},
		{"unresolvable spelling refused", "hivecommons", "hivecommons//hive", 42, false, "does not resolve"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := mergeTargetEligibleIn(tt.org, tt.repo, tt.number, sha)
			if got != tt.want || !strings.Contains(reason, tt.reason) {
				t.Errorf("mergeTargetEligibleIn(%q, %q, %d) = %v, %q; want %v with reason containing %q", tt.org, tt.repo, tt.number, got, reason, tt.want, tt.reason)
			}
		})
	}
}
