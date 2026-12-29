package automerge

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The lanes leave their answer about a pull request's author on its stage
// record, whatever else still holds the merge, and only for an author they
// accept (hivecommons/hive#27991).
func TestLanesRecordTheAuthorTheyAccept(t *testing.T) {
	key := stageKey("acme", "widget", 7)
	accepted := func(e *Engine) bool {
		rec, _ := e.stageStoreOrShared().Get(key)
		return rec.LaneAcceptsAuthor("sha7", e.now())
	}
	for _, tc := range []struct {
		name       string
		author     string
		permission string
		require    bool
		want       bool
	}{
		{name: "trusted role", want: true},
		{name: "trusted role with write access", permission: "write", require: true, want: true},
		{name: "trusted role without write access", permission: "read", require: true},
		{name: "no role", author: "mallory"},
	} {
		t.Run("trusted-author/"+tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{author: tc.author, permission: tc.permission}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			srv := newDecisionFront(t, api.URL, &decisionFront{files: []string{"src/a.go"}})
			defer srv.Close()
			engine, policy := newDecisionTrustedEngine(srv.URL, decisionGateOn())
			policy.RequireGitHubPermission = tc.require
			// The review is not in: the merge waits, the answer does not.
			engine.SetReviewGate(&ReviewGate{
				Mode:    func() string { return ReviewGateModeEnforce },
				Verdict: func(string, int, string) ReviewGateVerdict { return reviewGateNoBundle },
			})
			engine.stageStore.Observe(key, stagelabels.ReviewPending, "check-pending")
			if _, _, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy); err != nil {
				t.Fatal(err)
			}
			if fx.merges != 0 || accepted(engine) != tc.want {
				t.Fatalf("merges = %d, accepted = %v; want 0 / %v", fx.merges, accepted(engine), tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		tier string
		want bool
	}{{"registry tier trusted", "trusted", true}, {"registry tier newcomer", "newcomer", false}} {
		t.Run("contributor-lane/"+tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.issueComments = nil // no claim marker: the registry alone decides
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.RegistryTiersSufficient = true
			engine := newContributorLaneEngine(api.URL, policy, clock0(), Options{
				StageStore:              stagelabels.NewStore("", nil),
				ContributorRegistryTier: func(string) (string, bool) { return tc.tier, true },
				ContributorLaneVerdict:  func(string, int, string) ContributorLaneVerdict { return ContributorLaneVerdict{Configured: true} },
			})
			engine.stageStore.Observe(key, stagelabels.ReviewPending, "check-pending")
			if _, _, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy); err != nil {
				t.Fatal(err)
			}
			if fx.merges != 0 || accepted(engine) != tc.want {
				t.Fatalf("merges = %d, accepted = %v; want 0 / %v", fx.merges, accepted(engine), tc.want)
			}
		})
	}
}
