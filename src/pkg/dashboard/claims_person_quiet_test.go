package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// personClaimWithdrawal is one call of the forge half of a release.
type personClaimWithdrawal struct {
	repo      string
	number    int
	login     string
	claimedAt time.Time
	draft     *ghpkg.PersonClaimDraft
	comment   bool
}

// personClaimHub is a hub whose issue reads answer with events and whose
// releases are recorded instead of written to a forge.
func personClaimHub(t *testing.T, events ...ghpkg.IssueEvent) (*ContributeWSHub, *Server, *claims.Ledger, *[]personClaimWithdrawal) {
	t.Helper()
	hub, s, l := claimsHub(t)
	stubItemActivity(hub, events...)
	// A hive that has applied the rule to people's claims for a day: a claim
	// older than the window is not new to it (TestPersonClaimsHeldBeforeTheRule
	// has the hive that just got the rule).
	l.PersonRuleStart(time.Now().Add(-24 * time.Hour))
	var calls []personClaimWithdrawal
	hub.personClaimWithdraw = func(_ context.Context, repo string, number int, login string, claimedAt time.Time, draft *ghpkg.PersonClaimDraft, comment bool) error {
		calls = append(calls, personClaimWithdrawal{repo, number, login, claimedAt, draft, comment})
		return nil
	}
	return hub, s, l, &calls
}

// personClaim records alice's claim on myorg/repo1#issue, taken age ago.
func personClaim(t *testing.T, l *claims.Ledger, issue int, age time.Duration) claims.Claim {
	t.Helper()
	req := claims.Request{Repo: "myorg/repo1", Issue: issue, Holder: "alice", Kind: claims.KindHuman}
	if age > 0 {
		req.ClaimedAt = time.Now().Add(-age)
	}
	if _, err := l.Claim(req); err != nil {
		t.Fatal(err)
	}
	c, ok := l.Lookup("myorg/repo1", issue)
	if !ok {
		t.Fatal("the person's claim was not recorded")
	}
	return c
}

const personClaimPastWindow = config.DefaultClaimNoEvidenceRelease + time.Minute

// A person's claim nobody works is released at the same limit as a session's,
// and the person is told once.
func TestQuietPersonClaimIsReleasedAtTheLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		age  time.Duration
		kept bool
	}{
		"inside the window": {age: config.DefaultClaimNoEvidenceRelease - time.Minute, kept: true},
		"past the window":   {age: personClaimPastWindow},
	} {
		t.Run(name, func(t *testing.T) {
			hub, s, l, calls := personClaimHub(t)
			c := personClaim(t, l, 5, tc.age)
			released := hub.releaseEvidencelessClaims(time.Now())
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.kept {
				t.Fatalf("held = %v, want %v", held, tc.kept)
			}
			if tc.kept {
				if released != 0 || len(*calls) != 0 {
					t.Fatalf("released = %d, forge calls = %+v inside the window", released, *calls)
				}
				return
			}
			if released != 1 || len(*calls) != 1 {
				t.Fatalf("released = %d, forge calls = %+v, want one of each", released, *calls)
			}
			got := (*calls)[0]
			if got.repo != "myorg/repo1" || got.number != 5 || got.login != "alice" || !got.claimedAt.Equal(c.ClaimedAt) || !got.comment {
				t.Fatalf("forge call = %+v", got)
			}
			if !l.HandedBackSince("myorg/repo1", 5, "alice", c.ClaimedAt) {
				t.Fatal("the ledger does not remember the release: the old signal would claim the issue again")
			}
			found := false
			for _, e := range s.audit.Recent(50) {
				if e.Action == "claim_release" && e.User == personClaimReleaseActor && strings.Contains(e.Detail, claimReleaseReasonPersonQuiet) && e.Target == 5 {
					found = true
				}
			}
			if !found {
				t.Fatal("the release is not in the item's audit history")
			}
		})
	}
}

// The claimant's own activity keeps the claim: a comment in their words, a
// commit of theirs that names the issue, a pull request of theirs that links
// it. Somebody else's activity, the hive's bookkeeping under the same login,
// and activity older than the window do not.
func TestPersonClaimIsKeptByTheClaimantsOwnActivity(t *testing.T) {
	recent := time.Now().Add(-10 * time.Minute)
	for name, tc := range map[string]struct {
		event ghpkg.IssueEvent
		kept  bool
	}{
		"claimant comment":       {ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "still on it", At: recent}, true},
		"claimant commit":        {ghpkg.IssueEvent{Actor: "Alice", Event: "referenced", CommitID: "abc", At: recent}, true},
		"claimant pull request":  {ghpkg.IssueEvent{Actor: "alice", Event: "cross-referenced", SourcePR: 9, At: recent}, true},
		"claimant sub-issue":     {ghpkg.IssueEvent{Actor: "alice", Event: "cross-referenced", SourceIssue: 11, At: recent}, true},
		"somebody's sub-issue":   {ghpkg.IssueEvent{Actor: "bob", Event: "cross-referenced", SourceIssue: 11, At: recent}, false},
		"somebody else":          {ghpkg.IssueEvent{Actor: "bob", Event: "commented", Body: "any news?", At: recent}, false},
		"hive bookkeeping":       {ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "<!-- hive:claims-ledger -->\nclaimed", At: recent}, false},
		"claimant, long ago":     {ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "starting", At: time.Now().Add(-personClaimPastWindow - time.Hour)}, false},
		"the hive's own commits": {ghpkg.IssueEvent{Actor: "hive-test[bot]", Event: "referenced", CommitID: "abc", At: recent}, false},
	} {
		t.Run(name, func(t *testing.T) {
			hub, _, l, calls := personClaimHub(t, tc.event)
			personClaim(t, l, 5, 3*time.Hour)
			hub.releaseEvidencelessClaims(time.Now())
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.kept {
				t.Fatalf("held = %v, want %v (forge calls %+v)", held, tc.kept, *calls)
			}
		})
	}
}

// A comment restarts the clock: the claim that was kept by it is released one
// window after it, not before.
func TestPersonClaimClockRestartsAtTheClaimantsComment(t *testing.T) {
	commented := time.Now().Add(-10 * time.Minute)
	hub, _, l, _ := personClaimHub(t, ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "still on it", At: commented})
	personClaim(t, l, 5, 3*time.Hour)
	if n := hub.releaseEvidencelessClaims(commented.Add(config.DefaultClaimNoEvidenceRelease - time.Minute)); n != 0 {
		t.Fatalf("released %d claims inside the window that the comment restarted", n)
	}
	if n := hub.releaseEvidencelessClaims(commented.Add(personClaimPastWindow)); n != 1 {
		t.Fatalf("released %d claims a window after the claimant's last comment, want 1", n)
	}
}

// One setting: with governor.claims.no_evidence_release_s off nothing is
// released, a person's claim included.
func TestPersonClaimIsKeptWhenTheRuleIsOff(t *testing.T) {
	hub, s, l, calls := personClaimHub(t)
	if s.deps.Config == nil {
		s.deps.Config = &config.Config{}
	}
	s.deps.Config.Governor.Claims.NoEvidenceReleaseS = -1
	personClaim(t, l, 5, 3*time.Hour)
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
		t.Fatalf("released %d claims with the rule off (forge calls %+v)", n, *calls)
	}
	if _, held := l.Lookup("myorg/repo1", 5); !held {
		t.Fatal("the claim is gone")
	}
}

// A hub that cannot read the issue, or whose read fails, does not know that
// there was no activity, and keeps the claim.
func TestPersonClaimIsKeptWhenTheIssueCannotBeRead(t *testing.T) {
	t.Run("no reader", func(t *testing.T) {
		hub, s, l, calls := personClaimHub(t)
		hub.itemActivity, s.deps.GHClient = nil, nil
		personClaim(t, l, 5, 3*time.Hour)
		if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
			t.Fatalf("released %d claims with nothing to read the issue with", n)
		}
	})
	t.Run("failed read", func(t *testing.T) {
		hub, _, l, calls := personClaimHub(t)
		hub.itemActivity = func(context.Context, string, int, time.Time) ([]ghpkg.IssueEvent, error) {
			return nil, errors.New("boom")
		}
		personClaim(t, l, 5, 3*time.Hour)
		if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
			t.Fatalf("released %d claims on a failed read", n)
		}
	})
}

// The release sticks, and one released claim gets one comment. The signal the
// claim was read from is still on the issue, so a claim recorded again from it
// (same start) is released without a second comment; a claim the person takes
// again is a new one and gets its own.
func TestReleasedPersonClaimSticksAndIsAnnouncedOnce(t *testing.T) {
	hub, _, l, calls := personClaimHub(t)
	first := personClaim(t, l, 5, 3*time.Hour)
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 1 {
		t.Fatalf("released %d claims, want 1", n)
	}
	if len(*calls) != 1 || !(*calls)[0].comment {
		t.Fatalf("first release: forge calls = %+v, want one with the comment", *calls)
	}

	// A refusal answered from a verdict that still names the ledger must not
	// record the claim the ledger no longer holds.
	hub.recordRefusedHumanClaim("myorg/repo1", 5, claims.HumanClaimReason(humanClaimViaLedger, "alice"))
	if _, held := l.Lookup("myorg/repo1", 5); held {
		t.Fatal("a stale ledger verdict claimed the issue back for the person who just lost it")
	}

	// Nor may a refusal read from the issue a moment before the release: it
	// would date the old `/claim` as a claim taken now, to be released and
	// announced a second time.
	hub.recordRefusedHumanClaim("myorg/repo1", 5, claims.HumanClaimReason("/claim comment", "alice"))
	if _, held := l.Lookup("myorg/repo1", 5); held {
		t.Fatal("a verdict read before the release claimed the issue back, dated now")
	}

	// The same old signal, recorded again by a path that missed the ledger's
	// memory: released again, silently.
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 5, Holder: "alice", Kind: claims.KindHuman, ClaimedAt: first.ClaimedAt}); err != nil {
		t.Fatal(err)
	}
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 1 {
		t.Fatalf("the re-recorded claim was kept (released %d)", n)
	}
	if len(*calls) != 2 || (*calls)[1].comment {
		t.Fatalf("second release of the same claim: forge calls = %+v, want no second comment", *calls)
	}

	// The person takes it again: a new claim, kept for a window, and its own
	// release is announced.
	again := personClaim(t, l, 5, 0)
	if l.HandedBackSince("myorg/repo1", 5, "alice", again.ClaimedAt) {
		t.Fatal("a claim taken after the release is read as already released")
	}
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 {
		t.Fatalf("the new claim was released inside its window (released %d)", n)
	}
	if n := hub.releaseEvidencelessClaims(again.ClaimedAt.Add(personClaimPastWindow)); n != 1 {
		t.Fatalf("the new claim outlived its window (released %d)", n)
	}
	if len(*calls) != 3 || !(*calls)[2].comment || !(*calls)[2].claimedAt.Equal(again.ClaimedAt) {
		t.Fatalf("release of the new claim: forge calls = %+v, want a comment dated by the new claim", *calls)
	}
}

// A claim with a pull request behind it is not judged, as for a session.
func TestPersonClaimWithAPullRequestIsKept(t *testing.T) {
	hub, _, l, calls := personClaimHub(t)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 5, Holder: "alice", Kind: claims.KindHuman, PRStarted: true, ClaimedAt: time.Now().Add(-3 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if c, ok := l.Lookup("myorg/repo1", 5); !ok || !c.PRStarted {
		t.Fatalf("the ledger did not keep pull-request evidence on a person's claim: %+v", c)
	}
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
		t.Fatalf("released %d claims that have a pull request", n)
	}
}

// The row of a person's claim carries the same work.claim as a session's:
// starting, working once the claimant commented, quiet once the window is
// over.
func TestPersonClaimRowSaysWhatTheClaimantHasShown(t *testing.T) {
	row := func(s *Server) StageTrackerItem {
		it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 5, Stage: stagelabels.Claimed.Number(),
			Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
		s.stageTrackerApplyClaimProgress(&it, time.Now())
		return it
	}
	t.Run("starting", func(t *testing.T) {
		_, s, l, _ := personClaimHub(t)
		c := personClaim(t, l, 5, 5*time.Minute)
		p := row(s).Work.Claim
		if p == nil || p.State != claimProgressStarting || p.Started || p.ReleaseAt == nil || !p.ReleaseAt.Equal(c.ClaimedAt.Add(config.DefaultClaimNoEvidenceRelease)) {
			t.Fatalf("work.claim = %+v", p)
		}
	})
	t.Run("working", func(t *testing.T) {
		commented := time.Now().Add(-4 * time.Minute)
		hub, s, l, _ := personClaimHub(t, ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "on it", At: commented})
		personClaim(t, l, 5, 20*time.Minute)
		hub.releaseEvidencelessClaims(time.Now())
		it := row(s)
		p := it.Work.Claim
		if p == nil || p.State != claimProgressWorking || !p.Started || p.LastSign != claimSignComment || p.LastSignAt == nil || !p.LastSignAt.Equal(commented) {
			t.Fatalf("work.claim = %+v", p)
		}
		if !strings.HasPrefix(it.Caption, "Claimed; the holder is working") {
			t.Errorf("caption = %q", it.Caption)
		}
	})
	t.Run("quiet", func(t *testing.T) {
		p := claimProgressOf(claimProgressFacts{claimedAt: time.Now().Add(-personClaimPastWindow), window: config.DefaultClaimNoEvidenceRelease, person: true}, time.Now())
		if p.State != claimProgressQuiet || !strings.Contains(p.Text, "the hive is taking the claim back") || strings.Contains(p.Text, "asking the worker") {
			t.Fatalf("work.claim = %+v", p)
		}
	})
}

// The upgrade is gentle. A hive that gets the rule (an upgrade, or the setting
// switched on) holds people's claims that are already older than the window.
// Their window starts when the rule arrives, not when they were taken: nothing
// is released and nothing is posted on the first pass, a claim whose holder
// then shows activity is kept without a word, and a claim still quiet one
// whole window later is released with its one comment.
func TestPersonClaimsHeldBeforeTheRuleGetAWholeWindow(t *testing.T) {
	hub, _, l := claimsHub(t)
	stubItemActivity(hub)
	var calls []personClaimWithdrawal
	hub.personClaimWithdraw = func(_ context.Context, repo string, number int, login string, claimedAt time.Time, draft *ghpkg.PersonClaimDraft, comment bool) error {
		calls = append(calls, personClaimWithdrawal{repo, number, login, claimedAt, draft, comment})
		return nil
	}
	quiet := personClaim(t, l, 5, 9*time.Hour)
	personClaim(t, l, 6, 9*time.Hour)
	arrived := time.Now()
	if n := hub.releaseEvidencelessClaims(arrived); n != 0 || len(calls) != 0 {
		t.Fatalf("first pass with the rule: released %d claims, forge calls %+v, want none", n, calls)
	}
	if got := l.PersonRuleStarted(); !got.Equal(arrived) {
		t.Fatalf("rule start = %v, want the first pass %v", got, arrived)
	}
	// The row promises the release a window after the rule arrived.
	if f := hub.claimProgressFor(quiet, arrived); !f.claimedAt.Equal(arrived) {
		t.Fatalf("row clock starts at %v, want the rule's arrival %v", f.claimedAt, arrived)
	}
	if n := hub.releaseEvidencelessClaims(arrived.Add(config.DefaultClaimNoEvidenceRelease - time.Minute)); n != 0 || len(calls) != 0 {
		t.Fatalf("inside the first window: released %d claims, forge calls %+v, want none", n, calls)
	}
	// #6's holder comments inside the window; #5's stays quiet.
	commented := arrived.Add(config.DefaultClaimNoEvidenceRelease - time.Minute)
	hub.itemActivity = func(_ context.Context, _ string, number int, _ time.Time) ([]ghpkg.IssueEvent, error) {
		if number == 6 {
			return []ghpkg.IssueEvent{{Actor: "alice", Event: "commented", Body: "still on it", At: commented}}, nil
		}
		return nil, nil
	}
	if n := hub.releaseEvidencelessClaims(arrived.Add(personClaimPastWindow)); n != 1 {
		t.Fatalf("a window after the rule arrived: released %d claims, want the quiet one", n)
	}
	if _, held := l.Lookup("myorg/repo1", 6); !held {
		t.Fatal("the claim whose holder commented was released")
	}
	if len(calls) != 1 || calls[0].number != 5 || !calls[0].comment || !calls[0].claimedAt.Equal(quiet.ClaimedAt) {
		t.Fatalf("forge calls = %+v, want one comment, on the quiet claim only", calls)
	}
}

// With the rule switched off its start is forgotten, so switching it on again
// later gives the claims held then a whole window too.
func TestPersonRuleStartIsForgottenWhileTheRuleIsOff(t *testing.T) {
	hub, s, l, calls := personClaimHub(t)
	if s.deps.Config == nil {
		s.deps.Config = &config.Config{}
	}
	personClaim(t, l, 5, 9*time.Hour)
	s.deps.Config.Governor.Claims.NoEvidenceReleaseS = -1
	hub.releaseEvidencelessClaims(time.Now())
	if !l.PersonRuleStarted().IsZero() {
		t.Fatal("the rule's start is remembered while the rule is off")
	}
	s.deps.Config.Governor.Claims.NoEvidenceReleaseS = 0
	on := time.Now()
	if n := hub.releaseEvidencelessClaims(on); n != 0 || len(*calls) != 0 {
		t.Fatalf("switched on again: released %d claims on the first pass", n)
	}
	if n := hub.releaseEvidencelessClaims(on.Add(personClaimPastWindow)); n != 1 {
		t.Fatalf("a window after it was switched on: released %d claims, want 1", n)
	}
}

// personClaimForge answers issue reads per issue number.
func personClaimForge(hub *ContributeWSHub, byIssue map[int][]ghpkg.IssueEvent, failing ...int) {
	hub.itemActivity = func(_ context.Context, _ string, number int, since time.Time) ([]ghpkg.IssueEvent, error) {
		for _, n := range failing {
			if n == number {
				return nil, errors.New("boom")
			}
		}
		var out []ghpkg.IssueEvent
		for _, e := range byIssue[number] {
			if e.At.After(since) {
				out = append(out, e)
			}
		}
		return out, nil
	}
}

// A claimant's open pull request keeps the claim although nothing recent
// shows on the claimed issue: one that only refers to the issue ("Refs #5"),
// and one that is for the issue this one is blocked on. A closed one,
// somebody else's, and a blocker nobody of them works on do not.
func TestPersonClaimIsKeptByTheClaimantsOpenPullRequest(t *testing.T) {
	long := time.Now().Add(-2 * time.Hour)
	blockedOn := ghpkg.IssueEvent{Actor: "hive-test[bot]", Event: "commented", At: long,
		Body: "<!-- hive:blocked-on issue=myorg/repo1#23 -->\nwaits for the desktop test"}
	pr := func(author string, open bool) ghpkg.IssueEvent {
		return ghpkg.IssueEvent{Actor: author, Event: "cross-referenced", SourcePR: 9, SourceOpen: open, SourceAuthor: author, At: long}
	}
	for name, tc := range map[string]struct {
		forge   map[int][]ghpkg.IssueEvent
		failing []int
		kept    bool
	}{
		"open pull request that refers to the issue": {forge: map[int][]ghpkg.IssueEvent{5: {pr("alice", true)}}, kept: true},
		"the pull request is closed":                 {forge: map[int][]ghpkg.IssueEvent{5: {pr("alice", false)}}},
		"somebody else's open pull request":          {forge: map[int][]ghpkg.IssueEvent{5: {pr("bob", true)}}},
		"open pull request on the blocking issue":    {forge: map[int][]ghpkg.IssueEvent{5: {blockedOn}, 23: {pr("alice", true)}}, kept: true},
		"somebody else works on the blocking issue":  {forge: map[int][]ghpkg.IssueEvent{5: {blockedOn}, 23: {pr("bob", true)}}},
		"nobody works on the blocking issue":         {forge: map[int][]ghpkg.IssueEvent{5: {blockedOn}}},
		"the blocking issue cannot be read":          {forge: map[int][]ghpkg.IssueEvent{5: {blockedOn}}, failing: []int{23}, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			hub, _, l, calls := personClaimHub(t)
			personClaimForge(hub, tc.forge, tc.failing...)
			c := personClaim(t, l, 5, 90*time.Minute)
			now := time.Now()
			hub.releaseEvidencelessClaims(now)
			if _, held := l.Lookup("myorg/repo1", 5); held != tc.kept {
				t.Fatalf("held = %v, want %v (forge calls %+v)", held, tc.kept, *calls)
			}
			if tc.kept && len(*calls) != 0 {
				t.Fatalf("a kept claim got forge calls %+v", *calls)
			}
			if wantRow := tc.kept && len(tc.failing) == 0; hub.claimProgressFor(c, now).hasPR != wantRow {
				t.Fatalf("row says a pull request is under way = %v, want %v", !wantRow, wantRow)
			}
			if tc.kept && len(tc.failing) == 0 {
				// Asked again a window later, not every tick, and kept while
				// the pull request stays open.
				if n := hub.releaseEvidencelessClaims(now.Add(personClaimPastWindow)); n != 0 {
					t.Fatalf("released %d claims a window later with the pull request still open", n)
				}
			}
		})
	}
}
