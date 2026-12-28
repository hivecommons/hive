package dashboard

import (
	"testing"
	"time"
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
