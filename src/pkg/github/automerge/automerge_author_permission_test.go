package automerge

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A trusted author without write access on a repository is that lane's own
// objection (hivecommons/hive#28162): an operator's approval of the head
// releases it, a contributor lane that trusts the author carries the pull
// request, and only with neither does a person owe the decision.
func TestTrustedAuthorWithoutRepoPermission(t *testing.T) {
	trustedTier := registryTiers(map[string]string{"alice": "trusted"})
	lane := defaultContributorLanePolicy()
	lane.RegistryTiersSufficient = true
	elsewhere := lane
	elsewhere.Repos = map[string]bool{"gadget": true}
	off := lane
	off.Enabled = false
	for _, tc := range []struct {
		name       string
		author     string
		headRepo   string
		anyPerm    bool // require_github_permission: false
		admitHead  string
		tier       ContributorRegistryTierFunc
		lane       ContributorLanePolicy
		wantReason string
		wantMerges int
	}{
		{name: "nobody else trusts them", lane: lane, wantReason: "author-permission-missing"},
		{name: "the contributor lane trusts them", tier: trustedTier, lane: lane, wantReason: trustedAuthorReasonLeftToContributor},
		{name: "their tier is below the lane's", tier: registryTiers(map[string]string{"alice": "contributor"}), lane: lane, wantReason: "author-permission-missing"},
		{name: "the contributor lane is off", tier: trustedTier, lane: off, wantReason: "author-permission-missing"},
		{name: "the contributor lane serves another repository", tier: trustedTier, lane: elsewhere, wantReason: "author-permission-missing"},
		{name: "an approval of this head", lane: lane, admitHead: "sha7", wantMerges: 1},
		{name: "an approval of this head beside a lane that trusts them", tier: trustedTier, lane: lane, admitHead: "sha7", wantMerges: 1},
		{name: "an approval of an older head", lane: lane, admitHead: "sha-old", wantReason: "author-permission-missing"},
		{name: "a fork, nobody else trusts them", headRepo: "alice/widget", anyPerm: true, lane: lane, wantReason: "fork-non-member"},
		{name: "a fork the contributor lane takes", headRepo: "alice/widget", anyPerm: true, tier: trustedTier, lane: lane, wantReason: trustedAuthorReasonLeftToContributor},
		{name: "a fork whose head was approved", headRepo: "alice/widget", anyPerm: true, lane: lane, admitHead: "sha7", wantMerges: 1},
		{name: "an untrusted author", author: "mallory", tier: trustedTier, lane: lane, wantReason: "untrusted-author-role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{author: tc.author, headRepo: tc.headRepo, permission: "read"}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			policy := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger", RequireGitHubPermission: !tc.anyPerm}
			store := stagelabels.NewStore("", nil)
			key := stageKey("acme", "widget", 7)
			store.Observe(key, stagelabels.NeedsDecision, "author-permission-missing")
			if tc.admitHead != "" && !store.NoteAdmission(key, tc.admitHead, stagelabels.OperatorApprovalAdmission("clubanderson"), time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC)) {
				t.Fatal("NoteAdmission refused the stage record")
			}
			engine := newTrustedSweepEngine(api.URL, policy, Options{
				StageStore: store, ContributorRegistryTier: tc.tier,
				ContributorLanePolicy: func() ContributorLanePolicy { return tc.lane },
			})
			_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatal(err)
			}
			if reason != tc.wantReason || fx.merges != tc.wantMerges {
				t.Fatalf("reason=%q merges=%d, want %q/%d", reason, fx.merges, tc.wantReason, tc.wantMerges)
			}
			if tc.wantMerges == 1 && (!strings.Contains(fx.lastComment, stagelabels.OperatorApprovalAdmission("clubanderson")) || strings.Contains(fx.lastComment, "holds role")) {
				t.Fatalf("the merge must name the operator who approved it, not the author's role: %q", fx.lastComment)
			}
		})
	}
}

// A head the trusted-author lane left to the contributor lane has one owner:
// it rides no train of the first lane, and the second lane's hold takes its
// merge-queue entry out although the author is also a trusted one.
func TestLeftToContributorLaneHasOneOwner(t *testing.T) {
	c, f, pr, _ := nativeQueueEngine()
	c.trustedAuthorizer = func(string, string) TrustedAuthorDecision {
		return TrustedAuthorDecision{Allowed: true, Role: "merger"}
	}
	c.trustedAuthorPolicy = func() TrustedAuthorPolicy { return TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"} }
	f.state.IsInMergeQueue = true
	f.state.MergeQueueEntry = queueEntry(testHiveAppBotLogin)
	pr.User = &gh.User{Login: gh.Ptr("alice")}
	pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha7")}

	hold := func() {
		c.reconcileNativeQueueGate(context.Background(), stageLaneContributor, "acme", "widget", pr, contributorLaneReasonSentinelBlocked)
	}
	hold()
	if f.dequeues != 0 {
		t.Fatal("the trusted-author lane owns the entry: the contributor lane must not withdraw it")
	}
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 7, "sha6", trustedAuthorReasonLeftToContributor)
	if hold(); f.dequeues != 0 || c.leftToContributorLane("acme", "widget", 7, "sha7") {
		t.Fatal("a hand-off of an older head says nothing about this one")
	}
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 7, "sha7", trustedAuthorReasonLeftToContributor)
	if !c.leftToContributorLane("acme", "widget", 7, "sha7") {
		t.Fatal("the hand-off must be remembered for the head")
	}
	if hold(); f.dequeues != 1 {
		t.Fatalf("dequeues=%d, want the contributor lane to withdraw the entry it owns", f.dequeues)
	}
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 7, "sha7", "")
	if c.leftToContributorLane("acme", "widget", 7, "sha7") {
		t.Fatal("a head the trusted-author lane takes again is not left to the other lane")
	}
}

// The merge relay admits a trusted author by role and does not ask GitHub for
// the author's permission, whatever require_github_permission says. The sweep
// does ask. The difference is known and is the owner's to settle
// (hivecommons/hive#28162); this test makes a change to it visible. The
// fixture fails on a permission read.
func TestRelayDoesNotAskForTheAuthorsRepoPermission(t *testing.T) {
	fx := validContributorFixture()
	fx.author = "operator"
	policy := defaultContributorLanePolicy()
	policy.Enabled = false
	engine, _ := relayGateEngine(t, &fx, policy, Options{
		TrustedAuthorPolicy: func() TrustedAuthorPolicy {
			return TrustedAuthorPolicy{Enabled: true, RequireRole: "merger", RequireGitHubPermission: true}
		},
		TrustedAuthorizer: func(login, _ string) TrustedAuthorDecision {
			return TrustedAuthorDecision{Allowed: login == "operator", Role: "owner"}
		},
	})
	if refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7"); err != nil || refusal != "" {
		t.Fatalf("refusal = %q, err = %v; want the relay's current pass-through", refusal, err)
	}
}
