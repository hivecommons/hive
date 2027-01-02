package config

import (
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// ClaimsConfig is `governor.claims` (hivecommons/hive#8380): whether the hive
// recognises and posts ISSUE CLAIMS — the visible, expiring "I am working on
// this" marker on an issue that covers the window before a PR exists.
//
// Off by default. With Enabled false the hive reads no claim markers, posts
// none, withholds nothing on their account and emits no claim fields on any
// listing: an absent block is zero behaviour change.
type ClaimsConfig struct {
	// Enabled turns claim recognition and agent claim posting on.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// TTLS is how long a claim stands, in seconds, when the claimant set no
	// explicit expiry: the expiry the hub writes on an agent's claim, and the
	// window an assignee-inferred claim runs from the issue's last activity.
	// Absent or <= 0 → issueclaim.DefaultTTL (4h).
	TTLS int `yaml:"ttl_s,omitempty" json:"ttl_s,omitempty"`
	// HumanTTLS is how long a ranked human claim lives before it lapses unless
	// renewed. 0 falls back to TTLS, then the package default.
	HumanTTLS int `yaml:"human_ttl_s,omitempty" json:"human_ttl_s,omitempty"`
	// AgentTTLS is the lifetime of a claim auto-recorded when the hub kicks one
	// of its own agents on an issue. 0 uses the package default.
	AgentTTLS int `yaml:"agent_ttl_s,omitempty" json:"agent_ttl_s,omitempty"`
	// ContributorTTLS is the lifetime of a relay contributor claim. 0 uses the
	// package default, which matches the relay lease.
	ContributorTTLS int `yaml:"contributor_ttl_s,omitempty" json:"contributor_ttl_s,omitempty"`
	// MaxTTLS caps requested ranked-claim lifetimes. 0 uses the package default.
	MaxTTLS int `yaml:"max_ttl_s,omitempty" json:"max_ttl_s,omitempty"`
	// LivenessGraceS is how long, in seconds, a relay contributor's issue
	// claim may stand with NO live contributor connection for its holder
	// before the hub's claim liveness reaper releases it. The disconnect
	// release needs the connection it is tearing down, so a relay that is
	// killed without one — the process dies, the spoke or hub restarts —
	// would otherwise leave the issue parked as "Claimed · @x's clanker"
	// until the claim's own TTL. The window must outlast the relay's
	// reconnect backoff (BASE_RECONNECT_DELAY_MS .. MAX_RECONNECT_DELAY_MS,
	// 1s–60s) plus dial, TLS, auth and the lease resume, so a relay that
	// merely blipped is never reaped. 0 → DefaultClaimLivenessGrace (5m);
	// negative turns the reaper off. Human and agent claims are never
	// reaped.
	LivenessGraceS int `yaml:"liveness_grace_s,omitempty" json:"liveness_grace_s,omitempty"`
	// NoEvidenceReleaseS is how long, in seconds, a relay contributor's
	// issue claim may be kept alive by its holder's presence alone — the
	// connection is live, its current task IS the item, the lease keeps
	// renewing on task_progress — while NOTHING on the item shows work: no
	// pull request behind the claim, no open pull request by the holder
	// covering the issue, and no recent comment or commit by the holder on
	// it (hivecommons/hive#26654). A relay that parks an issue for hours of empty
	// progress pings keeps every other producer off it, which is the
	// failure this window bounds (hivecommons/hive#26491: a scanner
	// worker's claim on an alert issue was renewed for 20 hours with no
	// branch, no PR and no comment). Past the window the claim is released
	// and the item enters the reclaim cooldown for that holder, exactly as
	// for a task the wedged-task backstop reclaimed. The clock runs from
	// the claim's ClaimedAt, which a renewal does not move, so pinging
	// cannot reset it; a comment or commit by the holder on the issue
	// restarts it and a pull request lifts the rule for good.
	// A hive agent's claim and a person's claim have the same window; for a
	// person's see pkg/dashboard/claims_person_quiet.go.
	// 0 → DefaultClaimNoEvidenceRelease (30m); negative turns the rule off.
	NoEvidenceReleaseS int `yaml:"no_evidence_release_s,omitempty" json:"no_evidence_release_s,omitempty"`
	// NoEvidenceReleaseLargeS overrides no_evidence_release_s for an item
	// whose assigned task wears a large size label (size/l, size/xl,
	// size/xxl) (hivecommons/hive#29473): epic- and chain-link-scale work
	// legitimately runs longer heads-down before its first comment, commit
	// or pull request — one such task (hivecommons/hive#28663) was taken
	// back at exactly the default 30m while its session was actively
	// writing, re-claimed four minutes later, and left one bounce from a
	// needs-human park. The release rule and the tracker row read the label
	// off the same assigned task, so the caption a worker sees and the
	// release the hive makes can never disagree. 0 (or negative) follows the
	// effective no_evidence_release_s: nothing changes until the operator
	// sets it. The plain rule off turns the whole rule off, this window
	// included — it has no "off" of its own.
	NoEvidenceReleaseLargeS int `yaml:"no_evidence_release_large_s,omitempty" json:"no_evidence_release_large_s,omitempty"`
	// IdleDraftReleaseS is how long, in seconds, a person's own draft pull
	// request keeps their claim on its issue with no push to it and no comment
	// by them on it or on the issue (hivecommons/hive#28005). Past it the claim
	// is released and the issue is offered to other workers, with the draft
	// named as the starting point; nobody pushes to the draft. A pull request
	// that is ready for review keeps the claim as long as it is open. It works
	// only while no_evidence_release_s is on.
	// 0 → DefaultClaimIdleDraftRelease (60m); negative turns it off, and a
	// draft then keeps the claim as long as it is open.
	IdleDraftReleaseS int `yaml:"idle_draft_release_s,omitempty" json:"idle_draft_release_s,omitempty"`
	// QuietAfterFraction is the part of the no_evidence_release_s window a
	// worker's claim may show nothing before its row reads "Claimed · quiet"
	// instead of "Claimed · starting" (hivecommons/hive#27807). Display only:
	// it releases nothing. Unset, or outside 0 to 1, uses
	// DefaultClaimQuietAfterFraction (one third).
	QuietAfterFraction float64 `yaml:"quiet_after_fraction,omitempty" json:"quiet_after_fraction,omitempty"`
	// Comment posts claim / takeover / release comments on the GitHub issue.
	// Nil defaults to on when claims are enabled.
	Comment *bool `yaml:"comment,omitempty" json:"comment,omitempty"`
	// Label adds/removes the claimed and preempted labels. Nil defaults to on
	// when claims are enabled.
	Label *bool `yaml:"label,omitempty" json:"label,omitempty"`
	// EscalateAfterClaims is how many claims one agent may make on an issue
	// with nothing moving in between (no linked PR, referencing commit,
	// label/assignee change or close/reopen) before the next is refused and
	// the issue is labelled needs-human with one summary comment
	// (hivecommons/hive#10527). 0 uses DefaultClaimEscalateAfter; negative
	// turns the gate off.
	EscalateAfterClaims int `yaml:"escalate_after_claims,omitempty" json:"escalate_after_claims,omitempty"`
	// NeverClaimLabels are labels (matched case-insensitively) that mark an
	// issue as not a unit of agent work — umbrella/tracking issues — so every
	// automated claim producer refuses it and the stage engine never stages
	// a claim on it as stage/020 or stage/030. Absent → claims.DefaultNeverClaimLabels
	// (`epic`); an explicit empty list turns the gate off.
	NeverClaimLabels []string `yaml:"never_claim_labels,omitempty" json:"never_claim_labels,omitempty"`
	// ReclaimCooldownS is how long, in seconds, the SAME relay contributor
	// session must wait before it is handed an issue it just released
	// without shipping (task failed, abandoned, requeued, lease revoked)
	// (hivecommons/hive#13093). The per-issue failure cooldown is global
	// and short (10 min) so that a different contributor may retry at
	// once; without a per-contributor window the one whose environment
	// cannot run the task takes the same issue back every ten minutes,
	// flapping its claim. 0 → DefaultReclaimCooldown (6h); negative turns
	// the window off.
	ReclaimCooldownS int `yaml:"reclaim_cooldown_s,omitempty" json:"reclaim_cooldown_s,omitempty"`
	// ContributorFlapThreshold is how many contributor disconnect-releases
	// one issue may take inside contributor_flap_window_s before the issue
	// is withheld from contributor assignment for contributor_flap_cooloff_s
	// and left to the hive's own agents (hivecommons/hive#13579: a relay
	// that connected, was handed the issue, and dropped 18 times in 12h
	// kept the issue claimed and starved the scanner/coder). 0 →
	// DefaultContributorFlapThreshold (3); negative turns the cool-off off.
	ContributorFlapThreshold int `yaml:"contributor_flap_threshold,omitempty" json:"contributor_flap_threshold,omitempty"`
	// ContributorFlapWindowS is the window, in seconds, the drops are
	// counted over. 0 → DefaultContributorFlapWindow (2h).
	ContributorFlapWindowS int `yaml:"contributor_flap_window_s,omitempty" json:"contributor_flap_window_s,omitempty"`
	// ContributorFlapCooloffS is how long, in seconds, the issue stays
	// withheld from contributors once the threshold trips. 0 →
	// DefaultContributorFlapCooloff (6h).
	ContributorFlapCooloffS int `yaml:"contributor_flap_cooloff_s,omitempty" json:"contributor_flap_cooloff_s,omitempty"`
	// ContributorStarvationS is how long, in seconds, an issue may be
	// continuously withheld from the hive's own agents by contributor
	// claims — with no PR opened — before those claims become advisory and
	// a hive agent may claim it anyway (hivecommons/hive#13579). 0 →
	// DefaultContributorStarvation (4h); negative turns the guard off.
	ContributorStarvationS int `yaml:"contributor_starvation_s,omitempty" json:"contributor_starvation_s,omitempty"`
	// ContributorGraceS is how long, in seconds, a freshly filed issue whose
	// author is an owner/maintainer (author association OWNER, MEMBER or
	// COLLABORATOR) or this hive's own App/bot is withheld from the
	// contributor lane, so the owner or the owner's dispatcher can claim it
	// first (hivecommons/hive#18898; #18866 and #18880 each grew a duplicate
	// contributor PR inside that window). A person adding `help wanted` after
	// filing waives it. 0 → DefaultContributorGrace (15m); negative turns the
	// grace off.
	ContributorGraceS int `yaml:"contributor_grace_s,omitempty" json:"contributor_grace_s,omitempty"`
}

// DefaultReclaimCooldown is the reclaim_cooldown_s default.
const DefaultReclaimCooldown = 6 * time.Hour

// Contributor flap cool-off and starvation guard defaults
// (hivecommons/hive#13579).
const (
	DefaultContributorFlapThreshold = 3
	DefaultContributorFlapWindow    = 2 * time.Hour
	DefaultContributorFlapCooloff   = 6 * time.Hour
	DefaultContributorStarvation    = 4 * time.Hour
)

// DefaultContributorGrace is the contributor_grace_s default.
const DefaultContributorGrace = 15 * time.Minute

// DefaultClaimLivenessGrace is the liveness_grace_s default: five minutes.
// The window is a hold, not a timeout to tune against work. It only has to
// outlast the relay's reconnect backoff (1s–60s) plus dial, TLS, auth and the
// lease resume, with margin for one blip inside another, so a reconnect can
// never race a release that was decided while the socket was down. It is
// deliberately far shorter than the 15-minute contributor claim/lease TTL:
// the whole point is to free an issue long before an abandoned claim lapses,
// while still never touching a holder that is merely reconnecting.
const DefaultClaimLivenessGrace = 5 * time.Minute

// DefaultClaimNoEvidenceRelease is the no_evidence_release_s default: thirty
// minutes without a pull request, commit or comment on the issue
// (hivecommons/hive#26654). An operator whose relays legitimately run longer
// before their first sign of work raises it.
const DefaultClaimNoEvidenceRelease = 30 * time.Minute

// EffectiveNoEvidenceRelease returns no_evidence_release_s with the default
// applied; 0 means the rule is off.
func (c ClaimsConfig) EffectiveNoEvidenceRelease() time.Duration {
	switch {
	case c.NoEvidenceReleaseS < 0:
		return 0
	case c.NoEvidenceReleaseS == 0:
		return DefaultClaimNoEvidenceRelease
	}
	return time.Duration(c.NoEvidenceReleaseS) * time.Second
}

// EffectiveNoEvidenceReleaseLarge returns no_evidence_release_large_s with
// its fallback applied: unset (or negative) follows the effective
// no_evidence_release_s, and the plain rule off turns the whole rule off —
// the large window has no "off" of its own, so an override set while
// no_evidence_release_s is off releases nothing and promises nothing on the
// row. It is the no-evidence window for an item whose assigned task wears a
// large size label (size/l, size/xl, size/xxl).
func (c ClaimsConfig) EffectiveNoEvidenceReleaseLarge() time.Duration {
	plain := c.EffectiveNoEvidenceRelease()
	if plain <= 0 {
		return 0
	}
	if c.NoEvidenceReleaseLargeS <= 0 {
		return plain
	}
	return time.Duration(c.NoEvidenceReleaseLargeS) * time.Second
}

// DefaultClaimIdleDraftRelease is the idle_draft_release_s default.
const DefaultClaimIdleDraftRelease = time.Hour

// EffectiveIdleDraftRelease returns idle_draft_release_s with the default
// applied; 0 means a draft keeps its author's claim as long as it is open.
func (c ClaimsConfig) EffectiveIdleDraftRelease() time.Duration {
	switch {
	case c.IdleDraftReleaseS < 0:
		return 0
	case c.IdleDraftReleaseS == 0:
		return DefaultClaimIdleDraftRelease
	}
	return time.Duration(c.IdleDraftReleaseS) * time.Second
}

// DefaultClaimQuietAfterFraction is the quiet_after_fraction default.
const DefaultClaimQuietAfterFraction = 1.0 / 3

// EffectiveQuietAfter is how long a worker's claim may show nothing before its
// row says "quiet". With the no-evidence rule off it is measured against that
// rule's default window: a silent claim is still a silent claim.
func (c ClaimsConfig) EffectiveQuietAfter() time.Duration {
	return c.QuietAfterFractionOf(c.EffectiveNoEvidenceRelease())
}

// QuietAfterFractionOf is the quiet-after measure for a given no-evidence
// window, so a claim on an item with its own window (a large one, from
// no_evidence_release_large_s) goes quiet on the same fraction of it.
func (c ClaimsConfig) QuietAfterFractionOf(window time.Duration) time.Duration {
	if window <= 0 {
		window = DefaultClaimNoEvidenceRelease
	}
	fraction := c.QuietAfterFraction
	if !(fraction > 0 && fraction <= 1) {
		fraction = DefaultClaimQuietAfterFraction
	}
	return time.Duration(float64(window) * fraction)
}

// EffectiveContributorGrace returns contributor_grace_s with the default
// applied; 0 means the grace is off.
func (c ClaimsConfig) EffectiveContributorGrace() time.Duration {
	switch {
	case c.ContributorGraceS < 0:
		return 0
	case c.ContributorGraceS == 0:
		return DefaultContributorGrace
	}
	return time.Duration(c.ContributorGraceS) * time.Second
}

// EffectiveLivenessGrace returns liveness_grace_s with the default applied;
// 0 means the claim liveness reaper is off.
func (c ClaimsConfig) EffectiveLivenessGrace() time.Duration {
	switch {
	case c.LivenessGraceS < 0:
		return 0
	case c.LivenessGraceS == 0:
		return DefaultClaimLivenessGrace
	}
	return time.Duration(c.LivenessGraceS) * time.Second
}

// EffectiveContributorFlap returns the contributor flap cool-off settings
// with defaults applied. A threshold of 0 means the cool-off is off.
func (c ClaimsConfig) EffectiveContributorFlap() (threshold int, window, cooloff time.Duration) {
	switch {
	case c.ContributorFlapThreshold < 0:
		threshold = 0
	case c.ContributorFlapThreshold == 0:
		threshold = DefaultContributorFlapThreshold
	default:
		threshold = c.ContributorFlapThreshold
	}
	window = DefaultContributorFlapWindow
	if c.ContributorFlapWindowS > 0 {
		window = time.Duration(c.ContributorFlapWindowS) * time.Second
	}
	cooloff = DefaultContributorFlapCooloff
	if c.ContributorFlapCooloffS > 0 {
		cooloff = time.Duration(c.ContributorFlapCooloffS) * time.Second
	}
	return threshold, window, cooloff
}

// EffectiveContributorStarvation returns contributor_starvation_s with the
// default applied; 0 means the guard is off.
func (c ClaimsConfig) EffectiveContributorStarvation() time.Duration {
	switch {
	case c.ContributorStarvationS < 0:
		return 0
	case c.ContributorStarvationS == 0:
		return DefaultContributorStarvation
	}
	return time.Duration(c.ContributorStarvationS) * time.Second
}

// EffectiveReclaimCooldown returns reclaim_cooldown_s with the default
// applied; 0 means the window is off.
func (c ClaimsConfig) EffectiveReclaimCooldown() time.Duration {
	switch {
	case c.ReclaimCooldownS < 0:
		return 0
	case c.ReclaimCooldownS == 0:
		return DefaultReclaimCooldown
	}
	return time.Duration(c.ReclaimCooldownS) * time.Second
}

// EffectiveNeverClaimLabels returns never_claim_labels with the default
// applied: nil (key absent) → claims.DefaultNeverClaimLabels; an explicit
// empty list stays empty.
func (c ClaimsConfig) EffectiveNeverClaimLabels() []string {
	if c.NeverClaimLabels == nil {
		return append([]string(nil), claims.DefaultNeverClaimLabels...)
	}
	return append([]string{}, c.NeverClaimLabels...)
}

// DefaultClaimEscalateAfter is the escalate_after_claims default: an agent's
// third claim on an issue its first two moved nothing on is refused.
const DefaultClaimEscalateAfter = 2

// EscalationThreshold returns escalate_after_claims with the default applied;
// 0 means the gate is off.
func (c ClaimsConfig) EscalationThreshold() int {
	switch {
	case c.EscalateAfterClaims < 0:
		return 0
	case c.EscalateAfterClaims == 0:
		return DefaultClaimEscalateAfter
	}
	return c.EscalateAfterClaims
}

// IsEnabled reports whether issue claims are enabled. The governor feature is
// opt-in for v5, preserving the plain issue-claim default from #8397.
func (c ClaimsConfig) IsEnabled() bool { return c.Enabled }

// EffectiveTTL returns ttl_s as a duration with the default applied.
func (c ClaimsConfig) EffectiveTTL() time.Duration {
	if c.TTLS <= 0 {
		return issueclaim.DefaultTTL
	}
	return time.Duration(c.TTLS) * time.Second
}

// CommentEnabled reports whether GitHub issue comments are posted. Default ON.
func (c ClaimsConfig) CommentEnabled() bool { return c.Comment == nil || *c.Comment }

// LabelEnabled reports whether GitHub labels are applied. Default ON.
func (c ClaimsConfig) LabelEnabled() bool { return c.Label == nil || *c.Label }

// TTLs returns ranked-claim lifetimes. Zero durations mean "use the package
// default" in pkg/claims; human_ttl_s falls back to the original ttl_s knob.
func (c ClaimsConfig) TTLs() (human, agent, contributor, max time.Duration) {
	sec := func(n int) time.Duration {
		if n <= 0 {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	human = sec(c.HumanTTLS)
	if human == 0 {
		human = sec(c.TTLS)
	}
	return human, sec(c.AgentTTLS), sec(c.ContributorTTLS), sec(c.MaxTTLS)
}

// Policy returns the ledger TTL policy for these lifetimes. The dashboard and
// the config reload apply it to the live ledger, so a change takes effect
// without a restart (hivecommons/hive#10981).
func (c ClaimsConfig) Policy() claims.Policy {
	return claims.PolicyWith(c.TTLs())
}

// EffectiveTTLs returns the ranked-claim lifetimes in force: TTLs with the
// pkg/claims defaults applied.
func (c ClaimsConfig) EffectiveTTLs() (human, agent, contributor, max time.Duration) {
	p := c.Policy()
	return p.TTL[claims.KindHuman], p.TTL[claims.KindAgent], p.TTL[claims.KindContributor], p.MaxTTL
}

// DefaultTTLs returns what each ranked-claim lifetime falls back to when its
// own key is unset: human_ttl_s falls back to ttl_s, then the package default.
func (c ClaimsConfig) DefaultTTLs() (human, agent, contributor, max time.Duration) {
	human = claims.DefaultHumanTTL
	if c.TTLS > 0 {
		human = time.Duration(c.TTLS) * time.Second
	}
	return human, claims.DefaultAgentTTL, claims.DefaultContributorTTL, claims.DefaultMaxTTL
}

// ValidateTTLs rejects a negative lifetime (0 means the default) and a human,
// agent or contributor lifetime above the effective max_ttl_s.
func (c ClaimsConfig) ValidateTTLs() error {
	for _, f := range []struct {
		key string
		v   int
	}{
		{"ttl_s", c.TTLS},
		{"human_ttl_s", c.HumanTTLS},
		{"agent_ttl_s", c.AgentTTLS},
		{"contributor_ttl_s", c.ContributorTTLS},
		{"max_ttl_s", c.MaxTTLS},
	} {
		if f.v < 0 {
			return fmt.Errorf("claims %s must be zero (default) or positive", f.key)
		}
	}
	human, agent, contributor, max := c.EffectiveTTLs()
	for _, f := range []struct {
		key string
		d   time.Duration
	}{
		{"human_ttl_s", human},
		{"agent_ttl_s", agent},
		{"contributor_ttl_s", contributor},
	} {
		if f.d > max {
			return fmt.Errorf("claims %s (%s) must not exceed max_ttl_s (%s)", f.key, f.d, max)
		}
	}
	return nil
}
