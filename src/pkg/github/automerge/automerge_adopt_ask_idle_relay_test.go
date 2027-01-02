package automerge

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29407: under maintainer_policy: ask with ask_wait "0" a
// maintainer's PR whose relay was connected but pushed and said nothing sat
// claim-pinned with no takeover clock for 17h (2027-01-01: #29247, #29267,
// #29203) — connected read as progress. A connected relay now gets an idle
// bound, the online grace by default (adoption.ask_idle), counted from the
// question or the author's last word on the pull request, whichever is later.

// An online relay that pushes and says nothing is taken over once the idle
// bound runs out, and the question it was asked names that deadline.
func TestMaintainerPolicyAskForeverTakesOverAnIdleOnlineRelay(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	// The harness policy's online grace is 2h, so that is the idle bound.
	at := h.clock.now().Add(2 * time.Hour).UTC().Format(markerHistoryTimeLayout)
	asks := adoptionAskComments(h.api)
	if len(asks) != 1 || !strings.Contains(asks[0], "is not progress") || !strings.Contains(asks[0], at) {
		t.Fatalf("question does not name the idle deadline %s: %v", at, asks)
	}
	if rec := pass(2*time.Hour - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the idle bound ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("idle online relay's PR not taken over after the idle bound: %+v", rec)
	}
}

// A word from the author on the PR is progress: the idle bound counts from
// it, and the takeover waits until the author goes quiet past the bound. The
// review swarm approved the head, so the author-reply hold does not apply
// (that hold is the existing answer-a-person path, not this clock's).
func TestMaintainerPolicyAskForeverProgressResetsTheIdleBound(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, _ := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	pass := func(after time.Duration) stagelabels.Record {
		h.clock.advance(after)
		h.observeAsked(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit", authorReplyApprovedVerdict)
		rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
		return rec
	}
	asked := h.clock.now()
	h.setPRComments(prComment(1, "mallory", "User", asked.Add(time.Hour)))
	if rec := pass(2 * time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted while the author's word was within the idle bound: %+v", rec)
	}
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if !rec.AdoptAskProgressAt.Equal(asked.Add(time.Hour)) {
		t.Fatalf("the author's word was not noted: %+v", rec)
	}
	if rec := pass(59 * time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the bound from the author's word ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over once the author went quiet past the bound: %+v", rec)
	}
}

// adoption.ask_idle "0" keeps the earlier behaviour: a connected relay waits
// however long it pushes and says nothing.
func TestMaintainerPolicyAskForeverAskIdleOffWaitsWhileConnected(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	policy.AdoptAskIdle = config.AdoptionAskIdleOff
	_, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	if rec := pass(30 * 24 * time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted a connected relay's PR with the idle bound off: %+v", rec)
	}
}

// The idle bound is configurable and the question names the configured time.
func TestMaintainerPolicyAskIdleIsConfigurable(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	policy.AdoptAskIdle = time.Hour
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	at := h.clock.now().Add(time.Hour).UTC().Format(markerHistoryTimeLayout)
	if asks := adoptionAskComments(h.api); len(asks) != 1 || !strings.Contains(asks[0], at) {
		t.Fatalf("question does not name the configured idle deadline %s: %v", at, asks)
	}
	if rec := pass(time.Hour - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the configured idle bound ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over after the configured idle bound: %+v", rec)
	}
}

// An unreadable word list must not read as silence: the takeover waits, and
// adopts once the read says the author really said nothing.
func TestMaintainerPolicyAskForeverUnreadableWordsDefer(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass := askHarness(t, policy, &ContributorPresence{Registered: true, Online: true})
	h.adopt.failPRReviews = true // GET pulls/7/reviews answers 500
	h.setPRComments()            // the issue comments read fine but find nothing
	if rec := pass(2*time.Hour + time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted over an unreadable word list: %+v", rec)
	}
	h.adopt.failPRReviews = false
	if rec := pass(time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not taken over once the words read again: %+v", rec)
	}
}

func TestAskTakeoverAtIdleOnlineRelay(t *testing.T) {
	asked := time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)
	word := asked.Add(3 * time.Hour)
	online := ContributorPresence{Registered: true, Online: true}
	clock := AdoptionClock{AskWait: config.AdoptionAskWaitForever, AdoptAfterOffline: 30 * time.Minute, GraceOnline: 2 * time.Hour}
	asked2 := stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked}
	worded := stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked, AdoptAskProgressAt: word}
	for name, tc := range map[string]struct {
		head   string
		rec    stagelabels.Record
		clock  AdoptionClock
		p      ContributorPresence
		has    bool
		at     time.Time
		wantOK bool
	}{
		"online, no word":       {rec: asked2, clock: clock, p: online, has: true, at: asked.Add(2 * time.Hour), wantOK: true},
		"online, word later":    {rec: worded, clock: clock, p: online, has: true, at: word.Add(2 * time.Hour), wantOK: true},
		"online, word earlier":  {rec: stagelabels.Record{AdoptAskedHead: "aaa", AdoptAskedAt: asked, AdoptAskProgressAt: asked.Add(-time.Hour)}, clock: clock, p: online, has: true, at: asked.Add(2 * time.Hour), wantOK: true},
		"online, idle off":      {rec: asked2, clock: AdoptionClock{AskWait: config.AdoptionAskWaitForever, AdoptAfterOffline: 30 * time.Minute, AskIdle: config.AdoptionAskIdleOff}, p: online, has: true},
		"online, idle override": {rec: asked2, clock: AdoptionClock{AskWait: config.AdoptionAskWaitForever, AdoptAfterOffline: 30 * time.Minute, AskIdle: time.Hour}, p: online, has: true, at: asked.Add(time.Hour), wantOK: true},
		"pushed a new head":     {head: "bbb", rec: asked2, clock: clock, p: online, has: true},
		"offline is unchanged":  {rec: asked2, clock: clock, p: ContributorPresence{Registered: true}, has: true, at: asked.Add(30 * time.Minute), wantOK: true},
		"no presence source":    {rec: asked2, clock: clock},
		"unregistered":          {rec: asked2, clock: clock, has: true},
	} {
		head := tc.head
		if head == "" {
			head = "aaa"
		}
		at, ok := AskTakeoverAt(tc.rec, head, tc.clock, tc.p, tc.has)
		if ok != tc.wantOK || !at.Equal(tc.at) {
			t.Errorf("%s: AskTakeoverAt = %s, %v; want %s, %v", name, at, ok, tc.at, tc.wantOK)
		}
	}
}
