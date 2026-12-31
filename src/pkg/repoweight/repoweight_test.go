package repoweight

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

var (
	testNow      = time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	testSettings = Settings{Enabled: true, FreeHours: 3, HeldHours: 8, HeldWeight: 0.05, MinInFlight: 10}
)

func board(repos ...Input) Board {
	return Board{Now: testNow, AsOf: "2026-12-30T15:00:00Z", MergeWindow: 24 * time.Hour, OpenedWindow: time.Hour, Repos: repos}
}

func find(t *testing.T, a Answer, name string) Repo {
	t.Helper()
	for _, r := range a.Repos {
		if r.Repo == name {
			return r
		}
	}
	t.Fatalf("no %s in %+v", name, a.Repos)
	return Repo{}
}

func openedAgo(n int, ago time.Duration) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = testNow.Add(-ago)
	}
	return out
}

// The day the shared limit starved the fast repositories.
func TestSaturatedRepoIsHeldBackAndTheOthersGetItsShare(t *testing.T) {
	a := Compute(board(
		Input{Repo: "o/big", OpenIssues: 109, WorkableIssues: 60, InFlight: 170, Merged: 288, Checks: &Stage{Minutes: 34, Samples: 57}},
		Input{Repo: "o/a", InFlight: 4, Merged: 30},
		Input{Repo: "o/b", InFlight: 6, Merged: 30},
	), testSettings)
	big := find(t, a, "o/big")
	if a.Settings != testSettings || big.WorkableIssues != 60 || a.State != StateOn || !big.HeldBack || *big.Weight != 0.05 || *big.Share > 0.03 {
		t.Fatalf("big = %+v, state %s", big, a.State)
	}
	want := "Held back: 170 items in flight, about 14 hours of work at 12 merged an hour; checks take 34 minutes."
	if big.Reason != want {
		t.Fatalf("reason = %q, want %q", big.Reason, want)
	}
	if small := find(t, a, "o/a"); small.HeldBack || *small.Weight != 1 || *small.Share < 0.45 {
		t.Fatalf("small = %+v", small)
	}
	if a.Repos[len(a.Repos)-1].Repo != "o/big" {
		t.Fatalf("highest share must come first: %+v", a.Repos)
	}
}

func TestWeightRisesAgainAsTheRepoCatchesUp(t *testing.T) {
	last := 0.0
	// 10 merges an hour, so 100 items are 10 hours of work.
	for _, inFlight := range []int{100, 80, 60, 40, 30, 20} {
		s := testSettings
		in := Input{Repo: "o/r", InFlight: inFlight, Merged: 240}
		w := weigh(in, board(in), s).weight
		if w < last {
			t.Fatalf("%d in flight: weight %v fell below %v", inFlight, w, last)
		}
		last = w
	}
	if last != 1 {
		t.Fatalf("caught up: weight %v, want 1", last)
	}
	mid := weigh(Input{Repo: "o/r", InFlight: 55, Merged: 240}, board(), testSettings)
	if math.Abs(mid.weight-0.525) > 0.001 || mid.HeldBack || !strings.HasPrefix(mid.Reason, "Gets less: ") {
		t.Fatalf("halfway between free and held: %+v", mid)
	}
}

func TestQuietRepoHasRoomAndStuckRepoIsHeld(t *testing.T) {
	a := Compute(board(
		Input{Repo: "o/quiet", InFlight: 9},
		Input{Repo: "o/stuck", InFlight: 10},
		Input{Repo: "o/busy", InFlight: 10, Merged: 100},
	), testSettings)
	if r := find(t, a, "o/quiet"); r.HeldBack || *r.Weight != 1 {
		t.Fatalf("a quiet repository merges little because it has little: %+v", r)
	}
	if r := find(t, a, "o/stuck"); !r.HeldBack || r.Reason != "Held back: 10 items in flight and nothing merged in the last 24 hours." {
		t.Fatalf("stuck = %+v", r)
	}
}

func TestSlowChecksAndOldChangesCount(t *testing.T) {
	base := Input{Repo: "o/r", InFlight: 25, Merged: 240} // 2.5 hours
	if r := weigh(base, board(), testSettings); r.weight != 1 {
		t.Fatalf("without durations: %+v", r)
	}
	slow := base
	slow.Checks, slow.Review = &Stage{Minutes: 60}, &Stage{Minutes: 30}
	if r := weigh(slow, board(), testSettings); r.weight >= 1 || !strings.Contains(r.Reason, "checks take 60 minutes; review takes 30 minutes") {
		t.Fatalf("slow stages: %+v", r)
	}
	old := base
	old.ChangesOpenedAt = openedAgo(minAgedChanges, 20*time.Hour)
	if r := weigh(old, board(), testSettings); !r.HeldBack || !strings.Contains(r.Reason, "older than 20 hours") {
		t.Fatalf("old changes: %+v", r)
	}
	old.ChangesOpenedAt = openedAgo(minAgedChanges-1, 20*time.Hour)
	if r := weigh(old, board(), testSettings); r.weight != 1 {
		t.Fatalf("too few changes to say anything about age: %+v", r)
	}
}

func TestStatesSayOffLearningNotMeasuredAndPaused(t *testing.T) {
	repos := []Input{{Repo: "o/a", InFlight: 50}, {Repo: "o/p", Paused: true}, {Repo: "o/u", Unread: true}}
	a := Compute(board(repos...), testSettings)
	if a.State != StateLearning || a.Applies() {
		t.Fatalf("nothing merged anywhere: %+v", a)
	}
	for _, r := range a.Repos {
		if r.Share != nil || r.Weight != nil || r.HeldBack {
			t.Fatalf("learning must not show shares: %+v", r)
		}
	}
	repos[0].Merged = 1
	off := testSettings
	off.Enabled = false
	if a = Compute(board(repos...), off); a.State != StateOff || a.Applies() || a.TurnFor([]string{"o/a"}, "s", 1, false) != nil {
		t.Fatalf("off: %+v", a)
	}
	a = Compute(board(repos...), testSettings)
	if r := find(t, a, "o/p"); r.State != RepoPaused || *r.Share != 0 {
		t.Fatalf("paused = %+v", r)
	}
	if r := find(t, a, "o/u"); r.State != RepoNotMeasured || *r.Weight != 1 {
		t.Fatalf("not measured = %+v", r)
	}
}

func TestEveryFigureNamesItsSourceAndAgesAreTimes(t *testing.T) {
	in := Input{Repo: "o/r", InFlight: 12, Merged: 24, IssuesOpened: 3, ChangesOpenedAt: openedAgo(6, 2*time.Hour),
		Checks: &Stage{Minutes: 6, Samples: 9, Window: 24 * time.Hour, Record: "Buzzsaw", AsOf: "2026-12-30T14:55:00Z"}}
	a := Compute(board(in, Input{Repo: "o/s", IssuesOpened: 1}), testSettings)
	r := find(t, a, "o/r")
	if *r.IssuesOpenedShare != 0.75 || a.IssuesOpened != 4 {
		t.Fatalf("opened = %+v", r)
	}
	keys := []string{}
	for _, f := range r.Inputs {
		keys = append(keys, f.Key)
		if f.Record == "" || f.Measure == "" || f.AsOf == "" || (f.Value == nil) == (f.At == "") {
			t.Errorf("figure without a source, or without exactly one of value and at: %+v", f)
		}
	}
	if got := strings.Join(keys, " "); got != "in_flight merges_per_hour checks_minutes changes_opened_at" {
		t.Fatalf("keys = %s", got)
	}
	// Two answers a minute apart are the same.
	later := board(in, Input{Repo: "o/s", IssuesOpened: 1})
	later.Now = later.Now.Add(time.Minute)
	one, _ := json.Marshal(a)
	two, _ := json.Marshal(Compute(later, testSettings))
	if string(one) != string(two) {
		t.Fatalf("answer changed because time passed:\n%s\n%s", one, two)
	}
}

func TestTurnFollowsTheWeights(t *testing.T) {
	a := Compute(board(
		Input{Repo: "o/big", InFlight: 170, Merged: 240},
		Input{Repo: "o/a", InFlight: 1, Merged: 5},
		Input{Repo: "o/p", Paused: true},
	), testSettings)
	worker := []string{"O/Big", "o/a", "o/p", "x/unknown"}
	const turns = 4000
	got := map[string]int{}
	for i := range turns {
		got[a.TurnFor(worker, time.Duration(i).String(), 1, false).FocusOrder[0]]++
	}
	// 0.05 of 2.05, about 98 turns.
	if got["O/Big"] == 0 || got["O/Big"] > turns/20 || got["o/p"] != 0 || got["x/unknown"] < turns/3 || got["o/a"] < turns/3 {
		t.Fatalf("draws = %v", got)
	}
	turn := a.TurnFor(worker, "seed", 5, false)
	if len(turn.FocusOrder) != 5 || strings.Join(turn.Repos, " ") != "o/a x/unknown" {
		t.Fatalf("turn = %+v", turn)
	}
	if full := a.TurnFor(worker, "seed", 5, true); len(full.Repos) != len(worker) || strings.Join(full.FocusOrder, " ") != strings.Join(turn.FocusOrder, " ") {
		t.Fatalf("a full-list role keeps the list and shares the focus: %+v", full)
	}
	if only := a.TurnFor([]string{"o/big"}, "seed", 1, false); strings.Join(only.Repos, " ") != "o/big" || only.FocusOrder[0] != "o/big" {
		t.Fatalf("all held back: %+v", only)
	}
	if a.TurnFor([]string{"o/p"}, "seed", 1, false) != nil || a.TurnFor(nil, "seed", 1, false) != nil {
		t.Fatal("no repository to draw from must leave the worker to its own rotation")
	}
}
