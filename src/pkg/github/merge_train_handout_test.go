package github

import (
	"reflect"
	"testing"
	"time"
)

var handoutNow = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

func handoutOn() MergeTrainHandoutPolicy {
	return MergeTrainHandoutPolicy{Enabled: true, OutsideThreshold: 0, MaxWait: 4 * time.Hour}
}

// The rule, case by case: who is withheld, who goes after the others, who
// may be fixed but not rebased, and what lifts each.
func TestDecideMergeTrainHandout(t *testing.T) {
	recent := handoutNow.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		facts  MergeTrainHandoutFacts
		policy MergeTrainHandoutPolicy
		want   MergeTrainHandoutDecision
	}{
		{"outside every train", MergeTrainHandoutFacts{BaseOnly: true, OutsideWaiting: 9}, handoutOn(), MergeTrainHandoutDecision{}},
		{"mode off", MergeTrainHandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9}, MergeTrainHandoutPolicy{}, MergeTrainHandoutDecision{}},
		{"waiting member, base only: withheld for the front", MergeTrainHandoutFacts{InTrain: true, Position: 3, Size: 5, BaseOnly: true, WaitingSince: recent}, handoutOn(),
			MergeTrainHandoutDecision{Withhold: true, Reason: MergeTrainHandoutWaitsForFront}},
		{"front, base only, nothing outside: offered", MergeTrainHandoutFacts{InTrain: true, Front: true, BaseOnly: true}, handoutOn(), MergeTrainHandoutDecision{}},
		{"front, base only, work outside: after the others", MergeTrainHandoutFacts{InTrain: true, Front: true, BaseOnly: true, OutsideWaiting: 1}, handoutOn(),
			MergeTrainHandoutDecision{Deferred: true, Reason: MergeTrainHandoutAfterOutside}},
		{"waiting member with its own defect, nothing outside: fixed, not rebased", MergeTrainHandoutFacts{InTrain: true}, handoutOn(), MergeTrainHandoutDecision{NoRebase: true}},
		{"waiting member with its own defect, work outside: after the others", MergeTrainHandoutFacts{InTrain: true, OutsideWaiting: 2}, handoutOn(),
			MergeTrainHandoutDecision{Deferred: true, NoRebase: true, Reason: MergeTrainHandoutAfterOutside}},
		{"at the threshold: not put after", MergeTrainHandoutFacts{InTrain: true, Front: true, OutsideWaiting: 2}, MergeTrainHandoutPolicy{Enabled: true, OutsideThreshold: 2}, MergeTrainHandoutDecision{}},
		{"above the threshold", MergeTrainHandoutFacts{InTrain: true, Front: true, OutsideWaiting: 3}, MergeTrainHandoutPolicy{Enabled: true, OutsideThreshold: 2},
			MergeTrainHandoutDecision{Deferred: true, Reason: MergeTrainHandoutAfterOutside}},
		{"negative threshold reads as zero", MergeTrainHandoutFacts{InTrain: true, Front: true, OutsideWaiting: 1}, MergeTrainHandoutPolicy{Enabled: true, OutsideThreshold: -5},
			MergeTrainHandoutDecision{Deferred: true, Reason: MergeTrainHandoutAfterOutside}},
		{"priority item in a train goes first", MergeTrainHandoutFacts{InTrain: true, Front: true, Priority: true, OutsideWaiting: 9}, handoutOn(), MergeTrainHandoutDecision{}},
		{"priority waiting member, base only: offered, the rebase is the work", MergeTrainHandoutFacts{InTrain: true, Priority: true, BaseOnly: true, OutsideWaiting: 9}, handoutOn(), MergeTrainHandoutDecision{}},
		{"priority waiting member with its own defect: not rebased", MergeTrainHandoutFacts{InTrain: true, Priority: true, OutsideWaiting: 9}, handoutOn(), MergeTrainHandoutDecision{NoRebase: true}},
		{"waited the maximum: withhold lifted", MergeTrainHandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9, WaitingSince: handoutNow.Add(-4 * time.Hour)}, handoutOn(),
			MergeTrainHandoutDecision{Starved: true}},
		{"just short of the maximum: still withheld", MergeTrainHandoutFacts{InTrain: true, BaseOnly: true, WaitingSince: handoutNow.Add(-4*time.Hour + time.Second)}, handoutOn(),
			MergeTrainHandoutDecision{Withhold: true, Reason: MergeTrainHandoutWaitsForFront}},
		{"waited the maximum with its own defect: deferral lifted, still no rebase", MergeTrainHandoutFacts{InTrain: true, OutsideWaiting: 9, WaitingSince: handoutNow.Add(-5 * time.Hour)}, handoutOn(),
			MergeTrainHandoutDecision{Starved: true, NoRebase: true}},
		{"unknown wait never counts as starved", MergeTrainHandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9}, handoutOn(), MergeTrainHandoutDecision{Withhold: true, Reason: MergeTrainHandoutWaitsForFront}},
		{"zero max wait is the default", MergeTrainHandoutFacts{InTrain: true, BaseOnly: true, WaitingSince: handoutNow.Add(-DefaultMergeTrainHandoutMaxWait)}, MergeTrainHandoutPolicy{Enabled: true},
			MergeTrainHandoutDecision{Starved: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideMergeTrainHandout(tc.facts, tc.policy, handoutNow); got != tc.want {
				t.Fatalf("DecideMergeTrainHandout = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ArrangeMergeTrainHandout keeps the caller's order inside each group: offered items
// first, the deferred ones behind them, the withheld ones aside.
func TestArrangeMergeTrainHandout(t *testing.T) {
	decisions := map[string]MergeTrainHandoutDecision{
		"train-front": {Deferred: true}, "train-waiting": {Withhold: true}, "train-own-defect": {Deferred: true, NoRebase: true},
	}
	items := []string{"priority-in-train", "train-front", "outside-old", "train-waiting", "train-own-defect", "outside-new"}
	offered, withheld := ArrangeMergeTrainHandout(items, func(s string) MergeTrainHandoutDecision { return decisions[s] })
	if want := []string{"priority-in-train", "outside-old", "outside-new", "train-front", "train-own-defect"}; !reflect.DeepEqual(offered, want) {
		t.Fatalf("offered = %v\nwant    %v", offered, want)
	}
	if !reflect.DeepEqual(withheld, []string{"train-waiting"}) {
		t.Fatalf("withheld = %v", withheld)
	}
	offered, withheld = ArrangeMergeTrainHandout([]string{}, func(string) MergeTrainHandoutDecision { return MergeTrainHandoutDecision{} })
	if len(offered) != 0 || len(withheld) != 0 {
		t.Fatalf("empty input = %v %v", offered, withheld)
	}
}
