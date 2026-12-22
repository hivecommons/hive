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
)

// hivecommons/hive#26265: new work is shared in turn across contributors, not
// handed to whichever worker asks first.

const rotationTestRole = "scanner"

var rotationTestSettings = rotationSettings{TurnPassAfter: 90 * time.Second, ContinuityWindow: 10 * time.Minute}

func rotationTestIssue(n int) rotationItem {
	return rotationIssueItem("myorg/repo1", fmt.Sprintf("myorg/repo1#%d", n))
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
// taken, or -1 with every item withheld.
func rotationTestTake(r *contributorRotation, login, worker string, items []rotationItem, taken map[string]bool, now time.Time) int {
	for i, it := range items {
		if taken[it.Key] {
			continue
		}
		v := r.Decide(rotationTestRole, login, it, rotationTestSettings, now)
		if v.Withheld {
			continue
		}
		r.Grant(rotationTestRole, worker, login, it, v.Continuity, now)
		taken[it.Key] = true
		return i
	}
	return -1
}

// Two contributors, one with 50 idle workers and one with 2, receive new
// items alternately until the smaller one has no idle worker left; then the
// larger one takes the rest without waiting.
func TestContributorRotationFiftyAndTwoWorkersAlternate(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	big := rotationTestFleet(r, "alice", 50, now)
	small := rotationTestFleet(r, "bob", 2, now)
	var items []rotationItem
	for n := 1; n <= 8; n++ {
		items = append(items, rotationTestIssue(n))
	}
	taken := map[string]bool{}
	var order []string
	nextBig, nextSmall := 0, 0
	for len(order) < len(items) {
		now = now.Add(time.Second)
		// The big fleet always asks first: that is the race it used to win.
		if got := rotationTestTake(r, "alice", big[nextBig], items, taken, now); got >= 0 {
			order = append(order, fmt.Sprintf("alice:%d", got+1))
			nextBig++
			continue
		}
		if nextSmall >= len(small) {
			t.Fatalf("alice was refused with no idle worker of bob left; order so far %v", order)
		}
		got := rotationTestTake(r, "bob", small[nextSmall], items, taken, now)
		if got < 0 {
			t.Fatalf("bob's idle worker was refused on its own turn; order so far %v", order)
		}
		order = append(order, fmt.Sprintf("bob:%d", got+1))
		nextSmall++
	}
	want := "alice:1 bob:2 alice:3 bob:4 alice:5 alice:6 alice:7 alice:8"
	if got := strings.Join(order, " "); got != want {
		t.Fatalf("hand-out order = %s\nwant            %s", got, want)
	}
	lanes := r.Snapshot(rotationTestSettings.TurnPassAfter, now)
	if len(lanes) != 1 || len(lanes[0].Contributors) != 2 {
		t.Fatalf("snapshot = %+v, want one lane with two contributors", lanes)
	}
	a, b := lanes[0].Contributors[0], lanes[0].Contributors[1]
	if a.Login != "alice" || a.Given != 6 || a.IdleWorkers != 44 || b.Login != "bob" || b.Given != 2 || b.IdleWorkers != 0 {
		t.Fatalf("counts = %+v / %+v, want alice given 6 with 44 idle, bob given 2 with 0 idle", a, b)
	}
	if lanes[0].Turn != "alice" {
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

	// A waiting worker that asks again and takes nothing has declined what it
	// could see: the item is free at once, long before the turn bound.
	r := newContributorRotation("")
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, now)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, now)
	r.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	t1 := now.Add(time.Second)
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1); !v.Withheld || v.For != "bob" || v.Reason != rotationWithheldTurn {
		t.Fatalf("verdict = %+v, want item 2 kept for bob, who is waiting and was served less recently", v)
	}
	t2 := t1.Add(2 * time.Second)
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, t2)
	r.Declined(rotationTestRole, "bob-w1", t2)
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t2.Add(time.Second)); v.Withheld {
		t.Fatalf("item 2 still kept for %q after bob asked and took nothing", v.For)
	}
	// A new item first asked for after that decline is bob's to take again.
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(3), rotationTestSettings, t2.Add(2*time.Second)); !v.Withheld {
		t.Fatal("a new item must be kept for bob, who is still waiting and still next")
	}

	// A lane worker cannot say it took nothing; its next listing says so for
	// everything offered before its previous one.
	p := newContributorRotation("")
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, now)
	p.Grant(rotationTestRole, "alice-w1", "alice", rotationTestIssue(1), false, now)
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1); !v.Withheld {
		t.Fatal("item 2 must be kept for bob's listing worker")
	}
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, t1.Add(10*time.Second))
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1.Add(11*time.Second)); !v.Withheld {
		t.Fatal("bob's first listing since the item appeared is its chance to claim it, not a decline")
	}
	p.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-lane", Login: "bob", Polls: true}, t1.Add(20*time.Second))
	if v := p.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, t1.Add(21*time.Second)); v.Withheld {
		t.Fatal("bob listed twice since the item appeared and did not claim it: it has declined")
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
		t.Fatalf("verdict = %+v, want kept for bob until %s", v, first.Add(bound))
	}
	// Bob keeps asking but never takes the item and never finishes an ask
	// empty-handed (a worker that stalled mid-claim): the bound is the limit.
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, first.Add(bound-2*time.Second))
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound-time.Second)); !v.Withheld {
		t.Fatal("the turn passed on before the bound")
	}
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound)); v.Withheld {
		t.Fatalf("still kept for %q at the bound: nothing may wait on an absent worker", v.For)
	}
	// Counted once, however often the item is asked about afterwards.
	r.Decide(rotationTestRole, "alice", rotationTestIssue(2), rotationTestSettings, first.Add(bound+time.Second))
	for _, c := range r.Snapshot(bound, first.Add(bound+time.Second))[0].Contributors {
		if c.Login == "bob" && c.Passed != 1 {
			t.Fatalf("bob passed = %d, want 1", c.Passed)
		}
	}
	// A shorter configured bound applies at once.
	short := rotationSettings{TurnPassAfter: 20 * time.Second, ContinuityWindow: rotationTestSettings.ContinuityWindow}
	r.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, first.Add(bound+2*time.Second))
	at := first.Add(bound + 3*time.Second)
	if v := r.Decide(rotationTestRole, "alice", rotationTestIssue(3), short, at); !v.Withheld {
		t.Fatal("item 3 must be kept for bob")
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
	for _, c := range r.Snapshot(rotationTestSettings.TurnPassAfter, now.Add(3*time.Second))[0].Contributors {
		if c.Login == "alice" && (c.Given != 1 || c.Continued != 1) {
			t.Fatalf("alice given %d continued %d, want 1 and 1: continuity spends no turn", c.Given, c.Continued)
		}
	}
	// Bob is still next for new work.
	if v := r.Decide(rotationTestRole, "bob", rotationTestIssue(2), rotationTestSettings, now.Add(3*time.Second)); v.Withheld {
		t.Fatalf("bob refused new work after alice's continuity hand-out: %+v", v)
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
	first := s.rotationReworkItem(rotationTestRole, "myorg/repo1", 40, "alice", now)
	if len(first.Preferred) != 1 || first.Preferred[0] != "alice" {
		t.Fatalf("preferred = %v, want the author only", first.Preferred)
	}
	// Bob takes the rework over.
	r.Grant(rotationTestRole, "bob-w1", "bob", first, false, now)
	again := s.rotationReworkItem(rotationTestRole, "myorg/repo1", 40, "alice", now.Add(time.Hour))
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

// Priority decides WHICH item is next, the rotation only WHO gets it: the
// higher-priority item is handed out before the lower one whoever's turn it
// is, and a contributor whose turn it is not is not handed the lower item
// instead.
func TestContributorRotationHigherPriorityItemGoesFirstWhoeverHasTheTurn(t *testing.T) {
	high, low := rotationTestIssue(7), rotationTestIssue(3)
	order := []rotationItem{high, low}
	for _, turn := range []string{"alice", "bob"} {
		t.Run(turn+" has the turn", func(t *testing.T) {
			r := newContributorRotation("")
			now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			other := "alice"
			if turn == "alice" {
				other = "bob"
			}
			// other was served last, so turn is next.
			r.Grant(rotationTestRole, other+"-w0", other, rotationTestIssue(1), false, now)
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: turn + "-w1", Login: turn}, now)
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: other + "-w1", Login: other}, now)
			taken := map[string]bool{}
			now = now.Add(time.Second)
			// The contributor whose turn it is NOT asks first and is handed
			// nothing: not the high item, and not the low one in its place.
			if got := rotationTestTake(r, other, other+"-w1", order, taken, now); got != -1 {
				t.Fatalf("%s was handed item %d out of turn", other, got)
			}
			if got := rotationTestTake(r, turn, turn+"-w1", order, taken, now); got != 0 {
				t.Fatalf("%s was handed index %d on its turn, want the high-priority item first", turn, got)
			}
			if got := rotationTestTake(r, other, other+"-w1", order, taken, now.Add(time.Second)); got != 1 {
				t.Fatalf("%s was handed index %d next, want the low-priority item", other, got)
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
		t.Fatalf("a restarted hive kept an item for %q before any worker asked", v.For)
	}
	restarted.Ask(rotationAsk{Role: rotationTestRole, Worker: "alice-w1", Login: "alice"}, later)
	restarted.Ask(rotationAsk{Role: rotationTestRole, Worker: "bob-w1", Login: "bob"}, later)
	// Alice was served before bob, so alice is still next.
	if v := restarted.Decide(rotationTestRole, "bob", rotationTestIssue(4), rotationTestSettings, later.Add(time.Second)); !v.Withheld || v.For != "alice" {
		t.Fatalf("verdict after the restart = %+v, want alice's turn (the order before the restart)", v)
	}
	if v := restarted.Decide(rotationTestRole, "alice", rotationTestIssue(4), rotationTestSettings, later.Add(time.Second)); v.Withheld {
		t.Fatal("alice refused on the turn the stored order gives it")
	}
	lanes := restarted.Snapshot(rotationTestSettings.TurnPassAfter, later.Add(time.Second))
	if len(lanes) != 1 || lanes[0].Turn != "alice" {
		t.Fatalf("snapshot after the restart = %+v, want one lane and alice's turn", lanes)
	}
	a, b := lanes[0].Contributors[0], lanes[0].Contributors[1]
	if a.Given != 1 || b.Given != 1 || b.Continued != 1 || !a.LastGivenAt.Equal(now) {
		t.Fatalf("counts after the restart = %+v / %+v, want what was stored", a, b)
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

// A hand-out that never reached the worker gives the turn back.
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
	for _, c := range r.Snapshot(rotationTestSettings.TurnPassAfter, now.Add(2*time.Second))[0].Contributors {
		if c.Login == "alice" && (c.Given != 0 || c.IdleWorkers != 1) {
			t.Fatalf("alice given %d idle %d after the undo, want 0 and 1", c.Given, c.IdleWorkers)
		}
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
	old := rotationStatePathOverride
	rotationStatePathOverride = filepath.Join(t.TempDir(), rotationStateFileName)
	t.Cleanup(func() { rotationStatePathOverride = old })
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
// the farm's claim is withheld while a relay of the other contributor is
// waiting, the relay is handed the item on its next `ready`, and the status
// payload shows the counts.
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
	// With another contributor waiting, an idle relay is asked to come back
	// inside the turn bound instead of backing off.
	msg := hub.selectTask(relay1)
	if msg == nil || msg.RetryAfterS != int(rotationRetryAfter(config.DefaultRoundRobinTurnPassAfter)/time.Second) {
		t.Fatalf("idle relay answer = %+v, want retry_after_s inside the turn bound", msg)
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
	// A lower item is not handed to alice in its place.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w2", 3); code != http.StatusConflict || body["status"] != laneClaimStatusWithheld {
		t.Fatalf("alice's claim on a lower item = %d %v, want withheld too", code, body)
	}
	// Bob's relay is handed the next item in the lane's order.
	msg = hub.selectTask(relay1)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("bob's relay was handed %+v, want #2", msg)
	}
	// Alice again, then bob's second relay, then alice with nobody waiting.
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w2", 3); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("alice's claim after bob's turn = %d %v, want claimed", code, body)
	}
	if code, body := rotationLaneClaim(t, s, "alice", "farm-w3", 4); code != http.StatusConflict || body["turn"] != "bob" {
		t.Fatalf("alice's next claim = %d %v, want withheld for bob's second relay", code, body)
	}
	msg = hub.selectTask(relay2)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 4 {
		t.Fatalf("bob's second relay was handed %+v, want #4", msg)
	}
	for i, n := range []int{5, 6} {
		if code, body := rotationLaneClaim(t, s, "alice", fmt.Sprintf("farm-w%d", 3+i), n); code != http.StatusOK || body["status"] != "claimed" {
			t.Fatalf("alice's claim on #%d with no worker of bob idle = %d %v, want claimed", n, code, body)
		}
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
	if rows["alice"].Given != 4 || rows["bob"].Given != 2 || rows["bob"].InFlight != 2 || rows["bob"].IdleWorkers != 0 || rows["bob"].LastGivenAt == "" {
		t.Fatalf("rows = %+v, want alice given 4, bob given 2 with 2 in flight and none idle", rows)
	}
	raw, err := json.Marshal(served)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"contributorRotation"`, `"turnPassAfterS"`, `"continuityWindowS"`, `"given"`, `"continued"`, `"passed"`, `"inFlight"`, `"idleWorkers"`, `"turn"`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("status payload lacks %s", field)
		}
	}
}

// The relay path alone: a relay refused for another contributor's turn is
// told so, the waiting contributor's relay takes the item, and a relay whose
// worker-level gate refuses it does not hold a turn.
func TestRoundRobinRelayIsWithheldForAnotherContributorsTurn(t *testing.T) {
	s, hub := rotationTwoContributors(t)
	alice1 := rotationRelay(hub, "alice", "conn-alice-1")
	alice2 := rotationRelay(hub, "alice", "conn-alice-2")
	bob := rotationRelay(hub, "bob", "conn-bob-1")
	for _, c := range []*ContributorConnection{alice1, alice2, bob} {
		hub.selectTask(c)
	}
	rotationSetIssues(s, 1, 2, 3)
	if msg := hub.selectTask(alice1); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("alice's first relay was handed %+v, want #1", msg)
	}
	msg := hub.selectTask(alice2)
	if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork ||
		msg.Filtered[rotationWithheldTurn] != 2 || msg.RetryAfterS <= 0 || !strings.Contains(msg.Message, "another contributor's turn") {
		t.Fatalf("alice's second relay got %+v, want no_matching_work counting 2 contributor_turn, a retry hint and the reason", msg)
	}
	if relayHoldsIssue(alice2, 2) {
		t.Fatal("an item kept for another contributor was committed to the asker")
	}
	if msg := hub.selectTask(bob); msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("bob's relay was handed %+v, want #2", msg)
	}
	if msg := hub.selectTask(alice2); msg == nil || msg.Type != "task_assign" || msg.Number != 3 {
		t.Fatalf("alice's second relay was handed %+v after bob's turn, want #3", msg)
	}
}

// With contribute.contributor_round_robin off the first to ask wins, as
// before, and nothing is counted.
func TestRoundRobinOffLeavesFirstToAskWins(t *testing.T) {
	off := false
	s2, hub2 := rotationTwoContributors(t)
	s2.deps.Config.Contribute.ContributorRoundRobin = &off
	a1, a2, b := rotationRelay(hub2, "alice", "c-a1"), rotationRelay(hub2, "alice", "c-a2"), rotationRelay(hub2, "bob", "c-b1")
	for _, c := range []*ContributorConnection{a1, a2, b} {
		hub2.selectTask(c)
	}
	rotationSetIssues(s2, 1, 2)
	for i, c := range []*ContributorConnection{a1, a2} {
		if msg := hub2.selectTask(c); msg == nil || msg.Type != "task_assign" || msg.Number != i+1 {
			t.Fatalf("with the round-robin off alice's relay %d was handed %+v, want #%d", i+1, msg, i+1)
		}
	}
	now := time.Now()
	if rot := s2.statusForDashboard(&StatusPayload{HiveID: "h"}, now, s2.clankerStatusRows(now)).ContributorRotation; rot == nil || rot.Enabled || len(rot.Lanes) != 0 {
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
	// So bob is not kept waiting for alice's turn.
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
