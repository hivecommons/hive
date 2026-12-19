// Package contributortrust is the server-side trust and anti-abuse policy for
// the contributor MCP (#25287, part of the #25283 RFC): the door external
// agents use to claim and submit Hive tasks.
//
// It decides, for one request from one external agent identity, whether the
// action is allowed under the agent's trust tier, its claim and filing caps,
// the per-agent and per-repository kill switch, and the public-endpoint rate
// limits, and it records every decision in a queryable audit log. It is
// store-agnostic and performs no GitHub writes: the MCP server asks Authorize
// before every mutation and only writes when the decision allows it.
//
// The tiers are the contributor MCP's own three-rung ladder, not the
// contributor-relay ladder in src/docs/contributor-trust-and-roles.md. The
// two share the names newcomer and contributor because the rungs mean the
// same thing (self-registered entry, earned by merged work), but they are
// computed from different records: the relay promotes a person after five
// completed tasks, the MCP promotes an agent at PromoteToContributorAt merged
// PRs net of strikes. The relay's operator-granted rungs (trusted, merger,
// advisor) have one counterpart here, maintainer-sponsored; FromRegistryTier
// is the mapping an integrator must use, since ParseTier rejects them. No
// tier grants merge, publish, signing or production authority; those actions
// are refused for every tier.
package contributortrust

import (
	"fmt"
	"strings"
	"time"
)

// Tier is an external agent's trust tier.
type Tier string

const (
	// TierNewcomer is the entry tier: one claim at a time, approved-direction
	// issues only, and a human lgtm gates the merge of what it submits.
	TierNewcomer Tier = "newcomer"

	// TierContributor is earned by merged PRs: up to three concurrent claims
	// and the normal review path.
	TierContributor Tier = "contributor"

	// TierMaintainerSponsored is granted by a maintainer for a sponsor's
	// agent: up to five concurrent claims and the right to claim a
	// needs-triage issue with an explanatory note.
	TierMaintainerSponsored Tier = "maintainer-sponsored"

	// TierRevoked is terminal and sits off the ladder: a maintainer revoked
	// the agent (or its sponsor's registry entry). It ranks below every
	// ladder tier and the policy refuses it every mutating tool except the
	// wind-down ones, so it grants nothing. ParseTier does not accept it;
	// it comes only from FromRegistryTier or from Record.Revoked.
	TierRevoked Tier = "revoked"
)

// Tiers lists every tier from least to most trusted.
var Tiers = []Tier{TierNewcomer, TierContributor, TierMaintainerSponsored}

// Claim caps per tier (concurrent open claims), from the RFC.
const (
	NewcomerClaimCap            = 1
	ContributorClaimCap         = 3
	MaintainerSponsoredClaimCap = 5
)

// Promotion and demotion thresholds. See src/docs/contributor-mcp-trust.md
// for the rules in prose; the constants here are the single source of the
// numbers.
const (
	// PromoteToContributorAt is the net standing (merged PRs minus strikes)
	// at which a newcomer becomes a contributor.
	PromoteToContributorAt = 3

	// DemotionStrikes is the number of strikes (abandoned claims plus red
	// submissions) inside StrikeWindow that suspends a maintainer
	// sponsorship and drops the agent to the tier its net standing earns.
	DemotionStrikes = 3

	// StrikeWindow is how long an abandoned claim or a red submission counts
	// against the agent.
	StrikeWindow = 30 * 24 * time.Hour
)

// ParseTier returns the tier named by s (case-insensitive) or an error.
func ParseTier(s string) (Tier, error) {
	t := Tier(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range Tiers {
		if t == known {
			return t, nil
		}
	}
	return "", fmt.Errorf("contributortrust: unknown tier %q (want one of %s)", s, tierNames())
}

func tierNames() string {
	names := make([]string, len(Tiers))
	for i, t := range Tiers {
		names[i] = string(t)
	}
	return strings.Join(names, ", ")
}

// FromRegistryTier maps a contributor-relay trust_tier
// (src/docs/contributor-trust-and-roles.md) onto the MCP ladder: newcomer
// and contributor map to their namesakes; the operator-granted rungs
// trusted, merger and advisor map to maintainer-sponsored, because each is a
// grant a maintainer made for that account; revoked maps to TierRevoked,
// which the policy refuses every write, because a revoked contributor is
// never approved. Anything else, including an empty or unknown value, is
// newcomer with ok false: the integrator should treat that as a malformed
// registry entry rather than as a grant.
func FromRegistryTier(s string) (tier Tier, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(TierRevoked):
		return TierRevoked, true
	case string(TierNewcomer):
		return TierNewcomer, true
	case string(TierContributor):
		return TierContributor, true
	case "trusted", "merger", "advisor", string(TierMaintainerSponsored):
		return TierMaintainerSponsored, true
	}
	return TierNewcomer, false
}

// Rank orders tiers: higher is more trusted. Unknown tiers rank below
// newcomer so a malformed tier never gains anything.
func (t Tier) Rank() int {
	for i, known := range Tiers {
		if t == known {
			return i + 1
		}
	}
	return 0
}

// AtLeast reports whether t is as trusted as min or more.
func (t Tier) AtLeast(min Tier) bool { return t.Rank() >= min.Rank() }

// ClaimCap is the maximum number of concurrent open claims the tier allows.
// An unknown tier gets the newcomer cap.
func (t Tier) ClaimCap() int {
	switch t {
	case TierContributor:
		return ContributorClaimCap
	case TierMaintainerSponsored:
		return MaintainerSponsoredClaimCap
	}
	return NewcomerClaimCap
}

// ApprovedDirectionOnly reports whether the tier may only claim issues that
// carry the approved-direction label.
func (t Tier) ApprovedDirectionOnly() bool { return !t.AtLeast(TierContributor) }

// HumanLGTMGatesMerge reports whether a human lgtm is required before a PR
// this tier submitted may merge.
func (t Tier) HumanLGTMGatesMerge() bool { return !t.AtLeast(TierContributor) }

// MayClaimNeedsTriage reports whether the tier may claim a needs-triage
// issue (with a note).
func (t Tier) MayClaimNeedsTriage() bool { return t.AtLeast(TierMaintainerSponsored) }

// MayClaimSensitive reports whether the tier may claim an issue labelled
// needs-human or security.
func (t Tier) MayClaimSensitive() bool { return t.AtLeast(TierMaintainerSponsored) }

// Strike is one event that counts against an agent's standing.
type Strike struct {
	// Kind is StrikeAbandonedClaim or StrikeRedSubmission.
	Kind StrikeKind
	// At is when it happened.
	At time.Time
}

// StrikeKind names what the agent did wrong.
type StrikeKind string

const (
	// StrikeAbandonedClaim is a claim that expired or was reaped without a
	// release, a blocked report or a submission.
	StrikeAbandonedClaim StrikeKind = "abandoned-claim"

	// StrikeRedSubmission is a submitted PR whose required checks were red
	// when the agent handed it over.
	StrikeRedSubmission StrikeKind = "red-submission"
)

// Record is what the tier is computed from: the agent's history as the MCP
// server stores it. The zero value is a brand-new agent.
type Record struct {
	// MergedPRs is how many PRs the agent submitted that merged.
	MergedPRs int

	// Strikes are the agent's abandoned claims and red submissions. Only
	// those inside StrikeWindow of the evaluation time count.
	Strikes []Strike

	// Sponsored is set when a maintainer granted the agent the
	// maintainer-sponsored tier. A grant is suspended, not revoked, while the
	// agent has DemotionStrikes or more recent strikes.
	Sponsored bool

	// Revoked is set when a maintainer revoked the agent. It is terminal:
	// Evaluate returns TierRevoked whatever else the record holds, and
	// neither merged PRs nor ageing strikes lift it.
	Revoked bool
}

// RecentStrikes counts the strikes inside StrikeWindow of now.
func (r Record) RecentStrikes(now time.Time) int {
	n := 0
	cutoff := now.Add(-StrikeWindow)
	for _, s := range r.Strikes {
		if !s.At.Before(cutoff) {
			n++
		}
	}
	return n
}

// NetStanding is merged PRs minus recent strikes; it can go negative.
func (r Record) NetStanding(now time.Time) int {
	return r.MergedPRs - r.RecentStrikes(now)
}

// Evaluate returns the tier the record earns at now. The rules, in order:
//
//  0. A revoked agent is TierRevoked.
//  1. A sponsored agent with fewer than DemotionStrikes recent strikes is
//     maintainer-sponsored.
//  2. Otherwise the tier follows net standing: PromoteToContributorAt or
//     more is contributor, anything less is newcomer.
//
// Because strikes age out of StrikeWindow, a demotion is temporary: the agent
// regains its tier once the strikes expire or enough PRs merge to outweigh
// them. Promotion never requires an operator except for the sponsorship grant
// itself, and no evaluation grants more than maintainer-sponsored.
func Evaluate(r Record, now time.Time) Tier {
	if r.Revoked {
		return TierRevoked
	}
	if r.Sponsored && r.RecentStrikes(now) < DemotionStrikes {
		return TierMaintainerSponsored
	}
	if r.NetStanding(now) >= PromoteToContributorAt {
		return TierContributor
	}
	return TierNewcomer
}

// TierChange describes a promotion or a demotion between two evaluations.
type TierChange struct {
	From, To Tier
	// Promotion is true when To outranks From.
	Promotion bool
}

// Diff reports the change between a previously recorded tier and the one the
// record earns now; ok is false when nothing changed. An unknown previous
// tier (the zero value for an agent evaluated for the first time) is no
// change either: a first assignment is not a promotion. Revoked is a known
// previous tier, so a maintainer restoring an agent is logged.
func Diff(previous Tier, r Record, now time.Time) (change TierChange, ok bool) {
	next := Evaluate(r, now)
	if next == previous || (previous.Rank() == 0 && previous != TierRevoked) {
		return TierChange{}, false
	}
	return TierChange{From: previous, To: next, Promotion: next.Rank() > previous.Rank()}, true
}
