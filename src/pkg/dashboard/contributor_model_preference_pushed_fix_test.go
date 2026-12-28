package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

func pushedFixRelays(t *testing.T) (hub *ContributeWSHub, preferred, unlisted *ContributorConnection) {
	t.Helper()
	hub, s := covK2Hub(t)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	now := time.Now()
	preferred = fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now.Add(-2*time.Second))
	preferred.model = preferredModelForTest
	unlisted = fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	unlisted.model = unlistedModelForTest
	modelPreferenceQueueFix(t, hub)
	return hub, preferred, unlisted
}

// A finished fix refills its slot by pushing the next one to one of the same
// contributor's relays. An idle relay on the preferred model gets it, not the
// one that answered the last ping. Observed 2026-12-28 on
// hivecommons/hive#27713 (hive v6).
func TestPushedFixGoesToThePreferredModel(t *testing.T) {
	hub, preferred, unlisted := pushedFixRelays(t)
	hub.dispatchFixes([]*ContributorConnection{preferred, unlisted}, false)
	if len(preferred.fixTasks) != 1 || len(unlisted.fixTasks) != 0 {
		t.Fatalf("fixes held: preferred model %d, unlisted model %d, want 1 and 0", len(preferred.fixTasks), len(unlisted.fixTasks))
	}
	rot := hub.server.contributorRotationStore()
	rot.mu.Lock()
	defer rot.mu.Unlock()
	if len(rot.recent) != 1 || rot.recent[0].Number != 5 || rot.recent[0].Group != 1 {
		t.Fatalf("recorded hand-outs = %+v, want #5 to group 1", rot.recent)
	}
}

// A preferred relay that is busy does not take the fix from an idle one.
func TestPushedFixPrefersAnIdleRelay(t *testing.T) {
	hub, preferred, unlisted := pushedFixRelays(t)
	preferred.currentTask = &WSTaskAssign{TaskID: "ct-busy", Repo: "org/r", Number: 9}
	hub.dispatchFixes([]*ContributorConnection{preferred, unlisted}, false)
	if len(preferred.fixTasks) != 0 || len(unlisted.fixTasks) != 1 {
		t.Fatalf("fixes held: busy preferred model %d, idle unlisted model %d, want 0 and 1", len(preferred.fixTasks), len(unlisted.fixTasks))
	}
}

// Both relays are busy and the preferred one has no free fix slot: the fix
// fills the other relay's free slot instead of waiting.
func TestPushedFixSkipsAFullPreferredRelay(t *testing.T) {
	hub, preferred, unlisted := pushedFixRelays(t)
	preferred.currentTask = &WSTaskAssign{TaskID: "ct-preferred", Repo: "org/r", Number: 9}
	preferred.fixTasks = map[string]*WSTaskAssign{"fix-held": {TaskID: "fix-held", Kind: taskKindFixPR, Repo: "org/r", Number: 8}}
	unlisted.currentTask = &WSTaskAssign{TaskID: "ct-unlisted", Repo: "org/r", Number: 7}
	hub.dispatchFixes([]*ContributorConnection{preferred, unlisted}, false)
	if len(preferred.fixTasks) != 1 || len(unlisted.fixTasks) != 1 {
		t.Fatalf("fixes held: full preferred model %d, unlisted model with a free slot %d, want 1 and 1", len(preferred.fixTasks), len(unlisted.fixTasks))
	}
}

// A dispatch no live relay holds fills a slot of each of its contributor's
// relays, so an idle relay can be full too: a busy one with a free slot gets
// the fix.
func TestPushedFixSkipsAFullIdleRelay(t *testing.T) {
	hub, preferred, unlisted := pushedFixRelays(t)
	sched := hub.fixQueue()
	sched.Enqueue("", fixqueue.Item{Repo: "org/r", Number: 4, HeadSHA: "def", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)})
	orphan := func(it fixqueue.Item) bool { return it.Number == 4 }
	if sched.DispatchCheckedFor("", fixqueue.Capacity{Max: 1, Holder: "alice"}, true, nil, orphan) == nil {
		t.Fatal("setup: the orphaned fix was not booked")
	}
	unlisted.capabilities = fixCaps(capFixPRInterrupt, capParallelSessions)
	unlisted.capabilities.MaxParallelFixes = 2
	unlisted.currentTask = &WSTaskAssign{TaskID: "ct-unlisted", Repo: "org/r", Number: 7}
	hub.dispatchFixes([]*ContributorConnection{preferred, unlisted}, false)
	if len(preferred.fixTasks) != 0 || len(unlisted.fixTasks) != 1 {
		t.Fatalf("fixes held: full idle preferred model %d, busy unlisted model with a free slot %d, want 0 and 1", len(preferred.fixTasks), len(unlisted.fixTasks))
	}
}
