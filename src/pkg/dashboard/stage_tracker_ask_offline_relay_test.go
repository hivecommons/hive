package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29304: an offline maintainer's relay under
// maintainer_policy: ask with ask_wait "0" showed no takeover countdown and
// the hive never took the PR over. The row now names the same bounded clock a
// contributor's offline relay gets, on the adoption line and the relay line.
func TestStageTrackerAskForeverOfflineRelayShowsTheTakeoverClock(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-3*time.Hour - 24*time.Minute)
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, offlinePresence(lastSeen))
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-10*time.Minute))
	store.NoteAdoptionAsked(key, "feed", now.Add(-10*time.Minute))
	want := now.Add(-10*time.Minute + config.DefaultAdoptAfterOffline)

	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt == nil || !a.AutoAdoptAt.Equal(want) || a.AutoDue {
		t.Fatalf("adoption = %+v, want takeover at %s", a, want)
	}
	if p := it.Presence; p == nil || p.Next != presenceNextAdopt || p.AdoptAt == nil || !p.AdoptAt.Equal(want) {
		t.Fatalf("presence = %+v, want adopt at %s", p, want)
	}
	if got := stageTrackerWaitingForRelay(it, 0, now); !strings.Contains(got, "hanthor's relay (offline, last seen 3h24m ago); the hive takes it over in 5m if nothing is pushed") {
		t.Fatalf("waiting for = %q", got)
	}
	if it = trackerItem(t, s.buildStageTracker(status, store, want), "pr", 14524); it.Adoption == nil || !it.Adoption.AutoDue {
		t.Fatalf("not due at the deadline: %+v", it.Adoption)
	}
}

// With ask_idle "0" a connected relay keeps the pre-#29407 behaviour: the
// question has no deadline.
func TestStageTrackerAskForeverConnectedRelayWaits(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	online := func(login string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: now}, login == "hanthor"
	}
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, online)
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	s.deps.Config.Governor.Labels.Stage.Adoption.AskIdle = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-48*time.Hour))
	store.NoteAdoptionAsked(key, "feed", now.Add(-48*time.Hour))
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt != nil || a.AutoDue {
		t.Fatalf("adoption = %+v", a)
	}
	if p := it.Presence; p == nil || p.Next != presenceNextWait || p.AdoptAt != nil {
		t.Fatalf("presence = %+v", p)
	}
}

// Under maintainer_policy: never, an open ask record from an earlier ask
// policy must not show a countdown on either the adoption or presence line.
func TestStageTrackerAskNeverPolicyHidesTakeoverClock(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC)
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyNever, offlinePresence(now.Add(-3*time.Hour)))
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-10*time.Minute))
	store.NoteAdoptionAsked(key, "feed", now.Add(-10*time.Minute))

	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt != nil || a.AutoDue {
		t.Fatalf("adoption = %+v", a)
	}
	if p := it.Presence; p == nil || p.Next != presenceNextWait || p.AdoptAt != nil {
		t.Fatalf("presence = %+v", p)
	}
}

// hivecommons/hive#29407: an online relay that never pushed sat 17h with no
// countdown. The row now shows the ask_idle bound (unset: the online grace),
// counted from the question or the author's later comment, the same clock the
// sweep acts on.
func TestStageTrackerAskForeverIdleConnectedRelayShowsTheTakeoverClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 17, 0, 0, 0, time.UTC)
	online := func(login string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: now}, login == "hanthor"
	}
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, online)
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	asked := now.Add(-17 * time.Hour)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, asked)
	store.NoteAdoptionAsked(key, "feed", asked)
	want := asked.Add(config.DefaultContributorGraceOnline)

	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt == nil || !a.AutoAdoptAt.Equal(want) || !a.AutoDue {
		t.Fatalf("adoption = %+v, want takeover due since %s", a, want)
	}
	if p := it.Presence; p == nil || p.Next != presenceNextAdopt || p.AdoptAt == nil || !p.AdoptAt.Equal(want) {
		t.Fatalf("presence = %+v, want adopt at %s", p, want)
	}

	// The author commented 30m ago: the bound counts from there.
	store.NoteAdoptionAskAuthorActivity(key, "feed", now.Add(-30*time.Minute))
	want = now.Add(-30*time.Minute + config.DefaultContributorGraceOnline)
	it = trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt == nil || !a.AutoAdoptAt.Equal(want) || a.AutoDue {
		t.Fatalf("adoption = %+v, want takeover at %s", a, want)
	}

	s.deps.Config.Governor.Labels.Stage.Adoption.AskIdle = "45m"
	want = now.Add(-30*time.Minute + 45*time.Minute)
	it = trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if p := it.Presence; p == nil || p.AdoptAt == nil || !p.AdoptAt.Equal(want) {
		t.Fatalf("presence = %+v, want adopt at %s with ask_idle 45m", p, want)
	}
}
