package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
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
		{name: "the bot's pull request restates its re-check time in the pass that reads it, so it never rests overdue",
			item: row(3*time.Hour, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "github-actions[bot]", "" }), simple: waiting,
			facts: facts(nil), state: prWaitOutside, owner: "github-actions[bot]", deadline: now.Add(config.DefaultPRWaitRecheck)},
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
		{name: "a person's own draft is never taken over, so it names no takeover time",
			item:   row(5*time.Minute, func(it *StageTrackerItem) { draft(it); it.AuthorKind = authorKindHuman }),
			simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam"},
		{name: "an owner's own pull request is not taken over either",
			item: row(96*time.Hour, draft), simple: waiting, facts: facts(func(f *prWaitFacts) { f.ownAuthor = true }),
			state: prWaitContributorOffline, owner: "sam"},
		{name: "a person's pull request in a repository with the takeover timer keeps the notice's time",
			item: row(3*time.Hour, func(it *StageTrackerItem) {
				at := now.Add(22 * time.Hour)
				it.AuthorKind = authorKindHuman
				it.PersonTakeover = &StageTrackerPersonTakeover{After: "24h", Grace: "24h", At: &at}
			}), simple: waiting, facts: facts(nil),
			state: prWaitContributorOffline, owner: "sam", deadline: now.Add(22 * time.Hour)},
		{name: "the hive's own draft whose worker turns are spent is stuck, not promised or overdue",
			item: row(4*time.Hour, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(func(f *prWaitFacts) {
				f.ownDraft, f.ownDraftAt, f.ownAuthor = true, now.Add(-time.Hour), true
				f.withheld, f.noWorker = "3 worker turns ended here without a push or a close", true
			}),
			state: prWaitStuck, owner: prWaitOwnerPerson},
		{name: "the hive's own stale draft with a step in flight says so instead of going overdue",
			item: row(4*time.Hour, func(it *StageTrackerItem) { draft(it); it.Author, it.AuthorKind = "owner", authorKindHive }), simple: waiting,
			facts: facts(func(f *prWaitFacts) {
				f.ownDraft, f.ownDraftAt, f.inFlight = true, now.Add(-time.Hour), stageTrackerAdoptHeldCI
			}),
			state: prWaitOutside, owner: prWaitOwnerHive, deadline: now.Add(config.DefaultPRWaitRecheck)},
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
		{name: "a step in flight past its re-check time restates it, the way a withheld draft does",
			item: row(4*time.Hour, nil), simple: waiting, facts: facts(func(f *prWaitFacts) { f.inFlight = stageTrackerAdoptHeldCI }),
			state: prWaitOutside, owner: prWaitOwnerHive, deadline: now.Add(config.DefaultPRWaitRecheck)},
		{name: "a contributor's pull request whose adoption the engine holds is stuck with the hold's reason, not a takeover time",
			item: row(3*time.Hour, func(it *StageTrackerItem) {
				it.Stage = stagelabels.ReturnedToContributor.Number()
				it.Adoption = &StageTrackerAdoption{Author: "sam", Due: true, BlockedBy: stagelabels.AdoptBlockedAuthorMaintainer,
					Policy: config.AdoptionMaintainerPolicyNever}
			}), simple: waiting, facts: facts(nil),
			state: prWaitStuck, owner: "sam"},
		{name: "a pull request on offer that no worker took within the limit is counted",
			item: row(2*time.Hour, nil), simple: waiting, facts: facts(func(f *prWaitFacts) { f.offered = true }),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(-90 * time.Minute), unowned: true},
		{name: "an offer past its limit that no relay can be handed is stuck, not a resting offer",
			item: row(2*time.Hour, nil), simple: waiting, facts: facts(func(f *prWaitFacts) {
				f.offered, f.noTaker = true, true
			}),
			state: prWaitStuck, owner: prWaitOwnerPerson},
		{name: "an offer inside its limit keeps reading offered even with no relay connected",
			item: row(10*time.Minute, nil), simple: waiting, facts: facts(func(f *prWaitFacts) {
				f.offered, f.noTaker = true, true
			}),
			state: prWaitOffered, owner: prWaitOwnerWorker, deadline: now.Add(20 * time.Minute)},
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
			// A time already past is never shown as a promise
			// (hivecommons/hive#27710): an overdue row says the step that
			// is due instead, and a recheck wait restates its time in the
			// pass that reads it. The one exception is the hive's own close
			// of a replaced pull request, whose lateness the sweep owns.
			if until != nil && !until.After(tc.facts.now) && !stageTrackerSupersededGracePending(tc.item) {
				t.Fatalf("the chevron would show a time already past: %s (%+v)", until, *got)
			}
			// Every state but a hold, and the row in none, says what the hive
			// does when the deadline passes; none of them names a person.
			if got.State != prWaitHold && got.State != "" && (got.Then == "" || strings.Contains(got.Then, "person") || strings.Contains(got.Then, "maintainer")) {
				t.Fatalf("then = %q: a deadline must lead to the hive's own action", got.Then)
			}
		})
	}
}

// hub.pr_wait_own_draft_idle is read in both workflow modes: when it is on,
// the lane offers the hive's own stale draft to workers to finish or close;
// when it is off, neither mode offers it (hivecommons/hive#29304).
func TestPRWaitOwnDraftFactsFollowIdleSetting(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	at := time.Now().Add(-4 * 24 * time.Hour)
	draft := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 26991, Head: "ddd", Author: hiveReworkBot, AuthorKind: authorKindHive,
		Modifiers: []string{modDraft}, UpdatedAt: &at}

	defer simpleMode(s, true)
	for _, simple := range []bool{true, false} {
		simpleMode(s, simple)
		for _, knob := range []string{"", "200h"} {
			s.deps.Config.Hub.PRWaitOwnDraftIdle = knob
			f := s.stageTrackerPRWaitFacts(draft, time.Now())
			if !f.ownDraft || f.ownDraftAt.IsZero() {
				t.Fatalf("simple=%v, hub.pr_wait_own_draft_idle %q: own-draft facts = %+v, want the hive's own stale draft on offer", simple, knob, f)
			}
		}
		s.deps.Config.Hub.PRWaitOwnDraftIdle = config.PRWaitOff
		f := s.stageTrackerPRWaitFacts(draft, time.Now())
		if f.ownDraft || !f.ownDraftAt.IsZero() {
			t.Fatalf("simple=%v, hub.pr_wait_own_draft_idle off: own-draft facts = %+v, want none", simple, f)
		}
		if w := stageTrackerPRWaitOf(draft, StageTrackerSimple{Stage: simpleStagePR}, f); w != nil && w.State == prWaitOffered {
			t.Fatalf("simple=%v, hub.pr_wait_own_draft_idle off: pr_wait = %+v, want no offer", simple, *w)
		}
	}
	s.deps.Config.Hub.PRWaitOwnDraftIdle = ""
	off := false
	s.deps.Config.Contribute.HiveAuthoredRework = &off
	if f := s.stageTrackerPRWaitFacts(draft, time.Now()); f.ownDraft || f.offered || !f.draftTakeoverOff {
		t.Fatalf("detailed mode with hive-authored rework off: %+v, want neither offer nor takeover", f)
	}
	s.deps.Config.Contribute.HiveAuthoredRework = nil
	draft.SentinelAlert = true
	if f := s.stageTrackerPRWaitFacts(draft, time.Now()); f.ownDraft || f.offered {
		t.Fatalf("sentinel-held draft: %+v, want no offer", f)
	}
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
		{"on offer and nobody took it: the offer runs, the miss is counted, no past time is shown", StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, Deadline: &at, Overdue: true}, "offered to a worker", false},
		{"a contributor's relay, takeover clock running", StageTrackerPRWait{State: prWaitContributorOnline, Owner: "sam", Deadline: &at}, "hive takes it over from sam", true},
		{"a contributor's takeover past its time: due, not overdue", StageTrackerPRWait{State: prWaitContributorOnline, Owner: "sam", Deadline: &at, Overdue: true}, "hive takes it over from sam", false},
		{"a contributor with adoption off", StageTrackerPRWait{State: prWaitContributorOffline, Owner: "sam"}, "sam to push", false},
		{"a bot's next run", StageTrackerPRWait{State: prWaitOutside, Owner: "dependabot[bot]", Deadline: &at}, "dependabot's next run", false},
		{"a bot's next run whose recheck passed: the wait is restated, never a past time", StageTrackerPRWait{State: prWaitOutside, Owner: "dependabot[bot]", Deadline: &at, Overdue: true}, "dependabot's next run", false},
		{"the hive re-runs CI after a worker's report", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: noChangeWaitRerun, Deadline: &at}, "hive re-runs its CI", false},
		{"the re-run is going", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: noChangeWaitRunning, Deadline: &at}, "CI is running again", false},
		{"replaced by a merged pull request", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, Deadline: &at, Then: "the hive closes it, unless someone replied on it"}, "hive closes it", true},
		{"another step of the hive's", StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: stageTrackerAdoptHeldCI, Deadline: &at}, "the hive has it", false},
		{"a hold", StageTrackerPRWait{State: prWaitHold, Owner: prWaitOwnerPerson}, "on hold", false},
		{"stuck", StageTrackerPRWait{State: prWaitStuck, Owner: prWaitOwnerPerson, For: "3 worker turns ended here without a push or a close"}, "stuck", false},
		{"stuck with no relay to be handed the offer", StageTrackerPRWait{State: prWaitStuck, Owner: prWaitOwnerPerson, For: prWaitForNoTaker}, "stuck", false},
		{"in no state", StageTrackerPRWait{}, "nobody has it", false},
	} {
		words, until := tc.wait.words()
		if words != tc.words || (until != nil) != tc.timed {
			t.Fatalf("%s: %q, time %v; want %q, timed %v", tc.name, words, until, tc.words, tc.timed)
		}
	}
}

// hivecommons/hive#27710: a row nobody holds says what happens next and when;
// one whose checks run or that was just pushed does not look idle; a stuck one
// is not said to be moving.
func TestWaitingRowSaysWhatHappensNextAndWhetherItMoves27710(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	soon, pushed := now.Add(10*time.Minute), now.Add(-5*time.Minute)
	row := func(wait StageTrackerPRWait, edit func(*StageTrackerItem)) StageTrackerItem {
		it := consistencyPR(0, "passing", reviewStateNotStarted)
		it.PRWait, it.Simple = &wait, &StageTrackerSimple{Stage: simpleStagePR}
		it.Work = &StageTrackerWork{Idle: workIdleNobody, WaitingFor: "the author (sam) to push"}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	clocked := StageTrackerPRWait{State: prWaitContributorOffline, Owner: "sam", Deadline: &soon}
	overdueClock := StageTrackerPRWait{State: prWaitContributorOffline, Owner: "sam", Deadline: &pushed, Overdue: true}
	overdueOffer := StageTrackerPRWait{State: prWaitOffered, Owner: prWaitOwnerWorker, For: "a worker to take it; it is on offer now", Deadline: &pushed, Overdue: true}
	running := func(it *StageTrackerItem) { it.CIActivity = consistencyActivity("running") }
	cases := []struct {
		name         string
		item         StageTrackerItem
		next, moving string
	}{
		{"takeover clock", row(clocked, nil), "the hive takes it over in 10m if nothing is pushed", ""},
		{"just pushed", row(clocked, func(it *StageTrackerItem) { it.Work.LastPushAt = &pushed }),
			"the hive takes it over in 10m if nothing is pushed", "pushed 5m ago"},
		{"takeover past its time: due, never resting overdue", row(overdueClock, nil), "the hive takes it over on its next sweep", ""},
		{"on offer past the limit: the row is handed out first, the miss is counted", row(overdueOffer, nil), "it is on offer to workers now and is handed out first", ""},
		{"a person's own, checks running",
			row(StageTrackerPRWait{State: prWaitContributorOffline, Owner: "sam", Then: prWaitThenOwnAuthor}, running),
			"the hive does not take it over", "checks are running on this head"},
		{"stuck", row(StageTrackerPRWait{State: prWaitStuck, Owner: prWaitOwnerPerson}, running), "", ""},
	}
	for _, tc := range cases {
		items := []StageTrackerItem{tc.item}
		(&Server{}).stageTrackerSetWorkNext(items, now)
		if w := items[0].Work; w.Next != tc.next || w.Moving != tc.moving {
			t.Errorf("%s: next %q moving %q, want %q %q", tc.name, w.Next, w.Moving, tc.next, tc.moving)
		}
	}
	// An outside wait's words are a clause, so "Waiting for" names the hive
	// ahead of them.
	items := []StageTrackerItem{row(StageTrackerPRWait{State: prWaitOutside, Owner: prWaitOwnerHive, For: noChangeWaitRunning, Deadline: &soon},
		func(it *StageTrackerItem) { it.Work.WaitingFor = "" })}
	(&Server{}).stageTrackerSetWorkNext(items, now)
	if got, want := items[0].Work.WaitingFor, "the hive (CI is running again)"; got != want {
		t.Errorf("outside wait: waiting_for %q, want %q", got, want)
	}
}

// A live session holding a contributor's draft does not stop the takeover
// clock, so the row names it; a person's draft has none.
func TestHeldContributorDraftNamesItsTakeoverTime27710(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true}, true
	}
	now := time.Now()
	moved := now.Add(-5 * time.Minute)
	it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 26991, Head: "ddd", Author: "sam", AuthorKind: authorKindClanker,
		Modifiers: []string{modDraft}, UpdatedAt: &moved}
	if got, want := s.stageTrackerHeldDraftNext(it, now), "the hive takes it over in 10m if nothing is pushed"; got != want {
		t.Fatalf("held draft: %q, want %q", got, want)
	}
	it.AuthorKind = authorKindHuman
	if got := s.stageTrackerHeldDraftNext(it, now); got != "" {
		t.Fatalf("a person's draft: %q, want no takeover time", got)
	}
}

// A workflow's pull request under an owner's login is not the owner's: the
// engine takes it over, so the row names that time, whether its kind was
// stamped clanker or only inferred human from the listing.
func TestWorkflowOpenedPRIsNotItsOwnersOwn27710(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	s.deps.OwnerLogin = func(login string) bool { return login == "sam" }
	s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true}, true
	}
	now := time.Now()
	moved := now.Add(-5 * time.Minute)
	for _, kind := range []string{authorKindClanker, authorKindHuman} {
		for _, workflow := range []bool{true, false} {
			it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 26992, Head: "eee", Author: "sam", AuthorKind: kind, workflowOpened: workflow,
				UpdatedAt: &moved, Work: &StageTrackerWork{Idle: workIdleNobody}}
			wait := stageTrackerPRWaitOf(it, StageTrackerSimple{Stage: simpleStagePR}, s.stageTrackerPRWaitFacts(it, now))
			if wait == nil || (wait.Then != prWaitThenOwnAuthor) != workflow || (wait.Deadline != nil) != workflow {
				t.Errorf("%s, workflow %v: pr_wait = %+v", kind, workflow, wait)
			}
			it.Modifiers = []string{modDraft}
			if got := s.stageTrackerHeldDraftNext(it, now); (got != "") != workflow {
				t.Errorf("%s, workflow %v: held draft next = %q", kind, workflow, got)
			}
		}
	}
}

// A draft at "PR in progress" carries its checks' count, and one no worker is
// offered again reads stuck under the one rule.
func TestDraftRowShowsItsChecksAndSaysStuck27710(t *testing.T) {
	it := consistencyPR(0, "running", reviewStateNotStarted)
	it.Modifiers = []string{modDraft}
	it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal = 90, 95
	row, _ := stageTrackerResolveRow(it)
	if row.Stage != simpleStagePR || row.Checks != "90/95" {
		t.Fatalf("draft row = %+v, want PR in progress with 90/95", row)
	}

	const spent = "3 worker turns ended here without a push or a close"
	it.Simple = &row
	it.PRWait = &StageTrackerPRWait{State: prWaitStuck, Owner: prWaitOwnerPerson, For: spent}
	s := &Server{deps: &Dependencies{Config: testConfigForAskPolicy()}}
	resp := StageTrackerResponse{Items: []StageTrackerItem{it}}
	s.stageTrackerApplyAskPolicy(&resp)
	got := resp.Items[0].Simple.Outcome
	if got == nil || got.State != string(askpolicy.StateStuck) || !strings.Contains(got.Line, spent) {
		t.Fatalf("outcome = %+v, want stuck, naming the lane's reason", got)
	}
}

// hivecommons/hive#27710: a waiting contributor pull request whose adoption
// the engine holds promises no takeover time — the row reads stuck with the
// hold's reason, on the chevron and in the hover, and is not counted.
func TestHeldAdoptionWaitReadsStuck27710(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	moved := now.Add(-3 * time.Hour)
	it := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 7, Head: "aaa", Stage: stagelabels.ReturnedToContributor.Number(),
		Author: "sam", AuthorKind: authorKindClanker, UpdatedAt: &moved,
		Adoption: &StageTrackerAdoption{Author: "sam", Due: true, BlockedBy: stagelabels.AdoptBlockedAuthorMaintainer,
			Policy: config.AdoptionMaintainerPolicyNever},
		Work: &StageTrackerWork{Idle: workIdleNobody, LastProgressAt: &moved}}
	f := prWaitFacts{now: now, offerLimit: config.DefaultPRWaitOfferLimit, recheck: config.DefaultPRWaitRecheck,
		clock: stageTrackerAdoptionClock{Enabled: true}}
	w := stageTrackerPRWaitOf(it, StageTrackerSimple{Stage: simpleStagePR}, f)
	const reason = "author maintains this repository (maintainer_policy=never)"
	if w == nil || w.State != prWaitStuck || w.For != reason || w.Deadline != nil || w.unowned() {
		t.Fatalf("pr_wait = %+v, want stuck with the hold's reason %q, no deadline, not counted", w, reason)
	}
	if words, until := w.words(); words != prWaitWordsStuck || until != nil {
		t.Fatalf("words = %q %v, want stuck with no time", words, until)
	}
	it.PRWait = w
	if got := stageTrackerWaitingFor(it, 0, now); !strings.Contains(got, reason) {
		t.Fatalf("hover = %q, want it to name the hold's reason", got)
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
	if bot.Simple.Wait != prWaitWordsOffered || bot.Simple.WaitUntil != nil || !bot.Simple.WaitOverdue {
		t.Fatalf("simple = %+v, want the overdue offer with no past time", bot.Simple)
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
