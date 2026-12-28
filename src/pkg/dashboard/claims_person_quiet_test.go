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
	comment   bool
}

// personClaimHub is a hub whose issue reads answer with events and whose
// releases are recorded instead of written to a forge.
func personClaimHub(t *testing.T, events ...ghpkg.IssueEvent) (*ContributeWSHub, *Server, *claims.Ledger, *[]personClaimWithdrawal) {
	t.Helper()
	hub, s, l := claimsHub(t)
	stubItemActivity(hub, events...)
	var calls []personClaimWithdrawal
	hub.personClaimWithdraw = func(_ context.Context, repo string, number int, login string, claimedAt time.Time, comment bool) error {
		calls = append(calls, personClaimWithdrawal{repo, number, login, claimedAt, comment})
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
