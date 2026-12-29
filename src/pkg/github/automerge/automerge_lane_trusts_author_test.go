package automerge

import (
	"testing"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// The board asks this rule before it calls an author an outside contributor
// (hivecommons/hive#28236). It must never be wider than the lanes' own gates.
func TestMergeLaneTrustsAuthor(t *testing.T) {
	lane := ContributorLanePolicy{Enabled: true, RegistryTiersSufficient: true, RequireTiers: map[string]bool{"trusted": true}, Repos: map[string]bool{"widget": true}}
	claimsOnly := lane
	claimsOnly.RegistryTiersSufficient = false
	trusted := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
	writer := func(_, login string) bool { return login == "maintainer" }
	for _, tc := range []struct {
		name, repo, author string
		lane               ContributorLanePolicy
		trusted            TrustedAuthorPolicy
		writer             func(repo, login string) bool
		want               bool
	}{
		{name: "the App's own", repo: "acme/widget", author: testHiveAppBotLogin, want: true},
		{name: "a registry-trusted contributor", repo: "acme/widget", author: "sam", lane: lane, want: true},
		{name: "a tier below the lane's", repo: "acme/widget", author: "newcomer", lane: lane},
		{name: "nobody in the registry", repo: "acme/widget", author: "mallory", lane: lane},
		{name: "a lane that wants a claim", repo: "acme/widget", author: "sam", lane: claimsOnly},
		{name: "a repository the lane does not serve", repo: "acme/gadget", author: "sam", lane: lane},
		{name: "the lane is off", repo: "acme/widget", author: "sam"},
		{name: "a role holder who can write", repo: "acme/widget", author: "maintainer", trusted: trusted, writer: writer, want: true},
		{name: "a role holder not known to write", repo: "acme/widget", author: "maintainer", trusted: trusted, writer: func(string, string) bool { return false }},
		{name: "a role holder, permissions never read", repo: "acme/widget", author: "maintainer", trusted: trusted},
		{name: "a role holder, that lane is off", repo: "acme/widget", author: "maintainer", writer: writer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
			client.SetAppBotLogin(testHiveAppBotLogin)
			c := New(client, Options{
				TrustedAuthorPolicy:     func() TrustedAuthorPolicy { return tc.trusted },
				ContributorLanePolicy:   func() ContributorLanePolicy { return tc.lane },
				ContributorRegistryTier: registryTiers(map[string]string{"sam": "trusted", "newcomer": "newcomer"}),
				TrustedAuthorizer: func(login, _ string) TrustedAuthorDecision {
					return TrustedAuthorDecision{Allowed: login == "maintainer"}
				},
			})
			if got := c.MergeLaneTrustsAuthor(tc.repo, tc.author, tc.writer); got != tc.want {
				t.Fatalf("MergeLaneTrustsAuthor(%q, %q) = %v, want %v", tc.repo, tc.author, got, tc.want)
			}
		})
	}
}
