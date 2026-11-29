package standby

import "time"

// Writing target: which capability tier an issue should be WRITTEN for.
//
// This is a writing aid and nothing else. It never decides who may take an
// item: eligibility is the lane floor and the owner's item-tier list, read by
// Qualifies, and this file reads neither of them as anything but an input.
// Its output never reaches a matching decision, a floor or an item-tier
// entry. When `issues.write_for_floor_tier` is on, the issue-writing agents
// are asked to write for the tier this returns, and the relay records it on
// the issue so first-pass success can later be compared by tier.

// DefaultWritingWindow is how far back a contributor run counts as recent.
// It matches the 30d window the dashboard's model-effectiveness views use.
const DefaultWritingWindow = 30 * 24 * time.Hour

// TierObservation is one contributor run: the tier its whole configuration
// resolved to (TierUnknown when the owner never mapped it) and when it ran.
type TierObservation struct {
	Tier Tier
	At   time.Time
}

// WritingTarget returns the tier to write an issue for: the weakest model
// seen recently, never below floor when the lane has one.
//
//   - Only runs inside window (DefaultWritingWindow when window <= 0) count,
//     and a run with no timestamp is not recent.
//   - When every recent run has a known tier, the target is the weakest of
//     them.
//   - When the weakest model seen cannot be determined, the target is T3,
//     the weakest and most explicit: there are no recent runs, or a recent
//     run's tier is unknown (an unmapped model may be the weakest one seen).
//     Writing more explicitly than a strong model needs costs a few tokens;
//     writing too little for a weak one costs the task.
//   - floor is the lane's floor when the owner configured one, and
//     TierUnknown when the lane has none. A known floor clamps the target so
//     it is never weaker than the floor, which keeps the hive from writing
//     for a tier the lane excludes. With no floor nothing is clamped.
func WritingTarget(obs []TierObservation, floor Tier, now time.Time, window time.Duration) Tier {
	if window <= 0 {
		window = DefaultWritingWindow
	}
	cutoff := now.Add(-window)
	target := TierUnknown
	for _, o := range obs {
		if o.At.IsZero() || o.At.Before(cutoff) {
			continue
		}
		if !o.Tier.Known() {
			target = T3
			break
		}
		if target == TierUnknown || o.Tier.strength() < target.strength() {
			target = o.Tier
		}
	}
	if target == TierUnknown {
		target = T3
	}
	if floor.Known() && target.strength() < floor.strength() {
		return floor
	}
	return target
}
