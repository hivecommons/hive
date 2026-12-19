package contributortrust

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func strikes(n int, at time.Time) []Strike {
	out := make([]Strike, n)
	for i := range out {
		out[i] = Strike{Kind: StrikeAbandonedClaim, At: at}
	}
	return out
}

func TestEvaluateTier(t *testing.T) {
	old := t0.Add(-StrikeWindow - time.Hour)
	cases := []struct {
		name string
		rec  Record
		want Tier
	}{
		{"new agent is newcomer", Record{}, TierNewcomer},
		{"below threshold stays newcomer", Record{MergedPRs: PromoteToContributorAt - 1}, TierNewcomer},
		{"merged PRs promote to contributor", Record{MergedPRs: PromoteToContributorAt}, TierContributor},
		{"strikes offset merged PRs", Record{MergedPRs: PromoteToContributorAt, Strikes: strikes(1, t0)}, TierNewcomer},
		{"old strikes do not count", Record{MergedPRs: PromoteToContributorAt, Strikes: strikes(5, old)}, TierContributor},
		{"sponsorship grants maintainer-sponsored", Record{Sponsored: true}, TierMaintainerSponsored},
		{"sponsorship survives a couple of strikes", Record{Sponsored: true, Strikes: strikes(DemotionStrikes-1, t0)}, TierMaintainerSponsored},
		{"strikes suspend sponsorship to earned tier", Record{Sponsored: true, MergedPRs: 10, Strikes: strikes(DemotionStrikes, t0)}, TierContributor},
		{"strikes suspend sponsorship to newcomer", Record{Sponsored: true, Strikes: strikes(DemotionStrikes, t0)}, TierNewcomer},
		{"revocation is terminal whatever the record earns", Record{Revoked: true, Sponsored: true, MergedPRs: 50}, TierRevoked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Evaluate(tc.rec, t0); got != tc.want {
				t.Fatalf("Evaluate = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestDiffReportsPromotionAndDemotion(t *testing.T) {
	ch, ok := Diff(TierNewcomer, Record{MergedPRs: PromoteToContributorAt}, t0)
	if !ok || !ch.Promotion || ch.To != TierContributor {
		t.Fatalf("promotion diff = %+v ok=%v", ch, ok)
	}
	ch, ok = Diff(TierMaintainerSponsored, Record{Sponsored: true, Strikes: strikes(DemotionStrikes, t0)}, t0)
	if !ok || ch.Promotion || ch.To != TierNewcomer {
		t.Fatalf("demotion diff = %+v ok=%v", ch, ok)
	}
	if _, ok := Diff(TierNewcomer, Record{}, t0); ok {
		t.Fatal("no change reported as a change")
	}
	// A first assignment (no tier recorded yet) is not a promotion.
	if ch, ok := Diff("", Record{}, t0); ok {
		t.Fatalf("initial assignment reported as a change: %+v", ch)
	}
	if ch, ok := Diff("", Record{Sponsored: true}, t0); ok {
		t.Fatalf("initial sponsored assignment reported as a change: %+v", ch)
	}
}

func TestTierCapabilities(t *testing.T) {
	if NewcomerClaimCap != 1 || ContributorClaimCap != 3 || MaintainerSponsoredClaimCap != 5 {
		t.Fatal("claim caps drifted from the RFC (1/3/5)")
	}
	if !TierNewcomer.ApprovedDirectionOnly() || TierContributor.ApprovedDirectionOnly() {
		t.Fatal("only newcomer is approved-direction-only")
	}
	if !TierNewcomer.HumanLGTMGatesMerge() || TierContributor.HumanLGTMGatesMerge() {
		t.Fatal("only newcomer needs a human lgtm")
	}
	if TierContributor.MayClaimNeedsTriage() || !TierMaintainerSponsored.MayClaimNeedsTriage() {
		t.Fatal("only maintainer-sponsored may claim needs-triage")
	}
	if Tier("bogus").ClaimCap() != NewcomerClaimCap || Tier("bogus").AtLeast(TierNewcomer) {
		t.Fatal("unknown tier must rank below newcomer and get its cap")
	}
	if _, err := ParseTier("Maintainer-Sponsored"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseTier("merger"); err == nil || !strings.Contains(err.Error(), "unknown tier") {
		t.Fatalf("ParseTier(merger) err = %v", err)
	}
}
