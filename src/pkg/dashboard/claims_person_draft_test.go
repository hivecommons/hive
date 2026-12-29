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

// The draft idle window on a person's claim (hivecommons/hive#28005): a draft
// keeps the claim only while it moves. After draft_idle_release_s (default 1h)
// with no push to the draft and no comment by the claimant, the claim ends and
// the issue is offered again; the release names the draft as the starting
// point, the row says who held the issue, and nobody pushes to the draft.

// stubPersonPR answers the hub's reads of the claimant's pull requests.
func stubPersonPR(hub *ContributeWSHub, byNumber map[int]personPullRequest) {
	hub.personPRRead = func(_ context.Context, _ string, number int) (personPullRequest, error) {
		if pr, ok := byNumber[number]; ok {
			return pr, nil
		}
		return personPullRequest{}, errors.New("no such pull request")
	}
}

// personDraftClaim records alice's 3-hour-old claim on myorg/repo1#5 whose
// issue timeline shows her open draft pull request #9, opened hours ago.
func personDraftClaim(t *testing.T, events ...ghpkg.IssueEvent) (*ContributeWSHub, *Server, *claims.Ledger, *[]personClaimWithdrawal) {
	t.Helper()
	opened := time.Now().Add(-3 * time.Hour)
	events = append(events, ghpkg.IssueEvent{Actor: "alice", Event: "cross-referenced", SourcePR: 9, SourceOpen: true, SourceAuthor: "alice", At: opened})
	hub, s, l, calls := personClaimHub(t, events...)
	personClaim(t, l, 5, 3*time.Hour)
	return hub, s, l, calls
}

// A draft that stopped moving ends the claim once the draft idle window has
// passed, and the release names the draft as the starting point.
func TestPersonClaimIdleDraftReleasesTheClaim(t *testing.T) {
	moved := time.Now().Add(-2 * time.Hour)
	hub, s, l, calls := personDraftClaim(t)
	stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true, moved: moved}})
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 1 {
		t.Fatalf("released %d claims, want 1", n)
	}
	if _, held := l.Lookup("myorg/repo1", 5); held {
		t.Fatal("the claim a resting draft kept is still held")
	}
	if len(*calls) != 1 || !(*calls)[0].comment {
		t.Fatalf("forge calls = %+v, want one with the comment", *calls)
	}
	draft := (*calls)[0].draft
	if draft == nil || draft.Repo != "myorg/repo1" || draft.Number != 9 || !draft.LastMoved.Equal(moved) {
		t.Fatalf("the release does not name the draft: %+v", draft)
	}
	found := false
	for _, e := range s.audit.Recent(50) {
		if e.Action == "claim_release" && strings.Contains(e.Detail, claimReleaseReasonPersonDraftIdle) {
			found = true
		}
	}
	if !found {
		t.Fatal("the release is not recorded with the draft idle reason")
	}
	// The next worker is told where the work stands.
	if section := hub.priorDraftPromptSection("myorg/repo1#5", time.Now()); !strings.Contains(section, priorDraftPromptHeading) ||
		!strings.Contains(section, "myorg/repo1#9") || !strings.Contains(section, "alice") {
		t.Fatalf("hand-out section = %q", section)
	}
}

// A draft that is still moving keeps the claim, and the row names who holds
// the issue and where the draft stands. The claim is asked about again when
// the draft can first have rested the whole window, not every tick.
func TestPersonClaimMovingDraftKeepsTheClaim(t *testing.T) {
	pushed := time.Now().Add(-10 * time.Minute)
	hub, _, l, calls := personDraftClaim(t)
	stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true, moved: pushed}})
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
		t.Fatalf("released %d claims (forge calls %+v), want the moving draft kept", n, *calls)
	}
	if _, held := l.Lookup("myorg/repo1", 5); !held {
		t.Fatal("the claim a moving draft keeps was released")
	}
	c, ok := l.Lookup("myorg/repo1", 5)
	if !ok {
		t.Fatal("claim gone")
	}
	f := hub.claimProgressFor(c, time.Now())
	if f.draft == nil || f.draft.number != 9 || f.draftIdle != config.DefaultClaimDraftIdleRelease {
		t.Fatalf("row facts = %+v", f)
	}
	p := claimProgressOf(f, time.Now())
	if p.State != claimProgressWorking || !strings.Contains(p.Text, "alice's draft pull request #9") ||
		!strings.Contains(p.Text, "10m ago") || p.ReleaseAt == nil || !p.ReleaseAt.Equal(pushed.Add(config.DefaultClaimDraftIdleRelease)) {
		t.Fatalf("work.claim = %+v", p)
	}
	// The read is not repeated every tick: a sweep inside the window keeps
	// the claim without asking the forge again.
	reads := 0
	hub.personPRRead = func(context.Context, string, int) (personPullRequest, error) {
		reads++
		return personPullRequest{read: true, draft: true, moved: pushed}, nil
	}
	if n := hub.releaseEvidencelessClaims(time.Now().Add(5 * time.Minute)); n != 0 || reads != 0 {
		t.Fatalf("released %d claims with %d reads inside the window", n, reads)
	}
	// Once the draft can have rested the whole window, it is asked again, and
	// a draft that has not moved since is released.
	if n := hub.releaseEvidencelessClaims(pushed.Add(config.DefaultClaimDraftIdleRelease + time.Minute)); n != 1 {
		t.Fatalf("released %d claims a window after the draft's last move, want 1", n)
	}
}

// A comment by the claimant keeps a draft-held claim like a push does, also
// past the no-evidence window.
func TestPersonClaimDraftKeptByTheClaimantsComment(t *testing.T) {
	commented := time.Now().Add(-40 * time.Minute)
	hub, _, l, calls := personDraftClaim(t, ghpkg.IssueEvent{Actor: "alice", Event: "commented", Body: "still on it", At: commented})
	stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true, moved: time.Now().Add(-2 * time.Hour)}})
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
		t.Fatalf("released %d claims (forge calls %+v), want the comment to keep the claim", n, *calls)
	}
	if _, held := l.Lookup("myorg/repo1", 5); !held {
		t.Fatal("the claim a comment keeps was released")
	}
}

// With the setting off a draft keeps the claim like any other open pull
// request, for as long as it is open.
func TestPersonClaimDraftKeptWhenTheRuleIsOff(t *testing.T) {
	hub, s, l, calls := personDraftClaim(t)
	stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true, moved: time.Now().Add(-2 * time.Hour)}})
	s.deps.Config.Governor.Claims.DraftIdleReleaseS = -1
	if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
		t.Fatalf("released %d claims with the rule off (forge calls %+v)", n, *calls)
	}
	if _, held := l.Lookup("myorg/repo1", 5); !held {
		t.Fatal("the claim is gone")
	}
}

// A pull request that is not a draft keeps the claim for as long as it is
// open, and a draft nobody can read keeps it too: unknown is not a verdict.
func TestPersonClaimDraftReadFailuresKeepTheClaim(t *testing.T) {
	t.Run("not a draft", func(t *testing.T) {
		hub, _, l, calls := personDraftClaim(t)
		stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: false, moved: time.Now().Add(-2 * time.Hour)}})
		if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
			t.Fatalf("released %d claims behind an open pull request that is not a draft", n)
		}
		if _, held := l.Lookup("myorg/repo1", 5); !held {
			t.Fatal("the claim is gone")
		}
	})
	t.Run("the pull request cannot be read", func(t *testing.T) {
		hub, _, l, calls := personDraftClaim(t)
		stubPersonPR(hub, nil)
		if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
			t.Fatalf("released %d claims behind a pull request the forge would not describe", n)
		}
		if _, held := l.Lookup("myorg/repo1", 5); !held {
			t.Fatal("the claim is gone")
		}
	})
	t.Run("when the draft moved is unknown", func(t *testing.T) {
		hub, _, l, calls := personDraftClaim(t)
		stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true}})
		if n := hub.releaseEvidencelessClaims(time.Now()); n != 0 || len(*calls) != 0 {
			t.Fatalf("released %d claims without knowing when the draft last moved", n)
		}
		if _, held := l.Lookup("myorg/repo1", 5); !held {
			t.Fatal("the claim is gone")
		}
	})
}

// The row of a claim a draft holds names who holds the issue and says the
// claim ends with the draft's rest; the hand-out section says the same to the
// next worker, and both spell that nobody pushes to the draft.
func TestPersonClaimDraftRowAndHandOut(t *testing.T) {
	rested := time.Now().Add(-2 * time.Hour)
	p := claimProgressOf(claimProgressFacts{
		claimedAt: time.Now().Add(-3 * time.Hour), person: true, holder: "alice",
		draft:     &personClaimDraft{repo: "myorg/repo1", number: 9, moved: rested},
		draftIdle: config.DefaultClaimDraftIdleRelease,
	}, time.Now())
	if p.State != claimProgressQuiet || !strings.Contains(p.Text, "alice's draft pull request #9 has not moved") ||
		!strings.Contains(p.Text, "the hive is taking the claim back") || p.ReleaseAt == nil || !p.ReleaseAt.Equal(rested.Add(config.DefaultClaimDraftIdleRelease)) {
		t.Fatalf("work.claim = %+v", p)
	}
	hub, _, _, _ := personDraftClaim(t)
	hub.rememberDraftHandOver(claims.Claim{Repo: "myorg/repo1", Issue: 5, Holder: "alice"},
		personClaimDraft{repo: "myorg/repo1", number: 9, moved: rested}, time.Now())
	section := hub.priorDraftPromptSection("myorg/repo1#5", time.Now())
	for _, want := range []string{priorDraftPromptHeading, "alice", "myorg/repo1#9", "Nobody pushes to that draft", "Open a pull request of your own"} {
		if !strings.Contains(section, want) {
			t.Errorf("hand-out section missing %q: %q", want, section)
		}
	}
	if got := hub.priorDraftPromptSection("myorg/repo1#6", time.Now()); got != "" {
		t.Errorf("hand-out section for an issue with no draft = %q", got)
	}
	if got := hub.priorDraftPromptSection("myorg/repo1#5", time.Now().Add(workNoteKeep+time.Minute)); got != "" {
		t.Errorf("hand-out section after a day = %q", got)
	}
}

// The row the tracker shows for a draft-held claim carries the same caption
// machinery as every claimed issue.
func TestPersonClaimDraftRowCaption(t *testing.T) {
	hub, s, _, _ := personDraftClaim(t)
	stubPersonPR(hub, map[int]personPullRequest{9: {read: true, draft: true, moved: time.Now().Add(-10 * time.Minute)}})
	hub.releaseEvidencelessClaims(time.Now())
	it := StageTrackerItem{Kind: "issue", Repo: "myorg/repo1", Number: 5, Stage: stagelabels.Claimed.Number(),
		Caption: stageTrackerClaimedCaption, Work: &StageTrackerWork{Active: true}}
	s.stageTrackerApplyClaimProgress(&it, time.Now())
	if !strings.HasPrefix(it.Caption, "Claimed; alice's draft pull request #9") {
		t.Fatalf("caption = %q", it.Caption)
	}
}
