package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29407: an online maintainer's relay under
// maintainer_policy: ask with ask_wait "0" that pushed and said nothing kept
// the question open with no takeover clock, so returned-to-contributor rows
// sat claim-pinned for 17h while the tracker called the relay "online". The
// row now names the idle bound a connected relay gets (the online grace,
// adoption.ask_idle), on the adoption line and the relay line, and the
// author's word on the PR moves it.
func TestStageTrackerAskForeverIdleOnlineRelayShowsTheTakeoverClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 19, 0, 0, 0, time.UTC)
	online := func(login string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: now}, login == "hanthor"
	}
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, online)
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-10*time.Minute))
	store.NoteAdoptionAsked(key, "feed", now.Add(-10*time.Minute))
	want := now.Add(-10*time.Minute + config.DefaultContributorGraceOnline)

	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt == nil || !a.AutoAdoptAt.Equal(want) || a.AutoDue {
		t.Fatalf("adoption = %+v, want takeover at %s", a, want)
	}
	if p := it.Presence; p == nil || p.Next != presenceNextAdopt || p.AdoptAt == nil || !p.AdoptAt.Equal(want) {
		t.Fatalf("presence = %+v, want adopt at %s", p, want)
	}
	if got := stageTrackerWaitingForRelay(it, 0, now); !strings.Contains(got, "hanthor's relay (online); the hive takes it over in 1h50m if nothing is pushed") {
		t.Fatalf("waiting for = %q", got)
	}
	if it = trackerItem(t, s.buildStageTracker(status, store, want), "pr", 14524); it.Adoption == nil || !it.Adoption.AutoDue {
		t.Fatalf("not due at the deadline: %+v", it.Adoption)
	}
}

// The author's word on the pull request moves the idle clock: the countdown
// counts from it, not from the question.
func TestStageTrackerAskForeverIdleClockFollowsTheAuthorsWord(t *testing.T) {
	now := time.Date(2027, 1, 1, 19, 0, 0, 0, time.UTC)
	online := func(login string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: now}, login == "hanthor"
	}
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, online)
	s.deps.Config.Governor.Labels.Stage.Adoption.AskWait = "0"
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-10*time.Minute))
	store.NoteAdoptionAsked(key, "feed", now.Add(-10*time.Minute))
	store.NoteAdoptionAskProgress(key, now.Add(-5*time.Minute))
	want := now.Add(-5*time.Minute + config.DefaultContributorGraceOnline)

	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if a := it.Adoption; a == nil || a.AutoAdoptAt == nil || !a.AutoAdoptAt.Equal(want) {
		t.Fatalf("adoption = %+v, want takeover at %s", a, want)
	}
	if got := stageTrackerWaitingForRelay(it, 0, now); !strings.Contains(got, "hanthor's relay (online); the hive takes it over in 1h55m if nothing is pushed") {
		t.Fatalf("waiting for = %q", got)
	}
}

// adoption.ask_idle "0" keeps the earlier reading: a connected relay shows no
// countdown, however long it pushes nothing.
func TestStageTrackerAskForeverIdleOffKeepsNoClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 19, 0, 0, 0, time.UTC)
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
