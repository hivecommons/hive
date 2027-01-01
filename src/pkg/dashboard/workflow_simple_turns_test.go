package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func turnWorkerConn(id string) *ContributorConnection {
	return &ContributorConnection{profile: &ContributorProfile{GitHubUsername: id, ContributorID: "c-" + id, TrustTier: "contributor"}, lastPong: time.Now()}
}

// hivecommons/hive#29157: a relay that failed an issue got it back 3 seconds
// later. It is passed over while another worker is free, and only then: no
// timer keeps an issue from the only worker there is.
func TestAWorkerIsPassedOverOnlyWhileAnotherIsFree(t *testing.T) {
	_, hub, _ := issueFindingServer(t, &stallFallbackGH{})
	const key = "myorg/repo1#7"
	now := time.Now()
	alice, bob := turnWorkerConn("alice"), turnWorkerConn("bob")
	hub.mu.Lock()
	hub.connections["alice"] = alice
	hub.mu.Unlock()
	none := &WSMessage{Type: "task_unavailable"}

	hub.bookReclaimCooldownAt(identityOf(alice), key, now)
	if hub.simplePassedOver(alice, key, now) {
		t.Fatal("the only worker must get the issue again at once")
	}
	hub.mu.Lock()
	hub.connections["bob"] = bob
	hub.mu.Unlock()
	if hub.simplePassedOver(alice, key, now) {
		t.Fatal("a worker that never asked for work is not free to take it")
	}
	hub.simpleAnswered(bob, none)
	hub.simpleTurns.mu.Lock()
	hub.simpleTurns.unserved[identityOf(bob)] = now.Add(-time.Minute)
	hub.simpleTurns.mu.Unlock()
	if !hub.simplePassedOver(alice, key, now) || hub.simplePassedOver(bob, key, now) {
		t.Fatal("bob is idle and asked for work before alice failed: the issue is his to try")
	}
	bob.mu.Lock()
	bob.currentTask = &WSTaskAssign{}
	bob.mu.Unlock()
	if hub.simplePassedOver(alice, key, now) {
		t.Fatal("a busy worker is not free")
	}
	bob.mu.Lock()
	bob.currentTask = nil
	bob.mu.Unlock()
	// Bob asked again after alice's turn and was not given the issue: he
	// cannot take it, so it goes back to alice.
	hub.simpleAnswered(bob, none)
	if hub.simplePassedOver(alice, key, time.Now()) {
		t.Fatal("a worker that asked since and got nothing still held the issue back")
	}
}

// The owner's question counts different workers and says why the last run failed.
func TestTheQuestionCountsDifferentWorkers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		workers []string
		want    string
	}{
		{"two workers", []string{"c-alice", "c-bob"}, "2 workers in a row could not finish this."},
		{"one worker twice", []string{"c-alice", "c-alice"}, "One worker tried this 2 times in a row and could not finish it. No other worker was free to try."},
		{"before a restart", nil, "2 turns in a row did not finish this."},
	} {
		_, hub, _ := issueFindingServer(t, &stallFallbackGH{})
		const key = "myorg/repo1#7"
		for _, w := range tc.workers {
			hub.bookFailedTurn(w, key, "headless CLI exited with error: code 1: image input is not supported @alice ghp_"+strings.Repeat("a", 36))
		}
		got := hub.simpleIssueUnmovedFinding(key)
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s: question = %q, want it to start %q", tc.name, got, tc.want)
		}
		if tc.workers != nil && (!strings.Contains(got, "image input is not supported") || strings.Contains(got, "@") || strings.Contains(got, "ghp_aaaa")) {
			t.Errorf("%s: question = %q, want the reason with no mention and no token", tc.name, got)
		}
	}
}

// hivecommons/hive#27251 was parked after one worker: the hive had refused the
// second hand-out itself, and counted it.
func TestARefusedHandoutIsNoTurn(t *testing.T) {
	s, hub, it := issueFindingServer(t, &stallFallbackGH{})
	hiveReworkSkipSweeps(s)
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	const key = "myorg/repo1#7"
	now := time.Now()
	hub.bookReclaimCooldownAt("c-alice", key, now)
	for range 5 {
		hub.bookRefusedHandout("c-bob", key)
	}
	if rec, _ := s.stageStore.Get(stagelabels.Key(it.Repo, it.Number)); rec.ReworkRequeue.Count != 1 || hub.simpleIssueSpent(key, now) {
		t.Fatalf("turns = %d after one failed run and refused hand-outs, want 1", rec.ReworkRequeue.Count)
	}
	simpleMode(s, false)
	hub.bookRefusedHandout("c-bob", key)
	if !hub.inReclaimCooldown("c-bob", key) {
		t.Fatal("the detailed workflow must keep the refused pair apart, as before")
	}
}
