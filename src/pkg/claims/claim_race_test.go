package claims

import (
	"sync"
	"testing"
	"time"
)

// TestConcurrentReplicaClaims_ExactlyOneWins simulates autoscaled replicas of
// one lane racing on the same issue. The ledger serialises them; the winner is
// the one that gets OutcomeClaimed, every other replica is Held (same rank,
// no Force) and must back off instead of writing a claim label.
func TestConcurrentReplicaClaims_ExactlyOneWins(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})
	replicas := []string{"scanner", "scanner-2", "scanner-3", "scanner-4"}

	var wg sync.WaitGroup
	results := make([]Result, len(replicas))
	for i, agent := range replicas {
		wg.Add(1)
		go func(i int, agent string) {
			defer wg.Done()
			res, err := l.Claim(Request{Repo: "o/r", Issue: 21860, Holder: agent, HolderID: agent, Kind: KindAgent})
			if err != nil {
				t.Errorf("%s: Claim: %v", agent, err)
			}
			results[i] = res
		}(i, agent)
	}
	wg.Wait()

	winners := 0
	winner := ""
	for i, res := range results {
		if res.Outcome == OutcomeClaimed {
			winners++
			winner = replicas[i]
			continue
		}
		if res.Outcome != OutcomeHeld {
			t.Fatalf("%s: outcome = %s, want held (loser backs off)", replicas[i], res.Outcome)
		}
	}
	if winners != 1 {
		t.Fatalf("%d replicas claim the issue, want exactly 1", winners)
	}
	held, ok := l.Lookup("o/r", 21860)
	if !ok {
		t.Fatal("no live claim after the race")
	}
	if held.Holder != winner {
		t.Fatalf("live holder = %q, want the single winner %q", held.Holder, winner)
	}
}

// TestClaimOnStartReplicaRace_OneStartedOneBacksOff drives the real start
// seam: two replicas of a lane both observed the issue in their demand
// snapshot. Only one listing can be recorded for the issue, and only that
// listed replica may turn its start signal into a claim.
func TestClaimOnStartReplicaRace_OneStartedOneBacksOff(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})

	if _, listed := l.MarkListed("o/r", 21860, "scanner-2"); !listed {
		t.Fatal("first replica's listing was refused")
	}
	if _, listed := l.MarkListed("o/r", 21860, "scanner-4"); listed {
		t.Fatal("second replica listed an issue already listed to its sibling")
	}

	var wg sync.WaitGroup
	type outcome struct {
		started bool
		res     Result
	}
	got := make([]outcome, 2)
	agents := []string{"scanner-2", "scanner-4"}
	for i, agent := range agents {
		wg.Add(1)
		go func(i int, agent string) {
			defer wg.Done()
			res, started, err := l.ClaimOnStart("o/r", 21860, agent, false)
			if err != nil {
				t.Errorf("%s: ClaimOnStart: %v", agent, err)
			}
			got[i] = outcome{started: started, res: res}
		}(i, agent)
	}
	wg.Wait()

	if !got[0].started || got[0].res.Outcome != OutcomeClaimed {
		t.Fatalf("listed replica: started=%v outcome=%s, want claimed", got[0].started, got[0].res.Outcome)
	}
	if got[1].started {
		t.Fatalf("sibling replica started too: outcome=%s", got[1].res.Outcome)
	}
	if c, ok := l.Lookup("o/r", 21860); !ok || c.Holder != "scanner-2" {
		t.Fatalf("live holder = %+v, %v; want scanner-2", c, ok)
	}
}

// TestClaimOnStartOrList_TwoReplicasExactlyOneWins covers the claim-request
// path where the request can arrive before the kick listing is recorded:
// several replicas of one lane race on an unlisted issue, exactly one lists
// and claims, and every loser is told the winner's name (never an empty
// holder) so it can back off.
func TestClaimOnStartOrList_TwoReplicasExactlyOneWins(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})
	agents := []string{"scanner-2", "scanner-4"}

	var wg sync.WaitGroup
	type outcome struct {
		started bool
		holder  string
		err     error
	}
	got := make([]outcome, len(agents))
	for i, agent := range agents {
		wg.Add(1)
		go func(i int, agent string) {
			defer wg.Done()
			res, started, err := l.ClaimOnStartOrList("o/r", 21860, agent, false)
			got[i] = outcome{started: started, holder: res.Claim.Holder, err: err}
		}(i, agent)
	}
	wg.Wait()

	winners := 0
	for i, o := range got {
		if o.err != nil {
			t.Fatalf("%s: %v", agents[i], o.err)
		}
		if o.started {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d replicas won, want exactly 1: %+v", winners, got)
	}
	c, ok := l.Lookup("o/r", 21860)
	if !ok {
		t.Fatal("no ledger claim after the race")
	}
	for i, o := range got {
		if o.started {
			continue
		}
		if o.holder == "" {
			t.Fatalf("loser %s was told no holder: %+v", agents[i], got)
		}
		if o.holder != c.Holder {
			t.Fatalf("loser %s told holder %q, ledger holds %q", agents[i], o.holder, c.Holder)
		}
	}
}

// TestClaimOnStartStaleReplicaClaimCanBeTakenOver covers the sweep path: a
// dead replica's claim lapses with its TTL, after which another replica (or a
// restarted one) can be listed and claim the issue. The stale label itself is
// the reconciler's job; the ledger must not block the takeover.
func TestClaimOnStartStaleReplicaClaimCanBeTakenOver(t *testing.T) {
	l, now := newTestLedger(t, Hooks{})
	l.MarkListed("o/r", 21860, "scanner-2")
	res, started, err := l.ClaimOnStart("o/r", 21860, "scanner-2", false)
	if err != nil || !started || res.Outcome != OutcomeClaimed {
		t.Fatalf("initial claim = %+v started=%v err=%v", res, started, err)
	}

	*now = now.Add(DefaultAgentTTL + time.Minute)
	if li, listed := l.MarkListed("o/r", 21860, "scanner-4"); !listed || li.Holder != "scanner-4" {
		t.Fatalf("stale issue not listable: %+v, %v", li, listed)
	}
	res, started, err = l.ClaimOnStart("o/r", 21860, "scanner-4", false)
	if err != nil || !started || res.Outcome != OutcomeClaimed {
		t.Fatalf("stale-claim takeover = %+v started=%v err=%v", res, started, err)
	}
	if c, ok := l.Lookup("o/r", 21860); !ok || c.Holder != "scanner-4" {
		t.Fatalf("live holder = %+v, %v; want scanner-4", c, ok)
	}
}

// TestUnlistReleasesAListing covers cleanup of a listing made by a claim
// attempt that admission then refused: the issue must not stay withheld from
// other workers for the listing TTL, and another holder's listing is untouched.
func TestUnlistReleasesAListing(t *testing.T) {
	l, _ := newTestLedger(t, Hooks{})
	if _, ok := l.MarkListed("o/r", 7, "scanner-2"); !ok {
		t.Fatal("MarkListed")
	}
	if l.Unlist("o/r", 7, "scanner-4") {
		t.Fatal("Unlist removed another holder's listing")
	}
	if _, ok := l.Listed("o/r", 7); !ok {
		t.Fatal("wrong-holder Unlist dropped the listing")
	}
	if !l.Unlist("o/r", 7, "scanner-2") {
		t.Fatal("Unlist did not remove the owner's listing")
	}
	if _, ok := l.Listed("o/r", 7); ok {
		t.Fatal("listing survived Unlist")
	}
}

// TestReplicaBase keeps lane derivation conservative: only "<base>-<2..5>"
// names are replicas; ordinary agents keep their full name.
func TestReplicaBase(t *testing.T) {
	cases := map[string]string{
		"scanner":         "scanner",
		"scanner-2":       "scanner",
		"scanner-5":       "scanner",
		"code_reviewer":   "code_reviewer",
		"code_reviewer-2": "code_reviewer",
		"worker-1":        "worker-1", // -1 is not a derived replica
		"worker-6":        "worker-6", // above the replica cap
		"worker-x":        "worker-x",
		"-2":              "-2",
		"":                "",
	}
	for in, want := range cases {
		if got := ReplicaBase(in); got != want {
			t.Errorf("ReplicaBase(%q) = %q, want %q", in, got, want)
		}
	}
}
