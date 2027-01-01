package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29304: under maintainer_policy: ask with ask_wait "0" a
// maintainer's PR whose relay was offline sat pinned to that relay with no
// takeover clock at all (#29247, 3.4h). A question with no deadline waits only
// while the relay is connected; an offline relay gets the offline wait.
func TestMaintainerPolicyAskForeverTakesOverAnOfflineRelay(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: false})
	asks := adoptionAskComments(h.api)
	at := h.clock.now().Add(defaultAdoptAfterOffline).UTC().Format(markerHistoryTimeLayout)
	if len(asks) != 1 || !strings.Contains(asks[0], "while your relay is connected") || !strings.Contains(asks[0], at) {
		t.Fatalf("question does not name the offline deadline %s: %v", at, asks)
	}
	if rec := pass(defaultAdoptAfterOffline - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the offline wait ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("offline relay's PR not taken over after the offline wait: %+v", rec)
	}
}

// A connected relay keeps the offline transition's behaviour with the idle
// bound switched off (ask_idle "0"): no deadline however long, and the wait
// counts from the relay's last heartbeat once it goes away. With the idle
// bound on (the default, hivecommons/hive#29407) a connected relay that
// pushes nothing is taken over — that is automerge_adopt_ask_idle_relay_test.go.
func TestMaintainerPolicyAskForeverWaitsForAConnectedRelay(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	policy.AdoptAskIdle = config.AdoptionAskIdleOff
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	if rec := pass(30 * 24 * time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted a connected relay's PR with no deadline: %+v", rec)
	}
	// It goes away now: the wait counts from its last heartbeat, not from the
	// month-old question.
	h.sink.presence = &ContributorPresence{Registered: true, Online: false, LastSeen: h.clock.now()}
	if rec := pass(defaultAdoptAfterOffline - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted the moment the relay went offline: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over once the relay stayed offline: %+v", rec)
	}
}

func TestAskTakeoverAtForeverFollowsTheRelay(t *testing.T) {
	asked := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	rec := stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked}
	clock := AdoptionClock{AskWait: config.AdoptionAskWaitForever, AdoptAfterOffline: 30 * time.Minute, AskIdle: config.AdoptionAskIdleOff}
	for name, tc := range map[string]struct {
		p      ContributorPresence
		has    bool
		at     time.Time
		wantOK bool
	}{
		"no presence source":      {},
		"unregistered":            {has: true},
		"online":                  {p: ContributorPresence{Registered: true, Online: true}, has: true},
		"offline":                 {p: ContributorPresence{Registered: true}, has: true, at: asked.Add(30 * time.Minute), wantOK: true},
		"offline, seen after":     {p: ContributorPresence{Registered: true, LastSeen: asked.Add(2 * time.Hour)}, has: true, at: asked.Add(150 * time.Minute), wantOK: true},
		"offline, seen before":    {p: ContributorPresence{Registered: true, LastSeen: asked.Add(-time.Hour)}, has: true, at: asked.Add(30 * time.Minute), wantOK: true},
		"push-held from the repo": {p: ContributorPresence{Registered: true, PushHeld: true}, has: true, at: asked.Add(30 * time.Minute), wantOK: true},
		"push-held, heartbeating": {p: ContributorPresence{Registered: true, PushHeld: true, LastSeen: asked.Add(2 * time.Hour)}, has: true, at: asked.Add(30 * time.Minute), wantOK: true},
	} {
		at, ok := AskTakeoverAt(rec, "aaa", clock, tc.p, tc.has)
		if ok != tc.wantOK || !at.Equal(tc.at) {
			t.Errorf("%s: AskTakeoverAt = %s, %v; want %s, %v", name, at, ok, tc.at, tc.wantOK)
		}
	}
}
