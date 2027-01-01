package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29407: under maintainer_policy: ask with ask_wait "0" a
// maintainer's PR whose relay stayed online but never pushed sat pinned to it
// for 16-17h (#29247, #29267, #29203): connected was read as progress. The
// question is bounded by ask_idle (unset: the online grace) while the relay is
// connected.
func TestMaintainerPolicyAskForeverBoundsAnIdleConnectedRelay(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	asks := adoptionAskComments(h.api)
	at := h.clock.now().Add(defaultGraceOnline).UTC().Format(markerHistoryTimeLayout)
	if len(asks) != 1 || !strings.Contains(asks[0], "`adoption.ask_idle`") || !strings.Contains(asks[0], "2 hours") || !strings.Contains(asks[0], at) {
		t.Fatalf("question does not name the idle deadline %s: %v", at, asks)
	}
	if rec := pass(defaultGraceOnline - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the idle bound ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("idle connected relay's PR not taken over after ask_idle: %+v", rec)
	}
}

// The author's comment restarts the bound: an author who is talking keeps the
// PR, and the recorded activity is what the tracker counts from too.
func TestMaintainerPolicyAskIdleRestartsOnTheAuthorsComment(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	if rec := pass(defaultGraceOnline - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted early: %+v", rec)
	}
	said := h.clock.now()
	h.adopt.mu.Lock()
	h.adopt.issueComments = map[int][]map[string]any{7: {
		{"id": 1, "body": "looking at it", "user": map[string]any{"login": "Mallory", "type": "User"}, "created_at": said.UTC().Format(time.RFC3339)},
		{"id": 2, "body": "bump", "user": map[string]any{"login": "someone-else", "type": "User"}, "created_at": said.Add(time.Minute).UTC().Format(time.RFC3339)},
	}}
	h.adopt.mu.Unlock()
	rec := pass(2 * time.Minute)
	if rec.AdoptedHead != "" || !rec.AdoptAskAuthorActiveAt.Equal(said.UTC().Truncate(time.Second)) {
		t.Fatalf("the author's comment did not restart the idle bound: %+v", rec)
	}
	if at, ok := AskTakeoverAt(rec, "aaa", policy.AdoptionClock(), ContributorPresence{Registered: true, Online: true}, true); !ok || !at.Equal(rec.AdoptAskAuthorActiveAt.Add(defaultGraceOnline)) {
		t.Fatalf("AskTakeoverAt = %s, %v; want the bound from the comment", at, ok)
	}
	if rec := pass(defaultGraceOnline - 4*time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the restarted bound ran out: %+v", rec)
	}
	// Only another person's comment is left: it does not speak for the author.
	h.adopt.mu.Lock()
	h.adopt.issueComments[7] = h.adopt.issueComments[7][1:]
	h.adopt.mu.Unlock()
	if rec := pass(3 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over once the author went quiet again: %+v", rec)
	}
}

// An explicit ask_idle sets the bound; hold still stops the takeover.
func TestMaintainerPolicyAskIdleSettingAndHold(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	policy.AdoptAskIdle = 30 * time.Minute
	_, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	if rec := pass(29 * time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before ask_idle: %+v", rec)
	}
	if rec := pass(2*time.Minute, "hold"); rec.AdoptedHead != "" {
		t.Fatalf("adopted over hold: %+v", rec)
	}
	if rec := pass(time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over after ask_idle: %+v", rec)
	}
}

func TestAskTakeoverAtForeverBoundsAConnectedRelay(t *testing.T) {
	asked := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked}
	active := rec
	active.AdoptAskAuthorActiveAt = asked.Add(5 * time.Hour)
	online := ContributorPresence{Registered: true, Online: true, LastSeen: asked.Add(16 * time.Hour)}
	offline := ContributorPresence{Registered: true, LastSeen: asked.Add(time.Hour)}
	forever := AdoptionClock{AskWait: config.AdoptionAskWaitForever, AdoptAfterOffline: 30 * time.Minute}
	idle := forever
	idle.AskIdle = 45 * time.Minute
	off := forever
	off.AskIdle = config.AdoptionAskIdleOff
	for name, tc := range map[string]struct {
		rec    stagelabels.Record
		clock  AdoptionClock
		p      ContributorPresence
		has    bool
		at     time.Time
		wantOK bool
	}{
		"online, default bound":          {rec: rec, clock: forever, p: online, has: true, at: asked.Add(defaultGraceOnline), wantOK: true},
		"online, ask_idle set":           {rec: rec, clock: idle, p: online, has: true, at: asked.Add(45 * time.Minute), wantOK: true},
		"online, author active later":    {rec: active, clock: forever, p: online, has: true, at: asked.Add(7 * time.Hour), wantOK: true},
		"online, ask_idle 0":             {rec: rec, clock: off, p: online, has: true},
		"no presence source":             {rec: rec, clock: forever, at: asked.Add(defaultGraceOnline), wantOK: true},
		"offline keeps the offline wait": {rec: active, clock: forever, p: offline, has: true, at: asked.Add(90 * time.Minute), wantOK: true},
		"answered":                       {rec: stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked, AdoptAskAnswered: true}, clock: forever, p: online, has: true},
	} {
		at, ok := AskTakeoverAt(tc.rec, "aaa", tc.clock, tc.p, tc.has)
		if ok != tc.wantOK || !at.Equal(tc.at) {
			t.Errorf("%s: AskTakeoverAt = %s, %v; want %s, %v", name, at, ok, tc.at, tc.wantOK)
		}
	}
}

func TestAdoptionAskIdleSetting(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 0, "soon": 0, "-1h": 0, "6h": 6 * time.Hour, "0": config.AdoptionAskIdleOff, " 0s ": config.AdoptionAskIdleOff,
	} {
		if got := (config.StageAdoptionConfig{AskIdle: in}).EffectiveAskIdle(); got != want {
			t.Errorf("EffectiveAskIdle(%q) = %s, want %s", in, got, want)
		}
	}
}
