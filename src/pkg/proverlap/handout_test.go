package proverlap

import (
	"reflect"
	"testing"
	"time"
)

var handoutNow = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

func handoutOn() HandoutPolicy {
	return HandoutPolicy{Enabled: true, OutsideThreshold: 0, MaxWait: 4 * time.Hour}
}

// The rule, case by case: who is withheld, who goes after the others, who
// may be fixed but not rebased, and what lifts each.
func TestDecideHandout(t *testing.T) {
	recent := handoutNow.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		facts  HandoutFacts
		policy HandoutPolicy
		want   HandoutDecision
	}{
		{"outside every train", HandoutFacts{BaseOnly: true, OutsideWaiting: 9}, handoutOn(), HandoutDecision{}},
		{"mode off", HandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9}, HandoutPolicy{}, HandoutDecision{}},
		{"waiting member, base only: withheld for the front", HandoutFacts{InTrain: true, Position: 3, Size: 5, BaseOnly: true, WaitingSince: recent}, handoutOn(),
			HandoutDecision{Withhold: true, Reason: HandoutWaitsForFront}},
		{"front, base only, nothing outside: offered", HandoutFacts{InTrain: true, Front: true, BaseOnly: true}, handoutOn(), HandoutDecision{}},
		{"front, base only, work outside: after the others", HandoutFacts{InTrain: true, Front: true, BaseOnly: true, OutsideWaiting: 1}, handoutOn(),
			HandoutDecision{Deferred: true, Reason: HandoutAfterOutside}},
		{"waiting member with its own defect, nothing outside: fixed, not rebased", HandoutFacts{InTrain: true}, handoutOn(), HandoutDecision{NoRebase: true}},
		{"waiting member with its own defect, work outside: after the others", HandoutFacts{InTrain: true, OutsideWaiting: 2}, handoutOn(),
			HandoutDecision{Deferred: true, NoRebase: true, Reason: HandoutAfterOutside}},
		{"at the threshold: not put after", HandoutFacts{InTrain: true, Front: true, OutsideWaiting: 2}, HandoutPolicy{Enabled: true, OutsideThreshold: 2}, HandoutDecision{}},
		{"above the threshold", HandoutFacts{InTrain: true, Front: true, OutsideWaiting: 3}, HandoutPolicy{Enabled: true, OutsideThreshold: 2},
			HandoutDecision{Deferred: true, Reason: HandoutAfterOutside}},
		{"negative threshold reads as zero", HandoutFacts{InTrain: true, Front: true, OutsideWaiting: 1}, HandoutPolicy{Enabled: true, OutsideThreshold: -5},
			HandoutDecision{Deferred: true, Reason: HandoutAfterOutside}},
		{"priority item in a train goes first", HandoutFacts{InTrain: true, Front: true, Priority: true, OutsideWaiting: 9}, handoutOn(), HandoutDecision{}},
		{"priority waiting member, base only: offered, the rebase is the work", HandoutFacts{InTrain: true, Priority: true, BaseOnly: true, OutsideWaiting: 9}, handoutOn(), HandoutDecision{}},
		{"priority waiting member with its own defect: not rebased", HandoutFacts{InTrain: true, Priority: true, OutsideWaiting: 9}, handoutOn(), HandoutDecision{NoRebase: true}},
		{"waited the maximum: withhold lifted", HandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9, WaitingSince: handoutNow.Add(-4 * time.Hour)}, handoutOn(),
			HandoutDecision{Starved: true}},
		{"just short of the maximum: still withheld", HandoutFacts{InTrain: true, BaseOnly: true, WaitingSince: handoutNow.Add(-4*time.Hour + time.Second)}, handoutOn(),
			HandoutDecision{Withhold: true, Reason: HandoutWaitsForFront}},
		{"waited the maximum with its own defect: deferral lifted, still no rebase", HandoutFacts{InTrain: true, OutsideWaiting: 9, WaitingSince: handoutNow.Add(-5 * time.Hour)}, handoutOn(),
			HandoutDecision{Starved: true, NoRebase: true}},
		{"unknown wait never counts as starved", HandoutFacts{InTrain: true, BaseOnly: true, OutsideWaiting: 9}, handoutOn(), HandoutDecision{Withhold: true, Reason: HandoutWaitsForFront}},
		{"zero max wait is the default", HandoutFacts{InTrain: true, BaseOnly: true, WaitingSince: handoutNow.Add(-DefaultHandoutMaxWait)}, HandoutPolicy{Enabled: true},
			HandoutDecision{Starved: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(tc.facts, tc.policy, handoutNow); got != tc.want {
				t.Fatalf("Decide = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// ArrangeHandout keeps the caller's order inside each group: offered items
// first, the deferred ones behind them, the withheld ones aside.
func TestArrangeHandout(t *testing.T) {
	decisions := map[string]HandoutDecision{
		"train-front": {Deferred: true}, "train-waiting": {Withhold: true}, "train-own-defect": {Deferred: true, NoRebase: true},
	}
	items := []string{"priority-in-train", "train-front", "outside-old", "train-waiting", "train-own-defect", "outside-new"}
	offered, withheld := ArrangeHandout(items, func(s string) HandoutDecision { return decisions[s] })
	if want := []string{"priority-in-train", "outside-old", "outside-new", "train-front", "train-own-defect"}; !reflect.DeepEqual(offered, want) {
		t.Fatalf("offered = %v\nwant    %v", offered, want)
	}
	if !reflect.DeepEqual(withheld, []string{"train-waiting"}) {
		t.Fatalf("withheld = %v", withheld)
	}
	offered, withheld = ArrangeHandout([]string{}, func(string) HandoutDecision { return HandoutDecision{} })
	if len(offered) != 0 || len(withheld) != 0 {
		t.Fatalf("empty input = %v %v", offered, withheld)
	}
}
