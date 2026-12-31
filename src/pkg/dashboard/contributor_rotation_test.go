package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#26265: new work is shared in turn across contributors, not
// handed to whichever worker asks first.

const rotationTestRole = "scanner"

var rotationTestSettings = rotationSettings{TurnPassAfter: 90 * time.Second, ContinuityWindow: 10 * time.Minute}

func rotationTestIssue(n int) rotationItem {
	return rotationIssueItem("myorg/repo1", fmt.Sprintf("myorg/repo1#%d", n), false)
}

// rotationTestFleet registers n idle workers of login at now and returns
// their names.
func rotationTestFleet(r *contributorRotation, login string, n int, now time.Time) []string {
	workers := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		w := fmt.Sprintf("%s-w%d", login, i)
		r.Ask(rotationAsk{Role: rotationTestRole, Worker: w, Login: login}, now)
		workers = append(workers, w)
	}
	return workers
}

// rotationTestTake walks items in order for one worker, as both hand-out
// paths do, and takes the first one it is not refused. It returns the index
// taken, or -1 with every item withheld or gone.
func rotationTestTake(r *contributorRotation, login, worker string, items []rotationItem, taken map[string]string, now time.Time) int {
	for i, it := range items {
		if taken[it.Key] != "" {
			continue
		}
		v := r.Decide(rotationTestRole, login, it, rotationTestSettings, now)
		if v.Withheld {
			continue
		}
		r.Grant(rotationTestRole, worker, login, it, v.Continuity, now)
		taken[it.Key] = login
		return i
	}
	return -1
}

func rotationTestRow(t *testing.T, r *contributorRotation, login string, now time.Time) rotationContributorView {
	t.Helper()
	for _, lane := range r.Snapshot(rotationTestSettings.TurnPassAfter, now) {
		if lane.Role != rotationTestRole {
			continue
		}
		for _, c := range lane.Contributors {
			if c.Login == login {
				return c
			}
		}
	}
	t.Fatalf("no rotation row for %s", login)
	return rotationContributorView{}
}

// Two contributors, one with 50 idle workers and one with 2, are dealt new
// items alternately until the smaller one has no idle worker left, and then
// the larger one takes the rest. The larger fleet asks first every time, the
// race it used to win outright, and is never left without an item for it.
func TestContributorRotationFiftyAndTwoWorkersAlternate(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	big := rotationTestFleet(r, "alice", 50, now)
	small := rotationTestFleet(r, "bob", 2, now)
	var items []rotationItem
	for n := 1; n <= 8; n++ {
		items = append(items, rotationTestIssue(n))
	}
	taken := map[string]string{}
	// Six workers of the big fleet ask before either of bob's does.
	for i := 0; i < 6; i++ {
		now = now.Add(time.Second)
		if got := rotationTestTake(r, "alice", big[i], items, taken, now); got < 0 {
			t.Fatalf("alice's worker %d was handed nothing: the rotation must never keep a worker from the rest of the queue (taken %v)", i+1, taken)
		}
	}
	if row := rotationTestRow(t, r, "bob", now); row.Reserved != 2 || row.Given != 0 {
		t.Fatalf("bob = %+v, want two items reserved for its two idle workers and nothing given yet", row)
	}
	for _, w := range small {
		now = now.Add(time.Second)
		if got := rotationTestTake(r, "bob", w, items, taken, now); got < 0 {
			t.Fatalf("bob's idle worker %s found nothing on its own turn (taken %v)", w, taken)
		}
	}
	want := []string{"alice", "bob", "alice", "bob", "alice", "alice", "alice", "alice"}
	for i, it := range items {
		if taken[it.Key] != want[i] {
			t.Fatalf("item %d went to %q, want %q (all: %v)", i+1, taken[it.Key], want[i], taken)
		}
	}
	a, b := rotationTestRow(t, r, "alice", now), rotationTestRow(t, r, "bob", now)
	if a.Given != 6 || a.IdleWorkers != 44 || b.Given != 2 || b.IdleWorkers != 0 || b.Reserved != 0 || b.Passed != 0 {
		t.Fatalf("counts = %+v / %+v, want alice given 6 with 44 idle, bob given 2 with none idle, reserved or passed", a, b)
	}
	if lanes := r.Snapshot(rotationTestSettings.TurnPassAfter, now); lanes[0].Turn != "alice" {
		t.Fatalf("turn = %q, want alice (the only contributor with an idle worker)", lanes[0].Turn)
	}
}

// A contributor with no idle eligible worker never holds a turn: one that
// never asked, one a gate refused, one whose workers take another source or
// repository, and one that asked again and took nothing.
func TestContributorRotationSkipsContributorWithNoIdleEligibleWorker(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	setups := map[string]func(r *contributorRotation){
		"never asked": func(r *contributorRotation) {},
		"refused by a worker-level gate": func(r *contributorRotation) {
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
			r.Forget(rotationTestRole, "bob-w1")
		},
		"takes only rework": func(r *contributorRotation) {
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob", Sources: []string{rotationSourceRework}}, now)
		},
		"scoped to another repository": func(r *contributorRotation) {
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob", Repo: func(repo string) bool { return repo == "myorg/other" }}, now)
		},
		"on another role's lane": func(r *contributorRotation) {
			r.Ask(rotationAsk{Role: "quality", Worker: "bob-w1", Login: "bob"}, now)
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			r := newContributorRotation("")
			setup(r)
			at := now
			for n := 1; n <= 5; n++ {
				at = at.Add(time.Second)
				worker := fmt.Sprintf("alice-w%d", n)
				r.Ask(rotationAsk{Role: rotationTestRole, Worker: worker, Login: "alice"}, at)
				if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(n), rotationTestSettings, at); v.Withheld {
					t.Fatalf("item %d withheld from alice for %q (%s): nobody else can take it", n, v.For, v.Reason)
				}
				r.Grant(rotationTestRole, worker, "alice", rotationTestIssue(n), false, at)
			}
		})
	}

	// A waiting worker that asks again and takes nothing has declined what
	// was reserved for its contributor: the item is free at once, long before
	// the turn bound, and the turn it did not take is counted.
	r := newContributorRotation("")
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	r.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	t1 := now.Add(time.Second)
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1); !v.Withheld || v.For != "bob" || v.Reason != rotationWithheldTurn {
		t.Fatalf("verdict = %+v, want item 2 reserved for bob, who is waiting and was served less recently", v)
	}
	// One idle worker of bob reserves one item, not the queue.
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(3), rotationTestSettings, t1); v.Withheld {
		t.Fatalf("item 3 withheld for %q although bob's only idle worker is already spoken for", v.For)
	}
	t2 := t1.Add(2 * time.Second)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, t2)
	r.Declined(rotationTestRole, "bob-w1")
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t2.Add(time.Second)); v.Withheld {
		t.Fatalf("item 2 still reserved for %q after bob asked and took nothing", v.For)
	}
	if row := rotationTestRow(t, r, "bob", t2.Add(time.Second)); row.Passed != 1 || row.Reserved != 0 {
		t.Fatalf("bob = %+v, want the declined turn counted and nothing reserved", row)
	}
	// Bob is still waiting, so it is dealt in again on its next turn.
	r.Grant(rotationTestRole, "alice-w2", "alice", rotationTestIssue(2), false, t2.Add(time.Second))
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(4), rotationTestSettings, t2.Add(2*time.Second)); !v.Withheld || v.For != "bob" {
		t.Fatalf("verdict = %+v, want the next item reserved for bob, who is still waiting", v)
	}

	// A lane worker cannot say it took nothing; its next listing says so for
	// what was reserved before its previous one.
	p := newContributorRotation("")
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, now)
	p.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1); !v.Withheld {
		t.Fatal("item 2 must be reserved for bob's listing worker")
	}
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, t1.Add(10*time.Second))
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1.Add(11*time.Second)); !v.Withheld {
		t.Fatal("bob's first listing since the reservation is its chance to claim the item, not a decline")
	}
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, t1.Add(20*time.Second))
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1.Add(21*time.Second)); v.Withheld {
		t.Fatal("bob listed twice since the reservation and did not claim the item: it has declined")
	}
}

// An untaken turn passes on at the turn bound, and is counted.
func TestContributorRotationUntakenTurnPassesAfterBound(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	r.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)

	first := now.Add(time.Second)
	bound := rotationTestSettings.TurnPassAfter
	v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first)
	if !v.Withheld || v.For != "bob" || !v.Until.Equal(first.Add(bound)) {
		t.Fatalf("verdict = %+v, want reserved for bob until %s", v, first.Add(bound))
	}
	// Bob's worker keeps asking but never takes the item and never finishes
	// an ask empty-handed (it stalled mid-claim): the bound is the limit.
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, first.Add(bound-2*time.Second))
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound-time.Second)); !v.Withheld {
		t.Fatal("the turn passed on before the bound")
	}
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound)); v.Withheld {
		t.Fatalf("still reserved for %q at the bound: nothing may wait on an absent worker", v.For)
	}
	// Counted once, however often the item is asked about afterwards, and
	// not reserved for bob a second time: its turn passed on.
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound+time.Second)); v.Withheld {
		t.Fatal("the item was reserved again for the contributor whose turn had passed")
	}
	if row := rotationTestRow(t, r, "bob", first.Add(bound+time.Second)); row.Passed != 1 {
		t.Fatalf("bob passed = %d, want 1", row.Passed)
	}
	// A shorter configured bound applies at once.
	short := rotationSettings{TurnPassAfter: 20 * time.Second, ContinuityWindow: rotationTestSettings.ContinuityWindow}
	r.Grant(rotationTestRole, "alice-w2", "alice", rotationTestIssue(2), false, first.Add(bound+time.Second))
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, first.Add(bound+2*time.Second))
	at := first.Add(bound + 3*time.Second)
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(3), short, at); !v.Withheld || !v.Until.Equal(at.Add(20*time.Second)) {
		t.Fatalf("verdict = %+v, want item 3 reserved for bob for the configured 20s", v)
	}
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, at.Add(15*time.Second))
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(3), short, at.Add(20*time.Second)); v.Withheld {
		t.Fatal("the configured 20s bound did not pass the turn on")
	}
}

// Rework favours the contributor who opened the pull request or last worked
// it, inside the continuity window and only while that contributor is
// waiting; after the window it is shared in turn like new work.
func TestContributorRotationContinuityPrefersOriginalContributorInsideWindow(t *testing.T) {
	r := newContributorRotation("")
	returned := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	window := rotationTestSettings.ContinuityWindow
	pr := rotationItem{Key: "myorg/repo1#40", Repo: "myorg/repo1", Source: rotationSourceRework, Preferred: []string{"Alice"}, Since: returned}

	// Bob is next in the rotation, and waiting.
	r.Grant(rotationTestRole, "alice-w0", "alice", rotationTestIssue(1), false, returned)
	now := returned.Add(time.Minute)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)

	// The author is not waiting: nobody waits for an absent author.
	if v := r.Decide(rotationTestRole, "bob", pr, rotationTestSettings, now); v.Withheld {
		t.Fatalf("rework kept for %q although the author has no idle worker: continuity is never a lock", v.For)
	}
	// The author is waiting: inside the window the rework is kept for it,
	// although it is bob's turn.
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, now)
	pr2 := pr
	pr2.Key = "myorg/repo1#41"
	v := r.Decide(rotationTestRole, "bob", pr2, rotationTestSettings, now.Add(time.Second))
	if !v.Withheld || v.Reason != rotationWithheldContinuity || v.For != "alice" {
		t.Fatalf("verdict = %+v, want the rework kept for alice (continuity)", v)
	}
	// The author takes it without spending a turn.
	v = r.Decide(rotationTestRole, "alice", pr2, rotationTestSettings, now.Add(2*time.Second))
	if v.Withheld || !v.Continuity {
		t.Fatalf("verdict for the author = %+v, want a continuity hand-out", v)
	}
	r.Grant(rotationTestRole, "alice-w1", "alice", pr2, true, now.Add(2*time.Second))
	if row := rotationTestRow(t, r, "alice", now.Add(3*time.Second)); row.Given != 1 || row.Continued != 1 {
		t.Fatalf("alice = %+v, want given 1 and continued 1: continuity spends no turn", row)
	}
	// Bob is still next for new work.
	if v := r.Decide(rotationTestRole, "bob", rotationTestIssue(2), rotationTestSettings, now.Add(3*time.Second)); v.Withheld {
		t.Fatalf("bob refused new work after alice's continuity hand-out: %+v", v)
	}
	// An author whose worker asks and does not take the rework has had its
	// first refusal: the rework is not kept for it a second time.
	pr3 := pr
	pr3.Key = "myorg/repo1#44"
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w3", Login: "alice"}, now.Add(4*time.Second))
	if v := r.Decide(rotationTestRole, "bob", pr3, rotationTestSettings, now.Add(5*time.Second)); !v.Withheld || v.Reason != rotationWithheldContinuity {
		t.Fatalf("verdict = %+v, want the rework kept for alice", v)
	}
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w3", Login: "alice"}, now.Add(6*time.Second))
	r.Declined(rotationTestRole, "alice-w3")
	if v := r.Decide(rotationTestRole, "bob", pr3, rotationTestSettings, now.Add(7*time.Second)); v.Withheld {
		t.Fatalf("rework kept for %q again after it declined it: a preference, never a lock", v.For)
	}

	// After the window the preference is over: the rework goes by turn, and
	// it is bob's.
	after := returned.Add(window)
	late := pr
	late.Key = "myorg/repo1#42"
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w2", Login: "alice"}, after)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, after)
	if v := r.Decide(rotationTestRole, "alice", late, rotationTestSettings, after.Add(time.Second)); !v.Withheld || v.Reason != rotationWithheldTurn || v.For != "bob" {
		t.Fatalf("verdict for the author after the window = %+v, want bob's turn", v)
	}
	if v := r.Decide(rotationTestRole, "bob", late, rotationTestSettings, after.Add(time.Second)); v.Withheld || v.Continuity {
		t.Fatalf("verdict for bob after the window = %+v, want an ordinary hand-out in turn", v)
	}
	// A shorter configured window releases it sooner.
	short := rotationSettings{TurnPassAfter: rotationTestSettings.TurnPassAfter, ContinuityWindow: 30 * time.Second}
	early := pr
	early.Key = "myorg/repo1#43"
	early.Since = after
	if v := r.Decide(rotationTestRole, "alice", early, short, after.Add(31*time.Second)); v.Continuity {
		t.Fatal("the configured 30s window did not release the rework")
	}
}

// Whoever worked a pull request last is favoured like its author.
func TestContributorRotationContinuityFollowsLastWorker(t *testing.T) {
	s := &Server{}
	s.rotationOnce.Do(func() { s.rotation = newContributorRotation("") })
	r := s.rotation
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	first := s.rotationReworkItem(rotationTestRole, "myorg/repo1", 40, "alice", now, false)
	if len(first.Preferred) != 1 || first.Preferred[0] != "alice" {
		t.Fatalf("preferred = %v, want the author only", first.Preferred)
	}
	// Bob takes the rework over.
	r.Grant(rotationTestRole, "bob-w1", "bob", first, false, now)
	again := s.rotationReworkItem(rotationTestRole, "myorg/repo1", 40, "alice", now.Add(time.Hour), false)
	if len(again.Preferred) != 2 || again.Preferred[1] != "bob" {
		t.Fatalf("preferred = %v, want the author and bob, who worked it last", again.Preferred)
	}
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now.Add(time.Hour))
	if v := r.Decide(rotationTestRole, "carol", again, rotationTestSettings, now.Add(time.Hour+time.Second)); !v.Withheld || v.For != "bob" || v.Reason != rotationWithheldContinuity {
		t.Fatalf("verdict for a third contributor = %+v, want the rework kept for bob", v)
	}
	if v := r.Decide(rotationTestRole, "bob", again, rotationTestSettings, now.Add(time.Hour+time.Second)); !v.Continuity {
		t.Fatalf("verdict for the last worker = %+v, want continuity", v)
	}
}

// Priority decides WHICH item is next, the rotation only WHO gets it. The
// items are dealt in the callers' order: the contributor whose turn it is
// gets the higher item, and an asker out of turn is never handed it. An
// urgent item is not kept for anybody: the first eligible worker takes it,
// before any lower item, whoever has the turn.
func TestContributorRotationHigherPriorityItemGoesFirstWhoeverHasTheTurn(t *testing.T) {
	for _, turn := range []string{"alice", "bob"} {
		other := "alice"
		if turn == "alice" {
			other = "bob"
		}
		setup := func() (*contributorRotation, time.Time) {
			r := newContributorRotation("")
			now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			// other was served last, so turn is next.
			r.Grant(rotationTestRole, other+"-w0", other, rotationTestIssue(1), false, now)
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: turn + "-w1", Login: turn}, now)
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: other + "-w1", Login: other}, now)
			return r, now.Add(time.Second)
		}
		t.Run(turn+" has the turn, ordinary items", func(t *testing.T) {
			r, now := setup()
			order := []rotationItem{rotationTestIssue(7), rotationTestIssue(3)}
			taken := map[string]string{}
			// The contributor out of turn asks first. It is not handed the
			// higher item; that one is dealt to the contributor whose turn
			// it is, and the asker is dealt the next one.
			if got := rotationTestTake(r, other, other+"-w1", order, taken, now); got != 1 {
				t.Fatalf("%s, out of turn, was handed index %d, want the lower item (1)", other, got)
			}
			if got := rotationTestTake(r, turn, turn+"-w1", order, taken, now.Add(time.Second)); got != 0 {
				t.Fatalf("%s was handed index %d on its turn, want the higher-priority item (0)", turn, got)
			}
			if taken[order[0].Key] != turn || taken[order[1].Key] != other {
				t.Fatalf("dealt %v, want the higher item to %s and the lower to %s", taken, turn, other)
			}
		})
		t.Run(turn+" has the turn, urgent item", func(t *testing.T) {
			r, now := setup()
			urgent := rotationTestIssue(7)
			urgent.Urgent = true
			order := []rotationItem{urgent, rotationTestIssue(3)}
			taken := map[string]string{}
			// Priority wins over the rotation: whoever asks first takes the
			// urgent item at once, before the lower one.
			if got := rotationTestTake(r, other, other+"-w1", order, taken, now); got != 0 {
				t.Fatalf("%s asked first and was handed index %d, want the urgent item (0) although it is %s's turn", other, got, turn)
			}
			if got := rotationTestTake(r, turn, turn+"-w1", order, taken, now.Add(time.Second)); got != 1 {
				t.Fatalf("%s was handed index %d next, want the lower item (1)", turn, got)
			}
		})
	}
}

// The rotation's place and counts survive a restart; who is waiting is said
// again by the workers' next ask.
func TestContributorRotationSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), rotationStateFileName)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	r := newContributorRotation(path)
	r.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	r.Grant(rotationTestRole, "bob-w1", "bob", rotationTestIssue(2), false, now.Add(time.Second))
	pr := rotationItem{Key: "myorg/repo1#40", Repo: "myorg/repo1", Source: rotationSourceRework}
	r.Grant(rotationTestRole, "bob-w1", "bob", pr, true, now.Add(2*time.Second))

	restarted := newContributorRotation(path)
	later := now.Add(time.Minute)
	// Nobody is waiting until a worker asks again.
	if v := restarted.Decide(rotationTestRole, "bob", rotationTestIssue(3), rotationTestSettings, later); v.Withheld {
		t.Fatalf("a restarted hive reserved an item for %q before any worker asked", v.For)
	}
	restarted.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, later)
	restarted.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, later)
	lanes := restarted.Snapshot(rotationTestSettings.TurnPassAfter, later.Add(time.Second))
	if len(lanes) != 1 || lanes[0].Turn != "alice" {
		t.Fatalf("snapshot after the restart = %+v, want one lane and alice's turn (the order before the restart)", lanes)
	}
	a, b := lanes[0].Contributors[0], lanes[0].Contributors[1]
	if a.Given != 1 || b.Given != 1 || b.Continued != 1 || !a.LastGivenAt.Equal(now) {
		t.Fatalf("counts after the restart = %+v / %+v, want what was stored", a, b)
	}
	// Alice was served before bob, so the next item is alice's.
	if v := restarted.Decide(rotationTestRole, "bob", rotationTestIssue(4), rotationTestSettings, later.Add(time.Second)); !v.Withheld || v.For != "alice" {
		t.Fatalf("verdict after the restart = %+v, want alice's turn", v)
	}
	if v := restarted.Decide(rotationTestRole, "alice", rotationTestIssue(4), rotationTestSettings, later.Add(time.Second)); v.Withheld {
		t.Fatal("alice refused on the turn the stored order gives it")
	}
	if last, ok := restarted.LastWorker(rotationTestRole, pr.Key); !ok || last != "bob" {
		t.Fatalf("last worker of the PR after the restart = %q (%v), want bob", last, ok)
	}
	// An unreadable file is an empty rotation, not a failure.
	if err := writeFileAtomicUnique(path, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	if lanes := newContributorRotation(path).Snapshot(rotationTestSettings.TurnPassAfter, later); len(lanes) != 0 {
		t.Fatalf("an unreadable state file produced lanes: %+v", lanes)
	}
}

// A hand-out that never reached the worker gives the turn back, without
// rewinding past a later hand-out, and a reservation it used up stands again.
func TestContributorRotationUndoGivesTheTurnBack(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	r.Grant(rotationTestRole, "bob-w0", "bob", rotationTestIssue(1), false, now)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, now)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	g := r.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(2), false, now.Add(time.Second))
	r.Undo(g)
	// Alice is next again and still waiting.
	if v := r.Decide(rotationTestRole, "bob", rotationTestIssue(2), rotationTestSettings, now.Add(2*time.Second)); !v.Withheld || v.For != "alice" {
		t.Fatalf("verdict = %+v, want the undone hand-out to leave alice next", v)
	}
	if row := rotationTestRow(t, r, "alice", now.Add(2*time.Second)); row.Given != 0 || row.IdleWorkers != 1 {
		t.Fatalf("alice = %+v after the undo, want given 0 and one idle worker", row)
	}

	// Two workers of one contributor: undoing the first hand-out after the
	// second shipped must not put the contributor back in front.
	r2 := newContributorRotation("")
	r2.Grant(rotationTestRole, "bob-w0", "bob", rotationTestIssue(1), false, now)
	r2.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, now)
	r2.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w2", Login: "alice"}, now)
	r2.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	g1 := r2.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(2), false, now.Add(time.Second))
	r2.Grant(rotationTestRole, "alice-w2", "alice", rotationTestIssue(3), false, now.Add(2*time.Second))
	r2.Undo(g1)
	if v := r2.Decide(rotationTestRole, "bob", rotationTestIssue(4), rotationTestSettings, now.Add(3*time.Second)); v.Withheld {
		t.Fatalf("item reserved for %q: the undo rewound alice past the hand-out that did ship", v.For)
	}
	if row := rotationTestRow(t, r2, "alice", now.Add(3*time.Second)); row.Given != 1 {
		t.Fatalf("alice given = %d after one shipped and one undone hand-out, want 1", row.Given)
	}

	// A reserved item whose hand-out did not ship stays reserved.
	r3 := newContributorRotation("")
	r3.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	r3.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	if v := r3.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, now.Add(time.Second)); !v.Withheld {
		t.Fatal("item 2 must be reserved for bob")
	}
	g3 := r3.Grant(rotationTestRole, "bob-w1", "bob", rotationTestIssue(2), false, now.Add(2*time.Second))
	r3.Undo(g3)
	if v := r3.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, now.Add(3*time.Second)); !v.Withheld || v.For != "bob" {
		t.Fatalf("verdict = %+v, want the item still reserved for bob after its hand-out was undone", v)
	}
	if row := rotationTestRow(t, r3, "bob", now.Add(3*time.Second)); row.Given != 0 || row.Reserved != 1 || row.IdleWorkers != 1 {
		t.Fatalf("bob = %+v, want nothing given, one item reserved and its worker waiting", row)
	}
}

// ── Both hand-out paths, end to end ─────────────────────────────────────────

// rotationRelay registers a Clanker scanner relay of login.
func rotationRelay(hub *ContributeWSHub, login, connID string) *ContributorConnection {
	c := oneWorkerRelay(hub, login, connID)
	c.role = rotationTestRole
	c.clankerAgent = true
	c.profile.TrustTier = "trusted"
	return c
}

func rotationLaneClaim(t *testing.T, s *Server, login, instance string, number int) (int, map[string]any) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", login,
		map[string]any{"role": rotationTestRole, "repo": oneWorkerRepo, "number": number, "instance": instance})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode claim answer: %v (body %s)", err, rec.Body.String())
	}
	return rec.Code, body
}

func rotationLaneList(t *testing.T, s *Server, login, instance string) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role="+rotationTestRole+"&instance="+instance+"&sources=*", login)
	if rec.Code != http.StatusOK {
		t.Fatalf("lane listing = %d %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	return resp
}

// rotationTwoContributors is a hive with two granted scanner contributors:
// alice, whose farm polls the REST lane, and bob, who runs relays.
func rotationTwoContributors(t *testing.T) (*Server, *ContributeWSHub) {
	t.Helper()
	old := rotationStatePathOverride.Load()
	path := filepath.Join(t.TempDir(), rotationStateFileName)
	rotationStatePathOverride.Store(&path)
	t.Cleanup(func() { rotationStatePathOverride.Store(old) })
	s, hub := oneWorkerServer(t)
	s.deps.Config.Hub.ClankerAgentGrants = append(s.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: rotationTestRole})
	writeContributorProfileForTest(t, &ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted"})
	return s, hub
}

func rotationSetIssues(s *Server, numbers ...int) {
	issues := make([]map[string]any, 0, len(numbers))
	for _, n := range numbers {
		issues = append(issues, oneWorkerIssue(n))
	}
	setStatusIssues(s, issues...)
}

// The measured case: one contributor's farm claims on the REST lane, the
// other's two relays ask on the websocket. Both paths ask one turn-keeper, so
// an item that is the other contributor's turn is withheld from the farm's
// claim and reserved, the farm goes on to the next row, the relay is handed
// the reserved item on its next `ready`, and the status payload shows the
// counts.
func TestRoundRobinSharesNewWorkAcrossBothHandOutPaths(t *testing.T) {
	s, hub := rotationTwoContributors(t)
	relay1 := rotationRelay(hub, "bob", "conn-bob-1")
	relay2 := rotationRelay(hub, "bob", "conn-bob-2")

	// Nothing to do yet. Bob's relays ask and wait; alice's farm lists.
	for _, c := range []*ContributorConnection{relay1, relay2} {
		if msg := hub.selectTask(c); msg == nil || msg.Type != "task_unavailable" {
			t.Fatalf("an empty hive answered a relay %+v", msg)
		}
	}
	page := rotationLaneList(t, s, "alice", "farm-w1")
	if page.Rotation == nil || !page.Rotation.Enabled || !page.Rotation.Waiting || page.Rotation.TurnPassAfterS != int(config.DefaultRoundRobinTurnPassAfter/time.Second) {
		t.Fatalf("lane page rotation = %+v, want enabled, waiting, with the default turn bound", page.Rotation)
	}
	// A lane that has handed nothing out lets an idle relay back off.
	if msg := hub.selectTask(relay1); msg == nil || msg.RetryAfterS != 0 {
		t.Fatalf("idle relay answer on a quiet lane = %+v, want no retry hint", msg)
	}

	rotationSetIssues(s, 1, 2, 3, 4, 5, 6)
	// Alice's farm is first to every item, as it always was.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("alice's first claim = %d %v, want claimed", code, body)
	}
	code, body := rotationLaneClaim(t, s, "alice", "farm-w2", 2)
	if code != http.StatusConflict || body["status"] != laneClaimStatusWithheld || body["withheld_reason"] != rotationWithheldTurn || body["turn"] != "bob" {
		t.Fatalf("alice's second claim = %d %v, want 409 withheld, contributor_turn, turn bob", code, body)
	}
	if reason, _ := body["reason"].(string); !strings.Contains(reason, "another contributor's turn") {
		t.Fatalf("withheld reason = %q, want it to say it is another contributor's turn", reason)
	}
	// The farm is not kept from the rest of the lane: its next row is its own.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w2", 3); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("alice's claim on the next row = %d %v, want claimed", code, body)
	}
	// The row after that is bob's again, for its second idle relay.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w3", 4); code != http.StatusConflict || body["turn"] != "bob" {
		t.Fatalf("alice's claim on #4 = %d %v, want withheld for bob's second relay", code, body)
	}
	// Bob has no idle worker left that is not spoken for: the rest is alice's.
	for i, n := range []int{5, 6} {
		if code, body := rotationLaneClaim(t, s, "alice", fmt.Sprintf("farm-w%d", 3+i), n); code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("alice's claim on #%d = %d %v, want claimed", n, code, body)
		}
	}
	// Bob's relays are handed the items reserved for them, in the lane's order.
	if msg := hub.selectTask(relay1); msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("bob's relay was handed %+v, want #2", msg)
	}
	if msg := hub.selectTask(relay2); msg == nil || msg.Type != "task_assign" || msg.Number != 4 {
		t.Fatalf("bob's second relay was handed %+v, want #4", msg)
	}
	// A renewal of a claim alice holds is not a hand-out and is never asked.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w1", 1); code != http.StatusOK || body["status"] != "renewed" {
		t.Fatalf("alice's renewal = %d %v, want renewed", code, body)
	}

	// The status payload the "All agents" section reads.
	now := time.Now()
	served := s.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s.clankerStatusRows(now))
	rot := served.ContributorRotation
	if rot == nil || !rot.Enabled || len(rot.Lanes) != 1 || rot.Lanes[0].Role != rotationTestRole {
		t.Fatalf("contributorRotation = %+v, want one scanner lane", rot)
	}
	rows := map[string]FrontendContributorRotationRow{}
	for _, row := range rot.Lanes[0].Contributors {
		rows[row.Login] = row
	}
	if rows["alice"].Given != 4 || rows["bob"].Given != 2 || rows["bob"].InFlight != 2 || rows["bob"].IdleWorkers != 0 ||
		rows["bob"].Reserved != 0 || rows["bob"].Passed != 0 || rows["bob"].LastGivenAt == "" {
		t.Fatalf("rows = %+v, want alice given 4, bob given 2 with 2 in flight and nothing idle, reserved or passed", rows)
	}
	raw, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"contributorRotation"`, `"turnPassAfterS"`, `"continuityWindowS"`, `"given"`, `"continued"`, `"passed"`, `"inFlight"`, `"idleWorkers"`, `"reserved"`, `"turn"`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("status payload lacks %s", field)
		}
	}
}

// The relay path alone: a relay refused for another contributor's turn is
// told so and asked to come back soon, the waiting contributor's relay takes
// the reserved item, and an idle relay on an active lane is asked to come
// back inside the turn bound.
func TestRoundRobinRelayIsWithheldForAnotherContributorsTurn(t *testing.T) {
	s, hub := rotationTwoContributors(t)
	alice1 := rotationRelay(hub, "alice", "conn-alice-1")
	alice2 := rotationRelay(hub, "alice", "conn-alice-2")
	bob := rotationRelay(hub, "bob", "conn-bob-1")
	for _, c := range []*ContributorConnection{alice1, alice2, bob} {
		hub.selectTask(c)
	}
	rotationSetIssues(s, 1, 2)
	if msg := hub.selectTask(alice1); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("alice's first relay was handed %+v, want #1", msg)
	}
	hint := int(rotationRetryAfter(config.DefaultRoundRobinTurnPassAfter) / time.Second)
	msg := hub.selectTask(alice2)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork ||
		msg.Filtered[rotationWithheldTurn] != 1 || msg.RetryAfterS != hint || !strings.Contains(msg.Message, "another contributor's turn") {
		t.Fatalf("alice's second relay got %+v, want no_matching_work counting 1 contributor_turn, retry_after_s %d and the reason", msg, hint)
	}
	if relayHoldsIssue(alice2, 2) {
		t.Fatal("an item reserved for another contributor was committed to the asker")
	}
	if msg := hub.selectTask(bob); msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("bob's relay was handed %+v, want #2", msg)
	}
	rotationSetIssues(s, 1, 2, 3)
	if msg := hub.selectTask(alice2); msg == nil || msg.Type != "task_assign" || msg.Number != 3 {
		t.Fatalf("alice's second relay was handed %+v after bob's turn, want #3", msg)
	}
	// The lane is active and alice has a relay waiting: an idle relay of bob
	// is asked to come back inside the turn bound instead of backing off.
	alice3 := rotationRelay(hub, "alice", "conn-alice-3")
	if msg := hub.selectTask(alice3); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("alice's third relay got %+v, want nothing left", msg)
	}
	bob2 := rotationRelay(hub, "bob", "conn-bob-2")
	if msg := hub.selectTask(bob2); msg == nil || msg.Type != "task_unavailable" || msg.RetryAfterS != hint {
		t.Fatalf("idle relay answer on an active lane = %+v, want retry_after_s %d", msg, hint)
	}
	// A relay that closed is not a waiting worker.
	hub.rotationRelayForget(alice3)
	now := time.Now()
	for _, row := range s.contributorRotationStatus(now, nil).Lanes[0].Contributors {
		if row.Login == "alice" && row.IdleWorkers != 0 {
			t.Fatalf("alice idle workers = %d after its only idle relay closed, want 0", row.IdleWorkers)
		}
	}
}

// A `ready` with fix_only is a relay ask like any other (hivecommons/hive#22785
// meets #26265): the fix-only relay's contributor waits on rework, a queued fix
// that is another contributor's turn is left for that contributor — the
// fix-only steady state of every relay that has used up its task batch — and
// the fix the reserved-for contributor's relay is handed is booked as its
// hand-out.
func TestRoundRobinFixOnlyReadyTakesQueuedReworkInTurn(t *testing.T) {
	hub, s := covK2Hub(t)
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	// Alice was served a moment ago, so the next rework is bob's turn.
	s.contributorRotationStore().Grant(rotationTestRole, "relay:seed", "alice",
		rotationIssueItem("org/r", "org/r#1", false), false, time.Now())
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	alice.role = rotationTestRole
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	bob.role = rotationTestRole

	// Bob's fix-only relay asks first and finds nothing: its contributor waits.
	if msg := hub.selectFixOnlyTask(bob); msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixOnlyNoFix {
		t.Fatalf("bob's fix-only ready on an empty queue = %+v, want fix_only_no_fix", msg)
	}
	// Carol's PR comes back for rework, past the continuity window.
	if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
		t.Fatal("the rework item was not queued")
	}
	// Alice's fix-only relay asks: the rework is bob's turn, so it is withheld,
	// and the answer says so and asks the relay back inside the turn bound.
	hint := int(rotationRetryAfter(config.DefaultRoundRobinTurnPassAfter) / time.Second)
	msg := hub.selectFixOnlyTask(alice)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixOnlyNoFix ||
		msg.RetryAfterS != hint || !strings.Contains(msg.Message, "another contributor's turn") {
		t.Fatalf("alice's fix-only ready = %+v, want fix_only_no_fix, retry_after_s %d and the turn reason", msg, hint)
	}
	if queued := hub.fixQueue().Queued(""); len(queued) != 1 || queued[0].Number != 5 {
		t.Fatalf("queued after alice's ask = %+v, want the rework still queued", queued)
	}
	alice.mu.Lock()
	held := len(alice.fixTasks)
	alice.mu.Unlock()
	if held != 0 {
		t.Fatalf("alice was handed %d fix tasks out of turn", held)
	}
	// Bob's fix-only relay asks again and is handed the rework reserved for it.
	if msg := hub.selectFixOnlyTask(bob); msg == nil || msg.Type != "task_assign" || msg.Kind != taskKindFixPR || msg.Number != 5 {
		t.Fatalf("bob's fix-only ready = %+v, want the queued rework #5", msg)
	}
	// The hand-out is booked: the reservation spent bob's turn, and neither of
	// the two asking relays waits any longer.
	rows := map[string]FrontendContributorRotationRow{}
	for _, row := range s.contributorRotationStatus(time.Now(), nil).Lanes[0].Contributors {
		rows[row.Login] = row
	}
	if rows["alice"].Given != 1 || rows["bob"].Given != 1 || rows["bob"].IdleWorkers != 0 || rows["bob"].Reserved != 0 || rows["bob"].Passed != 0 {
		t.Fatalf("rows = %+v, want alice given 1 (the seed), bob given 1 with nothing idle, reserved or passed", rows)
	}
}

// With contribute.contributor_round_robin off the first to ask wins, as
// before, and nothing is counted.
func TestRoundRobinOffLeavesFirstToAskWins(t *testing.T) {
	off := false
	s, hub := rotationTwoContributors(t)
	s.deps.Config.Contribute.ContributorRoundRobin = &off
	a1, a2, b := rotationRelay(hub, "alice", "c-a1"), rotationRelay(hub, "alice", "c-a2"), rotationRelay(hub, "bob", "c-b1")
	for _, c := range []*ContributorConnection{a1, a2, b} {
		hub.selectTask(c)
	}
	rotationSetIssues(s, 1, 2)
	for i, c := range []*ContributorConnection{a1, a2} {
		if msg := hub.selectTask(c); msg == nil || msg.Type != "task_assign" || msg.Number != i+1 {
			t.Fatalf("with the round-robin off alice's relay %d was handed %+v, want #%d", i+1, msg, i+1)
		}
	}
	now := time.Now()
	if rot := s.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s.clankerStatusRows(now)).ContributorRotation; rot == nil || rot.Enabled || len(rot.Lanes) != 0 {
		t.Fatalf("contributorRotation with the setting off = %+v, want enabled false and no lanes", rot)
	}
}

// A lane worker whose next claim would be refused at_cap is not an eligible
// idle worker: its listing does not make its contributor wait for a turn.
func TestRoundRobinLaneWorkerAtCapIsNotWaiting(t *testing.T) {
	s, _ := rotationTwoContributors(t)
	grants := s.deps.Config.Hub.ClankerAgentGrants
	for i := range grants {
		if grants[i].Login == "alice" && grants[i].Role == rotationTestRole {
			grants[i].MaxRunners = 1
		}
	}
	rotationSetIssues(s, 1, 2)
	if page := rotationLaneList(t, s, "alice", "farm-w1"); page.Rotation == nil || !page.Rotation.Waiting {
		t.Fatalf("an idle worker under the cap must be waiting: %+v", page.Rotation)
	}
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w1", 1); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("claim = %d %v, want claimed", code, body)
	}
	// The instance holds its one item, and the login's fleet is at max_runners.
	for _, instance := range []string{"farm-w1", "farm-w2"} {
		if page := rotationLaneList(t, s, "alice", instance); page.Rotation == nil || page.Rotation.Waiting {
			t.Fatalf("%s at its cap was registered as waiting: %+v", instance, page.Rotation)
		}
	}
	// So nothing is reserved for alice, and bob takes the next item.
	if code, body := rotationLaneClaim(t, s, "bob", "bob-w1", 2); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("bob's claim = %d %v, want claimed: no worker of alice can take the item", code, body)
	}
	// A listing without an instance is never an ask.
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role="+rotationTestRole, "bob")
	var page clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.Rotation == nil || page.Rotation.Waiting {
		t.Fatalf("a listing without an instance was registered as waiting: %+v (%v)", page.Rotation, err)
	}
}

// An issue a contributor already holds (its own unexpired lease) is its work
// in progress, not new work: a re-ask from that contributor is handed nothing
// while the lease stands (#29086 — a relay that wants its dropped task back
// resumes it through task_progress, never through selection), and the issue is
// never reserved for another contributor that could not take it.
func TestRoundRobinOwnLeasedIssueIsNotRotated(t *testing.T) {
	s, hub := rotationTwoContributors(t)
	alice := rotationRelay(hub, "alice", "conn-alice-1")
	bob := rotationRelay(hub, "bob", "conn-bob-1")
	rotationSetIssues(s, 1)
	if msg := hub.selectTask(alice); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("alice was handed %+v, want #1", msg)
	}
	// Bob asks, finds the issue held, and waits: it is next in the rotation.
	if msg := hub.selectTask(bob); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("bob was handed %+v, want nothing", msg)
	}
	// Alice's relay lost the task without releasing it (its lease stands) and
	// asks again: the lease holds #1 against her own next ask exactly as it
	// does against bob's, so she is handed nothing — not her own issue back,
	// and not a rotation turn spent on it either.
	alice.mu.Lock()
	alice.currentTask = nil
	alice.mu.Unlock()
	if msg := hub.selectTask(alice); msg == nil || msg.Type != "task_unavailable" {
		t.Fatalf("alice asked again and was handed %+v, want nothing: her own live lease holds #1 (#29086)", msg)
	}
	now := time.Now()
	for _, row := range s.contributorRotationStatus(now, nil).Lanes[0].Contributors {
		if row.Login == "alice" && (row.Given != 1 || row.Continued != 0) {
			t.Fatalf("alice = %+v, want given 1 and continued 0: the refused re-ask spent no turn and booked no continuity", row)
		}
		if row.Login == "bob" && (row.Reserved != 0 || row.Passed != 0) {
			t.Fatalf("bob = %+v, want nothing reserved for it and no turn passed", row)
		}
	}
}

// Priority wins over the rotation on both hand-out paths: an item the hive's
// priority-items classifier marks (hivecommons/hive#26224; here a label named
// in hub.priority_items.labels) is never reserved for another contributor,
// while the ordinary item beside it is. With hub.priority_items off the same
// item is ordinary again: the rotation keeps no definition of its own.
func TestRoundRobinPriorityItemIsNeverReserved(t *testing.T) {
	setup := func(t *testing.T) (*Server, *ContributeWSHub, *ContributorConnection) {
		s, hub := rotationTwoContributors(t)
		s.deps.Config.Hub.PriorityItems = &config.PriorityItemsConfig{Labels: []string{"urgent-fix"}}
		alice1 := rotationRelay(hub, "alice", "conn-alice-1")
		alice2 := rotationRelay(hub, "alice", "conn-alice-2")
		bob := rotationRelay(hub, "bob", "conn-bob-1")
		for _, c := range []*ContributorConnection{alice1, alice2, bob} {
			hub.selectTask(c)
		}
		// Alice is served first, so bob, who is waiting, is next. She is
		// handed the ordinary #1 before the marked issue is listed: relay
		// selection offers a priority issue first (hivecommons/hive#26453),
		// so with all three listed she would take #2 here and leave the
		// subtests nothing to ask for.
		setStatusIssues(s, oneWorkerIssue(1))
		if msg := hub.selectTask(alice1); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
			t.Fatalf("alice's first relay was handed %+v, want the ordinary issue #1", msg)
		}
		marked := oneWorkerIssue(2)
		marked["labels"] = []any{"stage/010-actionable", "urgent-fix"}
		setStatusIssues(s, oneWorkerIssue(1), marked, oneWorkerIssue(3))
		return s, hub, alice2
	}
	t.Run("relay", func(t *testing.T) {
		_, hub, alice2 := setup(t)
		msg := hub.selectTask(alice2)
		if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
			t.Fatalf("alice's second relay was handed %+v, want the priority item #2 although it is bob's turn", msg)
		}
	})
	t.Run("lane claim", func(t *testing.T) {
		s, _, _ := setup(t)
		if code, body := rotationLaneClaim(t, s, "alice", "farm-w1", 2); code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("alice's claim on the priority item = %d %v, want claimed although it is bob's turn", code, body)
		}
	})
	t.Run("priority items off", func(t *testing.T) {
		s, hub, alice2 := setup(t)
		off := false
		s.deps.Config.Hub.PriorityItems.Enabled = &off
		if msg := hub.selectTask(alice2); msg != nil && msg.Type == "task_assign" && msg.Number == 2 {
			t.Fatalf("with hub.priority_items off #2 is an ordinary item and bob's turn, but alice was handed it: %+v", msg)
		}
	})
}
