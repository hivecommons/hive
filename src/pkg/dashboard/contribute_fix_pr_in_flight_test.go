package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// fix_pr_in_flight must mean "a live worker holds a fixing claim", not "a
// record exists" (hivecommons/hive#25724). Measured live (2026-12-21): every
// scanner pod was answered fix_pr_in_flight on a lane whose items had no
// claims and no live scanner presence, so the fixing lane was unreachable for
// exactly the returned PRs that needed it.
func TestSelectFixTaskFixInFlightRequiresLiveClaim(t *testing.T) {
	cases := []struct {
		name string
		// setup runs against a fresh hub; it may take work, age presence or
		// seed the stage store.
		setup func(t *testing.T, hub *ContributeWSHub, alice *ContributorConnection, now time.Time)
		// wantReason is the task_unavailable reason expected; "" means the
		// relay must be assignable (a fix task or ordinary work, never a
		// fix_pr_in_flight refusal).
		wantReason string
		wantFixPR  bool
	}{
		{
			name: "live fixing holder refuses new work",
			setup: func(t *testing.T, hub *ContributeWSHub, alice *ContributorConnection, now time.Time) {
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 1, Cause: fixqueue.Cause{Signature: "check-failing:a"}})
				if msg := hub.selectFixTask(alice); msg == nil || msg.Kind != taskKindFixPR {
					t.Fatalf("alice should take the first fix: %+v", msg)
				}
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 2, Cause: fixqueue.Cause{Signature: "check-failing:b"}})
			},
			wantReason: taskUnavailableFixInFlight,
		},
		{
			name: "holder presence gone is assignable",
			setup: func(t *testing.T, hub *ContributeWSHub, alice *ContributorConnection, now time.Time) {
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 1, Cause: fixqueue.Cause{Signature: "check-failing:a"}})
				if msg := hub.selectFixTask(alice); msg == nil || msg.Kind != taskKindFixPR {
					t.Fatalf("alice should take the first fix: %+v", msg)
				}
				// Same live lease, but nobody is ponging for the holder any
				// more: not a claim.
				alice.mu.Lock()
				alice.lastPong = now.Add(-time.Hour)
				alice.mu.Unlock()
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 2, Cause: fixqueue.Cause{Signature: "check-failing:b"}})
			},
		},
		{
			name: "stage-072 PR whose own record is the only one is assignable",
			setup: func(t *testing.T, hub *ContributeWSHub, alice *ContributorConnection, now time.Time) {
				store := stagelabels.NewStore("", func() time.Time { return now })
				store.Observe(stagelabels.Key("org/r", 7), stagelabels.ReturnedToContributor, "check-failing:x")
				hub.stageStore = store
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, Author: "clubanderson", Cause: fixqueue.Cause{Signature: "check-failing:x"}})
			},
			wantFixPR: true,
		},
		{
			name: "adoption-queued item with no holder is assignable",
			setup: func(t *testing.T, hub *ContributeWSHub, alice *ContributorConnection, now time.Time) {
				store := stagelabels.NewStore("", func() time.Time { return now })
				store.Observe(stagelabels.Key("org/r", 8), stagelabels.ReturnedToContributor, "check-failing:y")
				store.NoteAdoptionForced(stagelabels.Key("org/r", 8), "clubanderson", now)
				hub.stageStore = store
				hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 8, Author: "clubanderson", Cause: fixqueue.Cause{Signature: "check-failing:y"}})
			},
			wantFixPR: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			now := time.Now()
			alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
			tc.setup(t, hub, alice, now)
			msg := hub.selectFixTask(alice)
			if tc.wantReason != "" {
				if msg == nil || msg.Reason != tc.wantReason {
					t.Fatalf("msg = %+v, want reason %q", msg, tc.wantReason)
				}
				return
			}
			if msg != nil && msg.Reason == taskUnavailableFixInFlight {
				t.Fatalf("refused with fix_pr_in_flight with no live claim: %+v", msg)
			}
			if tc.wantFixPR && (msg == nil || msg.Kind != taskKindFixPR) {
				t.Fatalf("msg = %+v, want a fix-pr task", msg)
			}
		})
	}
}

// A fix a live worker is running is never handed out again: the item left the
// queue with its dispatch, so a second relay's boundary cannot see it.
func TestSelectFixTaskLiveFixNeverDoubleAssigned(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	alice := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	bob := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), now)
	hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 1, Cause: fixqueue.Cause{Signature: "check-failing:a"}})
	first := hub.selectFixTask(alice)
	if first == nil || first.Kind != taskKindFixPR || first.Number != 1 {
		t.Fatalf("alice should take #1: %+v", first)
	}
	if second := hub.selectFixTask(bob); second != nil && second.Kind == taskKindFixPR && second.Number == 1 {
		t.Fatalf("#1 was assigned twice: %+v", second)
	}
}
