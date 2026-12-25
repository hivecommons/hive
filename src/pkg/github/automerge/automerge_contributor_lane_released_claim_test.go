package automerge

import (
	"context"
	"testing"
	"time"
)

// When a contributor's claim is released, the hive rewrites its claim comment
// and the hive:claim marker becomes a hive:release marker. The author did hold
// the issue, so the refusal names their tier, not a missing claim
// (hivecommons/hive#26966). A released claim never admits a pull request.
func TestContributorLaneReleasedClaimNamesTheTier(t *testing.T) {
	released := func(who, kind string) string {
		return "<!-- hive:issue-claim-ledger -->\n<!-- hive:release who=" + who + " kind=" + kind +
			" reason=task_completed:_shipped at=2026-10-15T11:00:00Z -->\nReleased."
	}
	for _, tc := range []struct {
		name       string
		body       string
		commenter  string
		tier       string
		wantReason string
	}{
		{name: "author's released claim", body: released(contributorLaneTestAuthor, "contributor"), commenter: testHiveAppBotLogin, tier: "contributor", wantReason: contributorLaneReasonClaimTier},
		{name: "someone else's released claim", body: released("someoneelse", "contributor"), commenter: testHiveAppBotLogin, tier: "contributor", wantReason: contributorLaneReasonNoClaim},
		{name: "released claim of another kind", body: released(contributorLaneTestAuthor, "human"), commenter: testHiveAppBotLogin, tier: "contributor", wantReason: contributorLaneReasonNoClaim},
		{name: "release marker not written by the hive", body: released(contributorLaneTestAuthor, "contributor"), commenter: "someone", tier: "contributor", wantReason: contributorLaneReasonNoClaim},
		{name: "author has no registry tier", body: released(contributorLaneTestAuthor, "contributor"), commenter: testHiveAppBotLogin, wantReason: contributorLaneReasonNoClaim},
		{name: "trusted tier with the registry route off", body: released(contributorLaneTestAuthor, "contributor"), commenter: testHiveAppBotLogin, tier: "trusted", wantReason: contributorLaneReasonNoClaim},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.issueComments = []map[string]any{{"id": 1, "user": map[string]string{"login": tc.commenter}, "body": tc.body}}
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.RegistryTiersSufficient = false
			tiers := map[string]string{}
			if tc.tier != "" {
				tiers[contributorLaneTestAuthor] = tc.tier
			}
			clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(api.URL, policy, clock, Options{ContributorRegistryTier: registryTiers(tiers), ContributorSoak: soakedTracker(clock)})
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatal(err)
			}
			if reason != tc.wantReason || fx.merges != 0 {
				t.Errorf("%s: reason = %q, merges = %d; want %q, 0", tc.name, reason, fx.merges, tc.wantReason)
			}
		})
	}
}
