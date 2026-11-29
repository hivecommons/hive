package standby

import (
	"testing"
	"time"
)

// WritingTarget answers one question: which tier should an issue be WRITTEN
// for. These cases pin the rules: the weakest tier seen recently; T3 when the
// weakest cannot be determined (no data, or an unmapped run); an explicit
// lane floor clamps and an absent one does not; stale runs are ignored.
func TestWritingTarget(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	window := 30 * 24 * time.Hour
	recent := func(tier Tier, ago time.Duration) TierObservation {
		return TierObservation{Tier: tier, At: now.Add(-ago)}
	}
	for _, tc := range []struct {
		name  string
		obs   []TierObservation
		floor Tier
		want  Tier
	}{
		{
			name:  "weakest recent tier wins",
			obs:   []TierObservation{recent(T1, time.Hour), recent(T3, 2*time.Hour), recent(T2, 3*time.Hour)},
			floor: TierUnknown,
			want:  T3,
		},
		{
			name:  "a mid tier is the target when nothing weaker ran",
			obs:   []TierObservation{recent(T1, time.Hour), recent(T2, 24*time.Hour)},
			floor: TierUnknown,
			want:  T2,
		},
		{
			name:  "only strong runs write for T1",
			obs:   []TierObservation{recent(T1, time.Hour)},
			floor: TierUnknown,
			want:  T1,
		},
		{
			name:  "no contributor data writes for T3",
			obs:   nil,
			floor: TierUnknown,
			want:  T3,
		},
		{
			name:  "an unmapped run means the weakest is unknown, so T3",
			obs:   []TierObservation{recent(T1, time.Hour), recent(TierUnknown, 2*time.Hour)},
			floor: TierUnknown,
			want:  T3,
		},
		{
			name:  "an unset floor does not clamp",
			obs:   []TierObservation{recent(T3, time.Hour)},
			floor: TierUnknown,
			want:  T3,
		},
		{
			name:  "an explicit floor clamps a weaker tier the lane would never admit",
			obs:   []TierObservation{recent(T3, time.Hour), recent(T2, time.Hour)},
			floor: T2,
			want:  T2,
		},
		{
			name:  "an explicit floor clamps the no-data default too",
			obs:   nil,
			floor: T2,
			want:  T2,
		},
		{
			name:  "an explicit floor does not change a target already above it",
			obs:   []TierObservation{recent(T1, time.Hour)},
			floor: T3,
			want:  T1,
		},
		{
			name:  "stale runs outside the window are ignored",
			obs:   []TierObservation{recent(T3, 31*24*time.Hour), recent(T1, time.Hour)},
			floor: TierUnknown,
			want:  T1,
		},
		{
			name:  "only stale runs means no data, so T3",
			obs:   []TierObservation{recent(T1, 45*24*time.Hour)},
			floor: TierUnknown,
			want:  T3,
		},
		{
			name:  "a run with no timestamp is not recent",
			obs:   []TierObservation{{Tier: T1}},
			floor: TierUnknown,
			want:  T3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WritingTarget(tc.obs, tc.floor, now, window); got != tc.want {
				t.Fatalf("WritingTarget = %s, want %s", got, tc.want)
			}
		})
	}
}

// A zero or negative window falls back to the default rather than counting
// nothing or everything.
func TestWritingTargetDefaultWindow(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	inside := TierObservation{Tier: T1, At: now.Add(-(DefaultWritingWindow - time.Hour))}
	outside := TierObservation{Tier: T1, At: now.Add(-(DefaultWritingWindow + time.Hour))}
	if got := WritingTarget([]TierObservation{inside}, TierUnknown, now, 0); got != T1 {
		t.Fatalf("a run inside the default window: got %s, want T1", got)
	}
	if got := WritingTarget([]TierObservation{outside}, TierUnknown, now, -time.Hour); got != T3 {
		t.Fatalf("a run outside the default window: got %s, want T3 (no data)", got)
	}
}
