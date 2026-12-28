package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	automerge "github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request in progress that nobody works on has an owner and a deadline
// (hivecommons/hive#27329). Each case is a row that sat as "PR waiting" on
// 2026-12-27, or the state it should have been in.
func TestPRWaitHasAnOwnerAndADeadline(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	clock := stageTrackerAdoptionClock{Enabled: true, AdoptionClock: automerge.AdoptionClock{
		GraceOnline: 2 * time.Hour, AdoptAfterOffline: 15 * time.Minute, AdoptAfterUnregistered: 15 * time.Minute}}
	facts := func(edit func(*prWaitFacts)) prWaitFacts {
		f := prWaitFacts{now: now, offerLimit: config.DefaultPRWaitOfferLimit, recheck: config.DefaultPRWaitRecheck, clock: clock}
		if edit != nil {
			edit(&f)
		}
		return f
	}
	row := func(quiet time.Duration, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 7, Head: "aaa", Author: "sam", AuthorKind: authorKindClanker,
			Work: &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: ago(quiet)}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	draft := func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modDraft) }
	waiting := StageTrackerSimple{Stage: simpleStagePR}
	for _, tc := range []struct {
		name   string
		item   StageTrackerItem
		simple StageTrackerSimple
		facts  prWaitFacts
		// state "none" means the row is not one the invariant is about.
		state    string
		owner    string
		deadline time.Time
		unowned  bool
	}{
		{name: "the hive's own draft, 10 minutes old: offered when its idle limit runs out",
			item: row(10*time.Minute, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(func(f *prWaitFacts) { f.ownDraft, f.ownDraftAt = true, now.Add(20*time.Minute) }),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(20 * time.Minute)},
		{name: "the hive's own stale draft (docs#933): on offer to a worker now",
			item: row(40*time.Minute, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(func(f *prWaitFacts) { f.offered, f.ownDraft, f.ownDraftAt = true, true, now.Add(-10*time.Minute) }),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(20 * time.Minute)},
		{name: "the same draft four days on with no worker taking it is counted",
			item: row(96*time.Hour, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(func(f *prWaitFacts) {
				f.offered, f.ownDraft, f.ownDraftAt = true, true, now.Add(-95*time.Hour-30*time.Minute)
			}),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(-95 * time.Hour), unowned: true},
		{name: "the hive's own draft with the offer switched off has no owner",
			item: row(96*time.Hour, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(nil), state: "", unowned: true},
		{name: "a bot's red pull request (dibs#783): waits for the bot's next run, with a re-check time",
			item: row(20*time.Minute, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "github-actions[bot]", "" }), simple: waiting,
			facts: facts(nil), state: prWaitOutside, owner: "github-actions[bot]", deadline: now.Add(40 * time.Minute)},
		{name: "the bot's pull request is counted once the re-check time passed and nothing was done",
			item: row(3*time.Hour, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "github-actions[bot]", "" }), simple: waiting,
			facts: facts(nil), state: prWaitOutside, owner: "github-actions[bot]", deadline: now.Add(-2 * time.Hour), unowned: true},
		{name: "a contributor's fresh draft, relay online (#27271, #27301): waits for the relay, with the takeover clock",
			item: row(30*time.Minute, func(it *StageTrackerItem) {
				draft(it)
				it.Presence = &StageTrackerPresence{Login: "sam", Kind: presenceKindClanker, State: presenceStateOnline}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOnline, owner: "sam", deadline: now.Add(90 * time.Minute)},
		{name: "a contributor's draft whose relay went offline: the short clock",
			item: row(5*time.Minute, func(it *StageTrackerItem) {
				draft(it)
				it.Presence = &StageTrackerPresence{Login: "sam", Kind: presenceKindClanker, State: presenceStateOffline}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam", deadline: now.Add(10 * time.Minute)},
		{name: "an offline contributor's draft past the clock is counted until the hive has taken it over",
			item: row(4*time.Hour, func(it *StageTrackerItem) {
				draft(it)
				it.Presence = &StageTrackerPresence{Login: "sam", Kind: presenceKindClanker, State: presenceStateOffline}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam", deadline: now.Add(-4*time.Hour + 15*time.Minute), unowned: true},
		{name: "a heartbeat after the draft last moved moves its clock as it moves the engine's",
			item: row(20*time.Minute, func(it *StageTrackerItem) {
				draft(it)
				seen := ago(10 * time.Minute)
				it.Presence = &StageTrackerPresence{Login: "sam", Kind: presenceKindClanker, State: presenceStateOffline, LastSeen: seen}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam", deadline: now.Add(5 * time.Minute)},
		{name: "a person's draft with no relay here counts as offline",
			item:   row(5*time.Minute, func(it *StageTrackerItem) { draft(it); it.AuthorKind = authorKindHuman }),
			simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam", deadline: now.Add(10 * time.Minute)},
		{name: "a returned pull request keeps the engine's own adoption time",
			item: row(3*time.Hour, func(it *StageTrackerItem) {
				at := now.Add(25 * time.Minute)
				it.Stage = stagelabels.ReturnedToContributor.Number()
				it.Presence = &StageTrackerPresence{Login: "sam", Kind: presenceKindClanker, State: presenceStateOnline, Next: presenceNextAdopt, AdoptAt: &at}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOnline, owner: "sam", deadline: now.Add(25 * time.Minute)},
		{name: "a contributor wait with adoption switched off is the operator's choice: no deadline, not counted",
			item: row(96*time.Hour, draft), simple: waiting, facts: facts(func(f *prWaitFacts) { f.clock.Enabled = false }),
			state: prWaitContributorOffline, owner: "sam"},
		{name: "a contributor's draft with the draft takeover off names no takeover time and is not counted",
			item: row(96*time.Hour, draft), simple: waiting, facts: facts(func(f *prWaitFacts) { f.draftTakeoverOff = true }),
			state: prWaitContributorOffline, owner: "sam"},
		{name: "a step in flight (CI on a pushed head) is an outside wait with a re-check time",
			item: row(10*time.Minute, nil), simple: waiting, facts: facts(func(f *prWaitFacts) { f.inFlight = stageTrackerAdoptHeldCI }),
			state: prWaitOutside, owner: prWaitOwnerHive, deadline: now.Add(50 * time.Minute)},
		{name: "a pull request on offer that no worker took within the limit is counted",
			item: row(2*time.Hour, nil), simple: waiting, facts: facts(func(f *prWaitFacts) { f.offered = true }),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(-90 * time.Minute), unowned: true},
		{name: "replaced by a merged pull request, grace window running: the hive closes it when the window ends",
			item: row(30*time.Minute, func(it *StageTrackerItem) {
				draft(it)
				it.Superseded = &ghpkg.ReviewQueueSuperseded{CloserPR: 26995, GraceEndsAt: now.Add(5 * time.Hour)}
			}), simple: waiting, facts: facts(nil),
			state: prWaitOutside, owner: prWaitOwnerHive, deadline: now.Add(5 * time.Hour)},
		{name: "held on purpose: the only state with no deadline",
			item: row(96*time.Hour, func(it *StageTrackerItem) { it.Modifiers = []string{modHold} }), simple: StageTrackerSimple{Stage: simpleStagePR, Marker: simpleMarkerHold},
			facts: facts(nil), state: prWaitHold, owner: prWaitOwnerPerson},
		{name: "the hive's own pull request that no lane offers and nothing holds has no owner",
			item:   row(5*time.Minute, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "hive-bot[bot]", authorKindHive }),
			simple: waiting, facts: facts(nil), state: "", unowned: true},
		{name: "somebody is working on it: not a waiting row",
			item: row(5*time.Minute, func(it *StageTrackerItem) { it.Work.Active = true }), simple: waiting, facts: facts(nil), state: "none"},
		{name: "a row that asks a person is not a waiting row",
			item: row(5*time.Minute, nil), simple: StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true}, facts: facts(nil), state: "none"},
		{name: "nothing to change and CI green (#27277) reads Review: not a waiting row",
			item: row(5*time.Minute, func(it *StageTrackerItem) { it.noChangeWait = noChangeWaitReview }), simple: StageTrackerSimple{Stage: simpleStageReview}, facts: facts(nil), state: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := stageTrackerPRWaitOf(tc.item, tc.simple, tc.facts)
			if tc.state == "none" {
				if got != nil {
					t.Fatalf("pr_wait = %+v, want none", *got)
				}
				return
			}
			if got == nil {
				t.Fatal("pr_wait is missing on a waiting row")
			}
			if got.State != tc.state || got.Owner != tc.owner {
				t.Fatalf("state %q owner %q, want %q %q (%+v)", got.State, got.Owner, tc.state, tc.owner, *got)
			}
			switch {
			case tc.deadline.IsZero() && got.Deadline != nil:
				t.Fatalf("deadline = %s, want none", got.Deadline)
			case !tc.deadline.IsZero() && (got.Deadline == nil || !got.Deadline.Equal(tc.deadline)):
				t.Fatalf("deadline = %v, want %s", got.Deadline, tc.deadline)
			}
			if got.unowned() != tc.unowned {
				t.Fatalf("counted = %v, want %v (%+v)", got.unowned(), tc.unowned, *got)
			}
			// Every waiting row has words for its chevron, so none reads a
			// bare "PR waiting" (hivecommons/hive#27632). A time is shown
			// only where the row has a deadline to show.
			words, until := got.words()
			if strings.TrimSpace(words) == "" {
				t.Fatalf("no words for the chevron (%+v)", *got)
			}
			if until != nil && (got.Deadline == nil || !until.Equal(*got.Deadline)) {
				t.Fatalf("the chevron's time %s is not the row's deadline %v", until, got.Deadline)
			}
			if got.Overdue && got.State != prWaitHold && until == nil {
				t.Fatalf("an overdue row shows no time (%+v)", *got)
			}
			// Every state but a hold, and the row in none, says what the hive
			// does when the deadline passes; none of them names a person.
			if got.State != prWaitHold && got.State != "" && (got.Then == "" || strings.Contains(got.Then, "person") || strings.Contains(got.Then, "maintainer")) {
				t.Fatalf("then = %q: a deadline must lead to the hive's own action", got.Then)
			}
		})
	}
}

// hub.pr_wait_own_draft_idle is read in the simple workflow only: the lane
// that offers the hive's own stale draft is the simple workflow's, and in
// detailed mode no lane offers a draft, so pr_wait must not name an offer that
// does not exist (the #27333 review).
func TestPRWaitOwnDraftFactsAreSimpleWorkflowOnly(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	at := time.Now().Add(-4 * 24 * time.Hour)
	draft := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 26991, Head: "ddd", Author: hiveReworkBot, AuthorKind: authorKindHive,
		Modifiers: []string{modDraft}, UpdatedAt: &at}

	simpleMode(s, true)
	if f := s.stageTrackerPRWaitFacts(draft, time.Now()); !f.ownDraft {
		t.Fatalf("simple mode: own-draft facts = %+v, want the hive's own stale draft on offer", f)
	}

	simpleMode(s, false)
	defer simpleMode(s, true)
	for _, knob := range []string{"", "200h", config.PRWaitOff} {
		s.deps.Config.Hub.PRWaitOwnDraftIdle = knob
		f := s.stageTrackerPRWaitFacts(draft, time.Now())
		if f.ownDraft || !f.ownDraftAt.IsZero() {
			t.Fatalf("detailed mode, hub.pr_wait_own_draft_idle %q: own-draft facts = %+v, want none", knob, f)
		}
		if w := stageTrackerPRWaitOf(draft, StageTrackerSimple{Stage: simpleStagePR}, f); w != nil && w.State == prWaitOffered {
			t.Fatalf("detailed mode, hub.pr_wait_own_draft_idle %q: pr_wait = %+v, want no offer that does not exist", knob, *w)
		}
	}
	s.deps.Config.Hub.PRWaitOwnDraftIdle = ""
}

// The counter is in consistency.by_rule, and the row carries pr_wait.
func TestPRWaitRuleIsCounted(t *testing.T) {
	old := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	item := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 7, Head: consistencyHead, Stage: trackerNumberFixing, Author: "hive-bot[bot]", AuthorKind: authorKindHive,
		Work: &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: &old}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{item}, GeneratedAt: old.Add(24 * time.Hour)}
	(&Server{}).stageTrackerApplyConsistency(resp)
	got := resp.Items[0]
	if got.Simple == nil || got.Simple.Stage != simpleStagePR {
		t.Fatalf("row resolved to %+v, want PR in progress", got.Simple)
	}
	if got.PRWait == nil || got.PRWait.State != "" {
		t.Fatalf("pr_wait = %+v, want a row in no state", got.PRWait)
	}
	if n := resp.Consistency.ByRule[conflictRulePRWaitUnowned]; n != 1 {
		t.Fatalf("by_rule[%s] = %d, want 1 (%v)", conflictRulePRWaitUnowned, n, resp.Consistency.ByRule)
	}
}

// Nothing to change and every check green is a finished head: it reads Review,
// never "fix owed" with nobody on it (hivecommons/hive#27277's row).
func TestNothingToChangeAndGreenGoesToReview(t *testing.T) {
	for _, review := range []string{"assigned", reviewStateNotStarted} {
		item := consistencyPR(trackerNumberReturned, "passing", review)
		before, _ := stageTrackerResolveRow(item)
		if before.Stage != simpleStagePR || before.Fact != simpleFactFixOwed {
			t.Fatalf("review %s, without the finding: %+v, want PR in progress, fix owed", review, before)
		}
		item.noChangeWait = noChangeWaitReview
		after, _ := stageTrackerResolveRow(item)
		if after.Stage != simpleStageReview || after.NeedsDecision {
			t.Fatalf("review %s, nothing to change and green: %+v, want Review with nobody asked", review, after)
		}
	}
	// A red head with the same finding is still somebody's push or re-run.
	red := consistencyPR(trackerNumberReturned, "failing", "assigned")
	red.noChangeWait = noChangeWaitPerson
	if got, _ := stageTrackerResolveRow(red); got.Stage != simpleStagePR {
		t.Fatalf("red head: %+v, want PR in progress", got)
	}
}

// hivecommons/hive#27632: the chevron of a waiting pull request says what it
// waits for, in a few words, and the time the wait ends where there is one.
func TestPRWaitWordsForTheChevron(t *testing.T) {
	at := time.Date(2026, 12, 28, 16, 27, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		wait  StageTrackerPRWait
		words string
		timed bool
	}{
		{"the hive's own draft resting", StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, For: prWaitWordsOwnDraftFor, Deadline: &at}, "worker takes it", true},
		{"on offer", StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, For: "a worker to take it; it is on offer now", Deadline: &at}, "offered to a worker", false},
		{"on offer and nobody took it", StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, Deadline: &at, Overdue: true}, "offered to a worker", true},
		{"a contributor's relay, takeover clock running", StageTrackerPRWait{State: prWaitContributorOnline, Owner: "sam", Deadline: &at}, "hive takes it over from sam", true},
		{"a contributor with adoption off", StageTrackerPRWait{State: prWaitContributorOffline, Owner: "sam"}, "sam to push", false},
		{"a bot's next run", StageTrackerPRWait{State: prWaitOutside, Owner: "dependabot[bot]", Deadline: &at}, "dependabot's next run", false},
		{"a bot's next run that did not come", StageTrackerPRWait{State: prWaitOutside, Owner: "dependabot[bot]", Deadline: &at, Overdue: true}, "dependabot's next run", true},
		{"the hive re-runs CI after a worker's report", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: noChangeWaitRerun, Deadline: &at}, "hive re-runs its CI", false},
		{"the re-run is going", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: noChangeWaitRunning, Deadline: &at}, "CI is running again", false},
		{"replaced by a merged pull request", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, Deadline: &at, Then: "the hive closes it, unless someone replied on it"}, "hive closes it", true},
		{"another step of the hive's", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: stageTrackerAdoptHeldCI, Deadline: &at}, "the hive has it", false},
		{"a hold", StageTrackerPRWait{State: prWaitHold, Owner: prWaitOwnerPerson}, "on hold", false},
		{"in no state", StageTrackerPRWait{}, "nobody has it", false},
	} {
		words, until := tc.wait.words()
		if words != tc.words || (until != nil) != tc.timed {
			t.Fatalf("%s: %q, time %v; want %q, timed %v", tc.name, words, until, tc.words, tc.timed)
		}
	}
}

// The words are on the Simple row of every pull request that carries pr_wait,
// and a bot's pull request that is on offer does not also say the hive never
// fixes a bot's pull request.
func TestPRWaitIsSaidOnTheSimpleRow(t *testing.T) {
	old := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	item := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 7, Head: consistencyHead, Stage: trackerNumberFixing, Author: "hive-bot[bot]", AuthorKind: authorKindHive,
		Work: &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: &old}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{item}, GeneratedAt: old.Add(24 * time.Hour)}
	(&Server{}).stageTrackerApplyConsistency(resp)
	if got := resp.Items[0]; got.PRWait == nil || got.Simple == nil || got.Simple.Wait != prWaitWordsUnowned {
		t.Fatalf("pr_wait %+v, simple %+v: want the row to say nobody has it", got.PRWait, got.Simple)
	}

	deadline := old.Add(time.Hour)
	bot := StageTrackerItem{Kind: "pr", Author: "dependabot[bot]", Actor: StageActorBot, Simple: &StageTrackerSimple{Stage: simpleStagePR},
		Caption:        "Red or changes requested; " + stageTrackerBotWhy("dependabot[bot]"),
		FinisherReason: "Bot-authored PR: " + stageTrackerBotWaitWords,
		PRWait:         &StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, For: "a worker to take it; it is on offer now", Deadline: &deadline, Overdue: true}}
	stageTrackerSayPRWait(&bot)
	if bot.Simple.Wait != prWaitWordsOffered || bot.Simple.WaitUntil == nil || !bot.Simple.WaitOverdue {
		t.Fatalf("simple = %+v, want the overdue offer with its time", bot.Simple)
	}
	for name, text := range map[string]string{"caption": bot.Caption, "finisher reason": bot.FinisherReason, "hover": stageTrackerWaitingFor(bot, 0, old)} {
		if strings.Contains(text, "does not fix bot PRs") || strings.Contains(text, "does not push to a bot") || !strings.Contains(text, "offer") {
			t.Fatalf("%s = %q: a pull request on offer must say so, and not that the hive leaves it to the bot", name, text)
		}
	}
	// One the lane does not offer keeps the old words.
	waits := bot
	waits.Simple = &StageTrackerSimple{Stage: simpleStagePR}
	waits.Caption = "Red or changes requested; " + stageTrackerBotWhy("dependabot[bot]")
	waits.PRWait = &StageTrackerPRWait{State: prWaitOutside, Owner: "dependabot[bot]", Deadline: &deadline}
	stageTrackerSayPRWait(&waits)
	if !strings.Contains(waits.Caption, stageTrackerBotWaitWords) || waits.Simple.Wait != "dependabot's next run" {
		t.Fatalf("not on offer: caption %q, wait %q", waits.Caption, waits.Simple.Wait)
	}
}
